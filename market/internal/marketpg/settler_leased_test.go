package marketpg

import (
	"context"
	"errors"
	"testing"
	"time"

	"quantsage/market/internal/domain"
	"quantsage/market/internal/engine"
)

func setupPendingSettlementTasks(t *testing.T, w *world, pairs int) int {
	t.Helper()
	ctx := context.Background()
	svc := w.svc
	host := startHost(t, svc, w.marketID, "engine-settler-lease", 1000)
	if _, err := host.ProcessAll(ctx, 0); err != nil {
		t.Fatalf("process phase: %v", err)
	}
	for i := 0; i < pairs; i++ {
		buy, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
			MarketID: w.marketID, AccountID: w.buyerID, ClientOrderID: "ls-buy-" + string(rune('a'+i)),
			Symbol: w.symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
			TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
		})
		if err != nil {
			t.Fatalf("submit buy %d: %v", i, err)
		}
		sell, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
			MarketID: w.marketID, AccountID: w.sellerID, ClientOrderID: "ls-sell-" + string(rune('a'+i)),
			Symbol: w.symbol, Side: domain.SideSell, OrderType: domain.OrderTypeLimit,
			TIF: domain.TIFDay, PriceCents: 1000, Qty: 100,
		})
		if err != nil {
			t.Fatalf("submit sell %d: %v", i, err)
		}
		if buy.Status != domain.StatusQueued || sell.Status != domain.StatusQueued {
			t.Fatalf("orders not queued: buy=%+v sell=%+v", buy, sell)
		}
	}
	if _, err := host.ProcessAll(ctx, 0); err != nil {
		t.Fatalf("process orders: %v", err)
	}
	var pending int
	if err := svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.settlement_tasks WHERE status='pending'`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	return pending
}

func TestLeasedSettlerTakeoverDrainsTasksInOrder(t *testing.T) {
	ctx := context.Background()
	w := newTestWorld(t, engine.PhasePreOpen, "2026-12-24")
	mustSetPhase(t, ctx, w.svc, w.marketID, engine.PhaseContinuous)
	pendingBefore := setupPendingSettlementTasks(t, w, 2)
	if pendingBefore != 6 {
		t.Fatalf("pending tasks = %d want 6", pendingBefore)
	}

	// Another live leader holds the shard lease: this settler must stay idle.
	holderEpoch, acquired, err := AcquireRoleLease(ctx, w.svc.Pool, "settler", w.marketID, 0, "settler-holder", 500*time.Millisecond)
	if err != nil || !acquired || holderEpoch != 1 {
		t.Fatalf("seed holder lease = %d/%v/%v", holderEpoch, acquired, err)
	}
	settler := NewLeasedSettler(w.svc.Pool, "settler-b", 500*time.Millisecond, nil)
	n, events, err := settler.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce while lease held: %v", err)
	}
	if n != 0 {
		t.Fatalf("processed %d tasks while lease held by another leader", n)
	}
	for _, ev := range events {
		if ev.Action == "acquired" {
			t.Fatalf("idle settler reported acquired event: %+v", ev)
		}
	}
	var leader string
	var epoch int64
	if err := w.svc.Pool.QueryRow(ctx, `
		SELECT leader_id, epoch FROM market.role_leases
		WHERE role='settler' AND market_id=$1 AND shard_id=0`, uuidParam(w.marketID)).Scan(&leader, &epoch); err != nil {
		t.Fatal(err)
	}
	if leader != "settler-holder" || epoch != 1 {
		t.Fatalf("lease after idle attempt = %s epoch %d, want settler-holder/1", leader, epoch)
	}

	// Holder disappears (lease expires): the standby takes over, epoch+1, and
	// drains every pending task in order.
	if _, err := w.svc.Pool.Exec(ctx, `
		UPDATE market.role_leases SET expires_at = now() - interval '1 second'
		WHERE role='settler' AND market_id=$1 AND shard_id=0`, uuidParam(w.marketID)); err != nil {
		t.Fatal(err)
	}
	n, events, err = settler.RunOnce(ctx)
	if err != nil {
		t.Fatalf("takeover RunOnce: %v", err)
	}
	if n != pendingBefore {
		t.Fatalf("takeover processed %d tasks, want %d", n, pendingBefore)
	}
	acquiredEpoch := int64(0)
	for _, ev := range events {
		if ev.Action == "acquired" && ev.ShardID == 0 {
			acquiredEpoch = ev.Epoch
		}
	}
	if acquiredEpoch != 2 {
		t.Fatalf("takeover acquired epoch = %d, want 2 (events=%+v)", acquiredEpoch, events)
	}
	var pendingAfter, settledEvents int
	if err := w.svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.settlement_tasks WHERE status='pending'`).Scan(&pendingAfter); err != nil {
		t.Fatal(err)
	}
	if err := w.svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.settled_events`).Scan(&settledEvents); err != nil {
		t.Fatal(err)
	}
	if pendingAfter != 0 || settledEvents != pendingBefore {
		t.Fatalf("after drain pending=%d settled_events=%d want 0/%d", pendingAfter, settledEvents, pendingBefore)
	}
	var tradeSettled int
	if err := w.svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.trades WHERE settlement_status='settled'`).Scan(&tradeSettled); err != nil {
		t.Fatal(err)
	}
	if tradeSettled != 2 {
		t.Fatalf("settled trades = %d want 2", tradeSettled)
	}
	assertReconciles(t, ctx, w.svc, w.marketID)

	// With no pending tasks the settler releases its shard lease.
	_, events, err = settler.RunOnce(ctx)
	if err != nil {
		t.Fatalf("idle RunOnce: %v", err)
	}
	released := false
	for _, ev := range events {
		if ev.Action == "released" && ev.ShardID == 0 {
			released = true
		}
	}
	if !released {
		t.Fatalf("expected released event after drain, got %+v", events)
	}
}

