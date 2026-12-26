package marketpg

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// LeasedShard identifies one market shard settlement queue.
type LeasedShard struct {
	MarketID string
	ShardID  int
}

// SettlerLeaseEvent reports a lease transition observed by a LeasedSettler.
type SettlerLeaseEvent struct {
	Action   string // acquired | lost | released
	MarketID string
	ShardID  int
	Epoch    int64
}

// LeasedSettler is the multi-instance settler worker. It claims per
// (market_id, shard_id) role leases, processes only shards it owns, fences each
// task transaction against the lease row (which also blocks a competing leader
// until the transaction finishes), and keeps per-shard engine_seq order.
// The legacy Settler (used by LocalWorker and existing tests) is unchanged.
type LeasedSettler struct {
	Pool     *pgxpool.Pool
	LeaderID string
	TTL      time.Duration
	Shards   []int32 // optional static filter; empty means all shards

	held map[LeasedShard]int64
}

// NewLeasedSettler creates a leased settler worker.
func NewLeasedSettler(pool *pgxpool.Pool, leaderID string, ttl time.Duration, shards []int32) *LeasedSettler {
	return &LeasedSettler{
		Pool: pool, LeaderID: leaderID, TTL: ttl, Shards: shards,
		held: map[LeasedShard]int64{},
	}
}

func (s *LeasedSettler) ttl() time.Duration { return normalizeRoleLeaseTTL(s.TTL) }

func (s *LeasedSettler) shardAllowed(shardID int) bool {
	if len(s.Shards) == 0 {
		return true
	}
	for _, id := range s.Shards {
		if int(id) == shardID {
			return true
		}
	}
	return false
}

