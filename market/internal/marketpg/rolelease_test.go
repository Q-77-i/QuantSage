package marketpg

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRoleLeaseAcquireRenewTakeoverAndFencing(t *testing.T) {
	pool := newTestDB(t)
	ctx := context.Background()
	ttl := 500 * time.Millisecond

	epoch, acquired, err := AcquireRoleLease(ctx, pool, "controller", "", -1, "c1", ttl)
	if err != nil || !acquired || epoch != 1 {
		t.Fatalf("acquire c1 = epoch %d acquired %v err %v, want 1/true/nil", epoch, acquired, err)
	}
	// Another leader cannot take a live lease.
	if _, acquired, err := AcquireRoleLease(ctx, pool, "controller", "", -1, "c2", ttl); err != nil || acquired {
		t.Fatalf("acquire c2 while held = acquired %v err %v, want false/nil", acquired, err)
	}
	renewed, err := RenewRoleLease(ctx, pool, "controller", "", -1, "c1", epoch, ttl)
	if err != nil || !renewed {
		t.Fatalf("renew c1 = %v err %v, want true", renewed, err)
	}
	if renewed, err := RenewRoleLease(ctx, pool, "controller", "", -1, "c1", epoch+1, ttl); err != nil || renewed {
		t.Fatalf("renew wrong epoch = %v err %v, want false", renewed, err)
	}

	// Expire the lease: a new leader takes over and increments epoch.
	if _, err := pool.Exec(ctx, `UPDATE market.role_leases SET expires_at = now() - interval '1 second' WHERE role='controller'`); err != nil {
		t.Fatal(err)
	}
	epoch2, acquired, err := AcquireRoleLease(ctx, pool, "controller", "", -1, "c2", ttl)
	if err != nil || !acquired || epoch2 != 2 {
		t.Fatalf("takeover c2 = epoch %d acquired %v err %v, want 2/true/nil", epoch2, acquired, err)
	}
	if renewed, err := RenewRoleLease(ctx, pool, "controller", "", -1, "c1", epoch, ttl); err != nil || renewed {
		t.Fatalf("stale renew c1 = %v err %v, want false", renewed, err)
	}

	// Fencing inside a transaction rejects the stale leader and accepts the owner.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := FenceAndRenewRoleLeaseTx(ctx, tx, "controller", "", -1, "c1", epoch, ttl); !errors.Is(err, ErrRoleLeaseLost) {
		t.Fatalf("stale fencing err = %v, want ErrRoleLeaseLost", err)
	}
	_ = tx.Rollback(ctx)

	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := FenceAndRenewRoleLeaseTx(ctx, tx, "controller", "", -1, "c2", epoch2, ttl); err != nil {
		t.Fatalf("owner fencing: %v", err)
	}
	_ = tx.Rollback(ctx)

	// Per-shard settler leases are independent across shards and markets.
	marketID := NewUUID()
	s0, ok, err := AcquireRoleLease(ctx, pool, "settler", marketID, 0, "set-a", ttl)
	if err != nil || !ok || s0 != 1 {
		t.Fatalf("settler shard 0 = %d/%v/%v", s0, ok, err)
	}
	s1, ok, err := AcquireRoleLease(ctx, pool, "settler", marketID, 1, "set-b", ttl)
	if err != nil || !ok || s1 != 1 {
		t.Fatalf("settler shard 1 = %d/%v/%v", s1, ok, err)
	}
	if _, ok, err := AcquireRoleLease(ctx, pool, "settler", marketID, 0, "set-b", ttl); err != nil || ok {
		t.Fatalf("other leader acquired held settler shard: ok=%v err=%v", ok, err)
	}

	// Release frees the lease immediately for the next leader.
	if err := ReleaseRoleLease(ctx, pool, "controller", "", -1, "c2", epoch2); err != nil {
		t.Fatal(err)
	}
	epoch3, acquired, err := AcquireRoleLease(ctx, pool, "controller", "", -1, "c1", ttl)
	if err != nil || !acquired || epoch3 != 3 {
		t.Fatalf("acquire after release = epoch %d acquired %v err %v, want 3/true/nil", epoch3, acquired, err)
	}

	leases, err := ListRoleLeases(ctx, pool)
	if err != nil {
		t.Fatalf("list role leases: %v", err)
	}
	if len(leases) != 3 {
		t.Fatalf("role lease rows = %d want 3: %+v", len(leases), leases)
	}
	// Sorted by (role, market_id, shard_id): controller, settler shard 0, settler shard 1.
	if leases[0].Role != "controller" || leases[0].MarketID != GlobalRoleMarketID || leases[0].ShardID != -1 ||
		leases[0].LeaderID != "c1" || leases[0].Epoch != 3 || leases[0].ExpiresAt == nil || leases[0].UpdatedAt == nil {
		t.Fatalf("unexpected controller lease view: %+v", leases[0])
	}
	if leases[1].Role != "settler" || leases[1].MarketID != marketID || leases[1].ShardID != 0 ||
		leases[2].Role != "settler" || leases[2].ShardID != 1 {
		t.Fatalf("unexpected settler lease order: %+v", leases)
	}
}
