package marketpg

import (
	"context"
	"testing"

	"quantsage/market/internal/domain"
	"quantsage/market/internal/engine"
)

type outboxRow struct {
	Topic     string
	Symbol    string
	AccountID string
}

func outboxRows(t *testing.T, ctx context.Context, svc *Service, marketID string) []outboxRow {
	t.Helper()
	rows, err := svc.Pool.Query(ctx, `
		SELECT topic, symbol, COALESCE(account_id::text, '')
		FROM market.outbox_events WHERE market_id=$1 ORDER BY id`, uuidParam(marketID))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []outboxRow
	for rows.Next() {
		var r outboxRow
		if err := rows.Scan(&r.Topic, &r.Symbol, &r.AccountID); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func clearOutbox(t *testing.T, ctx context.Context, svc *Service, marketID string) {
	t.Helper()
	if _, err := svc.Pool.Exec(ctx, `DELETE FROM market.outbox_events WHERE market_id=$1`, uuidParam(marketID)); err != nil {
		t.Fatal(err)
	}
}

func hasOutbox(rows []outboxRow, topic, symbol, accountID string) bool {
	for _, r := range rows {
		if r.Topic == topic && r.Symbol == symbol && r.AccountID == accountID {
			return true
		}
	}
	return false
}

func TestOutboxAdmissionRejectCancelAndReplay(t *testing.T) {
	ctx := context.Background()
	w := newTestWorld(t, engine.PhasePreOpen, "2026-12-24")
	svc := w.svc
	mustSetPhase(t, ctx, svc, w.marketID, engine.PhaseContinuous)
	rows := outboxRows(t, ctx, svc, w.marketID)
	if !hasOutbox(rows, OutboxTopicMarket, "", "") {
		t.Fatalf("SetPhase did not emit market outbox row: %+v", rows)
	}
	clearOutbox(t, ctx, svc, w.marketID)

	// Accepted order -> account dirty row.
	buy, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "outbox-buy-1",
		Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	})
	if err != nil || buy.Status != domain.StatusQueued {
		t.Fatalf("submit buy = %+v err=%v", buy, err)
	}
	rows = outboxRows(t, ctx, svc, w.marketID)
	if len(rows) != 1 || !hasOutbox(rows, OutboxTopicAccount, "", w.buyerID) {
		t.Fatalf("accepted order outbox = %+v, want one account row for buyer", rows)
	}

	// Idempotent replay of the same client_order_id emits nothing new.
	clearOutbox(t, ctx, svc, w.marketID)
	if _, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "outbox-buy-1",
		Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	}); err != nil {
		t.Fatalf("replay submit: %v", err)
	}
	if rows := outboxRows(t, ctx, svc, w.marketID); len(rows) != 0 {
		t.Fatalf("idempotent replay emitted outbox rows: %+v", rows)
	}

	// Business-rejected order (price outside band) still emits account dirty.
	rej, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "outbox-reject-1",
		Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 5000, Qty: 100,
	})
	if err != nil || rej.Status != domain.StatusRejected {
		t.Fatalf("rejected submit = %+v err=%v", rej, err)
	}
	rows = outboxRows(t, ctx, svc, w.marketID)
	if len(rows) != 1 || !hasOutbox(rows, OutboxTopicAccount, "", w.buyerID) {
		t.Fatalf("rejected order outbox = %+v, want one account row", rows)
	}

	// Cancel request -> account dirty row.
	clearOutbox(t, ctx, svc, w.marketID)
	if _, err := svc.RequestCancel(ctx, w.marketID, w.buyerID, buy.ID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	rows = outboxRows(t, ctx, svc, w.marketID)
	if len(rows) != 1 || !hasOutbox(rows, OutboxTopicAccount, "", w.buyerID) {
		t.Fatalf("cancel outbox = %+v, want one account row", rows)
	}
}