func pendingSettlementShards(ctx context.Context, pool *pgxpool.Pool, allowed func(int) bool) ([]LeasedShard, error) {
	rows, err := pool.Query(ctx, `
		SELECT DISTINCT market_id::text, shard_id
		FROM market.settlement_tasks
		WHERE status='pending'
		ORDER BY 1, 2`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LeasedShard
	for rows.Next() {
		var k LeasedShard
		if err := rows.Scan(&k.MarketID, &k.ShardID); err != nil {
			return nil, err
		}
		if allowed != nil && !allowed(k.ShardID) {
			continue
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func sortedShards(m map[LeasedShard]int64) []LeasedShard {
	keys := make([]LeasedShard, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].MarketID != keys[j].MarketID {
			return keys[i].MarketID < keys[j].MarketID
		}
		return keys[i].ShardID < keys[j].ShardID
	})
	return keys
}

// RunOnce discovers pending shards, acquires/renews their leases, releases
// leases for shards with no pending work, and drains pending tasks for held
// shards in order. It returns the number of tasks applied and lease events.
func (s *LeasedSettler) RunOnce(ctx context.Context) (int, []SettlerLeaseEvent, error) {
	keys, err := pendingSettlementShards(ctx, s.Pool, s.shardAllowed)
	if err != nil {
		return 0, nil, err
	}
	pending := make(map[LeasedShard]bool, len(keys))
	for _, k := range keys {
		pending[k] = true
	}
	var events []SettlerLeaseEvent

	// Release leases for shards that no longer have pending tasks.
	for _, k := range sortedShards(s.held) {
		if pending[k] {
			continue
		}
		epoch := s.held[k]
		if err := ReleaseRoleLease(ctx, s.Pool, "settler", k.MarketID, k.ShardID, s.LeaderID, epoch); err != nil {
			return 0, events, err
		}
		delete(s.held, k)
		events = append(events, SettlerLeaseEvent{Action: "released", MarketID: k.MarketID, ShardID: k.ShardID, Epoch: epoch})
	}

	// Acquire or renew leases for pending shards.
	for _, k := range keys {
		if ctx.Err() != nil {
			return 0, events, ctx.Err()
		}
		if epoch, ok := s.held[k]; ok {
			renewed, err := RenewRoleLease(ctx, s.Pool, "settler", k.MarketID, k.ShardID, s.LeaderID, epoch, s.ttl())
			if err != nil {
				return 0, events, err
			}
			if !renewed {
				delete(s.held, k)
				events = append(events, SettlerLeaseEvent{Action: "lost", MarketID: k.MarketID, ShardID: k.ShardID, Epoch: epoch})
			}
			continue
		}
		epoch, acquired, err := AcquireRoleLease(ctx, s.Pool, "settler", k.MarketID, k.ShardID, s.LeaderID, s.ttl())
		if err != nil {
			return 0, events, err
		}
		if !acquired {
			continue
		}
		s.held[k] = epoch
		events = append(events, SettlerLeaseEvent{Action: "acquired", MarketID: k.MarketID, ShardID: k.ShardID, Epoch: epoch})
	}

	// Drain tasks for held shards; each task transaction fences itself.
	processed := 0
	for _, k := range sortedShards(s.held) {
		if ctx.Err() != nil {
			return processed, events, ctx.Err()
		}
		epoch := s.held[k]
		for {
			n, err := processNextLeasedTask(ctx, s.Pool, s.LeaderID, k.MarketID, k.ShardID, epoch, s.ttl())
			if errors.Is(err, ErrRoleLeaseLost) {
				delete(s.held, k)
				events = append(events, SettlerLeaseEvent{Action: "lost", MarketID: k.MarketID, ShardID: k.ShardID, Epoch: epoch})
				break
			}
			if err != nil {
				return processed, events, err
			}
			if n == 0 {
				break
			}
			processed += n
		}
	}
	return processed, events, nil
}

// ReleaseAll releases every held shard lease (best effort on graceful stop).
func (s *LeasedSettler) ReleaseAll(ctx context.Context) {
	for _, k := range sortedShards(s.held) {
		_ = ReleaseRoleLease(ctx, s.Pool, "settler", k.MarketID, k.ShardID, s.LeaderID, s.held[k])
		delete(s.held, k)
	}
}

// processNextLeasedTask applies at most one pending task for the given shard
// inside a transaction that first fences + renews the role lease row. Because
// the fence UPDATE locks the lease row, a competing leader cannot acquire the
// lease (and increment epoch) until this transaction finishes; a stale leader
// whose lease expired gets ErrRoleLeaseLost and writes nothing.
func processNextLeasedTask(ctx context.Context, pool *pgxpool.Pool, leaderID, marketID string, shardID int, epoch int64, ttl time.Duration) (int, error) {
	tx, err := beginTx(ctx, pool)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := FenceAndRenewRoleLeaseTx(ctx, tx, "settler", marketID, shardID, leaderID, epoch, ttl); err != nil {
		return 0, err
	}
	var task settlementTask
	err = tx.QueryRow(ctx, `
		SELECT id, market_id::text, shard_id, engine_seq, event_id::text, engine_event_id,
		       task_type, COALESCE(trade_id::text, ''), COALESCE(order_id::text, '')
		FROM market.settlement_tasks
		WHERE status='pending' AND market_id=$1 AND shard_id=$2
		ORDER BY engine_seq, id
		LIMIT 1
		FOR UPDATE SKIP LOCKED`,
		uuidParam(marketID), shardID).Scan(
		&task.ID, &task.MarketID, &task.ShardID, &task.EngineSeq, &task.EventID,
		&task.EngineEventID, &task.TaskType, &task.TradeID, &task.OrderID)
	if errors.Is(err, pgx.ErrNoRows) {
		if err := tx.Commit(ctx); err != nil {
			return 0, err
		}
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	settler := &Settler{Pool: pool}
	if err := applyClaimedTask(ctx, tx, settler, &task); err != nil {
		_ = tx.Rollback(ctx)
		recordSettlementFailure(ctx, pool, task.ID, err)
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return 1, nil
}
