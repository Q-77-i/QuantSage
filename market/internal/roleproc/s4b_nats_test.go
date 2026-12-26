package roleproc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"quantsage/market/internal/bench"
)

type wsTestMsg struct {
	Type    string          `json:"type"`
	Channel string          `json:"channel"`
	Seq     int64           `json:"seq"`
	Ts      string          `json:"ts"`
	Data    json.RawMessage `json:"data"`
}

type wsTestClient struct {
	t       *testing.T
	conn    *websocket.Conn
	msgs    chan wsTestMsg
	mu      sync.Mutex
	closed  bool
	pending []wsTestMsg
}

func dialWSClient(t *testing.T, baseURL, marketID, token string) *wsTestClient {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	u := "ws" + strings.TrimPrefix(baseURL, "http") + "/api/v1/market/ws?market_id=" + marketID
	opts := &websocket.DialOptions{HTTPHeader: http.Header{}}
	opts.HTTPHeader.Set("Cookie", "qs_session="+token)
	conn, _, err := websocket.Dial(ctx, u, opts)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	c := &wsTestClient{t: t, conn: conn, msgs: make(chan wsTestMsg, 256)}
	go func() {
		defer close(c.msgs)
		for {
			_, data, err := conn.Read(context.Background())
			if err != nil {
				return
			}
			var m wsTestMsg
			if err := json.Unmarshal(data, &m); err != nil {
				continue
			}
			c.mu.Lock()
			closed := c.closed
			c.mu.Unlock()
			if closed {
				return
			}
			select {
			case c.msgs <- m:
			default:
			}
		}
	}()
	return c
}

func (c *wsTestClient) close() {
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		_ = c.conn.CloseNow()
	}
	c.mu.Unlock()
}

func (c *wsTestClient) send(v any) {
	c.t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		c.t.Fatalf("marshal ws: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := c.conn.Write(ctx, websocket.MessageText, data); err != nil {
		c.t.Fatalf("ws write: %v", err)
	}
}

func (c *wsTestClient) waitFor(desc string, timeout time.Duration, pred func(wsTestMsg) bool) wsTestMsg {
	c.t.Helper()
	deadline := time.After(timeout)
	for {
		for i, m := range c.pending {
			if pred(m) {
				c.pending = append(c.pending[:i], c.pending[i+1:]...)
				return m
			}
		}
		select {
		case m, ok := <-c.msgs:
			if !ok {
				c.t.Fatalf("ws closed while waiting for %s", desc)
			}
			if pred(m) {
				return m
			}
			c.pending = append(c.pending, m)
		case <-deadline:
			c.t.Fatalf("timeout waiting for %s (pending=%d)", desc, len(c.pending))
		}
	}
}

func (c *wsTestClient) tryRead(timeout time.Duration) (wsTestMsg, bool) {
	for len(c.pending) > 0 {
		m := c.pending[0]
		c.pending = c.pending[1:]
		return m, true
	}
	select {
	case m, ok := <-c.msgs:
		return m, ok
	case <-time.After(timeout):
		return wsTestMsg{}, false
	}
}

func requireTestNATS(t *testing.T) string {
	t.Helper()
	url := strings.TrimSpace(os.Getenv("MARKET_TEST_NATS_URL"))
	if url == "" {
		t.Skip("MARKET_TEST_NATS_URL not set; skipping NATS integration test")
	}
	return url
}

