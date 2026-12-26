package roleproc

import (
	"context"
	"encoding/json"
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// natsProbeProxy is a tiny TCP proxy that can simulate a NATS outage (closing
// active connections and rejecting new ones) without stopping the real server.
type natsProbeProxy struct {
	t        *testing.T
	upstream string
	ln       net.Listener

	mu      sync.Mutex
	up      bool
	stalled atomic.Bool
	conns   map[net.Conn]bool
}

func newNATSProxy(t *testing.T, upstreamURL string) *natsProbeProxy {
	t.Helper()
	u, err := url.Parse(upstreamURL)
	if err != nil {
		t.Fatalf("parse upstream nats url: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("proxy listen: %v", err)
	}
	p := &natsProbeProxy{t: t, upstream: u.Host, ln: ln, up: true, conns: map[net.Conn]bool{}}
	go p.acceptLoop()
	t.Cleanup(func() { p.Close() })
	return p
}

func (p *natsProbeProxy) URL() string { return "nats://" + p.ln.Addr().String() }

// SetStall makes active proxied connections keep their TCP session open but
// discard all bytes in both directions (simulates a hung NATS ack window).
func (p *natsProbeProxy) SetStall(stall bool) { p.stalled.Store(stall) }

func (p *natsProbeProxy) SetUp(up bool) {
	p.mu.Lock()
	p.up = up
	var toClose []net.Conn
	if !up {
		for c := range p.conns {
			toClose = append(toClose, c)
		}
		p.conns = map[net.Conn]bool{}
	}
	p.mu.Unlock()
	for _, c := range toClose {
		_ = c.Close()
	}
}

func (p *natsProbeProxy) Close() {
	_ = p.ln.Close()
	p.SetUp(false)
}

func (p *natsProbeProxy) acceptLoop() {
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		up := p.up
		p.mu.Unlock()
		if !up {
			_ = c.Close()
			continue
		}
		go p.handle(c)
	}
}

func (p *natsProbeProxy) handle(client net.Conn) {
	upstream, err := net.DialTimeout("tcp", p.upstream, 2*time.Second)
	if err != nil {
		_ = client.Close()
		return
	}
	p.mu.Lock()
	if !p.up {
		p.mu.Unlock()
		_ = client.Close()
		_ = upstream.Close()
		return
	}
	p.conns[client] = true
	p.conns[upstream] = true
	p.mu.Unlock()
	var wg sync.WaitGroup
	wg.Add(2)
	pump := func(dst, src net.Conn) {
		defer wg.Done()
		defer func() { _ = dst.Close(); _ = src.Close() }()
		buf := make([]byte, 32*1024)
		for {
			n, err := src.Read(buf)
			if err != nil {
				return
			}
			if n == 0 || p.stalled.Load() {
				continue
			}
			if _, err := dst.Write(buf[:n]); err != nil {
				return
			}
		}
	}
	go pump(upstream, client)
	go pump(client, upstream)
	wg.Wait()
	p.mu.Lock()
	delete(p.conns, client)
	delete(p.conns, upstream)
	p.mu.Unlock()
}

func TestNATSDownTradingContinuesAndOutboxCatchesUp(t *testing.T) {
	upstream := requireTestNATS(t)
	proxy := newNATSProxy(t, upstream)
	env := startNATSTestEnvURL(t, proxy.URL())
	ctx := context.Background()
	env.startChild("engine", map[string]string{
		"MARKET_ENGINE_ID":      "eng-" + env.suffix,
		"MARKET_ENGINE_POLL_MS": "20",
		"MARKET_LEASE_TTL_MS":   "1200",
		"MARKET_SNAPSHOT_EVERY": "100",
		"MARKET_LOG_SILENT":     "1",
	})
	env.startChild("settler", map[string]string{
		"MARKET_SETTLER_ID":        "set-" + env.suffix,
		"MARKET_SETTLER_POLL_MS":   "20",
		"MARKET_ROLE_LEASE_TTL_MS": "1200",
		"MARKET_LOG_SILENT":        "1",
	})

	create := map[string]any{
		"name": "S4b NATS 故障演练", "season_no": 1, "season_label": "S4b-D6",
		"start_date": "2026-12-24", "end_date": "2026-12-24",
		"trading_days": []string{"2026-12-24"},
		"symbols":      []map[string]any{{"symbol": "600519", "display_name": "贵州茅台", "shard_id": 0, "prev_close": 1000, "issued_shares": 1000000, "float_shares": 1000000}},
	}
	r := apiDo(t, env.api1.url, "POST", "/api/v1/admin/market/markets", env.tokAdm, "", create)
	if r.status != 201 {
		t.Fatalf("create market status=%d body=%s", r.status, r.raw)
	}
	marketID := r.body["id"].(string)
	r = apiDo(t, env.api1.url, "POST", "/api/v1/admin/market/markets/"+marketID+"/open", env.tokAdm, "", map[string]any{})
	if r.status != 200 {
		t.Fatalf("open market status=%d body=%s", r.status, r.raw)
	}
	r = apiDo(t, env.api1.url, "POST", "/api/v1/market/"+marketID+"/accounts", env.tokA, "d6-join-a", nil)
	if r.status != 201 {
		t.Fatalf("join A status=%d body=%s", r.status, r.raw)
	}
	r = apiDo(t, env.api1.url, "POST", "/api/v1/market/"+marketID+"/accounts", env.tokB, "d6-join-b", nil)
	if r.status != 201 {
		t.Fatalf("join B status=%d body=%s", r.status, r.raw)
	}
	acctB := r.body["account_id"].(string)
	r = apiDo(t, env.api1.url, "POST", "/api/v1/admin/market/markets/"+marketID+"/adjustment-requests", env.tokAdm, "d6-stock-b", map[string]any{
		"target_account_id": acctB, "asset_type": "STOCK", "symbol": "600519",
		"delta_cents": 1000, "reason": "D6 演练库存",
	})
	if r.status != 201 {
		t.Fatalf("stock adjustment status=%d body=%s", r.status, r.raw)
	}

	client, snaps := subscribeNATSClient(t, env.api1.url, marketID, env.tokA, []string{"private.orders", "private.account", "trades.600519"}, nil)
	defer client.close()

	submitPair := func(tag string, price int64) (string, string) {
		t.Helper()
		r1 := apiDo(t, env.api1.url, "POST", "/api/v1/market/"+marketID+"/orders", env.tokA, "", map[string]any{
			"client_order_id": "d6-buy-" + tag, "symbol": "600519", "side": "buy",
			"order_type": "limit", "tif": "day", "price": price, "qty": 100,
		})
		if r1.status != 201 {
			t.Fatalf("buy %s status=%d body=%s", tag, r1.status, r1.raw)
		}
		r2 := apiDo(t, env.api1.url, "POST", "/api/v1/market/"+marketID+"/orders", env.tokB, "", map[string]any{
			"client_order_id": "d6-sell-" + tag, "symbol": "600519", "side": "sell",
			"order_type": "limit", "tif": "day", "price": price, "qty": 100,
		})
		if r2.status != 201 {
			t.Fatalf("sell %s status=%d body=%s", tag, r2.status, r2.raw)
		}
		return r1.body["order_id"].(string), r2.body["order_id"].(string)
	}
	waitOrderStatus := func(orderID, token, want string) {
		t.Helper()
		waitFor(t, 8*time.Second, "order "+orderID+" "+want, func() (bool, error) {
			res := apiDo(t, env.api1.url, "GET", "/api/v1/market/orders/"+orderID, token, "", nil)
			if res.status != 200 {
				return false, nil
			}
			st, _ := res.body["status"].(string)
			return st == want, nil
		})
	}

	// Trade 1 with NATS up: trade delta arrives.
	buy1, sell1 := submitPair("1", 1000)
	waitOrderStatus(buy1, env.tokA, "filled")
	waitOrderStatus(sell1, env.tokB, "filled")
	tradeDelta := client.waitFor("trades delta before outage", 5*time.Second, func(m wsTestMsg) bool {
		return m.Type == "delta" && m.Channel == "trades.600519"
	})
	if tradeDelta.Seq <= snaps["trades.600519"].Seq {
		t.Fatalf("trade delta seq %d not > snapshot %d", tradeDelta.Seq, snaps["trades.600519"].Seq)
	}
	waitFor(t, 5*time.Second, "trade 1 settled", func() (bool, error) {
		var n int
		err := env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.trades WHERE market_id=$1 AND settlement_status='settled'`, marketID).Scan(&n)
		return n >= 1, err
	})

	// ---- NATS outage ----
	proxy.SetUp(false)
	unpublishedBefore := 0
	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.ws_messages WHERE market_id=$1 AND published_at IS NULL`, marketID).Scan(&unpublishedBefore); err != nil {
		t.Fatal(err)
	}
	buy2, sell2 := submitPair("2", 1000)
	waitOrderStatus(buy2, env.tokA, "filled")
	waitOrderStatus(sell2, env.tokB, "filled")
	waitFor(t, 8*time.Second, "trade 2 settled during NATS outage", func() (bool, error) {
		var n int
		err := env.pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM market.trades WHERE market_id=$1 AND settlement_status='settled'`, marketID).Scan(&n)
		return n >= 2, err
	})
	rec := apiDo(t, env.api1.url, "POST", "/api/v1/admin/market/markets/"+marketID+"/reconcile", env.tokAdm, "", nil)
	if rec.status != 200 || rec.body["passed"] != true {
		t.Fatalf("reconcile during NATS outage status=%d body=%s", rec.status, rec.raw)
	}
	waitFor(t, 8*time.Second, "unpublished ws_messages queued during NATS outage", func() (bool, error) {
		var n int
		err := env.pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM market.ws_messages WHERE market_id=$1 AND published_at IS NULL`, marketID).Scan(&n)
		return n > unpublishedBefore, err
	})

	// ---- NATS recovery ----
	proxy.SetUp(true)
	waitFor(t, 20*time.Second, "outbox catch-up published all ws_messages", func() (bool, error) {
		var n int
		err := env.pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM market.ws_messages WHERE market_id=$1 AND published_at IS NULL`, marketID).Scan(&n)
		return n == 0, err
	})
	// API NATS reconnect either resyncs clients or delivers the durable backlog;
	// accept either a resync_required or the missed delta, then resync to verify
	// the snapshot reflects the outage trades.
	resyncReq := client.waitFor("resync_required or delta after NATS recovery", 10*time.Second, func(m wsTestMsg) bool {
		if m.Type == "resync_required" && m.Channel == "private.orders" {
			return true
		}
		if m.Type == "delta" && m.Channel == "private.orders" {
			return true
		}
		return false
	})
	client.send(map[string]any{"type": "resync", "channel": "private.orders"})
	ordersSnap := client.waitFor("private.orders snapshot after recovery resync", 8*time.Second, func(m wsTestMsg) bool {
		return m.Type == "snapshot" && m.Channel == "private.orders"
	})
	var snapOrders struct {
		Orders []struct {
			OrderID string `json:"order_id"`
		} `json:"orders"`
	}
	if err := json.Unmarshal(ordersSnap.Data, &snapOrders); err != nil {
		t.Fatalf("orders snapshot data: %v", err)
	}
	foundBuy2 := false
	for _, o := range snapOrders.Orders {
		if o.OrderID == buy2 {
			foundBuy2 = true
		}
	}
	if !foundBuy2 {
		t.Fatalf("post-recovery snapshot missing order %s: %s", buy2, ordersSnap.Data)
	}

	// A new order after recovery produces a live delta again.
	buy3, sell3 := submitPair("3", 1000)
	waitOrderStatus(buy3, env.tokA, "filled")
	waitOrderStatus(sell3, env.tokB, "filled")
	client.waitFor("live delta after NATS recovery", 8*time.Second, func(m wsTestMsg) bool {
		if m.Type != "delta" || m.Channel != "private.orders" {
			return false
		}
		var d struct {
			Events []struct {
				OrderID string `json:"order_id"`
			} `json:"events"`
		}
		if json.Unmarshal(m.Data, &d) != nil {
			return false
		}
		for _, ev := range d.Events {
			if ev.OrderID == buy3 {
				return true
			}
		}
		return false
	})
	t.Logf("[nats-d6] trade1 settled, NATS outage trade2 settled+reconciled, unpublished queued and published after recovery; resync=%s", resyncReq.Type)
}

func TestRelayPublishTimeoutRecoversAfterStalledNATS(t *testing.T) {
	upstream := requireTestNATS(t)
	proxy := newNATSProxy(t, upstream)
	env := startNATSTestEnvURL(t, proxy.URL())
	ctx := context.Background()
	create := map[string]any{
		"name": "S4d D6 stalled publish", "season_no": 1, "season_label": "S4d-D6",
		"start_date": "2026-12-24", "end_date": "2026-12-24",
		"trading_days": []string{"2026-12-24"},
		"symbols":      []map[string]any{{"symbol": "600519", "display_name": "贵州茅台", "shard_id": 0, "prev_close": 1000, "issued_shares": 1000000, "float_shares": 1000000}},
	}
	r := apiDo(t, env.api1.url, "POST", "/api/v1/admin/market/markets", env.tokAdm, "", create)
	if r.status != 201 {
		t.Fatalf("create market status=%d body=%s", r.status, r.raw)
	}
	marketID := r.body["id"].(string)
	r = apiDo(t, env.api1.url, "POST", "/api/v1/admin/market/markets/"+marketID+"/open", env.tokAdm, "", map[string]any{})
	if r.status != 200 {
		t.Fatalf("open market status=%d body=%s", r.status, r.raw)
	}
	r = apiDo(t, env.api1.url, "POST", "/api/v1/market/"+marketID+"/accounts", env.tokA, "stall-join-a", nil)
	if r.status != 201 {
		t.Fatalf("join A status=%d body=%s", r.status, r.raw)
	}
	client, _ := subscribeNATSClient(t, env.api1.url, marketID, env.tokA, []string{"private.orders"}, nil)
	defer client.close()
	submit := func(id string) {
		t.Helper()
		res := apiDo(t, env.api1.url, "POST", "/api/v1/market/"+marketID+"/orders", env.tokA, "", map[string]any{
			"client_order_id": id, "symbol": "600519", "side": "buy",
			"order_type": "limit", "tif": "day", "price": 1000, "qty": 100,
		})
		if res.status != 201 {
			t.Fatalf("submit %s status=%d body=%s", id, res.status, res.raw)
		}
	}
	submit("stall-1")
	client.waitFor("first private.orders delta", 5*time.Second, func(m wsTestMsg) bool {
		return m.Type == "delta" && m.Channel == "private.orders"
	})
	// Stall the NATS connection without closing it, then trigger a publish.
	proxy.SetStall(true)
	submit("stall-2")
	waitFor(t, 5*time.Second, "ws_messages queued while NATS stalled", func() (bool, error) {
		var n int
		err := env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.ws_messages WHERE market_id=$1 AND published_at IS NULL`, marketID).Scan(&n)
		return n > 0, err
	})
	time.Sleep(700 * time.Millisecond)
	// Drop the stalled TCP session so the client reconnects to a clean NATS stream.
	proxy.SetStall(false)
	proxy.SetUp(false)
	proxy.SetUp(true)
	waitFor(t, 12*time.Second, "stalled publish recovers and drains ws_messages", func() (bool, error) {
		var n int
		err := env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.ws_messages WHERE market_id=$1 AND published_at IS NULL`, marketID).Scan(&n)
		return n == 0, err
	})
}

func TestNATSRelayFailoverResyncAllAndContinue(t *testing.T) {
	env := newMPEnv(t)
	natsURL := requireTestNATS(t)
	suffix := env.dbName[len(env.dbName)-6:]
	mkRelay := func(id string) *childProc {
		return env.startChild("relay", map[string]string{
			"MARKET_NATS_URL":          natsURL,
			"MARKET_RELAY_ID":          id,
			"MARKET_ROLE_LEASE_TTL_MS": "400",
			"MARKET_RELAY_POLL_MS":     "20",
			"MARKET_RELAY_SWEEP_MS":    "60000",
			"MARKET_WS_HISTORY":        "50",
			"MARKET_LOG_SILENT":        "1",
		})
	}
	relayA := mkRelay("relay-a-" + suffix)
	relayB := mkRelay("relay-b-" + suffix)
	api := env.startChild("api", map[string]string{
		"MARKET_LOCAL_WORKER":          "0",
		"MARKET_HTTP_ADDR":             "127.0.0.1:0",
		"MARKET_CLOSE_WAIT_MS":         "15000",
		"MARKET_NATS_URL":              natsURL,
		"MARKET_API_INSTANCE_ID":       "api-failover-" + suffix,
		"MARKET_WS_CONTROL_TIMEOUT_MS": "2000",
		"MARKET_WS_INTEREST_TTL_MS":    "10000",
		"MARKET_WS_HISTORY":            "50",
		"MARKET_LOG_SILENT":            "1",
	})
	ctx := context.Background()

	readLeader := func() (string, int64) {
		var leader string
		var epoch int64
		_ = env.pool.QueryRow(ctx, `
			SELECT leader_id, epoch FROM market.role_leases WHERE role='ws_relay'`).Scan(&leader, &epoch)
		return leader, epoch
	}
	var leader string
	waitFor(t, 5*time.Second, "ws_relay leader elected", func() (bool, error) {
		leader, _ = readLeader()
		return leader == "relay-a-"+suffix || leader == "relay-b-"+suffix, nil
	})
	leaderProc := relayA
	standbyID := "relay-b-" + suffix
	if leader == "relay-b-"+suffix {
		leaderProc = relayB
		standbyID = "relay-a-" + suffix
	}

	create := map[string]any{
		"name": "S4b relay 换主", "season_no": 1, "season_label": "S4b-relay",
		"start_date": "2026-12-24", "end_date": "2026-12-24",
		"trading_days": []string{"2026-12-24"},
		"symbols":      []map[string]any{{"symbol": "600519", "display_name": "贵州茅台", "shard_id": 0, "prev_close": 1000, "issued_shares": 1000000, "float_shares": 1000000}},
	}
	r := apiDo(t, api.url, "POST", "/api/v1/admin/market/markets", env.tokAdm, "", create)
	if r.status != 201 {
		t.Fatalf("create market status=%d body=%s", r.status, r.raw)
	}
	marketID := r.body["id"].(string)
	r = apiDo(t, api.url, "POST", "/api/v1/admin/market/markets/"+marketID+"/open", env.tokAdm, "", map[string]any{})
	if r.status != 200 {
		t.Fatalf("open status=%d body=%s", r.status, r.raw)
	}
	r = apiDo(t, api.url, "POST", "/api/v1/market/"+marketID+"/accounts", env.tokA, "relay-join-a", nil)
	if r.status != 201 {
		t.Fatalf("join A status=%d body=%s", r.status, r.raw)
	}
	client, snaps := subscribeNATSClient(t, api.url, marketID, env.tokA, []string{"private.orders"}, nil)
	defer client.close()
	r = apiDo(t, api.url, "POST", "/api/v1/market/"+marketID+"/orders", env.tokA, "", map[string]any{
		"client_order_id": "relay-order-1", "symbol": "600519", "side": "buy",
		"order_type": "limit", "tif": "day", "price": 1000, "qty": 100,
	})
	if r.status != 201 {
		t.Fatalf("submit order1 status=%d body=%s", r.status, r.raw)
	}
	order1 := r.body["order_id"].(string)
	delta1 := client.waitFor("delta before relay failover", 5*time.Second, func(m wsTestMsg) bool {
		if m.Type != "delta" || m.Channel != "private.orders" {
			return false
		}
		var d struct {
			Events []struct {
				OrderID string `json:"order_id"`
			} `json:"events"`
		}
		if json.Unmarshal(m.Data, &d) != nil {
			return false
		}
		for _, ev := range d.Events {
			if ev.OrderID == order1 {
				return true
			}
		}
		return false
	})

	leaderProc.kill()
	waitFor(t, 5*time.Second, "standby relay takeover", func() (bool, error) {
		l, e := readLeader()
		return l == standbyID && e >= 2, nil
	})
	// New leader broadcasts resync_all; API forwards resync_required(relay_failover).
	rr := client.waitFor("resync_required after relay failover", 5*time.Second, func(m wsTestMsg) bool {
		if m.Type != "resync_required" || m.Channel != "private.orders" {
			return false
		}
		var d map[string]any
		_ = json.Unmarshal(m.Data, &d)
		return d["reason"] == "relay_failover"
	})
	_ = rr
	// A stale last_seq from before the relay reset is rejected as
	// history_unavailable instead of silently skipping state.
	staleClient := dialWSClient(t, api.url, marketID, env.tokA)
	defer staleClient.close()
	staleClient.send(map[string]any{
		"type":     "subscribe",
		"channels": []string{"private.orders"},
		"last_seq": map[string]any{"private.orders": delta1.Seq},
	})
	staleRR := staleClient.waitFor("resync_required history_unavailable", 5*time.Second, func(m wsTestMsg) bool {
		return m.Type == "resync_required" && m.Channel == "private.orders"
	})
	var staleData map[string]any
	_ = json.Unmarshal(staleRR.Data, &staleData)
	if staleData["reason"] != "history_unavailable" {
		t.Fatalf("stale last_seq reason = %v want history_unavailable", staleData["reason"])
	}
	client.send(map[string]any{"type": "resync", "channel": "private.orders"})
	snap := client.waitFor("resync snapshot after relay failover", 5*time.Second, func(m wsTestMsg) bool {
		return m.Type == "snapshot" && m.Channel == "private.orders" && m.Seq > delta1.Seq
	})
	if snap.Seq <= delta1.Seq {
		t.Fatalf("failover snapshot seq %d <= delta seq %d", snap.Seq, delta1.Seq)
	}
	// New leader continues publishing deltas.
	r = apiDo(t, api.url, "POST", "/api/v1/market/"+marketID+"/orders", env.tokA, "", map[string]any{
		"client_order_id": "relay-order-2", "symbol": "600519", "side": "buy",
		"order_type": "limit", "tif": "day", "price": 1000, "qty": 100,
	})
	if r.status != 201 {
		t.Fatalf("submit order2 status=%d body=%s", r.status, r.raw)
	}
	order2 := r.body["order_id"].(string)
	delta2 := client.waitFor("delta after relay failover", 5*time.Second, func(m wsTestMsg) bool {
		if m.Type != "delta" || m.Channel != "private.orders" {
			return false
		}
		var d struct {
			Events []struct {
				OrderID string `json:"order_id"`
			} `json:"events"`
		}
		if json.Unmarshal(m.Data, &d) != nil {
			return false
		}
		for _, ev := range d.Events {
			if ev.OrderID == order2 {
				return true
			}
		}
		return false
	})
	if delta2.Seq <= snap.Seq {
		t.Fatalf("post-failover delta seq %d <= snapshot seq %d", delta2.Seq, snap.Seq)
	}
	_ = snaps
	leaderAfter, epochAfter := readLeader()
	t.Logf("[nats-failover] killed %s; new leader %s epoch=%d; snapshot seq=%d; post-failover delta seq=%d",
		leader, leaderAfter, epochAfter, snap.Seq, delta2.Seq)
}
