package httpapi

import (
	"context"
	"testing"
)

func TestS2ANextDaySettleArchiveHTTP(t *testing.T) {
	env := newTestEnv(t)
	_, adminToken := env.insertUser("admin")
	_, userAToken := env.insertUser("user")
	_, userBToken := env.insertUser("user")
	marketID := env.createOpenMarket(adminToken, []string{"2026-12-24", "2026-12-25"})
	acctA := env.join(userAToken, marketID, "join-a")
	acctB := env.join(userBToken, marketID, "join-b")
	accountB := str(t, acctB["account_id"])
	_ = acctA

	// Give B 1000 shares via the audited adjustment path.
	status, _, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/adjustment-requests", adminToken, "adj-stock-b", map[string]any{
		"target_account_id": accountB, "asset_type": "STOCK", "symbol": "600519",
		"delta_cents": 1000, "reason": "S2a test inventory",
	})
	if status != 201 {
		t.Fatalf("stock adjustment status=%d body=%s", status, raw)
	}
	status, buyA, raw := env.submitOrder(userAToken, marketID, map[string]any{
		"client_order_id": "s2a-buy-a", "symbol": "600519", "side": "buy",
		"order_type": "limit", "tif": "day", "price": 150000, "qty": 100,
	})
	if status != 201 {
		t.Fatalf("buy A status=%d body=%s", status, raw)
	}
	status, sellB, raw := env.submitOrder(userBToken, marketID, map[string]any{
		"client_order_id": "s2a-sell-b", "symbol": "600519", "side": "sell",
		"order_type": "limit", "tif": "day", "price": 150000, "qty": 100,
	})
	if status != 201 {
		t.Fatalf("sell B status=%d body=%s", status, raw)
	}
	_ = buyA
	_ = sellB
	env.drain(marketID)

	// Day 1 close.
	status, closed, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/close", adminToken, "", nil)
	if status != 200 || closed["is_last_day"] != false || closed["phase"] != "closed" {
		t.Fatalf("close day1 status=%d body=%s", status, raw)
	}
	// Next-day advance + replay.
	status, next, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/next-day", adminToken, "", nil)
	if status != 200 {
		t.Fatalf("next-day status=%d body=%s", status, raw)
	}
	if next["trade_date"] != "2026-12-25" || next["previous_trade_date"] != "2026-12-24" ||
		next["phase"] != "pre_open" || next["status"] != "trading" || next["replayed"] == true ||
		num(t, next["unlocked_lots"]) != 1 || num(t, next["unlocked_shares"]) != 100 {
		t.Fatalf("next-day result: %s", raw)
	}
	status, next2, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/next-day", adminToken, "", nil)
	if status != 200 || next2["replayed"] != true || next2["trade_date"] != "2026-12-25" {
		t.Fatalf("next-day replay status=%d body=%s", status, raw)
	}
	env.drain(marketID)
	status, phaseResp, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/phase", adminToken, "", map[string]any{"phase": "continuous"})
	if status != 200 || phaseResp["phase"] != "continuous" {
		t.Fatalf("phase continuous status=%d body=%s", status, raw)
	}
	env.drain(marketID)
	status, posA, raw := env.do("GET", "/api/v1/market/"+marketID+"/me/positions", userAToken, "", nil)
	if status != 200 || len(arr(t, posA["items"])) != 1 {
		t.Fatalf("positions A status=%d body=%s", status, raw)
	}
	pA := obj(t, arr(t, posA["items"])[0])
	if num(t, pA["total_qty"]) != 100 || num(t, pA["available_qty"]) != 100 || num(t, pA["locked_qty"]) != 0 {
		t.Fatalf("A position after T+1 unlock: %s", raw)
	}
	// Day 2: A sells the unlocked shares to B.
	status, sellA, raw := env.submitOrder(userAToken, marketID, map[string]any{
		"client_order_id": "s2a-sell-a", "symbol": "600519", "side": "sell",
		"order_type": "limit", "tif": "day", "price": 150000, "qty": 100,
	})
	if status != 201 || sellA["status"] != "queued" {
		t.Fatalf("sell A day2 status=%d body=%s", status, raw)
	}
	status, buyB, raw := env.submitOrder(userBToken, marketID, map[string]any{
		"client_order_id": "s2a-buy-b", "symbol": "600519", "side": "buy",
		"order_type": "limit", "tif": "day", "price": 150000, "qty": 100,
	})
	if status != 201 || buyB["status"] != "queued" {
		t.Fatalf("buy B day2 status=%d body=%s", status, raw)
	}
	env.drain(marketID)
	status, sellA, raw = env.do("GET", "/api/v1/market/orders/"+str(t, sellA["order_id"]), userAToken, "", nil)
	if status != 200 || sellA["status"] != "filled" {
		t.Fatalf("sell A day2 filled status=%d body=%s", status, raw)
	}

	// Day 2 close (last day) -> season frozen.
	status, closed2, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/close", adminToken, "", nil)
	if status != 200 || closed2["is_last_day"] != true || closed2["status"] != "closed" || closed2["phase"] != "closed" {
		t.Fatalf("close day2 status=%d body=%s", status, raw)
	}
	// Settlement report unavailable before settle.
	status, body, raw := env.do("GET", "/api/v1/market/"+marketID+"/settlement-report", userAToken, "", nil)
	if status != 409 || errCode(body) != "SEASON_NOT_SETTLED" {
		t.Fatalf("pre-settle report status=%d body=%s", status, raw)
	}
	// Settle.
	status, settled, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/settle", adminToken, "", nil)
	if status != 200 || settled["status"] != "settled" || settled["replayed"] == true {
		t.Fatalf("settle status=%d body=%s", status, raw)
	}
	settlementID := str(t, settled["settlement_id"])
	if settlementID == "" || str(t, settled["report_hash"]) == "" || str(t, settled["leaderboard_snapshot_id"]) == "" {
		t.Fatalf("settle result missing fields: %s", raw)
	}
	status, settled2, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/settle", adminToken, "", nil)
	if status != 200 || settled2["replayed"] != true || settled2["settlement_id"] != settlementID {
		t.Fatalf("settle replay status=%d body=%s", status, raw)
	}
	status, report, raw := env.do("GET", "/api/v1/market/"+marketID+"/settlement-report", userAToken, "", nil)
	if status != 200 || report["settlement_id"] != settlementID || report["report_hash"] != settled["report_hash"] {
		t.Fatalf("settlement report status=%d body=%s", status, raw)
	}
	reportBody, ok := report["report"].(map[string]any)
	if !ok {
		t.Fatalf("report body missing: %s", raw)
	}
	for _, key := range []string{"accounts", "leaderboards", "market", "reconciliation"} {
		if _, ok := reportBody[key]; !ok {
			t.Fatalf("report missing %q: %s", key, raw)
		}
	}
	status, board, raw := env.do("GET", "/api/v1/market/"+marketID+"/leaderboard", userAToken, "", nil)
	if status != 200 || len(arr(t, board["items"])) != 2 {
		t.Fatalf("leaderboard after settle status=%d body=%s", status, raw)
	}
	status, seasons, raw := env.do("GET", "/api/v1/market/me/seasons", userAToken, "", nil)
	if status != 200 || len(arr(t, seasons["items"])) != 1 {
		t.Fatalf("me/seasons status=%d body=%s", status, raw)
	}
	if obj(t, arr(t, seasons["items"])[0])["settlement_id"] != settlementID {
		t.Fatalf("me/seasons missing settlement_id: %s", raw)
	}
	// Archive + replay; read-only afterwards.
	status, arch, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/archive", adminToken, "", nil)
	if status != 200 || arch["status"] != "archived" || arch["replayed"] == true {
		t.Fatalf("archive status=%d body=%s", status, raw)
	}
	status, arch2, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/archive", adminToken, "", nil)
	if status != 200 || arch2["replayed"] != true || arch2["status"] != "archived" {
		t.Fatalf("archive replay status=%d body=%s", status, raw)
	}
	status, archivedReport, raw := env.do("GET", "/api/v1/market/"+marketID+"/settlement-report", userAToken, "", nil)
	if status != 200 || str(t, archivedReport["settlement_id"]) == "" {
		t.Fatalf("archived settlement report status=%d body=%s", status, raw)
	}
	status, body, raw = env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/adjustment-requests", adminToken, "late-adj", map[string]any{
		"target_account_id": accountB, "asset_type": "CNY", "delta_cents": 100, "reason": "late",
	})
	if status != 409 || errCode(body) != "MARKET_STATE_CONFLICT" {
		t.Fatalf("adjustment after archive status=%d body=%s", status, raw)
	}
	if env.auditCount(marketID, "TRADING_DAY_STARTED") != 1 || env.auditCount(marketID, "SEASON_SETTLED") != 1 ||
		env.auditCount(marketID, "SEASON_ARCHIVED") != 1 {
		t.Fatalf("missing S2a audit rows")
	}
}

