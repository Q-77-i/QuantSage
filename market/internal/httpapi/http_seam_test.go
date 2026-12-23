package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"quantsage/market/internal/marketpg"
)

func obj(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("want object, got %T (%v)", v, v)
	}
	return m
}

func arr(t *testing.T, v any) []any {
	t.Helper()
	a, ok := v.([]any)
	if !ok {
		t.Fatalf("want array, got %T (%v)", v, v)
	}
	return a
}

func num(t *testing.T, v any) float64 {
	t.Helper()
	f, ok := v.(float64)
	if !ok {
		t.Fatalf("want number, got %T (%v)", v, v)
	}
	return f
}

func str(t *testing.T, v any) string {
	t.Helper()
	s, ok := v.(string)
	if !ok {
		t.Fatalf("want string, got %T (%v)", v, v)
	}
	return s
}

func errCode(m map[string]any) string {
	e, _ := m["error"].(map[string]any)
	s, _ := e["code"].(string)
	return s
}

func TestAuthAndAccessControl(t *testing.T) {
	env := newTestEnv(t)
	adminID, adminToken := env.insertUser("admin")
	_ = adminID
	userID, userToken := env.insertUser("user")
	_, otherToken := env.insertUser("user")
	marketID := env.createOpenMarket(adminToken, []string{"2026-12-24", "2026-12-25"})

	// Anonymous requests are rejected with the SPEC error envelope.
	for _, path := range []string{
		"/api/v1/market/markets",
		"/api/v1/market/" + marketID + "/snapshot",
		"/api/v1/admin/market/markets/" + marketID + "/engine-status",
		"/api/v1/market/ws",
	} {
		status, body, raw := env.do("GET", path, "", "", nil)
		if status != 401 {
			t.Fatalf("anon %s status = %d body=%s", path, status, raw)
		}
		if errCode(body) != "UNAUTHENTICATED" {
			t.Fatalf("anon %s code = %q body=%s", path, errCode(body), raw)
		}
		e := obj(t, body["error"])
		if str(t, e["request_id"]) == "" {
			t.Fatalf("missing request_id in error body: %s", raw)
		}
	}
	if reqID := env.doRawWithHeaderCheck(t, "/api/v1/market/markets", ""); reqID == "" {
		t.Fatalf("missing X-Request-ID header")
	}

	// Invalid / expired token.
	status, body, raw := env.do("GET", "/api/v1/market/markets", "not-a-jwt", "", nil)
	if status != 401 || errCode(body) != "SESSION_INVALID" {
		t.Fatalf("bad token status=%d body=%s", status, raw)
	}
	_ = body
	expired, err := signSessionToken(env.secret, userID, 0, time.Now().Add(-2*time.Hour), time.Hour)
	if err != nil {
		t.Fatalf("sign expired: %v", err)
	}
	status, _, raw = env.do("GET", "/api/v1/market/markets", expired, "", nil)
	if status != 401 {
		t.Fatalf("expired token status=%d body=%s", status, raw)
	}

	// Bearer token also works.
	status, body, raw = env.doRaw("GET", "/api/v1/market/markets", "", "", nil, map[string]string{
		"Authorization": "Bearer " + userToken,
	})
	if status != 200 || len(arr(t, body["items"])) != 1 {
		t.Fatalf("bearer markets status=%d body=%s", status, raw)
	}

	// Non-admin is refused on admin routes.
	status, body, raw = env.do("GET", "/api/v1/admin/market/markets/"+marketID+"/engine-status", userToken, "", nil)
	if status != 403 || errCode(body) != "ADMIN_REQUIRED" {
		t.Fatalf("non-admin status=%d body=%s", status, raw)
	}

	// Ownership: another user cannot see or cancel my order (404, same as missing).
	env.join(userToken, marketID, "join-a")
	status, order, raw := env.submitOrder(userToken, marketID, map[string]any{
		"client_order_id": "auth-0001", "symbol": "600519", "side": "buy",
		"order_type": "limit", "tif": "day", "price": 150000, "qty": 100,
	})
	if status != 201 {
		t.Fatalf("submit order status=%d body=%s", status, raw)
	}
	orderID := str(t, order["order_id"])
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/v1/market/orders/" + orderID},
		{"GET", "/api/v1/market/orders/" + orderID + "/events"},
		{"POST", "/api/v1/market/orders/" + orderID + "/cancel"},
	} {
		status, _, raw := env.do(tc.method, tc.path, otherToken, "other-key", nil)
		if status != 404 {
			t.Fatalf("other user %s %s status=%d body=%s", tc.method, tc.path, status, raw)
		}
	}

	// Token version bump revokes previously issued tokens.
	if _, err := env.pool.Exec(context.Background(), `UPDATE public.users SET token_version=token_version+1 WHERE id=$1`, userID); err != nil {
		t.Fatalf("bump token_version: %v", err)
	}
	status, body, raw = env.do("GET", "/api/v1/market/markets", userToken, "", nil)
	if status != 401 || errCode(body) != "SESSION_INVALID" {
		t.Fatalf("revoked token status=%d body=%s", status, raw)
	}

	// Health / readiness / metrics are public.
	for _, path := range []string{"/healthz", "/readyz"} {
		status, _, raw := env.do("GET", path, "", "", nil)
		if status != 200 {
			t.Fatalf("%s status=%d body=%s", path, status, raw)
		}
	}
	req, _ := http.NewRequest("GET", env.baseURL+"/metrics", nil)
	resp, err := env.httpSrv.Client().Do(req)
	if err != nil {
		t.Fatalf("metrics: %v", err)
	}
	rawMetrics := make([]byte, 4096)
	n, _ := resp.Body.Read(rawMetrics)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(rawMetrics[:n]), "market_http_requests_total") {
		t.Fatalf("metrics status=%d body=%s", resp.StatusCode, rawMetrics[:n])
	}

	// Unknown route uses the JSON error envelope.
	status, body, raw = env.do("GET", "/api/v1/market/nope/nope", adminToken, "", nil)
	if status != 404 || errCode(body) != "NOT_FOUND" {
		t.Fatalf("unknown route status=%d body=%s", status, raw)
	}
}

