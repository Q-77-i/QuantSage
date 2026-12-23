package marketpg

import (
	"context"
	"errors"
	"testing"
	"time"

	"quantsage/market/internal/domain"
	"quantsage/market/internal/engine"
)

func startHost(t *testing.T, svc *Service, marketID, leader string, snapshotEvery int) *EngineHost {
	t.Helper()
	host, err := NewEngineHost(svc.Pool, EngineHostConfig{
		MarketID: marketID, ShardID: 0, LeaderID: leader,
		LeaseTTL: 30 * time.Second, SnapshotEvery: snapshotEvery,
	})
	if err != nil {
		t.Fatalf("NewEngineHost: %v", err)
	}
	if _, err := host.AcquireLease(context.Background()); err != nil {
		t.Fatalf("AcquireLease: %v", err)
	}
	return host
}

func drainPipeline(t *testing.T, ctx context.Context, host *EngineHost, settler *Settler) {
	t.Helper()
	for {
		n, err := host.ProcessAll(ctx, 0)
		if err != nil {
			t.Fatalf("engine ProcessAll: %v", err)
		}
		settled, err := settler.ProcessAll(ctx)
		if err != nil {
			t.Fatalf("settler ProcessAll: %v", err)
		}
		if n == 0 && settled == 0 {
			return
		}
	}
}

func assertReconciles(t *testing.T, ctx context.Context, svc *Service, marketID string) ReconcileResult {
	t.Helper()
	res, err := NewReconciler(svc.Pool).Run(ctx, marketID, "", "on_demand", "test")
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !res.Passed || len(res.Breaks) != 0 {
		t.Fatalf("reconcile passed=%v breaks=%+v", res.Passed, res.Breaks)
	}
	return res
}

