package marketpg

import (
	"context"
	"errors"
	"testing"
	"time"

	"quantsage/market/internal/domain"
	"quantsage/market/internal/engine"
)

func mustSetPhase(t *testing.T, ctx context.Context, svc *Service, marketID string, phase engine.Phase) {
	t.Helper()
	if err := svc.SetPhase(ctx, marketID, phase); err != nil {
		t.Fatalf("SetPhase %s: %v", phase, err)
	}
}

func TestPipelineAdmitMatchSettleRelease(t *testing.T) {
	ctx := context.Background()
	w := newTestWorld(t, engine.PhasePreOpen, "2026-12-24")
	svc := w.svc
	mustSetPhase(t, ctx, svc, w.marketID, engine.PhaseContinuous)

	host, err := NewEngineHost(svc.Pool, EngineHostConfig{
		MarketID: w.marketID, ShardID: 0, LeaderID: "leader-1",
		LeaseTTL: 30 * time.Second, SnapshotEvery: 2,
	})
	if err != nil {
		t.Fatalf("NewEngineHost: %v", err)
	}
	epoch, err := host.AcquireLease(ctx)
	if err != nil || epoch != 1 {
		t.Fatalf("AcquireLease epoch=%d err=%v", epoch, err)
	}
	if n, err := host.ProcessAll(ctx, 0); err != nil || n != 1 {
		t.Fatalf("process phase command: n=%d err=%v", n, err)
	}

	buy, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "buy-1",
		Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	})
	if err != nil {
		t.Fatalf("submit buy: %v", err)
	}
	sell, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.sellerID, ClientOrderID: "sell-1",
		Symbol: w.symbol, Side: domain.SideSell, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	})
	if err != nil {
		t.Fatalf("submit sell: %v", err)
	}
	processed, err := host.ProcessAll(ctx, 0)
	if err != nil || processed != 2 {
		t.Fatalf("process orders: n=%d err=%v", processed, err)
	}
	buyView, err := svc.GetOrder(ctx, buy.ID)
	if err != nil {
		t.Fatal(err)
	}
	sellView, err := svc.GetOrder(ctx, sell.ID)
	if err != nil {
		t.Fatal(err)
	}
	if buyView.Status != domain.StatusFilled || sellView.Status != domain.StatusFilled {
		t.Fatalf("orders not filled: buy=%+v sell=%+v", buyView, sellView)
	}
	if buyView.FilledQty != 100 || sellView.FilledQty != 100 || buyView.RemainingQty != 0 || sellView.RemainingQty != 0 {
		t.Fatalf("fill quantities: buy=%+v sell=%+v", buyView, sellView)
	}
	var tradeCount, fillCount, taskCount int
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.trades`).Scan(&tradeCount); err != nil {
		t.Fatal(err)
	}
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.order_fills`).Scan(&fillCount); err != nil {
		t.Fatal(err)
	}
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.settlement_tasks`).Scan(&taskCount); err != nil {
		t.Fatal(err)
	}
	if tradeCount != 1 || fillCount != 2 || taskCount != 3 {
		t.Fatalf("counts trade=%d fill=%d tasks=%d", tradeCount, fillCount, taskCount)
	}
	var journalCount int
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.engine_journal WHERE shard_id=0`).Scan(&journalCount); err != nil {
		t.Fatal(err)
	}
	if journalCount != 3 { // phase + submit buy + submit sell
		t.Fatalf("journal entries = %d want 3", journalCount)
	}
	var snapshotCount int
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.engine_snapshots WHERE shard_id=0`).Scan(&snapshotCount); err != nil {
		t.Fatal(err)
	}
	if snapshotCount != 2 { // seq 0 initial + seq 2 periodic (SnapshotEvery=2)
		t.Fatalf("snapshots = %d want 2", snapshotCount)
	}
	hashAfterEngine, err := host.CurrentStateHash()
	if err != nil || hashAfterEngine == "" {
		t.Fatalf("state hash: %s err=%v", hashAfterEngine, err)
	}

	// Settle all pending tasks (trade first, then releases) in order.
	settler := NewSettler(svc.Pool)
	settled, err := settler.ProcessAll(ctx)
	if err != nil || settled != 3 {
		t.Fatalf("settler processed=%d err=%v", settled, err)
	}
	ids := map[string]string{
		"buyerCash":   participantCashLedgerID(w.marketID, w.buyerID),
		"buyerStock":  participantStockLedgerID(w.marketID, w.buyerID, w.symbol),
		"sellerCash":  participantCashLedgerID(w.marketID, w.sellerID),
		"sellerStock": participantStockLedgerID(w.marketID, w.sellerID, w.symbol),
		"feeIncome":   feeIncomeLedgerID(w.marketID),
	}
	if got := balanceOf(t, ctx, svc, ids["buyerCash"], "available"); got != 99_899_500 {
		t.Fatalf("buyer cash available = %d", got)
	}
	if got := balanceOf(t, ctx, svc, ids["buyerCash"], "frozen"); got != 0 {
		t.Fatalf("buyer cash frozen = %d", got)
	}
	if got := balanceOf(t, ctx, svc, ids["buyerStock"], "locked"); got != 100 {
		t.Fatalf("buyer shares locked = %d", got)
	}
	if got := balanceOf(t, ctx, svc, ids["sellerCash"], "available"); got != 100_099_450 {
		t.Fatalf("seller cash available = %d", got)
	}
	if got := balanceOf(t, ctx, svc, ids["sellerStock"], "available"); got != 100 {
		t.Fatalf("seller shares available = %d", got)
	}
	if got := balanceOf(t, ctx, svc, ids["sellerStock"], "frozen"); got != 0 {
		t.Fatalf("seller shares frozen = %d", got)
	}
	if got := balanceOf(t, ctx, svc, ids["feeIncome"], "available"); got != 1_050 {
		t.Fatalf("fee income = %d want 1050", got)
	}
	var tradeStatus string
	var buyComm, buyStamp, sellComm, sellStamp int64
	if err := svc.Pool.QueryRow(ctx, `
		SELECT settlement_status, buy_commission, buy_stamp_tax, sell_commission, sell_stamp_tax
		FROM market.trades`).Scan(&tradeStatus, &buyComm, &buyStamp, &sellComm, &sellStamp); err != nil {
		t.Fatal(err)
	}
	if tradeStatus != "settled" || buyComm != 500 || buyStamp != 0 || sellComm != 500 || sellStamp != 50 {
		t.Fatalf("trade settlement = %s fees %d/%d %d/%d", tradeStatus, buyComm, buyStamp, sellComm, sellStamp)
	}
	var fillStatuses, settledFills int
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*), COUNT(*) FILTER (WHERE settlement_status='settled' AND settled_tx_id IS NOT NULL) FROM market.order_fills`).Scan(&fillStatuses, &settledFills); err != nil {
		t.Fatal(err)
	}
	if fillStatuses != 2 || settledFills != 2 {
		t.Fatalf("fills = %d settled = %d", fillStatuses, settledFills)
	}
	var resStatus string
	var cashRemain, secRemain int64
	if err := svc.Pool.QueryRow(ctx, `
		SELECT status, cash_remaining, security_remaining FROM market.reservations WHERE order_id=$1`,
		uuidParam(buy.ID)).Scan(&resStatus, &cashRemain, &secRemain); err != nil {
		t.Fatal(err)
	}
	if resStatus != "released" || cashRemain != 0 || secRemain != 0 {
		t.Fatalf("buy reservation = %s %d %d", resStatus, cashRemain, secRemain)
	}
	// Buyer position / lot.
	var totalQty, availQty, frozenQty, lockedQty int64
	if err := svc.Pool.QueryRow(ctx, `
		SELECT total_qty, available_qty, frozen_qty, locked_qty FROM market.positions
		WHERE account_id=$1 AND symbol=$2`, uuidParam(w.buyerID), w.symbol).Scan(&totalQty, &availQty, &frozenQty, &lockedQty); err != nil {
		t.Fatal(err)
	}
	if totalQty != 100 || availQty != 0 || frozenQty != 0 || lockedQty != 100 {
		t.Fatalf("buyer position = %d/%d/%d/%d", totalQty, availQty, frozenQty, lockedQty)
	}
	var lotQty, lotRemaining, lotFrozen int64
	var sellableDate string
	if err := svc.Pool.QueryRow(ctx, `
		SELECT qty, remaining_qty, frozen_qty, sellable_date::text FROM market.position_lots
		WHERE account_id=$1 AND symbol=$2 AND trade_id IS NOT NULL`,
		uuidParam(w.buyerID), w.symbol).Scan(&lotQty, &lotRemaining, &lotFrozen, &sellableDate); err != nil {
		t.Fatal(err)
	}
	if lotQty != 100 || lotRemaining != 100 || lotFrozen != 0 || sellableDate != "2026-12-25" {
		t.Fatalf("buyer lot = %d/%d/%d sellable=%s", lotQty, lotRemaining, lotFrozen, sellableDate)
	}
	// Seller position: 200 initial - 100 sold = 100 available; realized PnL = net proceeds.
	var sTotal, sAvail, sFrozen, sLocked, realized int64
	if err := svc.Pool.QueryRow(ctx, `
		SELECT total_qty, available_qty, frozen_qty, locked_qty, realized_pnl FROM market.positions
		WHERE account_id=$1 AND symbol=$2`, uuidParam(w.sellerID), w.symbol).Scan(&sTotal, &sAvail, &sFrozen, &sLocked, &realized); err != nil {
		t.Fatal(err)
	}
	if sTotal != 100 || sAvail != 100 || sFrozen != 0 || sLocked != 0 || realized != 99_450 {
		t.Fatalf("seller position = %d/%d/%d/%d realized=%d", sTotal, sAvail, sFrozen, sLocked, realized)
	}

	// Full I1–I14 reconciliation must pass with zero breaks.
	reconciler := NewReconciler(svc.Pool)
	reconResult, err := reconciler.Run(ctx, w.marketID, "", "on_demand", "test")
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !reconResult.Passed || len(reconResult.Breaks) != 0 {
		t.Fatalf("reconcile breaks: %+v", reconResult.Breaks)
	}

	// Duplicate settlement event must not apply twice.
	var sellTaskID int64
	if err := svc.Pool.QueryRow(ctx, `
		SELECT id FROM market.settlement_tasks WHERE task_type='SETTLE_TRADE'`).Scan(&sellTaskID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Pool.Exec(ctx, `UPDATE market.settlement_tasks SET status='pending', processed_at=NULL WHERE id=$1`, sellTaskID); err != nil {
		t.Fatal(err)
	}
	settledAgain, err := settler.ProcessAll(ctx)
	if err != nil || settledAgain != 1 {
		t.Fatalf("duplicate task processed=%d err=%v", settledAgain, err)
	}
	if got := balanceOf(t, ctx, svc, ids["feeIncome"], "available"); got != 1_050 {
		t.Fatalf("fee income after duplicate = %d", got)
	}
	var settleTxCount int
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.ledger_tx WHERE tx_type='settle_trade'`).Scan(&settleTxCount); err != nil {
		t.Fatal(err)
	}
	if settleTxCount != 1 {
		t.Fatalf("settle txs = %d want 1", settleTxCount)
	}

	// Recovery: release host1 lease, host2 acquires new epoch and rebuilds from
	// latest snapshot + journal tail with identical state hash.
	if err := host.ReleaseLease(ctx); err != nil {
		t.Fatalf("ReleaseLease: %v", err)
	}
	host2, err := NewEngineHost(svc.Pool, EngineHostConfig{
		MarketID: w.marketID, ShardID: 0, LeaderID: "leader-2",
		LeaseTTL: 30 * time.Second, SnapshotEvery: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	epoch2, err := host2.AcquireLease(ctx)
	if err != nil || epoch2 != 2 {
		t.Fatalf("host2 AcquireLease epoch=%d err=%v", epoch2, err)
	}
	if err := host2.LoadEngine(ctx); err != nil {
		t.Fatalf("host2 LoadEngine: %v", err)
	}
	hash2, err := host2.CurrentStateHash()
	if err != nil || hash2 != hashAfterEngine {
		t.Fatalf("host2 hash=%s want %s err=%v", hash2, hashAfterEngine, err)
	}
	// Old host must be fenced out.
	if _, err := host.ProcessNext(ctx); !errors.Is(err, ErrNoLease) && !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("stale host err = %v", err)
	}
}
