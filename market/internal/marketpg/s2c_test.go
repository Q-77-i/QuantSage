package marketpg

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"quantsage/market/internal/ai"
	"quantsage/market/internal/domain"
)

type s2cWorld struct {
	svc      *Service
	marketID string
	symbol   string
	host     *EngineHost
	settler  *Settler
	buyerID  string
	sellerID string
	buyerU   int64
	sellerU  int64
}

func newS2CWorld(t *testing.T, rules map[string]any, buyerShares, sellerShares, floatShares int64) *s2cWorld {
	t.Helper()
	pool := newTestDB(t)
	ctx := context.Background()
	svc := NewService(pool)
	sym := SeasonSymbolRequest{
		Symbol: "600519", ShardID: 0, PrevCloseCents: 1000,
		IssuedShares: floatShares, FloatShares: floatShares,
	}
	mkt, err := svc.CreateSeason(ctx, CreateSeasonRequest{
		Name: "S2c test", SeasonNo: 1, StartDate: "2026-12-24", EndDate: "2026-12-24",
		TradingDays: []string{"2026-12-24"}, Rules: rules, Symbols: []SeasonSymbolRequest{sym},
	})
	if err != nil {
		t.Fatalf("CreateSeason: %v", err)
	}
	if _, err := svc.OpenMarket(ctx, mkt.ID, "continuous", 1, "open"); err != nil {
		t.Fatalf("OpenMarket: %v", err)
	}
	buyerU := insertTestUser(t, ctx, svc, "s2c-buyer@example.com")
	sellerU := insertTestUser(t, ctx, svc, "s2c-seller@example.com")
	buyer, _, err := svc.JoinSeason(ctx, mkt.ID, buyerU, "join-b")
	if err != nil {
		t.Fatal(err)
	}
	seller, _, err := svc.JoinSeason(ctx, mkt.ID, sellerU, "join-s")
	if err != nil {
		t.Fatal(err)
	}
	if buyerShares > 0 {
		if _, err := svc.IssueInitialShares(ctx, IssueInitialSharesRequest{
			MarketID: mkt.ID, AccountID: buyer.AccountID, Symbol: "600519", Qty: buyerShares,
			BuyDate: "2026-12-24", SellableDate: "2026-12-24",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if sellerShares > 0 {
		if _, err := svc.IssueInitialShares(ctx, IssueInitialSharesRequest{
			MarketID: mkt.ID, AccountID: seller.AccountID, Symbol: "600519", Qty: sellerShares,
			BuyDate: "2026-12-24", SellableDate: "2026-12-24",
		}); err != nil {
			t.Fatal(err)
		}
	}
	host := startHost(t, svc, mkt.ID, "leader-s2c", 5)
	settler := NewSettler(pool)
	drainPipeline(t, ctx, host, settler)
	return &s2cWorld{
		svc: svc, marketID: mkt.ID, symbol: "600519", host: host, settler: settler,
		buyerID: buyer.AccountID, sellerID: seller.AccountID, buyerU: buyerU, sellerU: sellerU,
	}
}

func (w *s2cWorld) drain(t *testing.T) {
	t.Helper()
	drainPipeline(t, context.Background(), w.host, w.settler)
}

func (w *s2cWorld) submit(t *testing.T, account, client string, side domain.Side, price, qty int64, typ domain.OrderType, tif domain.TIF) OrderView {
	t.Helper()
	v, err := w.svc.SubmitOrder(context.Background(), SubmitOrderRequest{
		MarketID: w.marketID, AccountID: account, ClientOrderID: client, Symbol: w.symbol,
		Side: side, OrderType: typ, TIF: tif, PriceCents: price, Qty: qty,
	})
	if err != nil {
		t.Fatalf("submit %s: %v", client, err)
	}
	return v
}

func assertRiskRejected(t *testing.T, w *s2cWorld, v OrderView, rule string) {
	t.Helper()
	ctx := context.Background()
	if v.Status != domain.StatusRejected || v.RejectCode != domain.RejectRiskLimit {
		t.Fatalf("order = %+v want REJECT_RISK_LIMIT", v)
	}
	var payloadRaw []byte
	if err := w.svc.Pool.QueryRow(ctx, `
		SELECT payload FROM market.order_events WHERE order_id=$1 AND event_type='RISK_REJECT'`,
		uuidParam(v.ID)).Scan(&payloadRaw); err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(payloadRaw, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["reject_code"] != string(domain.RejectRiskLimit) {
		t.Fatalf("RISK_REJECT payload = %s", payloadRaw)
	}
	detail, _ := payload["detail"].(map[string]any)
	if detail["rule"] != rule {
		t.Fatalf("reject detail rule = %v want %s (payload=%s)", detail["rule"], rule, payloadRaw)
	}
	var alertCount int
	if err := w.svc.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.surveillance_alerts
		WHERE market_id=$1 AND account_id=$2 AND alert_type='RISK_LIMIT_REJECT'
		  AND action_taken='reject' AND detail->>'rule'=$3 AND detail->>'order_id'=$4`,
		uuidParam(w.marketID), uuidParam(v.AccountID), rule, v.ID).Scan(&alertCount); err != nil {
		t.Fatal(err)
	}
	if alertCount != 1 {
		t.Fatalf("RISK_LIMIT_REJECT alert count = %d want 1", alertCount)
	}
}

func TestRiskLimitsRejectWithoutLedgerMutation(t *testing.T) {
	ctx := context.Background()
	rules := map[string]any{"risk_limits": map[string]any{
		"default": map[string]any{
			"max_order_value_cents": 400_000, "max_position_ratio_bps": 100, "max_participation_bps": 5000,
		},
		"by_risk_tier": map[string]any{
			"standard": map[string]any{"max_order_qty": 300},
		},
	}}
	w := newS2CWorld(t, rules, 9_800, 0, 1_000_000)
	buyerCash := participantCashLedgerID(w.marketID, w.buyerID)
	beforeCash := balanceOf(t, ctx, w.svc, buyerCash, "available")
	var beforeLedger, beforeReservations int
	_ = w.svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.ledger_tx`).Scan(&beforeLedger)
	_ = w.svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.reservations`).Scan(&beforeReservations)

	// 1) Order value: 500 @ 1000 = 500,000 > 400,000.
	v := w.submit(t, w.buyerID, "value-reject", domain.SideBuy, 1000, 500, domain.OrderTypeLimit, domain.TIFDay)
	assertRiskRejected(t, w, v, "max_order_value")
	// 2) Order qty: 400 @ 900 = 360,000 <= 400,000, but 400 > 300.
	v = w.submit(t, w.buyerID, "qty-reject", domain.SideBuy, 900, 400, domain.OrderTypeLimit, domain.TIFDay)
	assertRiskRejected(t, w, v, "max_order_qty")
	// 3) Position ratio: 9,800 + 300 = 10,100 > 1% of 1,000,000 = 10,000.
	v = w.submit(t, w.buyerID, "position-reject", domain.SideBuy, 1000, 300, domain.OrderTypeLimit, domain.TIFDay)
	assertRiskRejected(t, w, v, "max_position_ratio")

	var afterLedger, afterReservations int
	_ = w.svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.ledger_tx`).Scan(&afterLedger)
	_ = w.svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.reservations`).Scan(&afterReservations)
	if afterLedger != beforeLedger || afterReservations != beforeReservations {
		t.Fatalf("risk rejects mutated ledger/reservations: ledger %d->%d reservations %d->%d",
			beforeLedger, afterLedger, beforeReservations, afterReservations)
	}
	if got := balanceOf(t, ctx, w.svc, buyerCash, "available"); got != beforeCash {
		t.Fatalf("cash changed after risk rejects: %d -> %d", beforeCash, got)
	}
	if got := balanceOf(t, ctx, w.svc, buyerCash, "frozen"); got != 0 {
		t.Fatalf("frozen cash after risk rejects = %d", got)
	}
	// 4) Valid order within all limits is accepted normally.
	ok := w.submit(t, w.buyerID, "within-limits", domain.SideBuy, 1000, 100, domain.OrderTypeLimit, domain.TIFDay)
	if ok.Status != domain.StatusQueued {
		t.Fatalf("within-limits order = %+v", ok)
	}
	assertReconciles(t, ctx, w.svc, w.marketID)

	// Participation hard limit: once today's ratio exceeds the cap, new orders
	// on that symbol are rejected (both sides).
	rulesPart := map[string]any{"risk_limits": map[string]any{
		"default": map[string]any{"max_participation_bps": 3000},
	}}
	w2 := newS2CWorld(t, rulesPart, 0, 5000, 1_000_000)
	sell := w2.submit(t, w2.sellerID, "part-sell", domain.SideSell, 1000, 300, domain.OrderTypeLimit, domain.TIFDay)
	buy := w2.submit(t, w2.buyerID, "part-buy", domain.SideBuy, 1000, 300, domain.OrderTypeLimit, domain.TIFDay)
	if sell.Status != domain.StatusQueued || buy.Status != domain.StatusQueued {
		t.Fatalf("participation setup orders = %+v / %+v", sell, buy)
	}
	w2.drain(t)
	over := w2.submit(t, w2.buyerID, "part-over", domain.SideBuy, 1000, 100, domain.OrderTypeLimit, domain.TIFDay)
	assertRiskRejected(t, w2, over, "max_participation")
	sellerOver := w2.submit(t, w2.sellerID, "part-seller-over", domain.SideSell, 1000, 100, domain.OrderTypeLimit, domain.TIFDay)
	assertRiskRejected(t, w2, sellerOver, "max_participation")
	assertReconciles(t, ctx, w2.svc, w2.marketID)

	// AI config tightens the market-wide limits (stricter wins).
	pool := newTestDB(t)
	svc := NewService(pool)
	mkt, err := svc.CreateSeason(ctx, CreateSeasonRequest{
		Name: "AI risk", SeasonNo: 1, StartDate: "2026-12-24", EndDate: "2026-12-24",
		TradingDays: []string{"2026-12-24"},
		Rules: map[string]any{"risk_limits": map[string]any{
			"default": map[string]any{"max_order_value_cents": 10_000_000, "max_order_qty": 5000},
		}},
		Symbols: []SeasonSymbolRequest{{Symbol: "600519", ShardID: 0, PrevCloseCents: 1000, IssuedShares: 1_000_000, FloatShares: 1_000_000}},
	})
	if err != nil {
		t.Fatal(err)
	}
	aiCfg, _ := ai.DefaultConfig("retail", "steady")
	aiCfg.MaxOrderValueCents = 100_000
	if _, err := svc.PutAIPopulation(ctx, mkt.ID, 0, []AIPopulationTarget{
		{Identity: "retail", Style: "steady", Count: 1, Config: &aiCfg},
	}, "ai risk", 1, "put-ai-risk"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenMarket(ctx, mkt.ID, "continuous", 1, "open-ai-risk"); err != nil {
		t.Fatal(err)
	}
	parts, err := svc.ListAIParticipants(ctx, mkt.ID)
	if err != nil || len(parts) != 1 {
		t.Fatalf("ai participants = %+v err=%v", parts, err)
	}
	aiOrder, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: mkt.ID, AccountID: parts[0].AccountID, ClientOrderID: "ai-over-config",
		Symbol: "600519", Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 200, Origin: "ai",
	})
	if err != nil {
		t.Fatal(err)
	}
	if aiOrder.Status != domain.StatusRejected || aiOrder.RejectCode != domain.RejectRiskLimit {
		t.Fatalf("AI over-config order = %+v", aiOrder)
	}
	var rule string
	if err := pool.QueryRow(ctx, `
		SELECT detail->>'rule' FROM market.surveillance_alerts
		WHERE market_id=$1 AND account_id=$2 AND alert_type='RISK_LIMIT_REJECT' ORDER BY id DESC LIMIT 1`,
		uuidParam(mkt.ID), uuidParam(parts[0].AccountID)).Scan(&rule); err != nil || rule != "max_order_value" {
		t.Fatalf("AI reject alert rule = %q err=%v", rule, err)
	}
}

func TestSurveillanceAlertsFromRulesAndDedupe(t *testing.T) {
	ctx := context.Background()
	rules := map[string]any{"surveillance": map[string]any{
		"cancel_rate_warn_bps": 7500, "cancel_rate_min_orders": 3, "self_trade_warn": 1,
		"max_order_value_warn_cents": 50_000, "position_limit_warn_bps": 500,
		"participation_limit_warn_bps": 3000, "order_count_warn": 3, "pause_on_breach": false,
	}}
	// Float 100,000 -> position_limit_warn_bps 500 = 5,000 shares.
	w := newS2CWorld(t, rules, 6_000, 2_000, 100_000)
	var ids []string
	for i := 0; i < 4; i++ {
		o := w.submit(t, w.buyerID, "buy-"+string(rune('a'+i)), domain.SideBuy, 900, 100, domain.OrderTypeLimit, domain.TIFDay)
		if o.Status != domain.StatusQueued {
			t.Fatalf("buy setup order = %+v", o)
		}
		ids = append(ids, o.ID)
	}
	w.drain(t)
	for i, id := range ids {
		if _, err := w.svc.RequestCancel(ctx, w.marketID, w.buyerID, id); err != nil {
			t.Fatalf("cancel %d: %v", i, err)
		}
	}
	// Seller self-trade attempt.
	sell := w.submit(t, w.sellerID, "self-sell", domain.SideSell, 1000, 100, domain.OrderTypeLimit, domain.TIFDay)
	if sell.Status != domain.StatusQueued {
		t.Fatalf("self sell = %+v", sell)
	}
	w.drain(t)
	selfBuy := w.submit(t, w.sellerID, "self-buy", domain.SideBuy, 1000, 100, domain.OrderTypeLimit, domain.TIFIOC)
	if selfBuy.Status != domain.StatusQueued {
		t.Fatalf("self buy = %+v", selfBuy)
	}
	w.drain(t)
	// Real trade between seller and buyer (participation + prices).
	s := w.submit(t, w.sellerID, "trade-sell", domain.SideSell, 1000, 1000, domain.OrderTypeLimit, domain.TIFDay)
	b := w.submit(t, w.buyerID, "trade-buy", domain.SideBuy, 1000, 1000, domain.OrderTypeLimit, domain.TIFDay)
	if s.Status != domain.StatusQueued || b.Status != domain.StatusQueued {
		t.Fatalf("trade setup = %+v / %+v", s, b)
	}
	w.drain(t)
	assertReconciles(t, ctx, w.svc, w.marketID)

	surv := NewSurveillance(w.svc.Pool)
	report, err := surv.Run(ctx, w.marketID, "", nil)
	if err != nil {
		t.Fatalf("surveillance run: %v", err)
	}
	var buyerRow, sellerRow *SurveillanceRow
	for i := range report.Rows {
		switch report.Rows[i].AccountID {
		case w.buyerID:
			buyerRow = &report.Rows[i]
		case w.sellerID:
			sellerRow = &report.Rows[i]
		}
	}
	if buyerRow == nil || sellerRow == nil {
		t.Fatalf("missing rows: %+v", report.Rows)
	}
	for _, alert := range []string{"CANCEL_RATE", "MAX_ORDER_VALUE", "POSITION_LIMIT", "PARTICIPATION_LIMIT", "ORDER_RATE"} {
		if !containsString(buyerRow.Alerts, alert) {
			t.Fatalf("buyer alerts %v missing %s (row=%+v)", buyerRow.Alerts, alert, buyerRow)
		}
	}
	if !containsString(sellerRow.Alerts, "SELF_TRADE_ATTEMPT") || !containsString(sellerRow.Alerts, "PARTICIPATION_LIMIT") {
		t.Fatalf("seller alerts = %v", sellerRow.Alerts)
	}
	if buyerRow.MaxSymbolPositionRatio <= 0.05 {
		t.Fatalf("buyer max_symbol_position_ratio = %v want >0.05", buyerRow.MaxSymbolPositionRatio)
	}
	// Persisted daily row exposes the new column via the read model.
	q, err := w.svc.QuerySurveillance(ctx, w.marketID, "2026-12-24", w.buyerID, "", 10)
	if err != nil || len(q.Items) != 1 {
		t.Fatalf("query surveillance = %+v err=%v", q, err)
	}
	if q.Items[0].MaxSymbolPositionRatio == "" || q.Items[0].MaxSymbolPositionRatio == "0.0000" {
		t.Fatalf("read model max_symbol_position_ratio = %q", q.Items[0].MaxSymbolPositionRatio)
	}
	var alertRows int
	if err := w.svc.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.surveillance_alerts WHERE market_id=$1 AND action_taken='warn'`,
		uuidParam(w.marketID)).Scan(&alertRows); err != nil {
		t.Fatal(err)
	}
	if alertRows < 6 {
		t.Fatalf("alert rows = %d want >=6", alertRows)
	}
	// Rerun: daily rows upsert and alerts are not duplicated.
	if _, err := surv.Run(ctx, w.marketID, "", nil); err != nil {
		t.Fatalf("surveillance rerun: %v", err)
	}
	var alertRows2 int
	_ = w.svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.surveillance_alerts WHERE market_id=$1`,
		uuidParam(w.marketID)).Scan(&alertRows2)
	if alertRows2 != alertRows {
		t.Fatalf("surveillance rerun duplicated alerts: %d -> %d", alertRows, alertRows2)
	}
	assertReconciles(t, ctx, w.svc, w.marketID)
}

func TestSurveillanceAutoPauseAndResume(t *testing.T) {
	ctx := context.Background()
	rules := map[string]any{"surveillance": map[string]any{
		"order_count_warn": 1, "pause_on_breach": true,
	}}
	w := newS2CWorld(t, rules, 0, 1000, 1_000_000)
	buyerCash := participantCashLedgerID(w.marketID, w.buyerID)
	initialCash := balanceOf(t, ctx, w.svc, buyerCash, "available")
	var orderIDs []string
	for i := 0; i < 2; i++ {
		o := w.submit(t, w.buyerID, "auto-pause-buy-"+string(rune('a'+i)), domain.SideBuy, 900, 100, domain.OrderTypeLimit, domain.TIFDay)
		if o.Status != domain.StatusQueued {
			t.Fatalf("setup order = %+v", o)
		}
		orderIDs = append(orderIDs, o.ID)
	}
	w.drain(t)
	surv := NewSurveillance(w.svc.Pool)
	report, err := surv.Run(ctx, w.marketID, "", nil)
	if err != nil {
		t.Fatalf("surveillance auto pause: %v", err)
	}
	if report.AlertCount == 0 {
		t.Fatalf("expected alerts in report: %+v", report)
	}
	var accountStatus string
	if err := w.svc.Pool.QueryRow(ctx, `SELECT status FROM market.accounts WHERE id=$1`,
		uuidParam(w.buyerID)).Scan(&accountStatus); err != nil {
		t.Fatal(err)
	}
	if accountStatus != "frozen" {
		t.Fatalf("account status after auto pause = %s", accountStatus)
	}
	var pauseAudit int
	if err := w.svc.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.admin_audit
		WHERE market_id=$1 AND action='ACCOUNT_PAUSED' AND target_id=$2 AND payload->>'auto' = 'true'`,
		uuidParam(w.marketID), w.buyerID).Scan(&pauseAudit); err != nil {
		t.Fatal(err)
	}
	if pauseAudit != 1 {
		t.Fatalf("auto pause audit = %d", pauseAudit)
	}
	var pauseAlerts int
	_ = w.svc.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.surveillance_alerts
		WHERE market_id=$1 AND account_id=$2 AND action_taken='pause'`,
		uuidParam(w.marketID), uuidParam(w.buyerID)).Scan(&pauseAlerts)
	if pauseAlerts == 0 {
		t.Fatalf("expected action_taken=pause alerts")
	}
	// Engine + settler cancel the resting orders and release reservations.
	w.drain(t)
	for _, id := range orderIDs {
		o, err := w.svc.GetOrder(ctx, id)
		if err != nil || o.Status != domain.StatusCancelled {
			t.Fatalf("order %s after pause cancel = %+v err=%v", id, o, err)
		}
	}
	if got := balanceOf(t, ctx, w.svc, buyerCash, "available"); got != initialCash {
		t.Fatalf("cash after auto pause cancel = %d want %d", got, initialCash)
	}
	if got := balanceOf(t, ctx, w.svc, buyerCash, "frozen"); got != 0 {
		t.Fatalf("frozen cash after auto pause cancel = %d", got)
	}
	// Frozen account cannot place new orders.
	rejected := w.submit(t, w.buyerID, "frozen-order", domain.SideBuy, 1000, 100, domain.OrderTypeLimit, domain.TIFDay)
	if rejected.Status != domain.StatusRejected || rejected.RejectCode != domain.RejectInvalidState {
		t.Fatalf("frozen order = %+v", rejected)
	}
	// Resume via admin service -> can trade again.
	resumed, err := w.svc.ResumeAccount(ctx, w.marketID, w.buyerID, 1, "resume-1")
	if err != nil || resumed.Status != "active" || resumed.Replayed {
		t.Fatalf("resume = %+v err=%v", resumed, err)
	}
	resumed2, err := w.svc.ResumeAccount(ctx, w.marketID, w.buyerID, 1, "resume-2")
	if err != nil || !resumed2.Replayed {
		t.Fatalf("resume replay = %+v err=%v", resumed2, err)
	}
	accepted := w.submit(t, w.buyerID, "after-resume-order", domain.SideBuy, 1000, 100, domain.OrderTypeLimit, domain.TIFDay)
	if accepted.Status != domain.StatusQueued {
		t.Fatalf("order after resume = %+v", accepted)
	}
	assertReconciles(t, ctx, w.svc, w.marketID)
}

func TestManualPauseResumeAIAccountAndRetiredGuard(t *testing.T) {
	ctx := context.Background()
	makerCfg, _ := ai.DefaultConfig("market_maker", "steady")
	world := newAITestWorld(t, []string{"2026-12-24"},
		[]AIPopulationTarget{{Identity: "market_maker", Style: "steady", Count: 1, Config: &makerCfg}}, "continuous")
	runner := NewAIRunner(world.svc.Pool)
	if res, err := runner.RunMarket(ctx, world.marketID); err != nil || res.Placed != 2 {
		t.Fatalf("AI quote placement = %+v err=%v", res, err)
	}
	world.drain(t)
	parts, _ := world.svc.ListAIParticipants(ctx, world.marketID)
	if len(parts) != 1 {
		t.Fatalf("AI participants = %d", len(parts))
	}
	accountID := parts[0].AccountID
	paused, err := world.svc.PauseAccount(ctx, world.marketID, accountID, 1, "pause-ai", "manual test")
	if err != nil || paused.Status != "frozen" || paused.CancelledOrders != 2 {
		t.Fatalf("pause AI = %+v err=%v", paused, err)
	}
	var aiStatus, accStatus string
	_ = world.svc.Pool.QueryRow(ctx, `
		SELECT ap.status, a.status FROM market.ai_participants ap
		JOIN market.accounts a ON a.id=ap.account_id WHERE ap.account_id=$1`,
		uuidParam(accountID)).Scan(&aiStatus, &accStatus)
	if aiStatus != "paused" || accStatus != "frozen" {
		t.Fatalf("AI pause status ai=%s account=%s", aiStatus, accStatus)
	}
	// Pause again is idempotent.
	paused2, err := world.svc.PauseAccount(ctx, world.marketID, accountID, 1, "pause-ai-2", "")
	if err != nil || !paused2.Replayed {
		t.Fatalf("pause replay = %+v err=%v", paused2, err)
	}
	// Runner skips paused AI (active AIs query joins active accounts).
	skipped, err := runner.RunMarket(ctx, world.marketID)
	if err != nil || skipped.AIs != 0 {
		t.Fatalf("runner after pause = %+v err=%v", skipped, err)
	}
	world.drain(t)
	resumed, err := world.svc.ResumeAccount(ctx, world.marketID, accountID, 1, "resume-ai")
	if err != nil || resumed.Status != "active" || resumed.Replayed {
		t.Fatalf("resume AI = %+v err=%v", resumed, err)
	}
	_ = world.svc.Pool.QueryRow(ctx, `
		SELECT ap.status, a.status FROM market.ai_participants ap
		JOIN market.accounts a ON a.id=ap.account_id WHERE ap.account_id=$1`,
		uuidParam(accountID)).Scan(&aiStatus, &accStatus)
	if aiStatus != "active" || accStatus != "active" {
		t.Fatalf("AI resume status ai=%s account=%s", aiStatus, accStatus)
	}
	if res, err := runner.RunMarket(ctx, world.marketID); err != nil || res.Placed != 2 {
		t.Fatalf("runner after resume = %+v err=%v", res, err)
	}
	world.drain(t)
	assertReconciles(t, ctx, world.svc, world.marketID)

	// Retired accounts cannot be paused or resumed.
	if _, err := world.svc.Pool.Exec(ctx, `
		UPDATE market.ai_participants SET status='retired', retired_at=now() WHERE account_id=$1`,
		uuidParam(accountID)); err != nil {
		t.Fatal(err)
	}
	if _, err := world.svc.Pool.Exec(ctx, `
		UPDATE market.accounts SET status='retired', retired_at=now() WHERE id=$1`,
		uuidParam(accountID)); err != nil {
		t.Fatal(err)
	}
	if _, err := world.svc.PauseAccount(ctx, world.marketID, accountID, 1, "pause-retired", ""); !errors.Is(err, ErrMarketState) {
		t.Fatalf("pause retired err = %v", err)
	}
	if _, err := world.svc.ResumeAccount(ctx, world.marketID, accountID, 1, "resume-retired"); !errors.Is(err, ErrMarketState) {
		t.Fatalf("resume retired err = %v", err)
	}
}
