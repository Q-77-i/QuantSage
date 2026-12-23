package httpapi

import (
	"strings"
	"testing"
)

func TestS2CRiskRejectPauseResumeHTTP(t *testing.T) {
	env := newTestEnv(t)
	_, adminToken := env.insertUser("admin")
	_, userToken := env.insertUser("user")
	createBody := map[string]any{
		"name": "S2c 赛季", "season_no": 1, "season_label": "S1",
		"start_date": "2026-12-24", "end_date": "2026-12-24",
		"trading_days": []string{"2026-12-24"},
		"symbols":      []map[string]any{defaultSymbol()},
		"rules": map[string]any{
			"risk_limits": map[string]any{
				"default": map[string]any{
					"max_order_value_cents": 20_000_000, "max_order_qty": 500,
				},
			},
			"surveillance": map[string]any{
				"cancel_rate_warn_bps": 4000, "cancel_rate_min_orders": 1,
				"max_order_value_warn_cents": 5_000_000,
			},
		},
	}
	status, mkt, raw := env.do("POST", "/api/v1/admin/market/markets", adminToken, "", createBody)
	if status != 201 {
		t.Fatalf("create market status=%d body=%s", status, raw)
	}
	marketID := str(t, mkt["id"])
	status, _, raw = env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/open", adminToken, "", map[string]any{})
	if status != 200 {
		t.Fatalf("open status=%d body=%s", status, raw)
	}
	acct := env.join(userToken, marketID, "join-s2c")
	accountID := str(t, acct["account_id"])
	env.drain(marketID)

	// Hard limit reject: 200 @ 150000 = 30,000,000 > 20,000,000 cents.
	status, rej, raw := env.submitOrder(userToken, marketID, map[string]any{
		"client_order_id": "s2c-over-limit", "symbol": "600519", "side": "buy",
		"order_type": "limit", "tif": "day", "price": 150000, "qty": 200,
	})
	if status != 201 || rej["status"] != "rejected" || rej["reject_code"] != "REJECT_RISK_LIMIT" ||
		!strings.Contains(str(t, rej["reject_reason"]), "exceeds risk limit") {
		t.Fatalf("risk reject order status=%d body=%s", status, raw)
	}
	rejID := str(t, rej["order_id"])
	status, detail, raw := env.do("GET", "/api/v1/market/orders/"+rejID, userToken, "", nil)
	if status != 200 {
		t.Fatalf("reject detail status=%d body=%s", status, raw)
	}
	events := arr(t, detail["events"])
	if len(events) != 1 || obj(t, events[0])["event_type"] != "RISK_REJECT" {
		t.Fatalf("reject events = %s", raw)
	}
	payload := obj(t, obj(t, events[0])["payload"])
	if payload["reject_code"] != "REJECT_RISK_LIMIT" || obj(t, payload["detail"])["rule"] != "max_order_value" {
		t.Fatalf("RISK_REJECT payload = %s", raw)
	}
	// Admin surveillance exposes the reject alert.
	status, surv, raw := env.do("GET", "/api/v1/admin/market/markets/"+marketID+"/surveillance?trade_date=2026-12-24", adminToken, "", nil)
	if status != 200 {
		t.Fatalf("surveillance status=%d body=%s", status, raw)
	}
	foundRejectAlert := false
	for _, it := range arr(t, surv["alerts"]) {
		a := obj(t, it)
		if a["alert_type"] == "RISK_LIMIT_REJECT" && a["action_taken"] == "reject" && a["symbol"] == "600519" {
			foundRejectAlert = true
		}
	}
	if !foundRejectAlert {
		t.Fatalf("surveillance alerts missing RISK_LIMIT_REJECT: %s", raw)
	}
	// Valid order within limits.
	status, okOrder, raw := env.submitOrder(userToken, marketID, map[string]any{
		"client_order_id": "s2c-within-limit", "symbol": "600519", "side": "buy",
		"order_type": "limit", "tif": "day", "price": 150000, "qty": 100,
	})
	if status != 201 || okOrder["status"] != "queued" {
		t.Fatalf("valid order status=%d body=%s", status, raw)
	}
	orderID := str(t, okOrder["order_id"])
	env.drain(marketID)
	status, okOrder, raw = env.do("GET", "/api/v1/market/orders/"+orderID, userToken, "", nil)
	if status != 200 || okOrder["status"] != "open" {
		t.Fatalf("order after drain status=%d body=%s", status, raw)
	}
	// Non-admin cannot pause.
	status, _, _ = env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/surveillance/"+accountID+"/pause", userToken, "", map[string]any{"reason": "nope"})
	if status != 403 {
		t.Fatalf("non-admin pause status=%d want 403", status)
	}
	// Admin pause: freezes account and cancels open order.
	status, paused, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/surveillance/"+accountID+"/pause",
		adminToken, "", map[string]any{"reason": "manual pause"})
	if status != 200 || paused["status"] != "frozen" || num(t, paused["cancelled_orders"]) != 1 || paused["replayed"] == true {
		t.Fatalf("pause status=%d body=%s", status, raw)
	}
	env.drain(marketID)
	status, okOrder, raw = env.do("GET", "/api/v1/market/orders/"+orderID, userToken, "", nil)
	if status != 200 || okOrder["status"] != "cancelled" {
		t.Fatalf("order after pause cancel status=%d body=%s", status, raw)
	}
	status, paused2, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/surveillance/"+accountID+"/pause",
		adminToken, "", map[string]any{"reason": "again"})
	if status != 200 || paused2["replayed"] != true || paused2["status"] != "frozen" {
		t.Fatalf("pause replay status=%d body=%s", status, raw)
	}
	// Frozen account cannot place new orders.
	status, frozenOrder, raw := env.submitOrder(userToken, marketID, map[string]any{
		"client_order_id": "s2c-frozen-order", "symbol": "600519", "side": "buy",
		"order_type": "limit", "tif": "day", "price": 150000, "qty": 100,
	})
	if status != 201 || frozenOrder["status"] != "rejected" || frozenOrder["reject_code"] != "REJECT_INVALID_STATE" {
		t.Fatalf("frozen order status=%d body=%s", status, raw)
	}
	// Resume restores trading.
	status, resumed, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/surveillance/"+accountID+"/resume", adminToken, "", nil)
	if status != 200 || resumed["status"] != "active" || resumed["replayed"] == true {
		t.Fatalf("resume status=%d body=%s", status, raw)
	}
	status, resumed2, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/surveillance/"+accountID+"/resume", adminToken, "", nil)
	if status != 200 || resumed2["replayed"] != true {
		t.Fatalf("resume replay status=%d body=%s", status, raw)
	}
	status, afterResume, raw := env.submitOrder(userToken, marketID, map[string]any{
		"client_order_id": "s2c-after-resume", "symbol": "600519", "side": "buy",
		"order_type": "limit", "tif": "day", "price": 150000, "qty": 100,
	})
	if status != 201 || afterResume["status"] != "queued" {
		t.Fatalf("order after resume status=%d body=%s", status, raw)
	}
	env.drain(marketID)
	if env.auditCount(marketID, "ACCOUNT_PAUSED") != 1 || env.auditCount(marketID, "ACCOUNT_RESUMED") != 1 {
		t.Fatalf("missing pause/resume audits")
	}
	status, rec, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/reconcile", adminToken, "", nil)
	if status != 200 || rec["passed"] != true {
		t.Fatalf("reconcile status=%d body=%s", status, raw)
	}
	// Unknown account on pause -> 404.
	status, _, _ = env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/surveillance/00000000-0000-0000-0000-000000000000/pause",
		adminToken, "", nil)
	if status != 404 {
		t.Fatalf("unknown account pause status=%d want 404", status)
	}
}
