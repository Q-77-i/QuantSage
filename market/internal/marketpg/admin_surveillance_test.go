package marketpg

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"quantsage/market/internal/domain"
	"quantsage/market/internal/engine"
)

func TestAdjustmentRequestIdempotencyAuditAndRebuild(t *testing.T) {
	ctx := context.Background()
	w := newTestWorld(t, engine.PhasePreOpen, "2026-12-24")
	svc := w.svc
	assertReconciles(t, ctx, svc, w.marketID)

	buyerCash := participantCashLedgerID(w.marketID, w.buyerID)
	contraCash := cashIssuerLedgerID(w.marketID)
	req := AdjustmentRequest{
		MarketID: w.marketID, TargetAccountID: w.buyerID, AssetType: "CNY",
		DeltaCents: 1000, Reason: "test correction", ActorUserID: 77,
		IdempotencyKey: "adj-key-1", RelatedRefType: "incident", RelatedRefID: "inc-1",
	}
	out, err := svc.ApplyAdjustment(ctx, req)
	if err != nil {
		t.Fatalf("ApplyAdjustment: %v", err)
	}
	if out.Status != "applied" || out.Replayed || out.TargetBefore["available"] != 100_000_000 ||
		out.TargetAfter["available"] != 100_001_000 || out.ContraBefore["available"] != -200_000_000 ||
		out.ContraAfter["available"] != -200_001_000 || out.ExecutedTxID == "" {
		t.Fatalf("adjustment outcome = %+v", out)
	}
	if got := balanceOf(t, ctx, svc, buyerCash, "available"); got != 100_001_000 {
		t.Fatalf("buyer cash = %d", got)
	}
	if got := balanceOf(t, ctx, svc, contraCash, "available"); got != -200_001_000 {
		t.Fatalf("issuer cash = %d", got)
	}
	// Verify append-only request, ledger tx, entries and audit.
	var status, txID, txType, txReq, reason string
	var beforeRaw, afterRaw []byte
	if err := svc.Pool.QueryRow(ctx, `
		SELECT status, executed_tx_id::text, before_balance, after_balance, reason
		FROM market.adjustment_requests WHERE id=$1`, uuidParam(out.RequestID)).Scan(&status, &txID, &beforeRaw, &afterRaw, &reason); err != nil {
		t.Fatal(err)
	}
	if status != "applied" || txID != out.ExecutedTxID || reason != "test correction" {
		t.Fatalf("adjustment row = %s %s %s", status, txID, reason)
	}
	var beforeMap map[string]map[string]int64
	if err := json.Unmarshal(beforeRaw, &beforeMap); err != nil || beforeMap["target"]["available"] != 100_000_000 {
		t.Fatalf("before_balance = %s err=%v", string(beforeRaw), err)
	}
	if err := svc.Pool.QueryRow(ctx, `
		SELECT tx_type, adjustment_request_id::text FROM market.ledger_tx WHERE id=$1`,
		uuidParam(out.ExecutedTxID)).Scan(&txType, &txReq); err != nil {
		t.Fatal(err)
	}
	if txType != "adjustment" || txReq != out.RequestID {
		t.Fatalf("adjustment ledger tx = %s %s", txType, txReq)
	}
	var entryCount int
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.ledger_entries WHERE tx_id=$1`,
		uuidParam(out.ExecutedTxID)).Scan(&entryCount); err != nil {
		t.Fatal(err)
	}
	if entryCount != 2 {
		t.Fatalf("adjustment entries = %d want 2", entryCount)
	}
	var auditCount int
	if err := svc.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.admin_audit
		WHERE market_id=$1 AND action='ADJUSTMENT_APPLIED' AND target_type='adjustment_request' AND target_id=$2`,
		uuidParam(w.marketID), out.RequestID).Scan(&auditCount); err != nil {
		t.Fatal(err)
	}
	if auditCount != 1 {
		t.Fatalf("adjustment audit count = %d", auditCount)
	}
	assertReconciles(t, ctx, svc, w.marketID)

	// Same idempotency key + same body replays without applying twice.
	replay, err := svc.ApplyAdjustment(ctx, req)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if !replay.Replayed || replay.RequestID != out.RequestID || replay.ExecutedTxID != out.ExecutedTxID {
		t.Fatalf("replay outcome = %+v", replay)
	}
	if got := balanceOf(t, ctx, svc, buyerCash, "available"); got != 100_001_000 {
		t.Fatalf("buyer cash after replay = %d", got)
	}
	// Same key + different body is a conflict.
	conflictReq := req
	conflictReq.DeltaCents = 500
	if _, err := svc.ApplyAdjustment(ctx, conflictReq); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflict err = %v", err)
	}
	// Overdraw is rejected atomically and does not consume the key or mutate balances.
	overdraw := req
	overdraw.IdempotencyKey = "adj-key-overdraw"
	overdraw.DeltaCents = -1_000_000_000
	if _, err := svc.ApplyAdjustment(ctx, overdraw); !errors.Is(err, ErrConflict) {
		t.Fatalf("overdraw err = %v", err)
	}
	var adjCount int
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.adjustment_requests`).Scan(&adjCount); err != nil {
		t.Fatal(err)
	}
	if adjCount != 1 {
		t.Fatalf("adjustment requests after failed overdraw = %d want 1", adjCount)
	}
	if got := balanceOf(t, ctx, svc, buyerCash, "available"); got != 100_001_000 {
		t.Fatalf("buyer cash after overdraw = %d", got)
	}

	// Stock adjustment: +100 then -100 keeps lots/positions/balances in sync.
	stockReq := AdjustmentRequest{
		MarketID: w.marketID, TargetAccountID: w.buyerID, AssetType: "STOCK", Symbol: w.symbol,
		DeltaCents: 100, Reason: "stock correction", ActorUserID: 77, IdempotencyKey: "adj-stock-1",
	}
	if _, err := svc.ApplyAdjustment(ctx, stockReq); err != nil {
		t.Fatalf("stock +100: %v", err)
	}
	buyerStock := participantStockLedgerID(w.marketID, w.buyerID, w.symbol)
	if got := balanceOf(t, ctx, svc, buyerStock, "available"); got != 100 {
		t.Fatalf("buyer stock after +100 = %d", got)
	}
	assertReconciles(t, ctx, svc, w.marketID)
	stockReq.DeltaCents = -100
	stockReq.IdempotencyKey = "adj-stock-2"
	if _, err := svc.ApplyAdjustment(ctx, stockReq); err != nil {
		t.Fatalf("stock -100: %v", err)
	}
	if got := balanceOf(t, ctx, svc, buyerStock, "available"); got != 0 {
		t.Fatalf("buyer stock after -100 = %d", got)
	}
	assertReconciles(t, ctx, svc, w.marketID)

	// --- Projection rebuild after deliberate projection corruption ---
	// Corrupt buyer cash balance (I10) and seller position (I3).
	if _, err := svc.Pool.Exec(ctx, `
		UPDATE market.balances SET amount = amount + 12345
		WHERE ledger_account_id=$1 AND bucket='available'`, uuidParam(buyerCash)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Pool.Exec(ctx, `
		UPDATE market.positions
		SET total_qty=0, available_qty=0, frozen_qty=0, locked_qty=0, realized_pnl=999
		WHERE account_id=$1 AND symbol=$2`, uuidParam(w.sellerID), w.symbol); err != nil {
		t.Fatal(err)
	}
	reconciler := NewReconciler(svc.Pool)
	bad, err := reconciler.Run(ctx, w.marketID, "", "on_demand", "corrupt-injection")
	if err != nil {
		t.Fatal(err)
	}
	if bad.Passed || len(bad.Breaks) == 0 || bad.Checks["I10"] == 0 || bad.Checks["I3"] == 0 {
		t.Fatalf("reconciler should detect I10 and I3 breaks: %+v", bad)
	}
	var runStatus string
	if err := svc.Pool.QueryRow(ctx, `SELECT status FROM market.reconciliation_runs WHERE id=$1`,
		uuidParam(bad.RunID)).Scan(&runStatus); err != nil {
		t.Fatal(err)
	}
	if runStatus != "failed" {
		t.Fatalf("failed run status = %s", runStatus)
	}
	var entriesBefore, entriesAfter int
	var sumBefore, sumAfter int64
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*), COALESCE(SUM(delta),0) FROM market.ledger_entries`).Scan(&entriesBefore, &sumBefore); err != nil {
		t.Fatal(err)
	}
	rebuild, err := svc.RebuildProjections(ctx, w.marketID, ptrInt64(42), "fix projections")
	if err != nil {
		t.Fatalf("RebuildProjections: %v", err)
	}
	if rebuild.BalancesUpdated < 1 || rebuild.PositionsUpdated < 1 || len(rebuild.Differences) == 0 || rebuild.AuditID == 0 {
		t.Fatalf("rebuild result = %+v", rebuild)
	}
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*), COALESCE(SUM(delta),0) FROM market.ledger_entries`).Scan(&entriesAfter, &sumAfter); err != nil {
		t.Fatal(err)
	}
	if entriesBefore != entriesAfter || sumBefore != sumAfter {
		t.Fatalf("rebuild changed ledger entries: %d/%d -> %d/%d", entriesBefore, sumBefore, entriesAfter, sumAfter)
	}
	var rebuildAudit int
	if err := svc.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.admin_audit WHERE market_id=$1 AND action='PROJECTIONS_REBUILT'`,
		uuidParam(w.marketID)).Scan(&rebuildAudit); err != nil {
		t.Fatal(err)
	}
	if rebuildAudit != 1 {
		t.Fatalf("rebuild audit count = %d", rebuildAudit)
	}
	if got := balanceOf(t, ctx, svc, buyerCash, "available"); got != 100_001_000 {
		t.Fatalf("buyer cash after rebuild = %d", got)
	}
	var sellerTotal, sellerAvail int64
	if err := svc.Pool.QueryRow(ctx, `
		SELECT total_qty, available_qty FROM market.positions
		WHERE account_id=$1 AND symbol=$2`, uuidParam(w.sellerID), w.symbol).Scan(&sellerTotal, &sellerAvail); err != nil {
		t.Fatal(err)
	}
	if sellerTotal != 200 || sellerAvail != 200 {
		t.Fatalf("seller position after rebuild = %d/%d", sellerTotal, sellerAvail)
	}
	assertReconciles(t, ctx, svc, w.marketID)
}

