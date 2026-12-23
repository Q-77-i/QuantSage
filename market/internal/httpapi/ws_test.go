package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func dialWS(env *testEnv, marketID, token string) (*websocket.Conn, *http.Response, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	u := "ws" + strings.TrimPrefix(env.baseURL, "http") + "/api/v1/market/ws?market_id=" + marketID
	opts := &websocket.DialOptions{HTTPHeader: http.Header{}}
	if token != "" {
		opts.HTTPHeader.Set("Cookie", "qs_session="+token)
	}
	return websocket.Dial(ctx, u, opts)
}

type wsClient struct {
	t       *testing.T
	conn    *websocket.Conn
	pending []wsMessage
}

func newWSClient(t *testing.T, conn *websocket.Conn) *wsClient {
	return &wsClient{t: t, conn: conn}
}

func (c *wsClient) send(v any) {
	c.t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		c.t.Fatalf("marshal ws message: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := c.conn.Write(ctx, websocket.MessageText, data); err != nil {
		c.t.Fatalf("ws write: %v", err)
	}
}

func (c *wsClient) readSocket() wsMessage {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, data, err := c.conn.Read(ctx)
	if err != nil {
		c.t.Fatalf("ws read: %v", err)
	}
	var msg wsMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		c.t.Fatalf("unmarshal ws message %s: %v", data, err)
	}
	return msg
}

// readUntil matches buffered messages first (preserving unmatched ones) so
// channel polling order does not make assertions order-dependent.
func (c *wsClient) readUntil(desc string, pred func(wsMessage) bool) wsMessage {
	c.t.Helper()
	for i := 0; i < 200; i++ {
		for idx, msg := range c.pending {
			if pred(msg) {
				c.pending = append(c.pending[:idx], c.pending[idx+1:]...)
				return msg
			}
		}
		msg := c.readSocket()
		if pred(msg) {
			return msg
		}
		c.pending = append(c.pending, msg)
	}
	c.t.Fatalf("did not receive %s", desc)
	return wsMessage{}
}

func (c *wsClient) next() wsMessage {
	c.t.Helper()
	if len(c.pending) > 0 {
		msg := c.pending[0]
		c.pending = c.pending[1:]
		return msg
	}
	return c.readSocket()
}

