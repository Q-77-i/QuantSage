package marketpg

import (
	"context"
	"errors"
	"testing"

	"quantsage/market/internal/domain"
	"quantsage/market/internal/engine"
)

type world struct {
	svc          *Service
	marketID     string
	symbol       string
	buyerID      string
	sellerID     string
	buyerUserID  int64
	sellerUserID int64
}

func insertTestUser(t *testing.T, ctx context.Context, svc *Service, email string) int64 {
	t.Helper()
	var id int64
	if err := svc.Pool.QueryRow(ctx, `INSERT INTO public.users (email) VALUES ($1) RETURNING id`, email).Scan(&id); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	return id
}

func newTestWorld(t *testing.T, phase engine.Phase, tradeDate string) *world {
	t.Helper()
	pool := newTestDB(t)
	ctx := context.Background()
	svc := NewService(pool)
	marketID, err := svc.CreateMarket(ctx, CreateMarketRequest{
		Name: "S1c test market", SeasonNo: 1, Phase: phase,
		StartDate: tradeDate, EndDate: "2027-02-18", TradeDate: tradeDate,
	})
	if err != nil {
		t.Fatalf("CreateMarket: %v", err)
	}
	if err := svc.AddSymbol(ctx, AddSymbolRequest{
		MarketID: marketID, Symbol: "600519", ShardID: 0,
		PrevCloseCents: 1000, LimitUpCents: 1100, LimitDownCents: 900,
		IssuedShares: 1_000_000, FloatShares: 1_000_000,
	}); err != nil {
		t.Fatalf("AddSymbol: %v", err)
	}
	buyerUser := insertTestUser(t, ctx, svc, "buyer@example.com")
	sellerUser := insertTestUser(t, ctx, svc, "seller@example.com")
	buyerID, err := svc.OpenAccount(ctx, OpenAccountRequest{
		MarketID: marketID, OwnerType: "user", OwnerID: "buyer", UserID: &buyerUser,
		DisplayName: "buyer", EntryTradeDate: tradeDate, InitialCapital: 100_000_000,
	})
	if err != nil {
		t.Fatalf("OpenAccount buyer: %v", err)
	}
	sellerID, err := svc.OpenAccount(ctx, OpenAccountRequest{
		MarketID: marketID, OwnerType: "user", OwnerID: "seller", UserID: &sellerUser,
		DisplayName: "seller", EntryTradeDate: tradeDate, InitialCapital: 100_000_000,
	})
	if err != nil {
		t.Fatalf("OpenAccount seller: %v", err)
	}
	if _, err := svc.IssueInitialShares(ctx, IssueInitialSharesRequest{
		MarketID: marketID, AccountID: sellerID, Symbol: "600519", Qty: 200,
		BuyDate: tradeDate, SellableDate: tradeDate,
	}); err != nil {
		t.Fatalf("IssueInitialShares: %v", err)
	}
	return &world{svc: svc, marketID: marketID, symbol: "600519", buyerID: buyerID, sellerID: sellerID, buyerUserID: buyerUser, sellerUserID: sellerUser}
}

func balanceOf(t *testing.T, ctx context.Context, s *Service, ledgerID, bucket string) int64 {
	t.Helper()
	var amount int64
	if err := s.Pool.QueryRow(ctx, `SELECT amount FROM market.balances WHERE ledger_account_id=$1 AND bucket=$2`,
		uuidParam(ledgerID), bucket).Scan(&amount); err != nil {
		t.Fatalf("balance %s/%s: %v", ledgerID, bucket, err)
	}
	return amount
}

