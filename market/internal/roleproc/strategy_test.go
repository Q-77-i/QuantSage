package roleproc

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"quantsage/market/internal/marketpg"
)

func TestStrategyRoleProcessRunsDailyDecision(t *testing.T) {
	env := newMPEnv(t)
	ctx := context.Background()
	// Public strategy / backtest tables (existing backend schema).
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS public.strategies (
			id UUID PRIMARY KEY, user_id BIGINT NOT NULL, name TEXT NOT NULL, code TEXT NOT NULL,
			params JSONB NOT NULL DEFAULT '{}'::jsonb, version INT NOT NULL DEFAULT 1,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now(), updated_at TIMESTAMPTZ NOT NULL DEFAULT now())`,
		`CREATE TABLE IF NOT EXISTS public.strategy_versions (
			id UUID PRIMARY KEY, strategy_id UUID NOT NULL, version_no INT NOT NULL,
			name TEXT NOT NULL, code TEXT NOT NULL, params JSONB NOT NULL DEFAULT '{}'::jsonb,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now())`,
		`CREATE TABLE IF NOT EXISTS public.backtest_runs (
			id UUID PRIMARY KEY, user_id BIGINT NOT NULL, created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			request JSONB NOT NULL, report JSONB NOT NULL, strategy_id UUID, strategy_version INT, task_id UUID)`,
	}
	for _, stmt := range stmts {
		if _, err := env.pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("create public table: %v", err)
		}
	}
	strategyID := marketpg.NewUUID()
	backtestID := marketpg.NewUUID()
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO public.strategies (id, user_id, name, code, version) VALUES ($1,$2,'role-strategy','def on_bar(ctx): return []',1)`,
		strategyID, env.userA); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO public.strategy_versions (id, strategy_id, version_no, name, code, params)
		VALUES ($1,$2,1,'role-strategy','def on_bar(ctx): return []','{}'::jsonb)`,
		marketpg.NewUUID(), strategyID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO public.backtest_runs (id, user_id, request, report, strategy_id, strategy_version)
		VALUES ($1,$2,'{"symbol":"600519"}'::jsonb,'{"metrics":{},"equity_curve":[]}'::jsonb,$3,1)`,
		backtestID, env.userA, strategyID); err != nil {
		t.Fatal(err)
	}
	// Fake Python decision endpoint reachable from the child process.
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/market/strategy-decision" || r.Method != http.MethodPost {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(raw, &req)
		calls++
		_, _ = w.Write([]byte(`{"ok":true,"signals":[{"side":"buy","reason":"role-buy"}],"bars":1,"last_bar_date":"2026-12-24"}`))
	}))
	defer srv.Close()

	api := env.startChild("api", map[string]string{
		"MARKET_HTTP_ADDR":           "127.0.0.1:0",
		"MARKET_WS_POLL_INTERVAL_MS": "100",
		"MARKET_LOG_SILENT":          "1",
	})
	create := map[string]any{
		"name": "S2d 策略角色演练", "season_no": 1, "season_label": "S2d",
		"start_date": "2026-12-24", "end_date": "2026-12-24",
		"trading_days": []string{"2026-12-24"},
		"symbols":      []map[string]any{{"symbol": "600519", "display_name": "贵州茅台", "shard_id": 0, "prev_close": 1000, "issued_shares": 1000000, "float_shares": 1000000}},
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
	resp = apiDo(t, api.url, "POST", "/api/v1/market/"+marketID+"/accounts", env.tokA, "join-strategy", nil)
	if resp.status != 201 {
		t.Fatalf("join status=%d body=%s", resp.status, resp.raw)
	}
	resp = apiDo(t, api.url, "POST", "/api/v1/market/"+marketID+"/me/strategy-bindings", env.tokA, "bind-role", map[string]any{
		"strategy_id": strategyID, "strategy_version": 1, "backtest_run_id": backtestID,
		"decision_time": "pre_open", "params": map[string]any{},
	})
	if resp.status != 201 {
		t.Fatalf("bind status=%d body=%s", resp.status, resp.raw)
	}
	env.startChild("strategy", map[string]string{
		"MARKET_STRATEGY_ID":         "strategy-role-1",
		"MARKET_STRATEGY_ENDPOINT":   srv.URL + "/internal/market/strategy-decision",
		"MARKET_STRATEGY_POLL_MS":    "50",
		"MARKET_STRATEGY_TIMEOUT_MS": "5000",
		"MARKET_LOG_SILENT":          "1",
	})
	waitFor(t, 10*time.Second, "strategy run done", func() (bool, error) {
		var done, orders int
		err := env.pool.QueryRow(ctx, `
			SELECT (SELECT COUNT(*) FROM market.strategy_runs WHERE market_id=$1 AND status='done'),
			       (SELECT COUNT(*) FROM market.orders WHERE market_id=$1 AND origin='strategy')`,
			marketID).Scan(&done, &orders)
		return done >= 1 && orders >= 1, err
	})
	var status, symbol, sigJSON string
	if err := env.pool.QueryRow(ctx, `
		SELECT status, symbol, signals::text FROM market.strategy_runs WHERE market_id=$1`, marketID).Scan(&status, &symbol, &sigJSON); err != nil {
		t.Fatal(err)
	}
	if status != "done" || symbol != "600519" || calls < 1 {
		t.Fatalf("strategy_run status=%s symbol=%s calls=%d signals=%s", status, symbol, calls, sigJSON)
	}
	// Re-poll for a short while: the once-per-day unique run row prevents duplicates.
	time.Sleep(300 * time.Millisecond)
	var runs, orders int
	_ = env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.strategy_runs WHERE market_id=$1`, marketID).Scan(&runs)
	_ = env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.orders WHERE market_id=$1 AND origin='strategy'`, marketID).Scan(&orders)
	if runs != 1 || orders != 1 {
		t.Fatalf("runs=%d orders=%d want 1/1", runs, orders)
	}
}