func TestWebSocketSnapshotDeltaResyncAndAuth(t *testing.T) {
	env := newTestEnv(t, func(c *Config) { c.WSHistory = 2 })
	_, adminToken := env.insertUser("admin")
	_, userAToken := env.insertUser("user")
	_, userBToken := env.insertUser("user")
	_, userCToken := env.insertUser("user")
	marketID := env.createOpenMarket(adminToken, []string{"2026-12-24", "2026-12-25"})
	acctA := env.join(userAToken, marketID, "join-a")
	acctAID := str(t, acctA["account_id"])
	acctB := env.join(userBToken, marketID, "join-b")
	acctBID := str(t, acctB["account_id"])

	// Anonymous upgrade is rejected with 401 before the handshake.
	conn, resp, err := dialWS(env, marketID, "")
	if err == nil {
		conn.CloseNow()
		t.Fatalf("anonymous ws dial should fail")
	}
	if resp == nil || resp.StatusCode != 401 {
		t.Fatalf("anonymous ws status = %v err=%v", resp, err)
	}

	// User C has not joined the season: private channels are refused.
	connC, _, err := dialWS(env, marketID, userCToken)
	clientC := newWSClient(t, connC)
	if err != nil {
		t.Fatalf("dial C: %v", err)
	}
	defer connC.CloseNow()
	clientC.send(map[string]any{"type": "subscribe", "channels": []string{"private.orders"}})
	e := clientC.readUntil("error for private channel", func(m wsMessage) bool {
		return m.Type == "error" && m.Channel == "private.orders"
	})
	if obj(t, e.Data)["code"] != "ACCOUNT_NOT_JOINED" {
		t.Fatalf("unexpected error: %+v", e)
	}
	connC.CloseNow()

	// User A subscribes to public + private channels and receives snapshots.
	connA, _, err := dialWS(env, marketID, userAToken)
	clientA := newWSClient(t, connA)
	if err != nil {
		t.Fatalf("dial A: %v", err)
	}
	defer connA.CloseNow()
	channels := []string{"market.status", "book.600519", "trades.600519", "private.orders", "private.account"}
	clientA.send(map[string]any{"type": "subscribe", "channels": channels})
	snapshots := map[string]wsMessage{}
	for i := 0; i < len(channels); i++ {
		msg := clientA.next()
		if msg.Type != "snapshot" {
			t.Fatalf("expected snapshot, got %+v", msg)
		}
		if msg.Seq < 1 || msg.Ts == "" {
			t.Fatalf("snapshot missing seq/ts: %+v", msg)
		}
		snapshots[msg.Channel] = msg
	}
	for _, ch := range channels {
		if _, ok := snapshots[ch]; !ok {
			t.Fatalf("missing snapshot for %s", ch)
		}
	}
	if obj(t, snapshots["market.status"].Data)["status"] != "trading" {
		t.Fatalf("market.status snapshot: %+v", snapshots["market.status"])
	}
	if len(arr(t, obj(t, snapshots["book.600519"].Data)["bids"])) != 0 {
		t.Fatalf("book should start empty")
	}
	if obj(t, snapshots["private.account"].Data)["account_id"] != acctAID {
		t.Fatalf("private.account snapshot: %+v", snapshots["private.account"])
	}
	if len(arr(t, obj(t, snapshots["private.orders"].Data)["orders"])) != 0 {
		t.Fatalf("private.orders should start empty")
	}

	// Ping/pong and unknown channel error.
	clientA.send(map[string]any{"type": "ping"})
	clientA.readUntil("pong", func(m wsMessage) bool { return m.Type == "pong" && m.Channel == "system" })
	clientA.send(map[string]any{"type": "subscribe", "channels": []string{"nope.x"}})
	clientA.readUntil("unknown channel error", func(m wsMessage) bool {
		return m.Type == "error" && m.Channel == "nope.x" && obj(t, m.Data)["code"] == "UNKNOWN_CHANNEL"
	})

	// Submit order A: private.orders delta carries event_id/status/reserved.
	status, orderA, raw := env.submitOrder(userAToken, marketID, map[string]any{
		"client_order_id": "ws-buy-a", "symbol": "600519", "side": "buy",
		"order_type": "limit", "tif": "day", "price": 150000, "qty": 100,
	})
	if status != 201 {
		t.Fatalf("submit A status=%d body=%s", status, raw)
	}
	orderAID := str(t, orderA["order_id"])
	ordersDelta := clientA.readUntil("private.orders queued delta", func(m wsMessage) bool {
		if m.Type != "delta" || m.Channel != "private.orders" {
			return false
		}
		events := arr(t, obj(t, m.Data)["events"])
		if len(events) == 0 {
			return false
		}
		ev := obj(t, events[0])
		return ev["order_id"] == orderAID && ev["status"] == "queued"
	})
	if ordersDelta.Seq <= snapshots["private.orders"].Seq {
		t.Fatalf("private.orders seq did not advance: %+v", ordersDelta)
	}
	ev := obj(t, arr(t, obj(t, ordersDelta.Data)["events"])[0])
	if str(t, ev["event_id"]) == "" || num(t, obj(t, ev["reserved"])["cash_cents"]) != 15_003_750 {
		t.Fatalf("unexpected private order event: %+v", ev)
	}
	acctDelta := clientA.readUntil("private.account delta", func(m wsMessage) bool {
		return m.Type == "delta" && m.Channel == "private.account"
	})
	if obj(t, obj(t, acctDelta.Data)["account"])["cash_frozen_cents"].(float64) != 15_003_750 {
		t.Fatalf("unexpected account delta: %+v", acctDelta)
	}

	// Drain: resting order appears in the book and private.orders moves to open.
	env.drain(marketID)
	bookDelta := clientA.readUntil("book bid delta", func(m wsMessage) bool {
		if m.Type != "delta" || m.Channel != "book.600519" {
			return false
		}
		bids := arr(t, obj(t, m.Data)["bids"])
		return len(bids) == 1 && num(t, obj(t, bids[0])["qty"]) == 100 && num(t, obj(t, bids[0])["price"]) == 150000
	})
	if bookDelta.Seq <= snapshots["book.600519"].Seq {
		t.Fatalf("book seq did not advance: %+v", bookDelta)
	}
	clientA.readUntil("private.orders open delta", func(m wsMessage) bool {
		if m.Type != "delta" || m.Channel != "private.orders" {
			return false
		}
		for _, it := range arr(t, obj(t, m.Data)["events"]) {
			ev := obj(t, it)
			if ev["order_id"] == orderAID && ev["status"] == "open" {
				return true
			}
		}
		return false
	})

	// B receives stock via adjustment and sells into A's bid.
	status, _, raw = env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/adjustment-requests", adminToken, "adj-b-stock", map[string]any{
		"target_account_id": acctBID, "asset_type": "STOCK", "symbol": "600519",
		"delta_cents": 1000, "reason": "测试库存",
	})
	if status != 201 {
		t.Fatalf("stock adjustment status=%d body=%s", status, raw)
	}
	status, _, raw = env.submitOrder(userBToken, marketID, map[string]any{
		"client_order_id": "ws-sell-b", "symbol": "600519", "side": "sell",
		"order_type": "limit", "tif": "day", "price": 150000, "qty": 100,
	})
	if status != 201 {
		t.Fatalf("submit B status=%d body=%s", status, raw)
	}
	env.drain(marketID)
	tradesDelta := clientA.readUntil("trades delta", func(m wsMessage) bool {
		if m.Type != "delta" || m.Channel != "trades.600519" {
			return false
		}
		trades := arr(t, obj(t, m.Data)["trades"])
		return len(trades) == 1 && num(t, obj(t, trades[0])["price"]) == 150000 && num(t, obj(t, trades[0])["qty"]) == 100
	})
	delete(tradesDelta.Data.(map[string]any), "trades")
	clientA.readUntil("private.orders filled delta", func(m wsMessage) bool {
		if m.Type != "delta" || m.Channel != "private.orders" {
			return false
		}
		for _, it := range arr(t, obj(t, m.Data)["events"]) {
			ev := obj(t, it)
			if ev["order_id"] == orderAID && ev["status"] == "filled" {
				return true
			}
		}
		return false
	})

	// Explicit resync returns a fresh snapshot with an advanced seq.
	clientA.send(map[string]any{"type": "resync", "channel": "book.600519"})
	resyncSnap := clientA.readUntil("book resync snapshot", func(m wsMessage) bool {
		return m.Type == "snapshot" && m.Channel == "book.600519" && m.Seq > bookDelta.Seq
	})
	if len(arr(t, obj(t, resyncSnap.Data)["bids"])) != 0 || len(arr(t, obj(t, resyncSnap.Data)["asks"])) != 0 {
		t.Fatalf("book should be empty after match: %+v", resyncSnap)
	}

	// last_seq ahead of the server -> resync_required.
	connAhead, _, err := dialWS(env, marketID, userAToken)
	clientAhead := newWSClient(t, connAhead)
	if err != nil {
		t.Fatalf("dial ahead: %v", err)
	}
	defer connAhead.CloseNow()
	clientAhead.send(map[string]any{
		"type": "subscribe", "channels": []string{"book.600519"},
		"last_seq": map[string]any{"book.600519": 999999},
	})
	rr := clientAhead.readUntil("resync_required ahead", func(m wsMessage) bool {
		return m.Type == "resync_required" && m.Channel == "book.600519"
	})
	if obj(t, rr.Data)["reason"] != "last_seq_ahead" {
		t.Fatalf("unexpected resync_required: %+v", rr)
	}
	clientAhead.send(map[string]any{"type": "resync", "channel": "book.600519"})
	clientAhead.readUntil("snapshot after resync", func(m wsMessage) bool {
		return m.Type == "snapshot" && m.Channel == "book.600519"
	})

	// Push more book deltas so history (limit 2) drops the early sequence.
	status, extra, raw := env.submitOrder(userAToken, marketID, map[string]any{
		"client_order_id": "ws-extra-buy", "symbol": "600519", "side": "buy",
		"order_type": "limit", "tif": "day", "price": 149000, "qty": 100,
	})
	if status != 201 {
		t.Fatalf("submit extra status=%d body=%s", status, raw)
	}
	env.drain(marketID)
	clientA.readUntil("extra book delta", func(m wsMessage) bool {
		if m.Type != "delta" || m.Channel != "book.600519" {
			return false
		}
		return len(arr(t, obj(t, m.Data)["bids"])) == 1 && num(t, obj(t, arr(t, obj(t, m.Data)["bids"])[0])["price"]) == 149000
	})
	status, _, raw = env.do("POST", "/api/v1/market/orders/"+str(t, extra["order_id"])+"/cancel", userAToken, "ws-cancel", nil)
	if status != 200 {
		t.Fatalf("cancel extra status=%d body=%s", status, raw)
	}
	env.drain(marketID)
	clientA.readUntil("cancelled book delta", func(m wsMessage) bool {
		if m.Type != "delta" || m.Channel != "book.600519" {
			return false
		}
		return len(arr(t, obj(t, m.Data)["bids"])) == 0
	})
	// With history limit 2, last_seq=1 is outside the retention window.
	connOld, _, err := dialWS(env, marketID, userAToken)
	clientOld := newWSClient(t, connOld)
	if err != nil {
		t.Fatalf("dial old: %v", err)
	}
	defer connOld.CloseNow()
	clientOld.send(map[string]any{
		"type": "subscribe", "channels": []string{"book.600519"},
		"last_seq": map[string]any{"book.600519": 1},
	})
	rr2 := clientOld.readUntil("resync_required history", func(m wsMessage) bool {
		return m.Type == "resync_required" && m.Channel == "book.600519"
	})
	if obj(t, rr2.Data)["reason"] != "history_expired" {
		t.Fatalf("unexpected resync_required: %+v", rr2)
	}
}

func TestWSConnSlowConsumerDesync(t *testing.T) {
	m := newMetrics()
	wc := &wsConn{send: make(chan []byte, 1), done: make(chan struct{}), metrics: m, subs: map[string]string{}}
	wc.enqueue(wsMessage{Type: "delta", Channel: "x", Seq: 1, Ts: wsNow(), Data: map[string]any{}})
	wc.enqueue(wsMessage{Type: "delta", Channel: "x", Seq: 2, Ts: wsNow(), Data: map[string]any{}})
	if !wc.isDesynced() {
		t.Fatalf("expected desync flag after overflow")
	}
	if wc.isDesynced() {
		t.Fatalf("desync flag should clear after read")
	}
	if m.wsDropped != 1 {
		t.Fatalf("dropped = %d want 1", m.wsDropped)
	}
}