func subscribeNATSClient(t *testing.T, baseURL, marketID, token string, channels []string, lastSeq map[string]int64) (*wsTestClient, map[string]wsTestMsg) {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	var lastErr string
	for {
		c := dialWSClient(t, baseURL, marketID, token)
		sub := map[string]any{"type": "subscribe", "channels": channels}
		if lastSeq != nil {
			sub["last_seq"] = lastSeq
		}
		c.send(sub)
		snaps := map[string]wsTestMsg{}
		ok := true
		for len(snaps) < len(channels) {
			m, got := c.tryRead(300 * time.Millisecond)
			if !got {
				ok = false
				break
			}
			if m.Type == "error" {
				lastErr = string(m.Data)
				ok = false
				break
			}
			if m.Type == "snapshot" {
				snaps[m.Channel] = m
			}
		}
		if ok && len(snaps) == len(channels) {
			return c, snaps
		}
		c.close()
		if time.Now().After(deadline) {
			t.Fatalf("subscribe NATS client failed: last error %s", lastErr)
		}
		time.Sleep(80 * time.Millisecond)
	}
}

type natsTestEnv struct {
	*mpEnv
	natsURL string
	suffix  string
	api1    *childProc
	api2    *childProc
	relay   *childProc
}

func natsTestSilent() map[string]string {
	if os.Getenv("S4B_TEST_LOG") != "" {
		return map[string]string{"MARKET_LOG_SILENT": "0"}
	}
	return map[string]string{"MARKET_LOG_SILENT": "1"}
}

func withNATSLog(base map[string]string) map[string]string {
	for k, v := range natsTestSilent() {
		base[k] = v
	}
	return base
}

func startNATSTestEnv(t *testing.T) *natsTestEnv {
	t.Helper()
	return startNATSTestEnvURL(t, requireTestNATS(t))
}

func startNATSTestEnvURL(t *testing.T, natsURL string) *natsTestEnv {
	t.Helper()
	return startNATSTestEnvHistory(t, natsURL, 50)
}

func startNATSTestEnvHistory(t *testing.T, natsURL string, history int) *natsTestEnv {
	t.Helper()
	env := newMPEnv(t)
	suffix := env.dbName[len(env.dbName)-6:]
	hist := "50"
	if history > 0 {
		hist = fmt.Sprintf("%d", history)
	}
	relay := env.startChild("relay", withNATSLog(map[string]string{
		"MARKET_NATS_URL":          natsURL,
		"MARKET_RELAY_ID":          "relay-" + suffix,
		"MARKET_ROLE_LEASE_TTL_MS": "600",
		"MARKET_RELAY_POLL_MS":     "20",
		"MARKET_RELAY_SWEEP_MS":    "60000",
		"MARKET_WS_HISTORY":        hist,
	}))
	api1 := env.startChild("api", map[string]string{
		"MARKET_LOCAL_WORKER":          "0",
		"MARKET_HTTP_ADDR":             "127.0.0.1:0",
		"MARKET_CLOSE_WAIT_MS":         "15000",
		"MARKET_NATS_URL":              natsURL,
		"MARKET_API_INSTANCE_ID":       "api1-" + suffix,
		"MARKET_WS_CONTROL_TIMEOUT_MS": "2000",
		"MARKET_WS_INTEREST_TTL_MS":    "5000",
		"MARKET_WS_HISTORY":            hist,
		"MARKET_LOG_SILENT":            "1",
	})
	api2 := env.startChild("api", map[string]string{
		"MARKET_LOCAL_WORKER":          "0",
		"MARKET_HTTP_ADDR":             "127.0.0.1:0",
		"MARKET_CLOSE_WAIT_MS":         "15000",
		"MARKET_NATS_URL":              natsURL,
		"MARKET_API_INSTANCE_ID":       "api2-" + suffix,
		"MARKET_WS_CONTROL_TIMEOUT_MS": "2000",
		"MARKET_WS_INTEREST_TTL_MS":    "5000",
		"MARKET_WS_HISTORY":            hist,
		"MARKET_LOG_SILENT":            "1",
	})
	return &natsTestEnv{mpEnv: env, natsURL: natsURL, suffix: suffix, api1: api1, api2: api2, relay: relay}
}