func (e *testEnv) doRawWithHeaderCheck(t *testing.T, path, token string) string {
	t.Helper()
	req, _ := http.NewRequest("GET", e.baseURL+path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("X-Request-ID", "req-test-123")
	resp, err := e.httpSrv.Client().Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("expected 401, got %d", resp.StatusCode)
	}
	return resp.Header.Get("X-Request-ID")
}

func TestSeasonLifecycleOrdersAdjustmentsAndClose(t *testing.T) {
	env := newTestEnv(t)
	_, adminToken := env.insertUser("admin")
	_, userAToken := env.insertUser("user")
	_, userBToken := env.insertUser("user")

	// Create draft market (not opened yet).
	createBody := map[string]any{
		"name": "2026 冬季赛", "season_no": 1, "season_label": "S1",
		"start_date": "2026-12-24", "end_date": "2026-12-25",
		"trading_days": []string{"2026-12-24", "2026-12-25"},
		"symbols":      []map[string]any{defaultSymbol()},
	}
	status, mkt, raw := env.do("POST", "/api/v1/admin/market/markets", adminToken, "", createBody)
	if status != 201 {
		t.Fatalf("create market status=%d body=%s", status, raw)
	}
	marketID := str(t, mkt["id"])
	if mkt["status"] != "draft" || mkt["phase"] != "pre_open" {
		t.Fatalf("draft market = %s", raw)
	}
	if env.auditCount(marketID, "MARKET_CREATED") != 1 {
		t.Fatalf("expected MARKET_CREATED audit")
	}
	// Join before open is refused.
	status, body, raw := env.do("POST", "/api/v1/market/"+marketID+"/accounts", userAToken, "join-a", nil)
	if status != 409 || errCode(body) != "MARKET_STATE_CONFLICT" {
		t.Fatalf("join draft status=%d body=%s", status, raw)
	}
	// Failed open validations: empty symbols would be rejected at create; open requires config.
	status, resp, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/open", adminToken, "", map[string]any{})
	if status != 200 || resp["status"] != "trading" || resp["phase"] != "continuous" {
		t.Fatalf("open status=%d body=%s", status, raw)
	}
	if env.auditCount(marketID, "MARKET_OPENED") != 1 {
		t.Fatalf("expected MARKET_OPENED audit")
	}
	// Open is idempotent.
	status, resp, raw = env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/open", adminToken, "", map[string]any{})
	if status != 200 || resp["replayed"] != true {
		t.Fatalf("open replay status=%d body=%s", status, raw)
	}

	// Join season: 201 then idempotent 200.
	status, body, raw = env.do("POST", "/api/v1/market/"+marketID+"/accounts", userAToken, "", nil)
	if status != 400 || errCode(body) != "IDEMPOTENCY_KEY_REQUIRED" {
		t.Fatalf("join missing key status=%d body=%s", status, raw)
	}
	status, acctA, raw := env.do("POST", "/api/v1/market/"+marketID+"/accounts", userAToken, "join-a", nil)
	if status != 201 {
		t.Fatalf("join A status=%d body=%s", status, raw)
	}
	accountA := str(t, acctA["account_id"])
	if num(t, acctA["cash_available_cents"]) != 100_000_000 ||
		num(t, acctA["initial_capital_cents"]) != 100_000_000 ||
		acctA["entry_trade_date"] != "2026-12-24" ||
		num(t, acctA["active_days"]) != 0 || acctA["normalized_return"] != nil ||
		acctA["sample_sufficient"] != false {
		t.Fatalf("unexpected account A: %s", raw)
	}
	status, acctA2, raw := env.do("POST", "/api/v1/market/"+marketID+"/accounts", userAToken, "join-a", nil)
	if status != 200 || acctA2["replayed"] != true || acctA2["account_id"] != accountA {
		t.Fatalf("join replay status=%d body=%s", status, raw)
	}

	// Order matching the SPEC §6.2 example: 100 @ 150000 => reserve 15,003,750 cents.
	sampleOrder := map[string]any{
		"client_order_id": "20261224-0001-buy-600519", "symbol": "600519", "side": "buy",
		"order_type": "limit", "tif": "day", "price": 150000, "qty": 100,
	}
	status, order, raw := env.submitOrder(userAToken, marketID, sampleOrder)
	if status != 201 {
		t.Fatalf("submit status=%d body=%s", status, raw)
	}
	orderID := str(t, order["order_id"])
	if order["status"] != "queued" || order["status_label"] != "已受理，排队撮合" ||
		num(t, order["price"]) != 150000 || num(t, order["qty"]) != 100 || num(t, order["filled_qty"]) != 0 {
		t.Fatalf("unexpected order response: %s", raw)
	}
	res := obj(t, order["reservation"])
	if num(t, res["cash_cents"]) != 15_003_750 || num(t, res["security_shares"]) != 0 {
		t.Fatalf("unexpected reservation: %s", raw)
	}
	if !strings.HasSuffix(str(t, order["created_at"]), "Z") {
		t.Fatalf("created_at not UTC ISO: %s", raw)
	}
	// Same key + same body replays; same key + different body conflicts.
	status, replay, raw := env.submitOrder(userAToken, marketID, sampleOrder)
	if status != 200 || replay["replayed"] != true || replay["order_id"] != orderID {
		t.Fatalf("order replay status=%d body=%s", status, raw)
	}
	diff := map[string]any{
		"client_order_id": "20261224-0001-buy-600519", "symbol": "600519", "side": "buy",
		"order_type": "limit", "tif": "day", "price": 150000, "qty": 200,
	}
	status, body, raw = env.submitOrder(userAToken, marketID, diff)
	if status != 409 || errCode(body) != "CLIENT_ORDER_ID_CONFLICT" {
		t.Fatalf("order conflict status=%d body=%s", status, raw)
	}
	// Validation failures.
	for _, bad := range []map[string]any{
		{"client_order_id": "bad-1", "symbol": "600519", "side": "buy", "order_type": "limit", "tif": "day", "qty": 100},
		{"client_order_id": "bad-2", "symbol": "600519", "side": "buy", "order_type": "market", "tif": "day", "qty": 100},
	} {
		status, body, raw = env.submitOrder(userAToken, marketID, bad)
		if status != 422 || errCode(body) != "VALIDATION_FAILED" {
			t.Fatalf("bad order status=%d body=%s", status, raw)
		}
	}
	status, _, raw = env.do("POST", "/api/v1/market/"+marketID+"/orders", userBToken, "", sampleOrder)
	if status != 409 || !strings.Contains(string(raw), "ACCOUNT_NOT_JOINED") {
		t.Fatalf("submit without account status=%d body=%s", status, raw)
	}
	// Unknown JSON field is rejected.
	status, _, raw = env.do("POST", "/api/v1/market/"+marketID+"/orders", userAToken, "",
		`{"client_order_id":"x","symbol":"600519","side":"buy","order_type":"limit","tif":"day","price":150000,"qty":100,"evil":1}`)
	if status != 400 {
		t.Fatalf("unknown field status=%d body=%s", status, raw)
	}

	// Account summary reflects the freeze.
	status, summary, raw := env.do("GET", "/api/v1/market/"+marketID+"/me/account", userAToken, "", nil)
	if status != 200 {
		t.Fatalf("me/account status=%d body=%s", status, raw)
	}
	if num(t, summary["cash_available_cents"]) != 84_996_250 || num(t, summary["cash_frozen_cents"]) != 15_003_750 ||
		num(t, summary["equity_cents"]) != 100_000_000 {
		t.Fatalf("unexpected summary after freeze: %s", raw)
	}
	// Ledger contains genesis + freeze entries.
	status, ledger, raw := env.do("GET", "/api/v1/market/"+marketID+"/me/ledger", userAToken, "", nil)
	if status != 200 {
		t.Fatalf("ledger status=%d body=%s", status, raw)
	}
	types := map[string]bool{}
	for _, it := range arr(t, ledger["items"]) {
		types[str(t, obj(t, it)["tx_type"])] = true
	}
	if !types["genesis_funding"] || !types["freeze_buy"] {
		t.Fatalf("ledger missing genesis/freeze: %s", raw)
	}
	// Order detail + events.
	status, detail, raw := env.do("GET", "/api/v1/market/orders/"+orderID, userAToken, "", nil)
	if status != 200 || detail["status"] != "queued" {
		t.Fatalf("order detail status=%d body=%s", status, raw)
	}
	events := arr(t, detail["events"])
	if len(events) == 0 || obj(t, events[0])["event_type"] != "QUEUED" {
		t.Fatalf("unexpected order events: %s", raw)
	}
	// Positions / orders / trades lists before any fill.
	status, pos, raw := env.do("GET", "/api/v1/market/"+marketID+"/me/positions", userAToken, "", nil)
	if status != 200 || len(arr(t, pos["items"])) != 0 {
		t.Fatalf("positions status=%d body=%s", status, raw)
	}
	status, orders, raw := env.do("GET", "/api/v1/market/"+marketID+"/me/orders?status=queued", userAToken, "", nil)
	if status != 200 || len(arr(t, orders["items"])) != 1 {
		t.Fatalf("orders list status=%d body=%s", status, raw)
	}

	// Cancel requires Idempotency-Key, moves to pending_cancel, engine + settler release.
	status, body, raw = env.do("POST", "/api/v1/market/orders/"+orderID+"/cancel", userAToken, "", nil)
	if status != 400 || errCode(body) != "IDEMPOTENCY_KEY_REQUIRED" {
		t.Fatalf("cancel no key status=%d body=%s", status, raw)
	}
	status, cancelled, raw := env.do("POST", "/api/v1/market/orders/"+orderID+"/cancel", userAToken, "cancel-1", nil)
	if status != 200 || cancelled["status"] != "pending_cancel" {
		t.Fatalf("cancel status=%d body=%s", status, raw)
	}
	env.drain(marketID)
	status, cancelled, raw = env.do("GET", "/api/v1/market/orders/"+orderID, userAToken, "", nil)
	if status != 200 || cancelled["status"] != "cancelled" {
		t.Fatalf("cancel after drain status=%d body=%s", status, raw)
	}
	// Cancelling again is idempotent.
	status, cancelled2, raw := env.do("POST", "/api/v1/market/orders/"+orderID+"/cancel", userAToken, "cancel-2", nil)
	if status != 200 || cancelled2["status"] != "cancelled" {
		t.Fatalf("cancel replay status=%d body=%s", status, raw)
	}
	status, summary, raw = env.do("GET", "/api/v1/market/"+marketID+"/me/account", userAToken, "", nil)
	if num(t, summary["cash_available_cents"]) != 100_000_000 || num(t, summary["cash_frozen_cents"]) != 0 {
		t.Fatalf("cash not released: %s", raw)
	}
	status, ledger, raw = env.do("GET", "/api/v1/market/"+marketID+"/me/ledger?type=release", userAToken, "", nil)
	if status != 200 || len(arr(t, ledger["items"])) != 1 {
		t.Fatalf("release ledger status=%d body=%s", status, raw)
	}

	// Admin adjustment: append-only + audit + idempotent.
	adjBody := map[string]any{
		"target_account_id": accountA, "asset_type": "CNY", "delta_cents": 10000,
		"reason": "系统补偿", "related_ref_type": "incident", "related_ref_id": "inc-1",
	}
	status, adj, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/adjustment-requests", adminToken, "adj-1", adjBody)
	if status != 201 {
		t.Fatalf("adjustment status=%d body=%s", status, raw)
	}
	targetBefore := obj(t, adj["target_before"])
	targetAfter := obj(t, adj["target_after"])
	if num(t, targetBefore["available"]) != 100_000_000 || num(t, targetAfter["available"]) != 100_010_000 {
		t.Fatalf("unexpected adjustment before/after: %s", raw)
	}
	status, adj2, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/adjustment-requests", adminToken, "adj-1", adjBody)
	if status != 200 || adj2["replayed"] != true || adj2["request_id"] != adj["request_id"] {
		t.Fatalf("adjustment replay status=%d body=%s", status, raw)
	}
	if env.auditCount(marketID, "ADJUSTMENT_APPLIED") != 1 {
		t.Fatalf("expected ADJUSTMENT_APPLIED audit")
	}
	status, adjList, raw := env.do("GET", "/api/v1/admin/market/markets/"+marketID+"/adjustment-requests", adminToken, "", nil)
	if status != 200 || len(arr(t, adjList["items"])) != 1 {
		t.Fatalf("adjustment list status=%d body=%s", status, raw)
	}
	status, rebuilt, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/projections/rebuild", adminToken, "", map[string]any{"reason": "巡检重建"})
	if status != 200 {
		t.Fatalf("rebuild status=%d body=%s", status, raw)
	}
	if _, ok := rebuilt["audit_id"]; !ok {
		t.Fatalf("rebuild missing audit_id: %s", raw)
	}
	if env.auditCount(marketID, "PROJECTIONS_REBUILT") != 1 {
		t.Fatalf("expected PROJECTIONS_REBUILT audit")
	}

	// User B joins; admin grants stock via a STOCK adjustment so B can sell.
	status, acctB, raw := env.do("POST", "/api/v1/market/"+marketID+"/accounts", userBToken, "join-b", nil)
	if status != 201 {
		t.Fatalf("join B status=%d body=%s", status, raw)
	}
	accountB := str(t, acctB["account_id"])
	stockAdj := map[string]any{
		"target_account_id": accountB, "asset_type": "STOCK", "symbol": "600519",
		"delta_cents": 1000, "reason": "初始库存测试",
	}
	status, _, raw = env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/adjustment-requests", adminToken, "adj-stock-b", stockAdj)
	if status != 201 {
		t.Fatalf("stock adjustment status=%d body=%s", status, raw)
	}
	status, posB, raw := env.do("GET", "/api/v1/market/"+marketID+"/me/positions", userBToken, "", nil)
	if status != 200 || len(arr(t, posB["items"])) != 1 || num(t, obj(t, arr(t, posB["items"])[0])["available_qty"]) != 1000 {
		t.Fatalf("B positions status=%d body=%s", status, raw)
	}

	// A buys 100 @ 150000; B sells 100 @ 150000 -> trade 100 @ 150000.
	status, buyA, raw := env.submitOrder(userAToken, marketID, map[string]any{
		"client_order_id": "match-buy-a", "symbol": "600519", "side": "buy",
		"order_type": "limit", "tif": "day", "price": 150000, "qty": 100,
	})
	if status != 201 {
		t.Fatalf("buy A status=%d body=%s", status, raw)
	}
	status, sellB, raw := env.submitOrder(userBToken, marketID, map[string]any{
		"client_order_id": "match-sell-b", "symbol": "600519", "side": "sell",
		"order_type": "limit", "tif": "day", "price": 150000, "qty": 100,
	})
	if status != 201 {
		t.Fatalf("sell B status=%d body=%s", status, raw)
	}
	env.drain(marketID)
	status, buyA, raw = env.do("GET", "/api/v1/market/orders/"+str(t, buyA["order_id"]), userAToken, "", nil)
	if status != 200 || buyA["status"] != "filled" || num(t, buyA["filled_qty"]) != 100 {
		t.Fatalf("buy A filled status=%d body=%s", status, raw)
	}
	status, sellB, raw = env.do("GET", "/api/v1/market/orders/"+str(t, sellB["order_id"]), userBToken, "", nil)
	if status != 200 || sellB["status"] != "filled" {
		t.Fatalf("sell B filled status=%d body=%s", status, raw)
	}
	// A: cash available 85,006,250; 100 locked shares; equity 100,006,250.
	status, sumA, raw := env.do("GET", "/api/v1/market/"+marketID+"/me/account", userAToken, "", nil)
	if status != 200 || num(t, sumA["cash_available_cents"]) != 85_006_250 ||
		num(t, sumA["market_value_cents"]) != 15_000_000 || num(t, sumA["equity_cents"]) != 100_006_250 ||
		sumA["absolute_return"] != "0.00006250" {
		t.Fatalf("A summary after trade: %s", raw)
	}
	status, posA, raw := env.do("GET", "/api/v1/market/"+marketID+"/me/positions", userAToken, "", nil)
	if status != 200 || len(arr(t, posA["items"])) != 1 {
		t.Fatalf("A positions status=%d body=%s", status, raw)
	}
	pA := obj(t, arr(t, posA["items"])[0])
	if num(t, pA["total_qty"]) != 100 || num(t, pA["locked_qty"]) != 100 ||
		num(t, pA["available_qty"]) != 0 || num(t, pA["market_value_cents"]) != 15_000_000 {
		t.Fatalf("A position after trade: %s", raw)
	}
	// B: sell proceeds 15,000,000 - 3750 commission - 7500 stamp = 14,988,750.
	status, sumB, raw := env.do("GET", "/api/v1/market/"+marketID+"/me/account", userBToken, "", nil)
	if status != 200 || num(t, sumB["cash_available_cents"]) != 114_988_750 {
		t.Fatalf("B summary after sell: %s", raw)
	}
	status, fillsA, raw := env.do("GET", "/api/v1/market/"+marketID+"/me/trades", userAToken, "", nil)
	if status != 200 || len(arr(t, fillsA["items"])) != 1 {
		t.Fatalf("A trades status=%d body=%s", status, raw)
	}
	fillA := obj(t, arr(t, fillsA["items"])[0])
	if num(t, fillA["price"]) != 150000 || num(t, fillA["qty"]) != 100 || num(t, fillA["commission_cents"]) != 3750 ||
		num(t, fillA["stamp_tax_cents"]) != 0 {
		t.Fatalf("A fill detail: %s", raw)
	}
	status, fillsB, raw := env.do("GET", "/api/v1/market/"+marketID+"/me/trades", userBToken, "", nil)
	if status != 200 || len(arr(t, fillsB["items"])) != 1 {
		t.Fatalf("B trades status=%d body=%s", status, raw)
	}
	fillB := obj(t, arr(t, fillsB["items"])[0])
	if num(t, fillB["commission_cents"]) != 3750 || num(t, fillB["stamp_tax_cents"]) != 7500 {
		t.Fatalf("B fill fees: %s", raw)
	}

	// Public read endpoints.
	status, symbols, raw := env.do("GET", "/api/v1/market/"+marketID+"/symbols", userAToken, "", nil)
	if status != 200 || len(arr(t, symbols["items"])) != 1 {
		t.Fatalf("symbols status=%d body=%s", status, raw)
	}
	symInfo := obj(t, arr(t, symbols["items"])[0])
	if num(t, symInfo["last_price"]) != 150000 || num(t, symInfo["limit_up"]) != 165000 || num(t, symInfo["limit_down"]) != 135000 {
		t.Fatalf("symbol tape fields: %s", raw)
	}
	status, tape, raw := env.do("GET", "/api/v1/market/"+marketID+"/symbols/600519/trades?limit=10", userAToken, "", nil)
	if status != 200 || len(arr(t, tape["items"])) != 1 {
		t.Fatalf("trade tape status=%d body=%s", status, raw)
	}
	status, book, raw := env.do("GET", "/api/v1/market/"+marketID+"/symbols/600519/orderbook?depth=5", userAToken, "", nil)
	if status != 200 {
		t.Fatalf("orderbook status=%d body=%s", status, raw)
	}
	if len(arr(t, book["bids"])) != 0 || len(arr(t, book["asks"])) != 0 {
		t.Fatalf("orderbook should be empty after full match: %s", raw)
	}
	status, bars, raw := env.do("GET", "/api/v1/market/"+marketID+"/symbols/600519/bars?interval=1d", userAToken, "", nil)
	if status != 200 || len(arr(t, bars["items"])) != 1 || num(t, obj(t, arr(t, bars["items"])[0])["close"]) != 150000 {
		t.Fatalf("daily bars status=%d body=%s", status, raw)
	}
	status, bars1m, raw := env.do("GET", "/api/v1/market/"+marketID+"/symbols/600519/bars?interval=1m", userAToken, "", nil)
	if status != 200 || len(arr(t, bars1m["items"])) < 1 {
		t.Fatalf("1m bars status=%d body=%s", status, raw)
	}
	status, snap, raw := env.do("GET", "/api/v1/market/"+marketID+"/snapshot", userAToken, "", nil)
	if status != 200 || len(arr(t, snap["symbols"])) != 1 || obj(t, snap["account"])["account_id"] != accountA {
		t.Fatalf("snapshot status=%d body=%s", status, raw)
	}
	status, participants, raw := env.do("GET", "/api/v1/market/"+marketID+"/participants", userAToken, "", nil)
	if status != 200 || len(arr(t, participants["items"])) != 2 {
		t.Fatalf("participants status=%d body=%s", status, raw)
	}
	if strings.Contains(string(raw), "email") || strings.Contains(string(raw), "user_id") || strings.Contains(string(raw), "@example.com") {
		t.Fatalf("participants leaked PII: %s", raw)
	}
	status, board, raw := env.do("GET", "/api/v1/market/"+marketID+"/leaderboard?metric=absolute_return", userAToken, "", nil)
	if status != 200 || len(arr(t, board["items"])) != 2 {
		t.Fatalf("leaderboard status=%d body=%s", status, raw)
	}
	for _, it := range arr(t, board["items"]) {
		row := obj(t, it)
		if row["sample_sufficient"] != false || row["rank"] != nil {
			t.Fatalf("new accounts should be sample-insufficient: %s", raw)
		}
	}
	status, seasons, raw := env.do("GET", "/api/v1/market/me/seasons", userAToken, "", nil)
	if status != 200 || len(arr(t, seasons["items"])) != 1 {
		t.Fatalf("me/seasons status=%d body=%s", status, raw)
	}

	// Daily close (non-last day).
	status, closed, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/close", adminToken, "", nil)
	if status != 200 {
		t.Fatalf("close status=%d body=%s", status, raw)
	}
	if closed["status"] != "trading" || closed["phase"] != "closed" || closed["is_last_day"] != false ||
		closed["replayed"] != false || num(t, closed["equity_rows"]) != 2 {
		t.Fatalf("close result: %s", raw)
	}
	rec := obj(t, closed["reconciliation"])
	if rec["passed"] != true {
		t.Fatalf("close reconciliation failed: %s", raw)
	}
	if env.auditCount(marketID, "DAY_CLOSE_REQUESTED") != 1 || env.auditCount(marketID, "MARKET_DAY_CLOSED") != 1 {
		t.Fatalf("missing close audit rows")
	}
	status, closed2, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/close", adminToken, "", nil)
	if status != 200 || closed2["replayed"] != true {
		t.Fatalf("close replay status=%d body=%s", status, raw)
	}
	// Daily equity snapshots + active_days / normalized return.
	status, sumA, raw = env.do("GET", "/api/v1/market/"+marketID+"/me/account", userAToken, "", nil)
	if status != 200 || num(t, sumA["active_days"]) != 1 || num(t, sumA["season_days"]) != 2 ||
		sumA["normalized_return"] == nil || sumA["sample_sufficient"] != false {
		t.Fatalf("A summary after close: %s", raw)
	}
	status, equity, raw := env.do("GET", "/api/v1/market/"+marketID+"/me/equity", userAToken, "", nil)
	if status != 200 || len(arr(t, equity["items"])) != 1 {
		t.Fatalf("A equity status=%d body=%s", status, raw)
	}
	eq := obj(t, arr(t, equity["items"])[0])
	if eq["trade_date"] != "2026-12-24" || num(t, eq["equity_cents"]) != 100_006_250 ||
		num(t, eq["active_days"]) != 1 || eq["absolute_return"] != "0.00006250" {
		t.Fatalf("A equity row: %s", raw)
	}
	// Orders after close are business-rejected (201 rejected).
	status, rej, raw := env.submitOrder(userAToken, marketID, map[string]any{
		"client_order_id": "after-close", "symbol": "600519", "side": "buy",
		"order_type": "limit", "tif": "day", "price": 150000, "qty": 100,
	})
	if status != 201 || rej["status"] != "rejected" || rej["reject_code"] != "REJECT_INVALID_STATE" {
		t.Fatalf("after-close order status=%d body=%s", status, raw)
	}
	// Admin surveillance, engine status, reconcile + reconciliation lookup.
	status, surv, raw := env.do("GET", "/api/v1/admin/market/markets/"+marketID+"/surveillance?trade_date=2026-12-24", adminToken, "", nil)
	if status != 200 || len(arr(t, surv["items"])) < 2 {
		t.Fatalf("surveillance status=%d body=%s", status, raw)
	}
	status, eng, raw := env.do("GET", "/api/v1/admin/market/markets/"+marketID+"/engine-status", adminToken, "", nil)
	if status != 200 || len(arr(t, eng["shards"])) != 1 || num(t, eng["pending_settlement_tasks"]) != 0 {
		t.Fatalf("engine-status status=%d body=%s", status, raw)
	}
	status, recRun, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/reconcile", adminToken, "", nil)
	if status != 200 || recRun["passed"] != true {
		t.Fatalf("reconcile status=%d body=%s", status, raw)
	}
	status, recView, raw := env.do("GET", "/api/v1/admin/market/reconciliations/"+str(t, recRun["run_id"]), adminToken, "", nil)
	if status != 200 || recView["status"] != "passed" {
		t.Fatalf("reconciliation view status=%d body=%s", status, raw)
	}
	// No direct balance mutation route exists.
	status, _, _ = env.do("PATCH", "/api/v1/admin/market/markets/"+marketID+"/accounts/"+accountA+"/balances", adminToken, "", map[string]any{"available": 1})
	if status != 404 && status != 405 {
		t.Fatalf("direct balance mutation should not exist, got %d", status)
	}
}