func TestLeasedSettlerFencingRejectsStaleLeader(t *testing.T) {
	ctx := context.Background()
	w := newTestWorld(t, engine.PhasePreOpen, "2026-12-24")
	mustSetPhase(t, ctx, w.svc, w.marketID, engine.PhaseContinuous)
	pendingBefore := setupPendingSettlementTasks(t, w, 1)
	if pendingBefore != 3 {
		t.Fatalf("pending tasks = %d want 3", pendingBefore)
	}
	ttl := 5 * time.Second
	staleEpoch, acquired, err := AcquireRoleLease(ctx, w.svc.Pool, "settler", w.marketID, 0, "settler-stale", 100*time.Millisecond)
	if err != nil || !acquired || staleEpoch != 1 {
		t.Fatalf("stale acquire = %d/%v/%v", staleEpoch, acquired, err)
	}
	if _, err := w.svc.Pool.Exec(ctx, `
		UPDATE market.role_leases SET expires_at = now() - interval '1 second'
		WHERE role='settler' AND market_id=$1 AND shard_id=0`, uuidParam(w.marketID)); err != nil {
		t.Fatal(err)
	}
	ownerEpoch, acquired, err := AcquireRoleLease(ctx, w.svc.Pool, "settler", w.marketID, 0, "settler-owner", ttl)
	if err != nil || !acquired || ownerEpoch != 2 {
		t.Fatalf("owner acquire = %d/%v/%v", ownerEpoch, acquired, err)
	}
	// The stale leader's task transaction must be rejected by fencing and
	// leave the queue untouched.
	if n, err := processNextLeasedTask(ctx, w.svc.Pool, "settler-stale", w.marketID, 0, staleEpoch, ttl); !errors.Is(err, ErrRoleLeaseLost) || n != 0 {
		t.Fatalf("stale processNextLeasedTask = n %d err %v, want 0/ErrRoleLeaseLost", n, err)
	}
	var pending int
	var settledEvents int
	if err := w.svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.settlement_tasks WHERE status='pending'`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if err := w.svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.settled_events`).Scan(&settledEvents); err != nil {
		t.Fatal(err)
	}
	if pending != pendingBefore || settledEvents != 0 {
		t.Fatalf("stale leader changed queue: pending=%d settled_events=%d", pending, settledEvents)
	}
	// The lease owner processes exactly one task per call in engine_seq order.
	n, err := processNextLeasedTask(ctx, w.svc.Pool, "settler-owner", w.marketID, 0, ownerEpoch, ttl)
	if err != nil || n != 1 {
		t.Fatalf("owner processNextLeasedTask = n %d err %v, want 1/nil", n, err)
	}
	if err := w.svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.settlement_tasks WHERE status='pending'`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != pendingBefore-1 {
		t.Fatalf("pending after one owner task = %d want %d", pending, pendingBefore-1)
	}
	// A restarted owner role with the same id takes over its own live lease
	// (epoch+1) and finishes the remaining tasks.
	settler := NewLeasedSettler(w.svc.Pool, "settler-owner", ttl, nil)
	n, _, err = settler.RunOnce(ctx)
	if err != nil {
		t.Fatalf("owner RunOnce: %v", err)
	}
	if n != pendingBefore-1 {
		t.Fatalf("owner drained %d tasks want %d", n, pendingBefore-1)
	}
	var pendingAfter int
	if err := w.svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.settlement_tasks WHERE status='pending'`).Scan(&pendingAfter); err != nil {
		t.Fatal(err)
	}
	if pendingAfter != 0 {
		t.Fatalf("pending tasks after drain = %d", pendingAfter)
	}
	assertReconciles(t, ctx, w.svc, w.marketID)
}

func TestLeasedSettlerRespectsStaticShardFilter(t *testing.T) {
	ctx := context.Background()
	w := newTestWorld(t, engine.PhasePreOpen, "2026-12-24")
	mustSetPhase(t, ctx, w.svc, w.marketID, engine.PhaseContinuous)
	if pending := setupPendingSettlementTasks(t, w, 1); pending != 3 {
		t.Fatalf("pending tasks = %d want 3", pending)
	}
	other := NewLeasedSettler(w.svc.Pool, "settler-other", time.Second, []int32{1})
	n, _, err := other.RunOnce(ctx)
	if err != nil || n != 0 {
		t.Fatalf("filtered settler processed %d err %v, want 0/nil", n, err)
	}
	var pending int
	if err := w.svc.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.settlement_tasks WHERE status='pending'`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 3 {
		t.Fatalf("filtered settler consumed tasks: pending=%d", pending)
	}
	target := NewLeasedSettler(w.svc.Pool, "settler-target", time.Second, []int32{0})
	n, _, err = target.RunOnce(ctx)
	if err != nil || n != 3 {
		t.Fatalf("target settler processed %d err %v, want 3/nil", n, err)
	}
	assertReconciles(t, ctx, w.svc, w.marketID)
}