func TestNATSModeTwoAPIsSnapshotReplayResync(t *testing.T) {
	env := startNATSTestEnv(t)
	ctx := context.Background()

	create := map[string]any{
		"name": "S4b NATS 演练", "season_no": 1, "season_label": "S4b",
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
	r = apiDo(t, env.api1.url, "POST", "/api/v1/market/"+marketID+"/accounts", env.tokA, "nat-join-a", nil)
	if r.status != 201 {
		t.Fatalf("join A status=%d body=%s", r.status, r.raw)
	}
	acctA := r.body["account_id"].(string)
	r = apiDo(t, env.api1.url, "POST", "/api/v1/market/"+marketID+"/accounts", env.tokB, "nat-join-b", nil)
	if r.status != 201 {
		t.Fatalf("join B status=%d body=%s", r.status, r.raw)
	}
	acctB := r.body["account_id"].(string)

	channels := []string{"market.status", "private.orders", "private.account"}
	client1, snaps1 := subscribeNATSClient(t, env.api1.url, marketID, env.tokA, channels, nil)
	defer client1.close()
	for _, ch := range channels {
		if snaps1[ch].Seq < 1 || snaps1[ch].Ts == "" {
			t.Fatalf("snapshot %s missing seq/ts: %+v", ch, snaps1[ch])
		}
	}
	var statusData map[string]any
	if err := json.Unmarshal(snaps1["market.status"].Data, &statusData); err != nil || statusData["status"] != "trading" {
		t.Fatalf("market.status snapshot data=%s err=%v", snaps1["market.status"].Data, err)
	}
	var acctSnap map[string]any
	if err := json.Unmarshal(snaps1["private.account"].Data, &acctSnap); err != nil || acctSnap["account_id"] != acctA {
		t.Fatalf("private.account snapshot data=%s err=%v", snaps1["private.account"].Data, err)
	}

	// New order via API triggers an outbox account dirty row -> relay delta.
	r = apiDo(t, env.api1.url, "POST", "/api/v1/market/"+marketID+"/orders", env.tokA, "", map[string]any{
		"client_order_id": "nat-order-1", "symbol": "600519", "side": "buy",
		"order_type": "limit", "tif": "day", "price": 1000, "qty": 100,
	})
	if r.status != 201 {
		t.Fatalf("submit order status=%d body=%s", r.status, r.raw)
	}
	orderID := r.body["order_id"].(string)
	ordersDelta := client1.waitFor("private.orders queued delta", 5*time.Second, func(m wsTestMsg) bool {
		if m.Type != "delta" || m.Channel != "private.orders" {
			return false
		}
		var d struct {
			Events []struct {
				OrderID string `json:"order_id"`
				Status  string `json:"status"`
			} `json:"events"`
		}
		if json.Unmarshal(m.Data, &d) != nil {
			return false
		}
		for _, ev := range d.Events {
			if ev.OrderID == orderID && ev.Status == "queued" {
				return true
			}
		}
		return false
	})
	if ordersDelta.Seq <= snaps1["private.orders"].Seq {
		t.Fatalf("private.orders delta seq %d not > snapshot seq %d", ordersDelta.Seq, snaps1["private.orders"].Seq)
	}
	acctDelta := client1.waitFor("private.account delta", 5*time.Second, func(m wsTestMsg) bool {
		return m.Type == "delta" && m.Channel == "private.account"
	})
	if acctDelta.Seq <= snaps1["private.account"].Seq {
		t.Fatalf("private.account delta seq %d not > snapshot seq %d", acctDelta.Seq, snaps1["private.account"].Seq)
	}

	// Cross-instance last_seq replay on API 2 from the client 1 snapshot seq.
	replayClient := dialWSClient(t, env.api2.url, marketID, env.tokA)
	defer replayClient.close()
	// Wait for API 2 NATS readiness by retrying the subscribe request if needed.
	var replayed wsTestMsg
	replayOK := false
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		replayClient.send(map[string]any{
			"type":     "subscribe",
			"channels": []string{"private.orders"},
			"last_seq": map[string]any{"private.orders": snaps1["private.orders"].Seq},
		})
		m, ok := replayClient.tryRead(500 * time.Millisecond)
		if !ok {
			continue
		}
		if m.Type == "error" {
			time.Sleep(80 * time.Millisecond)
			continue
		}
		if m.Type == "delta" && m.Channel == "private.orders" {
			replayed = m
			replayOK = true
			break
		}
	}
	if !replayOK {
		t.Fatalf("cross-instance replay did not deliver the missed private.orders delta")
	}
	if replayed.Seq != ordersDelta.Seq {
		t.Fatalf("cross-instance replay seq = %d want same global seq %d", replayed.Seq, ordersDelta.Seq)
	}

	// Fresh subscribe on API 2 sees the current state and seq >= latest delta.
	freshClient, freshSnaps := subscribeNATSClient(t, env.api2.url, marketID, env.tokA, []string{"private.orders"}, nil)
	defer freshClient.close()
	if freshSnaps["private.orders"].Seq < ordersDelta.Seq {
		t.Fatalf("fresh snapshot seq %d < delta seq %d", freshSnaps["private.orders"].Seq, ordersDelta.Seq)
	}
	var freshData struct {
		Orders []struct {
			OrderID string `json:"order_id"`
		} `json:"orders"`
	}
	if err := json.Unmarshal(freshSnaps["private.orders"].Data, &freshData); err != nil {
		t.Fatalf("fresh snapshot data: %v", err)
	}
	found := false
	for _, o := range freshData.Orders {
		if o.OrderID == orderID {
			found = true
		}
	}
	if !found {
		t.Fatalf("fresh snapshot missing order %s: %s", orderID, freshSnaps["private.orders"].Data)
	}

	// Explicit resync returns a snapshot with an advanced seq.
	client1.send(map[string]any{"type": "resync", "channel": "private.orders"})
	resyncSnap := client1.waitFor("private.orders resync snapshot", 5*time.Second, func(m wsTestMsg) bool {
		return m.Type == "snapshot" && m.Channel == "private.orders" && m.Seq > ordersDelta.Seq
	})
	if resyncSnap.Seq <= ordersDelta.Seq {
		t.Fatalf("resync snapshot seq %d not > delta seq %d", resyncSnap.Seq, ordersDelta.Seq)
	}

	// last_seq ahead -> resync_required(last_seq_ahead).
	aheadClient := dialWSClient(t, env.api1.url, marketID, env.tokA)
	defer aheadClient.close()
	aheadClient.send(map[string]any{
		"type":     "subscribe",
		"channels": []string{"private.orders"},
		"last_seq": map[string]any{"private.orders": 999999},
	})
	rr := aheadClient.waitFor("resync_required ahead", 5*time.Second, func(m wsTestMsg) bool {
		return m.Type == "resync_required" && m.Channel == "private.orders"
	})
	var rrData map[string]any
	_ = json.Unmarshal(rr.Data, &rrData)
	if rrData["reason"] != "last_seq_ahead" {
		t.Fatalf("unexpected resync_required data: %s", rr.Data)
	}

	// Private isolation: B's private.orders snapshot is B's empty account.
	clientB, snapsB := subscribeNATSClient(t, env.api2.url, marketID, env.tokB, []string{"private.orders", "private.account"}, nil)
	defer clientB.close()
	var acctBData map[string]any
	if err := json.Unmarshal(snapsB["private.account"].Data, &acctBData); err != nil || acctBData["account_id"] != acctB {
		t.Fatalf("B account snapshot=%s want account %s", snapsB["private.account"].Data, acctB)
	}
	var ordersB struct {
		Orders []struct {
			OrderID string `json:"order_id"`
		} `json:"orders"`
	}
	_ = json.Unmarshal(snapsB["private.orders"].Data, &ordersB)
	if len(ordersB.Orders) != 0 {
		t.Fatalf("B private.orders snapshot leaked orders: %s", snapsB["private.orders"].Data)
	}

	// Outbox and ws_messages were persisted and relayed.
	waitFor(t, 5*time.Second, "outbox relayed", func() (bool, error) {
		var n int
		err := env.pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM market.outbox_events WHERE market_id=$1 AND relayed_at IS NULL`, marketID).Scan(&n)
		return n == 0, err
	})
	var publishedDeltas int
	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.ws_messages
		WHERE market_id=$1 AND type='delta' AND published_at IS NOT NULL`, marketID).Scan(&publishedDeltas); err != nil {
		t.Fatal(err)
	}
	if publishedDeltas < 2 {
		t.Fatalf("published delta ws_messages = %d want >=2", publishedDeltas)
	}
	t.Logf("[nats] snapshots seq orders=%d account=%d; deltas seq orders=%d account=%d; published deltas=%d; replayed seq=%d",
		snaps1["private.orders"].Seq, snaps1["private.account"].Seq, ordersDelta.Seq, acctDelta.Seq, publishedDeltas, replayed.Seq)
}

func TestNATSModeHistoryExpired(t *testing.T) {
	env := startNATSTestEnvHistory(t, requireTestNATS(t), 2)
	create := map[string]any{
		"name": "S4b history", "season_no": 1, "season_label": "S4b-hist",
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
		t.Fatalf("open status=%d body=%s", r.status, r.raw)
	}
	r = apiDo(t, env.api1.url, "POST", "/api/v1/market/"+marketID+"/accounts", env.tokA, "hist-join-a", nil)
	if r.status != 201 {
		t.Fatalf("join A status=%d body=%s", r.status, r.raw)
	}
	client, snaps := subscribeNATSClient(t, env.api1.url, marketID, env.tokA, []string{"private.orders"}, nil)
	defer client.close()
	baseSeq := snaps["private.orders"].Seq
	lastDelta := baseSeq
	for i := 1; i <= 3; i++ {
		oid := fmt.Sprintf("hist-order-%d", i)
		r := apiDo(t, env.api1.url, "POST", "/api/v1/market/"+marketID+"/orders", env.tokA, "", map[string]any{
			"client_order_id": oid, "symbol": "600519", "side": "buy",
			"order_type": "limit", "tif": "day", "price": 1000, "qty": 100,
		})
		if r.status != 201 {
			t.Fatalf("submit %s status=%d body=%s", oid, r.status, r.raw)
		}
		orderID := r.body["order_id"].(string)
		d := client.waitFor("delta for "+oid, 5*time.Second, func(m wsTestMsg) bool {
			if m.Type != "delta" || m.Channel != "private.orders" {
				return false
			}
			var dd struct {
				Events []struct {
					OrderID string `json:"order_id"`
				} `json:"events"`
			}
			if json.Unmarshal(m.Data, &dd) != nil {
				return false
			}
			for _, ev := range dd.Events {
				if ev.OrderID == orderID {
					return true
				}
			}
			return false
		})
		if d.Seq <= lastDelta {
			t.Fatalf("delta seq %d not advancing past %d", d.Seq, lastDelta)
		}
		lastDelta = d.Seq
	}
	// Wait until all deltas are published so the relay can trim old rows.
	waitFor(t, 5*time.Second, "deltas published", func() (bool, error) {
		var n int
		err := env.pool.QueryRow(context.Background(), `
			SELECT COUNT(*) FROM market.ws_messages WHERE market_id=$1 AND published_at IS NULL`, marketID).Scan(&n)
		return n == 0, err
	})
	// last_seq at the initial snapshot is now outside the 2-message retention window.
	oldClient := dialWSClient(t, env.api1.url, marketID, env.tokA)
	defer oldClient.close()
	oldClient.send(map[string]any{
		"type":     "subscribe",
		"channels": []string{"private.orders"},
		"last_seq": map[string]any{"private.orders": baseSeq},
	})
	rr := oldClient.waitFor("history_expired", 5*time.Second, func(m wsTestMsg) bool {
		return m.Type == "resync_required" && m.Channel == "private.orders"
	})
	var d map[string]any
	_ = json.Unmarshal(rr.Data, &d)
	if d["reason"] != "history_expired" {
		t.Fatalf("resync_required reason = %v want history_expired (lastDelta=%d base=%d)", d["reason"], lastDelta, baseSeq)
	}
}

func TestNATSModeBenchReconnectAcrossInstances(t *testing.T) {
	env := startNATSTestEnv(t)
	create := map[string]any{
		"name": "S4b bench reconnect", "season_no": 1, "season_label": "S4b-bench",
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
		t.Fatalf("open status=%d body=%s", r.status, r.raw)
	}
	r = apiDo(t, env.api1.url, "POST", "/api/v1/market/"+marketID+"/accounts", env.tokA, "bench-join-a", nil)
	if r.status != 201 {
		t.Fatalf("join A status=%d body=%s", r.status, r.raw)
	}
	// Ensure both API instances are connected to NATS before the bench run.
	warm1, _ := subscribeNATSClient(t, env.api1.url, marketID, env.tokA, []string{"private.orders"}, nil)
	warm1.close()
	warm2, _ := subscribeNATSClient(t, env.api2.url, marketID, env.tokA, []string{"private.orders"}, nil)
	warm2.close()

	dir := t.TempDir()
	seedPath := filepath.Join(dir, "seed.json")
	seed := map[string]any{
		"schema_version": 1, "market_id": marketID, "trade_date": "2026-12-24",
		"humans": []map[string]any{{"user_id": 1, "email": "bench@test", "token": env.tokA}},
	}
	b, _ := json.Marshal(seed)
	if err := os.WriteFile(seedPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(dir, "ws.json")
	type benchDone struct {
		code int
		out  string
	}
	done := make(chan benchDone, 1)
	go func() {
		var buf bytes.Buffer
		code := bench.RunLoadWS(context.Background(), []string{
			"--seed-file", seedPath, "--out", outPath,
			"--base-url", env.api1.url, "--reconnect-base-url", env.api2.url,
			"--channels", "market.status,private.orders",
			"--duration", "1600ms", "--conns", "2",
			"--reconnect-every", "250ms", "--resume-last-seq",
		}, &buf, io.Discard)
		done <- benchDone{code: code, out: buf.String()}
	}()
	for i := 0; i < 4; i++ {
		time.Sleep(150 * time.Millisecond)
		apiDo(t, env.api1.url, "POST", "/api/v1/market/"+marketID+"/orders", env.tokA, "", map[string]any{
			"client_order_id": fmt.Sprintf("bench-reconnect-order-%d", i), "symbol": "600519", "side": "buy",
			"order_type": "limit", "tif": "day", "price": 1000, "qty": 100,
		})
	}
	res := <-done
	if res.code != 0 {
		t.Fatalf("bench load ws failed code=%d out=%s", res.code, res.out)
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Conns struct {
			Connected int `json:"connected"`
			Failed    int `json:"failed"`
		} `json:"conns"`
		Messages struct {
			Errors int64 `json:"errors"`
		} `json:"messages"`
		Reconnect bench.WSReconnectStats `json:"reconnect"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("parse bench result: %v", err)
	}
	if parsed.Conns.Connected != 2 || parsed.Conns.Failed != 0 || parsed.Messages.Errors != 0 {
		t.Fatalf("bench conns/messages: %+v errors=%d", parsed.Conns, parsed.Messages.Errors)
	}
	if parsed.Reconnect.Attempts == 0 || parsed.Reconnect.Succeeded == 0 {
		t.Fatalf("bench reconnect stats missing: %+v (out=%s)", parsed.Reconnect, raw)
	}
	if parsed.Reconnect.DuplicateSeq != 0 {
		t.Fatalf("bench observed duplicate seq: %+v", parsed.Reconnect)
	}
	t.Logf("[nats-bench] reconnect=%+v", parsed.Reconnect)
}