func ptrInt64(v int64) *int64 { return &v }

func TestSurveillanceDailyMetricsAndAlerts(t *testing.T) {
	ctx := context.Background()
	w := newTestWorld(t, engine.PhasePreOpen, "2026-12-24")
	svc := w.svc
	mustSetPhase(t, ctx, svc, w.marketID, engine.PhaseContinuous)
	host := startHost(t, svc, w.marketID, "leader-surv", 100)
	settler := NewSettler(svc.Pool)
	drainPipeline(t, ctx, host, settler)

	// Buyer: 5 orders, 4 cancel requests -> cancel_rate 0.8.
	buyerOrders := make([]OrderView, 0, 5)
	for i := 0; i < 5; i++ {
		o, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
			MarketID: w.marketID, AccountID: w.buyerID,
			ClientOrderID: "surv-buy-" + string(rune('a'+i)),
			Symbol:        w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
			TIF: domain.TIFDay, PriceCents: 910, Qty: 100,
		})
		if err != nil {
			t.Fatalf("buyer submit %d: %v", i, err)
		}
		buyerOrders = append(buyerOrders, o)
	}
	if _, err := host.ProcessAll(ctx, 0); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		if _, err := svc.RequestCancel(ctx, w.marketID, w.buyerID, buyerOrders[i].ID); err != nil {
			t.Fatalf("cancel %d: %v", i, err)
		}
	}
	// Seller: self-trade attempt (resting sell then own buy IOC).
	if _, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.sellerID, ClientOrderID: "surv-sell",
		Symbol: w.symbol, Side: domain.SideSell, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := host.ProcessAll(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.sellerID, ClientOrderID: "surv-buy-self",
		Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFIOC, PriceCents: 1000, Qty: 100,
	}); err != nil {
		t.Fatal(err)
	}
	drainPipeline(t, ctx, host, settler)

	surv := NewSurveillance(svc.Pool)
	th := SurveillanceThresholds{CancelRateWarn: 0.75, CancelRateMinOrders: 3, SelfTradeWarn: 1, MaxOrderValueWarn: 50_000}
	report, err := surv.Run(ctx, w.marketID, "", &th)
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
	if buyerRow.OrderCount != 5 || buyerRow.CancelCount != 4 || buyerRow.CancelRate != 0.8 {
		t.Fatalf("buyer row = %+v", buyerRow)
	}
	if !containsString(buyerRow.Alerts, "CANCEL_RATE") || !containsString(buyerRow.Alerts, "MAX_ORDER_VALUE") {
		t.Fatalf("buyer alerts = %v", buyerRow.Alerts)
	}
	if sellerRow.SelfTradeAttempts != 1 || !containsString(sellerRow.Alerts, "SELF_TRADE_ATTEMPT") {
		t.Fatalf("seller row = %+v", sellerRow)
	}
	if sellerRow.OrderCount != 2 {
		t.Fatalf("seller order count = %d want 2", sellerRow.OrderCount)
	}
	var dailyRows, alertRows int
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.surveillance_daily`).Scan(&dailyRows); err != nil {
		t.Fatal(err)
	}
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.surveillance_alerts`).Scan(&alertRows); err != nil {
		t.Fatal(err)
	}
	if dailyRows != 2 || alertRows < 4 {
		t.Fatalf("surveillance persisted rows: daily=%d alerts=%d", dailyRows, alertRows)
	}
	// Re-running on the same day upserts the daily row and does not duplicate alerts.
	if _, err := surv.Run(ctx, w.marketID, "", &th); err != nil {
		t.Fatalf("second surveillance run: %v", err)
	}
	var dailyRows2, alertRows2 int
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.surveillance_daily`).Scan(&dailyRows2); err != nil {
		t.Fatal(err)
	}
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.surveillance_alerts`).Scan(&alertRows2); err != nil {
		t.Fatal(err)
	}
	if dailyRows2 != dailyRows || alertRows2 != alertRows {
		t.Fatalf("idempotent surveillance changed rows: daily %d->%d alerts %d->%d", dailyRows, dailyRows2, alertRows, alertRows2)
	}
	assertReconciles(t, ctx, svc, w.marketID)
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}