func TestPartialFillCancelAndT1ThroughPipeline(t *testing.T) {
	ctx := context.Background()
	w := newTestWorld(t, engine.PhasePreOpen, "2026-12-24")
	svc := w.svc
	mustSetPhase(t, ctx, svc, w.marketID, engine.PhaseContinuous)
	host := startHost(t, svc, w.marketID, "leader-1", 3)
	settler := NewSettler(svc.Pool)
	drainPipeline(t, ctx, host, settler)

	sell, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.sellerID, ClientOrderID: "sell-200",
		Symbol: w.symbol, Side: domain.SideSell, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 200,
	})
	if err != nil || sell.Status != domain.StatusQueued {
		t.Fatalf("sell submit = %+v err=%v", sell, err)
	}
	buy, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "buy-100",
		Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	})
	if err != nil || buy.Status != domain.StatusQueued {
		t.Fatalf("buy submit = %+v err=%v", buy, err)
	}
	drainPipeline(t, ctx, host, settler)
	assertReconciles(t, ctx, svc, w.marketID)
	bv, _ := svc.GetOrder(ctx, buy.ID)
	sv, _ := svc.GetOrder(ctx, sell.ID)
	if bv.Status != domain.StatusFilled || sv.Status != domain.StatusPartiallyFilled || sv.FilledQty != 100 || sv.RemainingQty != 100 {
		t.Fatalf("after partial fill buy=%+v sell=%+v", bv, sv)
	}

	// Cancel remaining seller order.
	cancelled, err := svc.RequestCancel(ctx, w.marketID, w.sellerID, sell.ID)
	if err != nil || cancelled.Status != domain.StatusPendingCancel {
		t.Fatalf("cancel request = %+v err=%v", cancelled, err)
	}
	drainPipeline(t, ctx, host, settler)
	sv, _ = svc.GetOrder(ctx, sell.ID)
	if sv.Status != domain.StatusCancelled || sv.FilledQty != 100 || sv.RemainingQty != 0 {
		t.Fatalf("after cancel sell=%+v", sv)
	}
	// Seller still holds 100 available shares, frozen 0, lot frozen 0.
	var avail, frozen int64
	if err := svc.Pool.QueryRow(ctx, `
		SELECT available_qty, frozen_qty FROM market.positions
		WHERE account_id=$1 AND symbol=$2`, uuidParam(w.sellerID), w.symbol).Scan(&avail, &frozen); err != nil {
		t.Fatal(err)
	}
	if avail != 100 || frozen != 0 {
		t.Fatalf("seller position after cancel = %d/%d", avail, frozen)
	}
	var lotFrozen int64
	if err := svc.Pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(frozen_qty),0) FROM market.position_lots
		WHERE account_id=$1 AND symbol=$2`, uuidParam(w.sellerID), w.symbol).Scan(&lotFrozen); err != nil {
		t.Fatal(err)
	}
	if lotFrozen != 0 {
		t.Fatalf("seller lot frozen = %d", lotFrozen)
	}
	// Same-day sell of buyer's T+1 locked shares is rejected at intake.
	t1, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "buyer-sell-t1",
		Symbol: w.symbol, Side: domain.SideSell, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	})
	if err != nil {
		t.Fatalf("t1 submit: %v", err)
	}
	if t1.Status != domain.StatusRejected || t1.RejectCode != domain.RejectT1 {
		t.Fatalf("t1 order = %+v", t1)
	}
	assertReconciles(t, ctx, svc, w.marketID)
}

func TestMarketOrderPartialFillAndIOCThroughPipeline(t *testing.T) {
	ctx := context.Background()
	w := newTestWorld(t, engine.PhasePreOpen, "2026-12-24")
	svc := w.svc
	// Give seller a second account with extra shares so two asks can rest.
	seller2User := insertTestUser(t, ctx, svc, "seller2@example.com")
	seller2ID, err := svc.OpenAccount(ctx, OpenAccountRequest{
		MarketID: w.marketID, OwnerType: "user", OwnerID: "seller2", UserID: &seller2User,
		EntryTradeDate: "2026-12-24", InitialCapital: 100_000_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.IssueInitialShares(ctx, IssueInitialSharesRequest{
		MarketID: w.marketID, AccountID: seller2ID, Symbol: w.symbol, Qty: 200,
		BuyDate: "2026-12-24", SellableDate: "2026-12-24",
	}); err != nil {
		t.Fatal(err)
	}
	mustSetPhase(t, ctx, svc, w.marketID, engine.PhaseContinuous)
	host := startHost(t, svc, w.marketID, "leader-mkt", 2)
	settler := NewSettler(svc.Pool)
	drainPipeline(t, ctx, host, settler)

	_, err = svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.sellerID, ClientOrderID: "ask-1",
		Symbol: w.symbol, Side: domain.SideSell, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: seller2ID, ClientOrderID: "ask-2",
		Symbol: w.symbol, Side: domain.SideSell, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1010, Qty: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Market buy 300 fills 200 against the two asks, cancels remaining 100.
	mkt, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "mkt-buy",
		Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeMarket,
		TIF: domain.TIFIOC, PriceCents: 0, Qty: 300,
	})
	if err != nil || mkt.Status != domain.StatusQueued {
		t.Fatalf("market submit = %+v err=%v", mkt, err)
	}
	drainPipeline(t, ctx, host, settler)
	mv, _ := svc.GetOrder(ctx, mkt.ID)
	if mv.Status != domain.StatusCancelled || mv.FilledQty != 200 || mv.RemainingQty != 0 {
		t.Fatalf("market order final = %+v", mv)
	}
	buyerCash := participantCashLedgerID(w.marketID, w.buyerID)
	if got := balanceOf(t, ctx, svc, buyerCash, "available"); got != 100_000_000-100_500-101_000 {
		// 100@1000: 100,000 gross + 500 min commission; 100@1010: 101,000 gross + 0 incremental commission.
		t.Fatalf("buyer available = %d", got)
	}
	if got := balanceOf(t, ctx, svc, buyerCash, "frozen"); got != 0 {
		t.Fatalf("buyer frozen = %d", got)
	}
	feeIncome := feeIncomeLedgerID(w.marketID)
	// buyer 500 commission + seller1 (500+50) + seller2 (500+51) = 1601.
	if got := balanceOf(t, ctx, svc, feeIncome, "available"); got != 1_601 {
		t.Fatalf("fee income = %d want 1601", got)
	}
	buyerStock := participantStockLedgerID(w.marketID, w.buyerID, w.symbol)
	if got := balanceOf(t, ctx, svc, buyerStock, "locked"); got != 200 {
		t.Fatalf("buyer locked = %d", got)
	}
	assertReconciles(t, ctx, svc, w.marketID)
}

func TestOpeningAuctionPipelineThroughPG(t *testing.T) {
	ctx := context.Background()
	w := newTestWorld(t, engine.PhasePreOpen, "2026-12-24")
	svc := w.svc
	mustSetPhase(t, ctx, svc, w.marketID, engine.PhaseOpeningAuction)
	host := startHost(t, svc, w.marketID, "leader-auction", 10)
	settler := NewSettler(svc.Pool)
	drainPipeline(t, ctx, host, settler)

	buy, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "auc-buy",
		Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1050, Qty: 100,
	})
	if err != nil || buy.Status != domain.StatusQueued {
		t.Fatalf("auction buy = %+v err=%v", buy, err)
	}
	sell, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.sellerID, ClientOrderID: "auc-sell",
		Symbol: w.symbol, Side: domain.SideSell, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	})
	if err != nil || sell.Status != domain.StatusQueued {
		t.Fatalf("auction sell = %+v err=%v", sell, err)
	}
	drainPipeline(t, ctx, host, settler)
	var tradeCount int
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.trades`).Scan(&tradeCount); err != nil {
		t.Fatal(err)
	}
	if tradeCount != 0 {
		t.Fatalf("opening auction traded before continuous phase: %d", tradeCount)
	}
	// Both auction orders rest OPEN until the phase transitions to continuous.
	bv, _ := svc.GetOrder(ctx, buy.ID)
	sv, _ := svc.GetOrder(ctx, sell.ID)
	if bv.Status != domain.StatusOpen || sv.Status != domain.StatusOpen {
		t.Fatalf("auction orders before uncross = %+v / %+v", bv, sv)
	}
	mustSetPhase(t, ctx, svc, w.marketID, engine.PhaseContinuous)
	drainPipeline(t, ctx, host, settler)
	bv, _ = svc.GetOrder(ctx, buy.ID)
	sv, _ = svc.GetOrder(ctx, sell.ID)
	if bv.Status != domain.StatusFilled || sv.Status != domain.StatusFilled {
		t.Fatalf("orders after uncross = %+v / %+v", bv, sv)
	}
	var price int64
	var aggressor string
	if err := svc.Pool.QueryRow(ctx, `SELECT price, aggressor_side FROM market.trades`).Scan(&price, &aggressor); err != nil {
		t.Fatal(err)
	}
	if price != 1000 || aggressor != "auction" {
		t.Fatalf("auction trade price=%d aggressor=%s", price, aggressor)
	}
	if got := balanceOf(t, ctx, svc, participantCashLedgerID(w.marketID, w.buyerID), "available"); got != 99_899_500 {
		t.Fatalf("buyer cash = %d want 99899500", got)
	}
	assertReconciles(t, ctx, svc, w.marketID)
}

func TestCancelUnknownAndTerminalErrors(t *testing.T) {
	ctx := context.Background()
	w := newTestWorld(t, engine.PhasePreOpen, "2026-12-24")
	svc := w.svc
	mustSetPhase(t, ctx, svc, w.marketID, engine.PhaseContinuous)
	host := startHost(t, svc, w.marketID, "leader-cancel", 10)
	settler := NewSettler(svc.Pool)
	drainPipeline(t, ctx, host, settler)

	sell, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.sellerID, ClientOrderID: "sell-fill",
		Symbol: w.symbol, Side: domain.SideSell, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "buy-fill",
		Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	}); err != nil {
		t.Fatal(err)
	}
	drainPipeline(t, ctx, host, settler)
	if _, err := svc.RequestCancel(ctx, w.marketID, w.sellerID, sell.ID); !errors.Is(err, ErrNotCancelable) {
		t.Fatalf("cancel filled err = %v", err)
	}
	if _, err := svc.RequestCancel(ctx, w.marketID, w.sellerID, NewUUID()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cancel unknown err = %v", err)
	}
	assertReconciles(t, ctx, svc, w.marketID)
}
