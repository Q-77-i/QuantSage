package marketpg

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"quantsage/market/internal/domain"
	"quantsage/market/internal/engine"
)

func TestConcurrentSameClientOrderID(t *testing.T) {
	ctx := context.Background()
	w := newTestWorld(t, engine.PhasePreOpen, "2026-12-24")
	svc := w.svc
	mustSetPhase(t, ctx, svc, w.marketID, engine.PhaseContinuous)
	req := SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "same-key-1",
		Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
	}
	const goroutines = 6
	start := make(chan struct{})
	var wg sync.WaitGroup
	views := make([]OrderView, goroutines)
	errs := make([]error, goroutines)
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			views[idx], errs[idx] = svc.SubmitOrder(ctx, req)
		}(i)
	}
	close(start)
	wg.Wait()
	for i := 0; i < goroutines; i++ {
		if errs[i] != nil {
			t.Fatalf("goroutine %d err: %v", i, errs[i])
		}
		if views[i].ID != views[0].ID || views[i].Status != domain.StatusQueued {
			t.Fatalf("goroutine %d view=%+v want id %s", i, views[i], views[0].ID)
		}
	}
	var orderCount, freezeCount, submitCommands int
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.orders`).Scan(&orderCount); err != nil {
		t.Fatal(err)
	}
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.ledger_tx WHERE tx_type='freeze_buy'`).Scan(&freezeCount); err != nil {
		t.Fatal(err)
	}
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.engine_commands WHERE command_type='SUBMIT_ORDER'`).Scan(&submitCommands); err != nil {
		t.Fatal(err)
	}
	if orderCount != 1 || freezeCount != 1 || submitCommands != 1 {
		t.Fatalf("order=%d freeze=%d submitCmd=%d want 1/1/1", orderCount, freezeCount, submitCommands)
	}
	if got := balanceOf(t, ctx, svc, participantCashLedgerID(w.marketID, w.buyerID), "frozen"); got != 100_500 {
		t.Fatalf("buyer frozen = %d", got)
	}
	assertReconciles(t, ctx, svc, w.marketID)
}

func TestCancelFillRaceConsistency(t *testing.T) {
	ctx := context.Background()
	w := newTestWorld(t, engine.PhasePreOpen, "2026-12-24")
	svc := w.svc
	if _, err := svc.IssueInitialShares(ctx, IssueInitialSharesRequest{
		MarketID: w.marketID, AccountID: w.sellerID, Symbol: w.symbol, Qty: 10_000,
		BuyDate: "2026-12-24", SellableDate: "2026-12-24",
	}); err != nil {
		t.Fatal(err)
	}
	mustSetPhase(t, ctx, svc, w.marketID, engine.PhaseContinuous)
	host := startHost(t, svc, w.marketID, "leader-race", 100)
	settler := NewSettler(svc.Pool)
	drainPipeline(t, ctx, host, settler)

	for round := 0; round < 3; round++ {
		sellReq := SubmitOrderRequest{
			MarketID: w.marketID, AccountID: w.sellerID,
			ClientOrderID: "race-sell-" + string(rune('a'+round)),
			Symbol:        w.symbol, Side: domain.SideSell, OrderType: domain.OrderTypeLimit,
			TIF: domain.TIFDay, PriceCents: 1000, Qty: 1000,
		}
		sell, err := svc.SubmitOrder(ctx, sellReq)
		if err != nil {
			t.Fatalf("round %d sell submit: %v", round, err)
		}
		// Let the sell order reach the engine book as OPEN.
		if _, err := host.ProcessAll(ctx, 0); err != nil {
			t.Fatalf("round %d process sell: %v", round, err)
		}
		buyReq := SubmitOrderRequest{
			MarketID: w.marketID, AccountID: w.buyerID,
			ClientOrderID: "race-buy-" + string(rune('a'+round)),
			Symbol:        w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
			TIF: domain.TIFDay, PriceCents: 1000, Qty: 600,
		}
		if _, err := svc.SubmitOrder(ctx, buyReq); err != nil {
			t.Fatalf("round %d buy submit: %v", round, err)
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		var engineErr, cancelErr error
		var cancelView OrderView
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, engineErr = host.ProcessAll(ctx, 0)
		}()
		go func() {
			defer wg.Done()
			<-start
			cancelView, cancelErr = svc.RequestCancel(ctx, w.marketID, w.sellerID, sell.ID)
		}()
		close(start)
		wg.Wait()
		if engineErr != nil {
			t.Fatalf("round %d engine error: %v", round, engineErr)
		}
		if cancelErr != nil {
			t.Fatalf("round %d cancel error: %v (view=%+v)", round, cancelErr, cancelView)
		}
		drainPipeline(t, ctx, host, settler)
		finalView, err := svc.GetOrder(ctx, sell.ID)
		if err != nil {
			t.Fatal(err)
		}
		if finalView.Status != domain.StatusCancelled || finalView.FilledQty != 600 || finalView.RemainingQty != 0 {
			t.Fatalf("round %d final sell order = %+v", round, finalView)
		}
		assertOrderEventChainLegal(t, ctx, svc, sell.ID)
	}
	// Seller: initial 200 + 10,000 = 10,200 shares; sold 600 * 3 = 1,800, so
	// available 8,400 and frozen 0.
	var avail, frozen int64
	if err := svc.Pool.QueryRow(ctx, `
		SELECT available_qty, frozen_qty FROM market.positions
		WHERE account_id=$1 AND symbol=$2`, uuidParam(w.sellerID), w.symbol).Scan(&avail, &frozen); err != nil {
		t.Fatal(err)
	}
	if avail != 8_400 || frozen != 0 {
		t.Fatalf("seller position = %d/%d want 8400/0", avail, frozen)
	}
	assertReconciles(t, ctx, svc, w.marketID)
}

func assertOrderEventChainLegal(t *testing.T, ctx context.Context, svc *Service, orderID string) {
	t.Helper()
	rows, err := svc.Pool.Query(ctx, `
		SELECT seq, event_type, from_status, to_status
		FROM market.order_events WHERE order_id=$1 ORDER BY seq`, uuidParam(orderID))
	if err != nil {
		t.Fatalf("load order events %s: %v", orderID, err)
	}
	defer rows.Close()
	type evRow struct {
		seq      int
		event    string
		from, to string
	}
	var events []evRow
	for rows.Next() {
		var ev evRow
		var from, to *string
		if err := rows.Scan(&ev.seq, &ev.event, &from, &to); err != nil {
			t.Fatalf("scan order events %s: %v", orderID, err)
		}
		if from != nil {
			ev.from = *from
		}
		if to != nil {
			ev.to = *to
		}
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(events) == 0 {
		t.Fatalf("order %s has no events", orderID)
	}
	for i, ev := range events {
		if ev.seq != i+1 {
			t.Fatalf("order %s event seq gap: %d", orderID, ev.seq)
		}
		if ev.event == "RISK_REJECT" {
			if ev.to != "REJECTED" {
				t.Fatalf("order %s RISK_REJECT to=%s", orderID, ev.to)
			}
			continue
		}
		if ev.from == "" {
			if ev.event != "QUEUED" || ev.to != "QUEUED" {
				t.Fatalf("order %s first event = %+v", orderID, ev)
			}
			continue
		}
		if ev.event == "CANCEL_REJECTED" {
			if ev.from != ev.to || !domain.OrderStatus(ev.from).IsTerminal() {
				t.Fatalf("order %s CANCEL_REJECTED invalid: %+v", orderID, ev)
			}
			continue
		}
		next, ok := domain.Transition(domain.OrderStatus(ev.from), domain.OrderEvent(ev.event))
		if !ok || string(next) != ev.to {
			t.Fatalf("order %s illegal event chain at seq %d: %s + %s -> %s (want %s, ok=%v)",
				orderID, ev.seq, ev.from, ev.event, ev.to, next, ok)
		}
	}
}

func TestLeaseFencingRejectsStaleLeader(t *testing.T) {
	ctx := context.Background()
	w := newTestWorld(t, engine.PhasePreOpen, "2026-12-24")
	svc := w.svc
	mustSetPhase(t, ctx, svc, w.marketID, engine.PhaseContinuous)
	host1 := startHost(t, svc, w.marketID, "leader-1", 100)
	if _, err := host1.ProcessAll(ctx, 0); err != nil {
		t.Fatalf("host1 process phase: %v", err)
	}
	order, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
		MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "fence-order",
		Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TIF: domain.TIFDay, PriceCents: 990, Qty: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Expire host1's lease and let host2 acquire epoch 2.
	if _, err := svc.Pool.Exec(ctx, `
		UPDATE market.shard_leases SET expires_at = now() - interval '1 second' WHERE shard_id=0`); err != nil {
		t.Fatal(err)
	}
	host2, err := NewEngineHost(svc.Pool, EngineHostConfig{
		MarketID: w.marketID, ShardID: 0, LeaderID: "leader-2", LeaseTTL: 30 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	epoch2, err := host2.AcquireLease(ctx)
	if err != nil || epoch2 != 2 {
		t.Fatalf("host2 epoch=%d err=%v", epoch2, err)
	}
	// Old leader's fencing guard must fail before mutating anything.
	if _, err := host1.ProcessNext(ctx); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("stale host1 ProcessNext err = %v", err)
	}
	var pending int
	if err := svc.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.engine_commands WHERE command_type='SUBMIT_ORDER' AND status='pending'`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 1 {
		t.Fatalf("pending submit after stale attempt = %d want 1", pending)
	}
	queued, _ := svc.GetOrder(ctx, order.ID)
	if queued.Status != domain.StatusQueued {
		t.Fatalf("order status after stale attempt = %s", queued.Status)
	}
	var journalCount int
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.engine_journal`).Scan(&journalCount); err != nil {
		t.Fatal(err)
	}
	if journalCount != 1 {
		t.Fatalf("journal count after stale attempt = %d want 1", journalCount)
	}
	if err := host1.RenewLease(ctx); err == nil {
		t.Fatal("stale host1 RenewLease should fail")
	}
	// New leader processes the pending command.
	if _, err := host2.ProcessAll(ctx, 0); err != nil {
		t.Fatalf("host2 ProcessAll: %v", err)
	}
	open, _ := svc.GetOrder(ctx, order.ID)
	if open.Status != domain.StatusOpen {
		t.Fatalf("order after host2 = %+v", open)
	}
	assertReconciles(t, ctx, svc, w.marketID)
}

func TestEngineRecoveryFromSnapshotAndJournalTail(t *testing.T) {
	ctx := context.Background()
	w := newTestWorld(t, engine.PhasePreOpen, "2026-12-24")
	svc := w.svc
	mustSetPhase(t, ctx, svc, w.marketID, engine.PhaseContinuous)
	host1 := startHost(t, svc, w.marketID, "leader-1", 3) // snapshot at seq 3, 6, ...
	if _, err := host1.ProcessAll(ctx, 0); err != nil {   // seq 1: phase
		t.Fatal(err)
	}
	submit := func(account, client string, side domain.Side, price, qty int64) OrderView {
		t.Helper()
		v, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
			MarketID: w.marketID, AccountID: account, ClientOrderID: client,
			Symbol: w.symbol, Side: side, OrderType: domain.OrderTypeLimit,
			TIF: domain.TIFDay, PriceCents: price, Qty: qty,
		})
		if err != nil {
			t.Fatalf("submit %s: %v", client, err)
		}
		return v
	}
	submit(w.buyerID, "rec-buy-1", domain.SideBuy, 1000, 100)    // seq 2
	submit(w.sellerID, "rec-sell-1", domain.SideSell, 1000, 100) // seq 3 (snapshot here)
	if _, err := host1.ProcessAll(ctx, 0); err != nil {
		t.Fatal(err)
	}
	submit(w.buyerID, "rec-buy-2", domain.SideBuy, 990, 200)    // seq 4
	submit(w.sellerID, "rec-sell-2", domain.SideSell, 990, 100) // seq 5 partial fill
	if _, err := host1.ProcessAll(ctx, 0); err != nil {
		t.Fatal(err)
	}
	hash1, err := host1.CurrentStateHash()
	if err != nil {
		t.Fatal(err)
	}
	var snapSeq int64
	var snapCount int
	if err := svc.Pool.QueryRow(ctx, `
		SELECT COUNT(*), COALESCE(MAX(seq), 0) FROM market.engine_snapshots WHERE shard_id=0`).Scan(&snapCount, &snapSeq); err != nil {
		t.Fatal(err)
	}
	if snapCount < 2 || snapSeq != 3 {
		t.Fatalf("snapshots count=%d latest=%d want latest 3 (tail replay needed)", snapCount, snapSeq)
	}
	var journalCount int
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.engine_journal WHERE shard_id=0`).Scan(&journalCount); err != nil {
		t.Fatal(err)
	}
	if journalCount != 5 {
		t.Fatalf("journal count = %d want 5", journalCount)
	}
	// "Crash": lease expires, host2 takes over and recovers snapshot 3 + tail 4..5.
	if _, err := svc.Pool.Exec(ctx, `
		UPDATE market.shard_leases SET expires_at = now() - interval '1 second' WHERE shard_id=0`); err != nil {
		t.Fatal(err)
	}
	host2, err := NewEngineHost(svc.Pool, EngineHostConfig{
		MarketID: w.marketID, ShardID: 0, LeaderID: "leader-2", LeaseTTL: 30 * time.Second,
		SnapshotEvery: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	epoch2, err := host2.AcquireLease(ctx)
	if err != nil || epoch2 != 2 {
		t.Fatalf("host2 epoch=%d err=%v", epoch2, err)
	}
	if err := host2.LoadEngine(ctx); err != nil {
		t.Fatalf("host2 LoadEngine: %v", err)
	}
	hash2, err := host2.CurrentStateHash()
	if err != nil || hash2 != hash1 {
		t.Fatalf("recovered hash=%s want %s err=%v", hash2, hash1, err)
	}
	if host2.LastSeq() != 5 {
		t.Fatalf("recovered seq = %d want 5", host2.LastSeq())
	}
	// New command continues from recovered seq and settles + reconciles.
	submit(w.buyerID, "rec-buy-3", domain.SideBuy, 1000, 100)
	if _, err := host2.ProcessAll(ctx, 0); err != nil {
		t.Fatalf("host2 process: %v", err)
	}
	if _, err := NewSettler(svc.Pool).ProcessAll(ctx); err != nil {
		t.Fatalf("settler: %v", err)
	}
	var maxSeq int64
	if err := svc.Pool.QueryRow(ctx, `SELECT MAX(seq) FROM market.engine_journal WHERE shard_id=0`).Scan(&maxSeq); err != nil {
		t.Fatal(err)
	}
	if maxSeq != 6 {
		t.Fatalf("max journal seq after recovery = %d want 6", maxSeq)
	}
	assertReconciles(t, ctx, svc, w.marketID)
}

func TestEngineRecoveryDetectsTamperedSnapshot(t *testing.T) {
	ctx := context.Background()
	w := newTestWorld(t, engine.PhasePreOpen, "2026-12-24")
	svc := w.svc
	mustSetPhase(t, ctx, svc, w.marketID, engine.PhaseContinuous)
	host1 := startHost(t, svc, w.marketID, "leader-1", 1)
	if _, err := host1.ProcessAll(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if err := host1.ReleaseLease(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Pool.Exec(ctx, `
		UPDATE market.engine_snapshots SET state_hash='0000' WHERE shard_id=0 AND seq=(SELECT MAX(seq) FROM market.engine_snapshots WHERE shard_id=0)`); err != nil {
		t.Fatal(err)
	}
	host2, err := NewEngineHost(svc.Pool, EngineHostConfig{
		MarketID: w.marketID, ShardID: 0, LeaderID: "leader-2", LeaseTTL: 30 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host2.AcquireLease(ctx); err != nil {
		t.Fatal(err)
	}
	if err := host2.LoadEngine(ctx); err == nil {
		t.Fatal("expected snapshot state_hash mismatch error")
	}
}