func TestOutboxEngineSettlerLifecycleAndSingleProcessOrder(t *testing.T) {
	ctx := context.Background()
	w := newTestWorld(t, engine.PhasePreOpen, "2026-12-24")
	svc := w.svc
	mustSetPhase(t, ctx, svc, w.marketID, engine.PhaseContinuous)
	host := startHost(t, svc, w.marketID, "engine-outbox", 100)
	clearOutbox(t, ctx, svc, w.marketID)

	// Phase command -> broad market dirty row.
	if _, err := host.ProcessAll(ctx, 0); err != nil {
		t.Fatalf("process phase: %v", err)
	}
	rows := outboxRows(t, ctx, svc, w.marketID)
	if !hasOutbox(rows, OutboxTopicMarket, "", "") {
		t.Fatalf("SESSION_PHASE engine command did not emit market row: %+v", rows)
	}
	clearOutbox(t, ctx, svc, w.marketID)

	// Submit + match -> engine emits symbol + account rows.
	buy, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "outbox-buy-2",
		Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	})
	if err != nil {
		t.Fatalf("submit buy: %v", err)
	}
	sell, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.sellerID, ClientOrderID: "outbox-sell-2",
		Symbol: w.symbol, Side: domain.SideSell, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	})
	if err != nil {
		t.Fatalf("submit sell: %v", err)
	}
	_ = buy
	_ = sell
	clearOutbox(t, ctx, svc, w.marketID)
	if _, err := host.ProcessAll(ctx, 0); err != nil {
		t.Fatalf("process orders: %v", err)
	}
	rows = outboxRows(t, ctx, svc, w.marketID)
	if !hasOutbox(rows, OutboxTopicSymbol, w.symbol, "") ||
		!hasOutbox(rows, OutboxTopicAccount, "", w.buyerID) ||
		!hasOutbox(rows, OutboxTopicAccount, "", w.sellerID) {
		t.Fatalf("engine trade outbox = %+v, want symbol + buyer + seller rows", rows)
	}
	clearOutbox(t, ctx, svc, w.marketID)

	// Settler settle + release -> account rows for both parties.
	if _, err := NewSettler(svc.Pool).ProcessAll(ctx); err != nil {
		t.Fatalf("settle: %v", err)
	}
	rows = outboxRows(t, ctx, svc, w.marketID)
	if !hasOutbox(rows, OutboxTopicAccount, "", w.buyerID) || !hasOutbox(rows, OutboxTopicAccount, "", w.sellerID) {
		t.Fatalf("settler outbox = %+v, want buyer + seller account rows", rows)
	}
	clearOutbox(t, ctx, svc, w.marketID)

	// Lifecycle: pause (market row), resume (market row), close-day request (market row).
	if _, err := svc.PauseMarket(ctx, w.marketID, 7, "pause-1"); err != nil {
		t.Fatalf("pause market: %v", err)
	}
	rows = outboxRows(t, ctx, svc, w.marketID)
	if !hasOutbox(rows, OutboxTopicMarket, "", "") {
		t.Fatalf("PauseMarket outbox = %+v, want market row", rows)
	}
	clearOutbox(t, ctx, svc, w.marketID)
	if _, err := svc.ResumeMarket(ctx, w.marketID, 7, "resume-1"); err != nil {
		t.Fatalf("resume market: %v", err)
	}
	rows = outboxRows(t, ctx, svc, w.marketID)
	if !hasOutbox(rows, OutboxTopicMarket, "", "") {
		t.Fatalf("ResumeMarket outbox = %+v, want market row", rows)
	}
	clearOutbox(t, ctx, svc, w.marketID)
	if _, err := svc.RequestCloseDay(ctx, w.marketID, 7, "close-1"); err != nil {
		t.Fatalf("request close: %v", err)
	}
	rows = outboxRows(t, ctx, svc, w.marketID)
	if !hasOutbox(rows, OutboxTopicMarket, "", "") {
		t.Fatalf("RequestCloseDay outbox = %+v, want market row", rows)
	}
}

func TestOutboxPauseResumeAdjustmentAndRebuild(t *testing.T) {
	ctx := context.Background()
	w := newTestWorld(t, engine.PhasePreOpen, "2026-12-24")
	svc := w.svc
	clearOutbox(t, ctx, svc, w.marketID)

	if _, err := svc.PauseAccount(ctx, w.marketID, w.buyerID, 9, "acct-pause-1", "test"); err != nil {
		t.Fatalf("pause account: %v", err)
	}
	rows := outboxRows(t, ctx, svc, w.marketID)
	if !hasOutbox(rows, OutboxTopicAccount, "", w.buyerID) {
		t.Fatalf("PauseAccount outbox = %+v, want buyer account row", rows)
	}
	clearOutbox(t, ctx, svc, w.marketID)
	if _, err := svc.ResumeAccount(ctx, w.marketID, w.buyerID, 9, "acct-resume-1"); err != nil {
		t.Fatalf("resume account: %v", err)
	}
	rows = outboxRows(t, ctx, svc, w.marketID)
	if !hasOutbox(rows, OutboxTopicAccount, "", w.buyerID) {
		t.Fatalf("ResumeAccount outbox = %+v, want buyer account row", rows)
	}
	clearOutbox(t, ctx, svc, w.marketID)

	adj := AdjustmentRequest{
		MarketID: w.marketID, TargetAccountID: w.buyerID, AssetType: "CNY",
		DeltaCents: 100, Reason: "outbox test", ActorUserID: 9, IdempotencyKey: "outbox-adj-1",
	}
	if _, err := svc.ApplyAdjustment(ctx, adj); err != nil {
		t.Fatalf("adjustment: %v", err)
	}
	rows = outboxRows(t, ctx, svc, w.marketID)
	if !hasOutbox(rows, OutboxTopicAccount, "", w.buyerID) {
		t.Fatalf("ApplyAdjustment outbox = %+v, want target account row", rows)
	}
	clearOutbox(t, ctx, svc, w.marketID)

	if _, err := svc.RebuildProjections(ctx, w.marketID, ptrInt64(9), "outbox rebuild"); err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	rows = outboxRows(t, ctx, svc, w.marketID)
	if !hasOutbox(rows, OutboxTopicAccount, "", w.buyerID) || !hasOutbox(rows, OutboxTopicAccount, "", w.sellerID) {
		t.Fatalf("RebuildProjections outbox = %+v, want account rows for market accounts", rows)
	}
}
