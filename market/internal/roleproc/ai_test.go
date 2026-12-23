package roleproc

import (
	"context"
	"testing"
	"time"
)

func TestAIRoleProcessPlacesQuotesAndRestartsIdempotently(t *testing.T) {
	env := newMPEnv(t)
	ctx := context.Background()
	api := env.startChild("api", map[string]string{
		"MARKET_HTTP_ADDR":           "127.0.0.1:0",
		"MARKET_WS_POLL_INTERVAL_MS": "100",
		"MARKET_LOG_SILENT":          "1",
	})
	create := map[string]any{
		"name": "S2b AI 角色演练", "season_no": 1, "season_label": "S2b",
		"start_date": "2026-12-24", "end_date": "2026-12-24",
		"trading_days": []string{"2026-12-24"},
		"symbols":      []map[string]any{{"symbol": "600519", "display_name": "贵州茅台", "shard_id": 0, "prev_close": 1000, "issued_shares": 1000000, "float_shares": 1000000}},
	}
	resp := apiDo(t, api.url, "POST", "/api/v1/admin/market/markets", env.tokAdm, "", create)
	if resp.status != 201 {
		t.Fatalf("create market status=%d body=%s", resp.status, resp.raw)
	}
	marketID, _ := resp.body["id"].(string)
	if marketID == "" {
		t.Fatalf("missing market id: %s", resp.raw)
	}
	resp = apiDo(t, api.url, "PUT", "/api/v1/admin/market/markets/"+marketID+"/ai-population", env.tokAdm, "", map[string]any{
		"version": 0,
		"targets": []map[string]any{{"identity": "market_maker", "style": "steady", "count": 1}},
		"note":    "role test",
	})
	if resp.status != 200 {
		t.Fatalf("put ai-population status=%d body=%s", resp.status, resp.raw)
	}
	resp = apiDo(t, api.url, "POST", "/api/v1/admin/market/markets/"+marketID+"/open", env.tokAdm, "", map[string]any{})
	if resp.status != 200 || resp.body["status"] != "trading" {
		t.Fatalf("open market status=%d body=%s", resp.status, resp.raw)
	}
	env.startChild("ai", map[string]string{
		"MARKET_AI_ID":      "ai-role-1",
		"MARKET_AI_POLL_MS": "50",
		"MARKET_LOG_SILENT": "1",
	})
	countOrders := func() (int, error) {
		var n int
		err := env.pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM market.orders WHERE market_id=$1 AND origin='ai'`, marketID).Scan(&n)
		return n, err
	}
	waitFor(t, 10*time.Second, "ai orders placed", func() (bool, error) {
		n, err := countOrders()
		return n >= 2, err
	})
	n1, err := countOrders()
	if err != nil {
		t.Fatal(err)
	}
	// Kill and restart the AI process: matching queued quotes must not be
	// duplicated (only the price-matched quotes are seen; decision_seq advances).
	env.killAll()
	env.mu.Lock()
	env.children = nil
	env.mu.Unlock()
	env.startChild("api", map[string]string{
		"MARKET_HTTP_ADDR":           "127.0.0.1:0",
		"MARKET_WS_POLL_INTERVAL_MS": "100",
		"MARKET_LOG_SILENT":          "1",
	})
	env.startChild("ai", map[string]string{
		"MARKET_AI_ID":      "ai-role-2",
		"MARKET_AI_POLL_MS": "50",
		"MARKET_LOG_SILENT": "1",
	})
	time.Sleep(400 * time.Millisecond)
	n2, err := countOrders()
	if err != nil {
		t.Fatal(err)
	}
	if n2 != n1 {
		t.Fatalf("AI restart duplicated orders: before=%d after=%d", n1, n2)
	}
	var seqs int
	if err := env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.ai_runner_state`).Scan(&seqs); err != nil {
		t.Fatal(err)
	}
	if seqs != 1 {
		t.Fatalf("ai_runner_state rows = %d", seqs)
	}
}