func TestS2ASettleFailureHTTP(t *testing.T) {
	env := newTestEnv(t)
	_, adminToken := env.insertUser("admin")
	_, userToken := env.insertUser("user")
	marketID := env.createOpenMarket(adminToken, []string{"2026-12-24"})
	env.join(userToken, marketID, "join-u")
	status, closed, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/close", adminToken, "", nil)
	if status != 200 || closed["is_last_day"] != true {
		t.Fatalf("close status=%d body=%s", status, raw)
	}
	// Corrupt a balance projection to force season_close reconciliation failure.
	ctx := context.Background()
	var ledgerID string
	if err := env.pool.QueryRow(ctx, `
		SELECT b.ledger_account_id::text FROM market.balances b
		JOIN market.ledger_accounts la ON la.id=b.ledger_account_id
		WHERE la.market_id=$1 AND la.account_id IS NOT NULL AND b.bucket='available' LIMIT 1`,
		marketID).Scan(&ledgerID); err != nil {
		t.Fatalf("find ledger balance: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `
		UPDATE market.balances SET amount=amount+1 WHERE ledger_account_id=$1 AND bucket='available'`,
		ledgerID); err != nil {
		t.Fatal(err)
	}
	status, body, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/settle", adminToken, "", nil)
	if status != 409 || errCode(body) != "SEASON_SETTLEMENT_FAILED" {
		t.Fatalf("failed settle status=%d body=%s", status, raw)
	}
	errDetail := obj(t, body["error"])
	detail, _ := errDetail["detail"].(map[string]any)
	if str(t, detail["run_id"]) == "" || num(t, detail["breaks"]) == 0 {
		t.Fatalf("failed settle detail: %s", raw)
	}
	// Repair and settle.
	if _, err := env.pool.Exec(ctx, `
		UPDATE market.balances SET amount=amount-1 WHERE ledger_account_id=$1 AND bucket='available'`,
		ledgerID); err != nil {
		t.Fatal(err)
	}
	status, settled, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/settle", adminToken, "", nil)
	if status != 200 || settled["status"] != "settled" {
		t.Fatalf("settle after repair status=%d body=%s", status, raw)
	}
}
