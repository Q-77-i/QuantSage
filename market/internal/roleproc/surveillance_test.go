package roleproc

import (
	"context"
	"testing"
	"time"
)

func TestSurveillanceRoleProcessAutoPauses(t *testing.T) {
	env := newMPEnv(t)
	ctx := context.Background()
	api := env.startChild("api", map[string]string{
		"MARKET_HTTP_ADDR":           "127.0.0.1:0",
		"MARKET_WS_POLL_INTERVAL_MS": "100",
		"MARKET_LOG_SILENT":          "1",
	})
	create := map[string]any{
		"name": "S2c 监控角色演练", "season_no": 1, "season_label": "S2c",
		"start_date": "2026-12-24", "end_date": "2026-12-24",
		"trading_days": []string{"2026-12-24"},
		"symbols":      []map[string]any{{"symbol": "600519", "display_name": "贵州茅台", "shard_id": 0, "prev_close": 1000, "issued_shares": 1000000, "float_shares": 1000000}},
		"rules": map[string]any{
			"surveillance": map[string]any{"order_count_warn": 1, "pause_on_breach": true},
		},
	}
	resp := apiDo(t, api.url, "POST", "/api/v1/admin/market/markets", env.tokAdm, "", create)
	if resp.status != 201 {
		t.Fatalf("create market status=%d body=%s", resp.status, resp.raw)
	}
	marketID, _ := resp.body["id"].(string)
	resp = apiDo(t, api.url, "POST", "/api/v1/admin/market/markets/"+marketID+"/open", env.tokAdm, "", map[string]any{})
	if resp.status != 200 || resp.body["status"] != "trading" {
		t.Fatalf("open status=%d body=%s", resp.status, resp.raw)
	}
	resp = apiDo(t, api.url, "POST", "/api/v1/market/"+marketID+"/accounts", env.tokA, "join-a", nil)
	if resp.status != 201 {
		t.Fatalf("join status=%d body=%s", resp.status, resp.raw)
	}
	accountID, _ := resp.body["account_id"].(string)
	resp = apiDo(t, api.url, "POST", "/api/v1/market/"+marketID+"/orders", env.tokA, "", map[string]any{
		"client_order_id": "surv-role-order", "symbol": "600519", "side": "buy",
		"order_type": "limit", "tif": "day", "price": 1000, "qty": 100,
	})
	if resp.status != 201 {
		t.Fatalf("order status=%d body=%s", resp.status, resp.raw)
	}
	env.startChild("surveillance", map[string]string{
		"MARKET_SURVEILLANCE_ID":          "surv-role-1",
		"MARKET_SURVEILLANCE_INTERVAL_MS": "50",
		"MARKET_LOG_SILENT":               "1",
	})
	waitFor(t, 10*time.Second, "surveillance auto pause", func() (bool, error) {
		var status string
		err := env.pool.QueryRow(ctx, `SELECT status FROM market.accounts WHERE id=$1`, accountID).Scan(&status)
		return status == "frozen", err
	})
	var alerts int
	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.surveillance_alerts
		WHERE market_id=$1 AND alert_type='ORDER_RATE' AND action_taken='pause'`, marketID).Scan(&alerts); err != nil {
		t.Fatal(err)
	}
	if alerts != 1 {
		t.Fatalf("ORDER_RATE pause alerts = %d", alerts)
	}
	var audits int
	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.admin_audit
		WHERE market_id=$1 AND action='ACCOUNT_PAUSED' AND payload->>'auto'='true'`, marketID).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("auto pause audits = %d", audits)
	}
}