func TestSetupIntakeCancelAndRejections(t *testing.T) {
	ctx := context.Background()
	w := newTestWorld(t, engine.PhasePreOpen, "2026-12-24")
	svc := w.svc
	ids := map[string]string{
		"buyerCash":   participantCashLedgerID(w.marketID, w.buyerID),
		"buyerStock":  participantStockLedgerID(w.marketID, w.buyerID, w.symbol),
		"sellerCash":  participantCashLedgerID(w.marketID, w.sellerID),
		"sellerStock": participantStockLedgerID(w.marketID, w.sellerID, w.symbol),
		"cashIssuer":  cashIssuerLedgerID(w.marketID),
		"feeIncome":   feeIncomeLedgerID(w.marketID),
		"secIssuer":   securitiesIssuerLedgerID(w.marketID, w.symbol),
	}
	if got := balanceOf(t, ctx, svc, ids["buyerCash"], "available"); got != 100_000_000 {
		t.Fatalf("buyer cash = %d", got)
	}
	if got := balanceOf(t, ctx, svc, ids["sellerStock"], "available"); got != 200 {
		t.Fatalf("seller stock available = %d", got)
	}
	if got := balanceOf(t, ctx, svc, ids["secIssuer"], "available"); got != -200 {
		t.Fatalf("securities issuer = %d", got)
	}
	if got := balanceOf(t, ctx, svc, ids["cashIssuer"], "available"); got != -200_000_000 {
		t.Fatalf("cash issuer = %d", got)
	}
	var lotCount, txCount int
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.position_lots`).Scan(&lotCount); err != nil {
		t.Fatal(err)
	}
	if lotCount != 1 {
		t.Fatalf("position lots = %d want 1", lotCount)
	}
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.ledger_tx WHERE tx_type='initial_allocation'`).Scan(&txCount); err != nil {
		t.Fatal(err)
	}
	if txCount != 1 {
		t.Fatalf("initial allocation txs = %d", txCount)
	}

	// pre_open rejects new orders at intake.
	req := SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "c-pre",
		Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	}
	rej, err := svc.SubmitOrder(ctx, req)
	if err != nil {
		t.Fatalf("pre_open submit: %v", err)
	}
	if rej.Status != domain.StatusRejected || rej.RejectCode != domain.RejectInvalidState {
		t.Fatalf("pre_open order = %+v", rej)
	}

	if err := svc.SetPhase(ctx, w.marketID, engine.PhaseOpeningAuction); err != nil {
		t.Fatalf("SetPhase opening: %v", err)
	}
	// Market orders are rejected in call auction.
	mktReq := SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "c-mkt",
		Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeMarket,
		TIF: domain.TIFIOC, PriceCents: 0, Qty: 100,
	}
	mkt, err := svc.SubmitOrder(ctx, mktReq)
	if err != nil {
		t.Fatalf("auction market submit: %v", err)
	}
	if mkt.Status != domain.StatusRejected || mkt.RejectCode != domain.RejectInvalidOrder {
		t.Fatalf("auction market order = %+v", mkt)
	}
	// Invalid lot, price band, unknown symbol.
	lotReq := SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "c-lot",
		Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 150,
	}
	lot, err := svc.SubmitOrder(ctx, lotReq)
	if err != nil {
		t.Fatalf("lot submit: %v", err)
	}
	if lot.Status != domain.StatusRejected || lot.RejectCode != domain.RejectLot {
		t.Fatalf("lot order = %+v", lot)
	}
	bandReq := SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "c-band",
		Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1200, Qty: 100,
	}
	band, err := svc.SubmitOrder(ctx, bandReq)
	if err != nil {
		t.Fatalf("band submit: %v", err)
	}
	if band.Status != domain.StatusRejected || band.RejectCode != domain.RejectPriceBand {
		t.Fatalf("band order = %+v", band)
	}
	symReq := SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "c-sym",
		Symbol: "000001", Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	}
	sym, err := svc.SubmitOrder(ctx, symReq)
	if err != nil {
		t.Fatalf("unknown symbol submit: %v", err)
	}
	if sym.Status != domain.StatusRejected || sym.RejectCode != domain.RejectSymbolDisabled {
		t.Fatalf("unknown symbol order = %+v", sym)
	}
	// Structural errors return ErrInvalidRequest without storing an order.
	badReq := SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "c-bad",
		Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeMarket,
		TIF: domain.TIFDay, PriceCents: 0, Qty: 100,
	}
	if _, err := svc.SubmitOrder(ctx, badReq); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("structural invalid error = %v", err)
	}
	if _, err := svc.GetOrder(ctx, band.ID); err != nil {
		t.Fatalf("rejected order not persisted: %v", err)
	}

	if err := svc.SetPhase(ctx, w.marketID, engine.PhaseContinuous); err != nil {
		t.Fatalf("SetPhase continuous: %v", err)
	}
	// Valid buy: freeze 100 * 1000 + 500 commission = 100,500.
	goodReq := SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "c-buy-1",
		Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	}
	order, err := svc.SubmitOrder(ctx, goodReq)
	if err != nil {
		t.Fatalf("valid submit: %v", err)
	}
	if order.Status != domain.StatusQueued || order.ReservationID == "" || order.PriceCents != 1000 || order.Qty != 100 {
		t.Fatalf("queued order = %+v", order)
	}
	if got := balanceOf(t, ctx, svc, ids["buyerCash"], "available"); got != 99_899_500 {
		t.Fatalf("buyer available = %d", got)
	}
	if got := balanceOf(t, ctx, svc, ids["buyerCash"], "frozen"); got != 100_500 {
		t.Fatalf("buyer frozen = %d", got)
	}
	var resStatus string
	var cashReserved, cashRemaining int64
	if err := svc.Pool.QueryRow(ctx, `
		SELECT status, cash_reserved, cash_remaining FROM market.reservations WHERE order_id=$1`,
		uuidParam(order.ID)).Scan(&resStatus, &cashReserved, &cashRemaining); err != nil {
		t.Fatal(err)
	}
	if resStatus != "held" || cashReserved != 100_500 || cashRemaining != 100_500 {
		t.Fatalf("reservation = %s %d %d", resStatus, cashReserved, cashRemaining)
	}
	var queuedCommands, pendingCommands int
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.engine_commands WHERE command_type='SUBMIT_ORDER' AND status='pending'`).Scan(&queuedCommands); err != nil {
		t.Fatal(err)
	}
	pendingCommands = queuedCommands
	if pendingCommands != 1 {
		t.Fatalf("pending SUBMIT_ORDER commands = %d", pendingCommands)
	}
	// Idempotent replay same body.
	replay, err := svc.SubmitOrder(ctx, goodReq)
	if err != nil {
		t.Fatalf("replay submit: %v", err)
	}
	if replay.ID != order.ID || !replay.Replayed || replay.Status != domain.StatusQueued {
		t.Fatalf("replay = %+v", replay)
	}
	if got := balanceOf(t, ctx, svc, ids["buyerCash"], "frozen"); got != 100_500 {
		t.Fatalf("frozen after replay = %d", got)
	}
	// Same client_order_id different body conflicts.
	conflictReq := goodReq
	conflictReq.Qty = 200
	if _, err := svc.SubmitOrder(ctx, conflictReq); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflict error = %v", err)
	}

	// Insufficient cash rejection.
	bigReq := SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "c-big",
		Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100_000,
	}
	big, err := svc.SubmitOrder(ctx, bigReq)
	if err != nil {
		t.Fatalf("big submit: %v", err)
	}
	if big.Status != domain.StatusRejected || big.RejectCode != domain.RejectInsufficient {
		t.Fatalf("big order = %+v", big)
	}

	// Sell freeze: 100 shares FIFO + no fee reserve at normal price.
	sellReq := SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.sellerID, ClientOrderID: "c-sell-1",
		Symbol: w.symbol, Side: domain.SideSell, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	}
	sell, err := svc.SubmitOrder(ctx, sellReq)
	if err != nil {
		t.Fatalf("valid sell: %v", err)
	}
	if sell.Status != domain.StatusQueued || sell.ReservationID == "" {
		t.Fatalf("sell = %+v", sell)
	}
	if got := balanceOf(t, ctx, svc, ids["sellerStock"], "available"); got != 100 {
		t.Fatalf("seller available shares = %d", got)
	}
	if got := balanceOf(t, ctx, svc, ids["sellerStock"], "frozen"); got != 100 {
		t.Fatalf("seller frozen shares = %d", got)
	}
	var frozenLot int64
	if err := svc.Pool.QueryRow(ctx, `SELECT COALESCE(SUM(frozen_qty),0) FROM market.position_lots WHERE account_id=$1 AND symbol=$2`,
		uuidParam(w.sellerID), w.symbol).Scan(&frozenLot); err != nil {
		t.Fatal(err)
	}
	if frozenLot != 100 {
		t.Fatalf("frozen lot qty = %d", frozenLot)
	}
	// Sell insufficient shares rejected.
	insSellReq := sellReq
	insSellReq.ClientOrderID = "c-sell-ins"
	insSellReq.Qty = 200
	insSell, err := svc.SubmitOrder(ctx, insSellReq)
	if err != nil {
		t.Fatalf("insufficient sell: %v", err)
	}
	if insSell.Status != domain.StatusRejected || insSell.RejectCode != domain.RejectInsufficient {
		t.Fatalf("insufficient sell = %+v", insSell)
	}

	// Cancel request: PENDING_CANCEL event + command, idempotent repeat.
	cancelled, err := svc.RequestCancel(ctx, w.marketID, w.buyerID, order.ID)
	if err != nil {
		t.Fatalf("RequestCancel: %v", err)
	}
	if cancelled.Status != domain.StatusPendingCancel {
		t.Fatalf("cancel status = %s", cancelled.Status)
	}
	again, err := svc.RequestCancel(ctx, w.marketID, w.buyerID, order.ID)
	if err != nil || again.Status != domain.StatusPendingCancel {
		t.Fatalf("repeat cancel = %+v err=%v", again, err)
	}
	var cancelCmds int
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.engine_commands WHERE command_type='CANCEL_ORDER'`).Scan(&cancelCmds); err != nil {
		t.Fatal(err)
	}
	if cancelCmds != 1 {
		t.Fatalf("cancel commands = %d want 1", cancelCmds)
	}
	var cancelEvents int
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.order_events WHERE order_id=$1 AND event_type='CANCEL_REQUEST'`,
		uuidParam(order.ID)).Scan(&cancelEvents); err != nil {
		t.Fatal(err)
	}
	if cancelEvents != 1 {
		t.Fatalf("cancel request events = %d want 1", cancelEvents)
	}
	if _, err := svc.RequestCancel(ctx, w.marketID, w.sellerID, order.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("wrong owner cancel err = %v", err)
	}

	// Halt / resume.
	if err := svc.HaltSymbol(ctx, w.marketID, w.symbol, "test halt"); err != nil {
		t.Fatalf("HaltSymbol: %v", err)
	}
	haltedReq := SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.sellerID, ClientOrderID: "c-halted",
		Symbol: w.symbol, Side: domain.SideSell, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	}
	halted, err := svc.SubmitOrder(ctx, haltedReq)
	if err != nil {
		t.Fatalf("halted submit: %v", err)
	}
	if halted.Status != domain.StatusRejected || halted.RejectCode != domain.RejectSuspended {
		t.Fatalf("halted order = %+v", halted)
	}
	if err := svc.ResumeSymbol(ctx, w.marketID, w.symbol); err != nil {
		t.Fatalf("ResumeSymbol: %v", err)
	}
}
