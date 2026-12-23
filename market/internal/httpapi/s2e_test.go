package httpapi

import (
	"context"
	"testing"

	"quantsage/market/internal/marketpg"
)

func TestS2EStrategyBindingListAndLeaderboardFilter(t *testing.T) {
	env := newTestEnv(t)
	_, adminToken := env.insertUser("admin")
	userID, userToken := env.insertUser("user")
	_, otherToken := env.insertUser("user")
	marketID := env.createOpenMarket(adminToken, []string{"2026-12-24", "2026-12-25"})
	env.join(userToken, marketID, "join-a")
	env.join(otherToken, marketID, "join-b")

	// No account yet -> ACCOUNT_NOT_FOUND (same as other personal endpoints).
	_, noAcctToken := env.insertUser("user")
	status, body, raw := env.do("GET", "/api/v1/market/"+marketID+"/me/strategy-bindings", noAcctToken, "", nil)
	if status != 404 || errCode(body) != "ACCOUNT_NOT_FOUND" {
		t.Fatalf("bindings without account status=%d body=%s", status, raw)
	}

	ctx := context.Background()
	strategyID := marketpg.NewUUID()
	if _, err := env.pool.Exec(ctx, `INSERT INTO public.strategies (id, user_id, name, code, version) VALUES ($1,$2,'双均线','def run(): pass',1)`, strategyID, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `INSERT INTO public.strategy_versions (id, strategy_id, version_no, name, code) VALUES ($1,$2,1,'双均线','def run(): pass')`, marketpg.NewUUID(), strategyID); err != nil {
		t.Fatal(err)
	}
	backtestID := marketpg.NewUUID()
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO public.backtest_runs (id, user_id, request, report, strategy_id, strategy_version)
		VALUES ($1,$2,'{"symbol":"600519"}'::jsonb,'{"metrics":{},"equity_curve":[]}'::jsonb,$3,1)`,
		backtestID, userID, strategyID); err != nil {
		t.Fatal(err)
	}
	status, bound, raw := env.do("POST", "/api/v1/market/"+marketID+"/me/strategy-bindings", userToken, "bind-s2e", map[string]any{
		"strategy_id": strategyID, "strategy_version": 1, "backtest_run_id": backtestID,
		"decision_time": "pre_open", "params": map[string]any{"fast": 5},
	})
	if status != 201 {
		t.Fatalf("bind status=%d body=%s", status, raw)
	}
	bindingID := str(t, bound["binding_id"])

	status, list, raw := env.do("GET", "/api/v1/market/"+marketID+"/me/strategy-bindings", userToken, "", nil)
	if status != 200 {
		t.Fatalf("list bindings status=%d body=%s", status, raw)
	}
	items := arr(t, list["items"])
	if len(items) != 1 {
		t.Fatalf("bindings list = %s", raw)
	}
	item := obj(t, items[0])
	if item["binding_id"] != bindingID || item["status"] != "active" || item["strategy_version"] == nil {
		t.Fatalf("binding item = %s", raw)
	}
	// Another user sees no bindings.
	status, otherList, raw := env.do("GET", "/api/v1/market/"+marketID+"/me/strategy-bindings", otherToken, "", nil)
	if status != 200 || len(arr(t, otherList["items"])) != 0 {
		t.Fatalf("other bindings status=%d body=%s", status, raw)
	}
	// Revoked rows stay available in history.
	status, _, raw = env.do("DELETE", "/api/v1/market/"+marketID+"/me/strategy-bindings/"+bindingID, userToken, "", nil)
	if status != 200 {
		t.Fatalf("revoke status=%d body=%s", status, raw)
	}
	status, list, _ = env.do("GET", "/api/v1/market/"+marketID+"/me/strategy-bindings", userToken, "", nil)
	if status != 200 || len(arr(t, list["items"])) != 1 || obj(t, arr(t, list["items"])[0])["status"] != "revoked" {
		t.Fatalf("list after revoke status=%d body=%s", status, raw)
	}

	// Leaderboard owner_type filter.
	status, board, raw := env.do("GET", "/api/v1/market/"+marketID+"/leaderboard?owner_type=human", userToken, "", nil)
	if status != 200 || len(arr(t, board["items"])) != 2 || num(t, board["sufficient_count"]) != 0 {
		t.Fatalf("leaderboard human status=%d body=%s", status, raw)
	}
	status, aiBoard, raw := env.do("GET", "/api/v1/market/"+marketID+"/leaderboard?owner_type=ai", userToken, "", nil)
	if status != 200 || len(arr(t, aiBoard["items"])) != 0 {
		t.Fatalf("leaderboard ai status=%d body=%s", status, raw)
	}
	status, bad, raw := env.do("GET", "/api/v1/market/"+marketID+"/leaderboard?owner_type=robot", userToken, "", nil)
	if status != 422 || errCode(bad) != "VALIDATION_FAILED" {
		t.Fatalf("leaderboard invalid owner_type status=%d body=%s", status, raw)
	}
}