func TestStrategyBindingValidation(t *testing.T) {
	env := newTestEnv(t)
	_, adminToken := env.insertUser("admin")
	userID, userToken := env.insertUser("user")
	_, otherToken := env.insertUser("user")
	otherID, _ := env.insertUser("user")
	marketID := env.createOpenMarket(adminToken, []string{"2026-12-24", "2026-12-25"})
	env.join(userToken, marketID, "join-a")

	ctx := context.Background()
	strategyID := marketpg.NewUUID()
	versionID := marketpg.NewUUID()
	if _, err := env.pool.Exec(ctx, `INSERT INTO public.strategies (id, user_id, name, code, version) VALUES ($1,$2,'双均线','def run(): pass',1)`, strategyID, userID); err != nil {
		t.Fatalf("insert strategy: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `INSERT INTO public.strategy_versions (id, strategy_id, version_no, name, code) VALUES ($1,$2,1,'双均线','def run(): pass')`, versionID, strategyID); err != nil {
		t.Fatalf("insert strategy version: %v", err)
	}
	insertBacktest := func(id string, uid int64, sid string, ver int, report string, taskID any) {
		if _, err := env.pool.Exec(ctx, `
			INSERT INTO public.backtest_runs (id, user_id, request, report, strategy_id, strategy_version, task_id)
			VALUES ($1,$2,'{}'::jsonb,$3::jsonb,$4,$5,$6)`, id, uid, report, sid, ver, taskID); err != nil {
			t.Fatalf("insert backtest: %v", err)
		}
	}
	bt1 := marketpg.NewUUID()
	insertBacktest(bt1, userID, strategyID, 1, `{"metrics":{"total_return":0.1},"equity_curve":[{"date":"2026-01-01","equity":1}]}`, nil)
	bt2 := marketpg.NewUUID()
	insertBacktest(bt2, userID, strategyID, 1, `{"metrics":{},"equity_curve":[]}`, nil)
	btBadReport := marketpg.NewUUID()
	insertBacktest(btBadReport, userID, strategyID, 1, `{"metrics":{}}`, nil)
	btBadVersion := marketpg.NewUUID()
	insertBacktest(btBadVersion, userID, strategyID, 2, `{"metrics":{},"equity_curve":[]}`, nil)
	btOther := marketpg.NewUUID()
	insertBacktest(btOther, otherID, strategyID, 1, `{"metrics":{},"equity_curve":[]}`, nil)

	bind := func(token, key string, body map[string]any) (int, map[string]any, []byte) {
		return env.do("POST", "/api/v1/market/"+marketID+"/me/strategy-bindings", token, key, body)
	}
	base := map[string]any{
		"strategy_id": strategyID, "strategy_version": 1,
		"backtest_run_id": bt1, "decision_time": "pre_open", "params": map[string]any{"fast": 5},
	}
	status, body, raw := bind(userToken, "", base)
	if status != 400 || errCode(body) != "IDEMPOTENCY_KEY_REQUIRED" {
		t.Fatalf("bind missing key status=%d body=%s", status, raw)
	}
	status, bound, raw := bind(userToken, "bind-1", base)
	if status != 201 || bound["status"] != "active" || bound["decision_time"] != "pre_open" || bound["mode"] != "daily_open" {
		t.Fatalf("bind status=%d body=%s", status, raw)
	}
	bindingID := str(t, bound["binding_id"])
	status, replay, raw := bind(userToken, "bind-1", base)
	if status != 200 || replay["replayed"] != true || replay["binding_id"] != bindingID {
		t.Fatalf("bind replay status=%d body=%s", status, raw)
	}
	// Different active binding conflicts.
	conflict := map[string]any{
		"strategy_id": strategyID, "strategy_version": 1,
		"backtest_run_id": bt2, "decision_time": "pre_open", "params": map[string]any{},
	}
	status, body, raw = bind(userToken, "bind-2", conflict)
	if status != 409 || errCode(body) != "STRATEGY_BINDING_CONFLICT" {
		t.Fatalf("conflict bind status=%d body=%s", status, raw)
	}
	// Mismatched version / bad report / other user's run.
	for _, tc := range []struct {
		body map[string]any
		code int
	}{
		{map[string]any{"strategy_id": strategyID, "strategy_version": 1, "backtest_run_id": btBadVersion, "decision_time": "pre_open"}, 422},
		{map[string]any{"strategy_id": strategyID, "strategy_version": 1, "backtest_run_id": btBadReport, "decision_time": "pre_open"}, 422},
		{map[string]any{"strategy_id": strategyID, "strategy_version": 1, "backtest_run_id": btOther, "decision_time": "pre_open"}, 404},
		{map[string]any{"strategy_id": strategyID, "strategy_version": 1, "backtest_run_id": bt1, "decision_time": "intraday"}, 422},
	} {
		status, _, raw := bind(userToken, "bind-x", tc.body)
		if status != tc.code {
			t.Fatalf("bind case want %d got %d body=%s", tc.code, status, raw)
		}
	}
	// A task-backed backtest requires task status done.
	btRunning := marketpg.NewUUID()
	taskID := marketpg.NewUUID()
	if _, err := env.pool.Exec(ctx, `INSERT INTO public.tasks (id, user_id, kind, status) VALUES ($1,$2,'backtest','running')`, taskID, userID); err != nil {
		t.Fatalf("insert task: %v", err)
	}
	insertBacktest(btRunning, userID, strategyID, 1, `{"metrics":{},"equity_curve":[]}`, taskID)
	status, _, raw = bind(userToken, "bind-3", map[string]any{
		"strategy_id": strategyID, "strategy_version": 1, "backtest_run_id": btRunning, "decision_time": "pre_open",
	})
	if status != 409 {
		t.Fatalf("running task bind status=%d body=%s", status, raw)
	}
	// Non-joined user gets ACCOUNT_NOT_JOINED.
	status, body, raw = bind(otherToken, "bind-4", base)
	if status != 409 || errCode(body) != "ACCOUNT_NOT_JOINED" {
		t.Fatalf("non-joined bind status=%d body=%s", status, raw)
	}
	// Revoke + idempotent revoke.
	status, revoked, raw := env.do("DELETE", "/api/v1/market/"+marketID+"/me/strategy-bindings/"+bindingID, userToken, "", nil)
	if status != 200 || revoked["status"] != "revoked" || revoked["revoked_at"] == nil {
		t.Fatalf("revoke status=%d body=%s", status, raw)
	}
	status, revoked2, raw := env.do("DELETE", "/api/v1/market/"+marketID+"/me/strategy-bindings/"+bindingID, userToken, "", nil)
	if status != 200 || revoked2["status"] != "revoked" {
		t.Fatalf("revoke replay status=%d body=%s", status, raw)
	}
	// After revoke a new binding is allowed.
	status, _, raw = bind(userToken, "bind-5", conflict)
	if status != 201 {
		t.Fatalf("rebind status=%d body=%s", status, raw)
	}
}

func TestHaltResumeLastDayFreeze(t *testing.T) {
	env := newTestEnv(t)
	_, adminToken := env.insertUser("admin")
	_, userToken := env.insertUser("user")
	marketID := env.createOpenMarket(adminToken, []string{"2026-12-24"})
	env.join(userToken, marketID, "join-a")

	// Halt: new orders rejected as suspended.
	status, _, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/symbols/600519/halt", adminToken, "", map[string]any{"reason": "核查"})
	if status != 200 {
		t.Fatalf("halt status=%d body=%s", status, raw)
	}
	env.drain(marketID)
	if env.auditCount(marketID, "SYMBOL_HALTED") != 1 {
		t.Fatalf("missing SYMBOL_HALTED audit")
	}
	orderBody := map[string]any{
		"client_order_id": "halt-1", "symbol": "600519", "side": "buy",
		"order_type": "limit", "tif": "day", "price": 150000, "qty": 100,
	}
	status, rej, raw := env.submitOrder(userToken, marketID, orderBody)
	if status != 201 || rej["status"] != "rejected" || rej["reject_code"] != "REJECT_SUSPENDED" {
		t.Fatalf("halted order status=%d body=%s", status, raw)
	}
	// Resume: order accepted and rests.
	status, _, raw = env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/symbols/600519/resume", adminToken, "", nil)
	if status != 200 {
		t.Fatalf("resume status=%d body=%s", status, raw)
	}
	env.drain(marketID)
	orderBody["client_order_id"] = "resume-1"
	status, accepted, raw := env.submitOrder(userToken, marketID, orderBody)
	if status != 201 || accepted["status"] != "queued" {
		t.Fatalf("resumed order status=%d body=%s", status, raw)
	}
	env.drain(marketID)
	status, detail, raw := env.do("GET", "/api/v1/market/orders/"+str(t, accepted["order_id"]), userToken, "", nil)
	if status != 200 || detail["status"] != "open" {
		t.Fatalf("resting order status=%d body=%s", status, raw)
	}
	// Orderbook shows the resting bid.
	status, book, raw := env.do("GET", "/api/v1/market/"+marketID+"/symbols/600519/orderbook", userToken, "", nil)
	if status != 200 || len(arr(t, book["bids"])) != 1 || num(t, obj(t, arr(t, book["bids"])[0])["qty"]) != 100 {
		t.Fatalf("orderbook status=%d body=%s", status, raw)
	}
	// Last trading day close: expiring the resting order, releasing cash, freezing the season.
	status, closed, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/close", adminToken, "", nil)
	if status != 200 {
		t.Fatalf("last-day close status=%d body=%s", status, raw)
	}
	if closed["status"] != "closed" || closed["phase"] != "closed" || closed["is_last_day"] != true || closed["freezing_at"] == nil {
		t.Fatalf("last-day close result: %s", raw)
	}
	if obj(t, closed["reconciliation"])["passed"] != true {
		t.Fatalf("last-day reconciliation failed: %s", raw)
	}
	status, detail, raw = env.do("GET", "/api/v1/market/orders/"+str(t, accepted["order_id"]), userToken, "", nil)
	if status != 200 || detail["status"] != "expired" {
		t.Fatalf("order after close status=%d body=%s", status, raw)
	}
	status, sum, raw := env.do("GET", "/api/v1/market/"+marketID+"/me/account", userToken, "", nil)
	if status != 200 || num(t, sum["cash_available_cents"]) != 100_000_000 || num(t, sum["cash_frozen_cents"]) != 0 {
		t.Fatalf("cash after last-day close: %s", raw)
	}
	// Settlement report is unavailable until S2 settles the season.
	status, body, raw := env.do("GET", "/api/v1/market/"+marketID+"/settlement-report", userToken, "", nil)
	if status != 409 || errCode(body) != "SEASON_NOT_SETTLED" {
		t.Fatalf("settlement report status=%d body=%s", status, raw)
	}
	// Paper trail: market detail carries freezing_at and closed status.
	status, mkt, raw := env.do("GET", "/api/v1/market/markets/"+marketID, userToken, "", nil)
	if status != 200 || mkt["status"] != "closed" || mkt["freezing_at"] == nil {
		t.Fatalf("market detail after freeze: %s", raw)
	}
	var auditPayload []byte
	_ = auditPayload
	payload := env.adminAuditPayload(marketID, "MARKET_DAY_CLOSED")
	if payload["is_last_day"] != true {
		_ = json.Marshal
		t.Fatalf("last-day audit payload: %v", payload)
	}
}

func TestPauseResumePhaseAndCORS(t *testing.T) {
	env := newTestEnv(t)
	_, adminToken := env.insertUser("admin")
	_, userToken := env.insertUser("user")
	marketID := env.createOpenMarket(adminToken, []string{"2026-12-24", "2026-12-25"})
	env.join(userToken, marketID, "join-a")

	// CORS preflight for an allowed origin does not require auth.
	req, _ := http.NewRequest("OPTIONS", env.baseURL+"/api/v1/market/markets", nil)
	req.Header.Set("Origin", "http://127.0.0.1:3001")
	req.Header.Set("Access-Control-Request-Method", "GET")
	resp, err := env.httpSrv.Client().Do(req)
	if err != nil {
		t.Fatalf("cors preflight: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 || resp.Header.Get("Access-Control-Allow-Origin") != "http://127.0.0.1:3001" {
		t.Fatalf("cors preflight status=%d headers=%v", resp.StatusCode, resp.Header)
	}
	req, _ = http.NewRequest("OPTIONS", env.baseURL+"/api/v1/market/markets", nil)
	req.Header.Set("Origin", "http://evil.example.com")
	resp, err = env.httpSrv.Client().Do(req)
	if err != nil {
		t.Fatalf("cors denied: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("disallowed origin status=%d", resp.StatusCode)
	}

	// Pause rejects new orders; resume restores continuous trading.
	status, stopped, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/pause", adminToken, "", nil)
	if status != 200 || stopped["phase"] != "lunch_break" || stopped["status"] != "trading" {
		t.Fatalf("pause status=%d body=%s", status, raw)
	}
	orderBody := map[string]any{
		"client_order_id": "pause-1", "symbol": "600519", "side": "buy",
		"order_type": "limit", "tif": "day", "price": 150000, "qty": 100,
	}
	status, rej, raw := env.submitOrder(userToken, marketID, orderBody)
	if status != 201 || rej["status"] != "rejected" || rej["reject_code"] != "REJECT_INVALID_STATE" {
		t.Fatalf("paused order status=%d body=%s", status, raw)
	}
	status, resumed, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/resume", adminToken, "", nil)
	if status != 200 || resumed["phase"] != "continuous" {
		t.Fatalf("resume status=%d body=%s", status, raw)
	}
	// Resume when not paused is idempotent.
	status, resumed2, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/resume", adminToken, "", nil)
	if status != 200 || resumed2["replayed"] != true {
		t.Fatalf("resume replay status=%d body=%s", status, raw)
	}

	// Manual phase switch on a fresh market: opening_auction -> continuous -> closing_auction.
	createBody := map[string]any{
		"name": "开盘竞价赛季", "season_no": 2, "season_label": "S2",
		"start_date": "2026-12-24", "end_date": "2026-12-25",
		"trading_days": []string{"2026-12-24", "2026-12-25"},
		"symbols":      []map[string]any{defaultSymbol()},
	}
	status, mkt2, raw := env.do("POST", "/api/v1/admin/market/markets", adminToken, "", createBody)
	if status != 201 {
		t.Fatalf("create market2 status=%d body=%s", status, raw)
	}
	market2 := str(t, mkt2["id"])
	status, openView, raw := env.do("POST", "/api/v1/admin/market/markets/"+market2+"/open", adminToken, "", map[string]any{"phase": "opening_auction"})
	if status != 200 || openView["phase"] != "opening_auction" || openView["status"] != "trading" {
		t.Fatalf("open auction market status=%d body=%s", status, raw)
	}
	env.join(userToken, market2, "join-a2")
	orderBody["client_order_id"] = "auction-1"
	orderBody["price"] = 149000
	status, auctionOrder, raw := env.submitOrder(userToken, market2, orderBody)
	if status != 201 || auctionOrder["status"] != "queued" {
		t.Fatalf("auction order status=%d body=%s", status, raw)
	}
	env.drain(market2)
	status, phaseView, raw := env.do("POST", "/api/v1/admin/market/markets/"+market2+"/phase", adminToken, "", map[string]any{"phase": "continuous"})
	if status != 200 || phaseView["phase"] != "continuous" {
		t.Fatalf("phase continuous status=%d body=%s", status, raw)
	}
	env.drain(market2)
	status, detail, raw := env.do("GET", "/api/v1/market/orders/"+str(t, auctionOrder["order_id"]), userToken, "", nil)
	if status != 200 || detail["status"] != "open" {
		t.Fatalf("auction residual order status=%d body=%s", status, raw)
	}
	status, phaseView, raw = env.do("POST", "/api/v1/admin/market/markets/"+market2+"/phase", adminToken, "", map[string]any{"phase": "closing_auction"})
	if status != 200 || phaseView["phase"] != "closing_auction" {
		t.Fatalf("phase closing_auction status=%d body=%s", status, raw)
	}
	// closing_auction cannot go back to continuous.
	status, body, raw := env.do("POST", "/api/v1/admin/market/markets/"+market2+"/phase", adminToken, "", map[string]any{"phase": "continuous"})
	if status != 409 || errCode(body) != "MARKET_STATE_CONFLICT" {
		t.Fatalf("invalid phase transition status=%d body=%s", status, raw)
	}
	// Close from closing_auction runs the auction/expiry and reconciles cleanly.
	status, closed, raw := env.do("POST", "/api/v1/admin/market/markets/"+market2+"/close", adminToken, "", nil)
	if status != 200 || obj(t, closed["reconciliation"])["passed"] != true {
		t.Fatalf("close from closing_auction status=%d body=%s", status, raw)
	}
	status, detail, raw = env.do("GET", "/api/v1/market/orders/"+str(t, auctionOrder["order_id"]), userToken, "", nil)
	if status != 200 || detail["status"] != "expired" {
		t.Fatalf("order after closing auction close status=%d body=%s", status, raw)
	}
	for _, action := range []string{"MARKET_PAUSED", "MARKET_RESUMED"} {
		if env.auditCount(marketID, action) == 0 {
			t.Fatalf("missing audit %s", action)
		}
	}
	if env.auditCount(market2, "MARKET_PHASE_CHANGED") < 2 {
		t.Fatalf("missing MARKET_PHASE_CHANGED audits on market2")
	}
}
