package marketpg

import (
	"context"
	"encoding/json"
	"testing"

	"quantsage/market/internal/domain"
	"quantsage/market/internal/engine"
)

func TestReconcilerBreakAutoPausesMarketAndResumeAfterRebuild(t *testing.T) {
	ctx := context.Background()
	w := newTestWorld(t, engine.PhasePreOpen, "2026-12-24")
	svc := w.svc
	mustSetPhase(t, ctx, svc, w.marketID, engine.PhaseContinuous)
	host := startHost(t, svc, w.marketID, "engine-d9", 100)
	if _, err := host.ProcessAll(ctx, 0); err != nil {
		t.Fatalf("process phase command: %v", err)
	}
	var statusBefore, phaseBefore string
	var seqBefore int64
	if err := svc.Pool.QueryRow(ctx, `
		SELECT status, phase, phase_seq FROM market.markets WHERE id=$1`,
		uuidParam(w.marketID)).Scan(&statusBefore, &phaseBefore, &seqBefore); err != nil {
		t.Fatal(err)
	}
	if statusBefore != "trading" || phaseBefore != "continuous" {
		t.Fatalf("setup market = %s/%s, want trading/continuous", statusBefore, phaseBefore)
	}

	// Inject a projection inconsistency (I10): balances differ from ledger entries.
	buyerCash := participantCashLedgerID(w.marketID, w.buyerID)
	if _, err := svc.Pool.Exec(ctx, `
		UPDATE market.balances SET amount = amount + 12345
		WHERE ledger_account_id=$1 AND bucket='available'`, uuidParam(buyerCash)); err != nil {
		t.Fatal(err)
	}
	res, err := NewReconciler(svc.Pool).Run(ctx, w.marketID, "", "on_demand", "test-d9")
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if res.Passed || len(res.Breaks) == 0 {
		t.Fatalf("reconcile should report breaks: %+v", res)
	}

	// The live market is paused (lunch_break), phase_seq increments and a
	// SESSION_PHASE(lunch_break) command is enqueued.
	var statusAfter, phaseAfter, dayPhase string
	var seqAfter int64
	if err := svc.Pool.QueryRow(ctx, `
		SELECT status, phase, phase_seq FROM market.markets WHERE id=$1`,
		uuidParam(w.marketID)).Scan(&statusAfter, &phaseAfter, &seqAfter); err != nil {
		t.Fatal(err)
	}
	if statusAfter != "trading" || phaseAfter != "lunch_break" || seqAfter != seqBefore+1 {
		t.Fatalf("market after break = status %s phase %s seq %d, want trading/lunch_break/%d", statusAfter, phaseAfter, seqAfter, seqBefore+1)
	}
	if err := svc.Pool.QueryRow(ctx, `
		SELECT phase FROM market.trading_days WHERE market_id=$1 AND trade_date='2026-12-24'`,
		uuidParam(w.marketID)).Scan(&dayPhase); err != nil {
		t.Fatal(err)
	}
	if dayPhase != "lunch_break" {
		t.Fatalf("trading_days.phase = %q want lunch_break", dayPhase)
	}
	var pendingPhaseCmds int
	if err := svc.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.engine_commands
		WHERE market_id=$1 AND command_type='SESSION_PHASE' AND status='pending'`,
		uuidParam(w.marketID)).Scan(&pendingPhaseCmds); err != nil {
		t.Fatal(err)
	}
	if pendingPhaseCmds == 0 {
		t.Fatalf("no pending SESSION_PHASE command enqueued for auto-pause")
	}

	// System audit row: actor NULL, request_id reconcile:<run_id>, payload fields.
	var actorNull bool
	var requestID string
	var payloadRaw []byte
	if err := svc.Pool.QueryRow(ctx, `
		SELECT actor_user_id IS NULL, request_id, payload
		FROM market.admin_audit
		WHERE market_id=$1 AND action='MARKET_PAUSED'
		ORDER BY id DESC LIMIT 1`, uuidParam(w.marketID)).Scan(&actorNull, &requestID, &payloadRaw); err != nil {
		t.Fatal(err)
	}
	if !actorNull || requestID != "reconcile:"+res.RunID {
		t.Fatalf("auto-pause audit actorNull=%v request_id=%q want true / reconcile:%s", actorNull, requestID, res.RunID)
	}
	var payload map[string]any
	if err := json.Unmarshal(payloadRaw, &payload); err != nil {
		t.Fatalf("audit payload: %v (%s)", err, payloadRaw)
	}
	if payload["previous_phase"] != "continuous" || payload["source"] != "reconciler" ||
		payload["run_id"] != res.RunID || payload["scope"] != "on_demand" ||
		payload["triggered_by"] != "test-d9" || payload["breaks"] != float64(len(res.Breaks)) {
		t.Fatalf("auto-pause audit payload = %s", payloadRaw)
	}

	// New orders are rejected while paused.
	order, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "d9-paused-order",
		Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	})
	if err != nil {
		t.Fatalf("submit while paused: %v", err)
	}
	if order.Status != domain.StatusRejected || order.RejectCode != domain.RejectInvalidState {
		t.Fatalf("order while paused = %+v, want rejected/%s", order, domain.RejectInvalidState)
	}

	// A second failing reconcile on the already-paused market does not duplicate
	// the pause audit.
	res2, err := NewReconciler(svc.Pool).Run(ctx, w.marketID, "", "on_demand", "test-d9-again")
	if err != nil {
		t.Fatalf("second reconcile: %v", err)
	}
	if res2.Passed {
		t.Fatalf("second reconcile unexpectedly passed")
	}
	var pauseAudits int
	if err := svc.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.admin_audit WHERE market_id=$1 AND action='MARKET_PAUSED'`,
		uuidParam(w.marketID)).Scan(&pauseAudits); err != nil {
		t.Fatal(err)
	}
	if pauseAudits != 1 {
		t.Fatalf("MARKET_PAUSED audits after repeat failing reconcile = %d want 1", pauseAudits)
	}

	// Rebuild projections, then the admin resumes trading; the earlier phase is
	// restored from the pause audit payload and new orders are accepted again.
	rebuild, err := svc.RebuildProjections(ctx, w.marketID, ptrInt64(42), "fix projections")
	if err != nil {
		t.Fatalf("RebuildProjections: %v", err)
	}
	if rebuild.BalancesUpdated < 1 {
		t.Fatalf("rebuild balances updated = %d want >=1", rebuild.BalancesUpdated)
	}
	if _, err := svc.ResumeMarket(ctx, w.marketID, 42, "resume-d9"); err != nil {
		t.Fatalf("ResumeMarket: %v", err)
	}
	var phaseResumed string
	if err := svc.Pool.QueryRow(ctx, `SELECT phase FROM market.markets WHERE id=$1`, uuidParam(w.marketID)).Scan(&phaseResumed); err != nil {
		t.Fatal(err)
	}
	if phaseResumed != "continuous" {
		t.Fatalf("phase after resume = %q want continuous", phaseResumed)
	}
	okOrder, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "d9-after-resume",
		Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	})
	if err != nil {
		t.Fatalf("submit after resume: %v", err)
	}
	if okOrder.Status != domain.StatusQueued {
		t.Fatalf("order after resume = %+v, want queued", okOrder)
	}

	// A clean reconcile passes and does not write another pause audit.
	assertReconciles(t, ctx, svc, w.marketID)
	if err := svc.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.admin_audit WHERE market_id=$1 AND action='MARKET_PAUSED'`,
		uuidParam(w.marketID)).Scan(&pauseAudits); err != nil {
		t.Fatal(err)
	}
	if pauseAudits != 1 {
		t.Fatalf("MARKET_PAUSED audits after clean reconcile = %d want 1", pauseAudits)
	}
}

func TestReconcilerLiveInFlightSettlementIsNotBreak(t *testing.T) {
	ctx := context.Background()
	w := newTestWorld(t, engine.PhasePreOpen, "2026-12-24")
	svc := w.svc
	mustSetPhase(t, ctx, svc, w.marketID, engine.PhaseContinuous)
	host := startHost(t, svc, w.marketID, "engine-inflight", 100)
	if _, err := host.ProcessAll(ctx, 0); err != nil {
		t.Fatalf("process phase command: %v", err)
	}
	if _, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "inflight-buy",
		Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	}); err != nil {
		t.Fatalf("submit buy: %v", err)
	}
	if _, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.sellerID, ClientOrderID: "inflight-sell",
		Symbol: w.symbol, Side: domain.SideSell, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	}); err != nil {
		t.Fatalf("submit sell: %v", err)
	}
	if _, err := host.ProcessAll(ctx, 0); err != nil {
		t.Fatalf("process orders: %v", err)
	}
	var pending int
	if err := svc.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.settlement_tasks WHERE market_id=$1 AND status='pending' AND task_type='SETTLE_TRADE'`,
		uuidParam(w.marketID)).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending == 0 {
		t.Fatal("expected a pending SETTLE_TRADE task before settlement")
	}
	// An on_demand reconcile while settlement is still in flight must not
	// report I7 breaks and must not auto-pause the live market.
	res, err := NewReconciler(svc.Pool).Run(ctx, w.marketID, "", "on_demand", "test-inflight")
	if err != nil {
		t.Fatalf("in-flight reconcile: %v", err)
	}
	if !res.Passed || len(res.Breaks) != 0 {
		t.Fatalf("in-flight reconcile reported breaks: %+v", res)
	}
	var phase string
	if err := svc.Pool.QueryRow(ctx, `SELECT phase FROM market.markets WHERE id=$1`, uuidParam(w.marketID)).Scan(&phase); err != nil {
		t.Fatal(err)
	}
	if phase != "continuous" {
		t.Fatalf("market phase = %q, want continuous (must not auto-pause on in-flight settlement)", phase)
	}
	var audits int
	if err := svc.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.admin_audit WHERE market_id=$1 AND action='MARKET_PAUSED'`,
		uuidParam(w.marketID)).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 0 {
		t.Fatalf("MARKET_PAUSED audits = %d want 0", audits)
	}
	// After the async settler drains, the market still reconciles cleanly.
	if _, err := NewSettler(svc.Pool).ProcessAll(ctx); err != nil {
		t.Fatalf("settle: %v", err)
	}
	assertReconciles(t, ctx, svc, w.marketID)
}
