package marketpg

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// LocalWorker drives the deterministic engine and settlement queue for all
// shards of a market inside one process. S1d uses it for the single-node API
// skeleton (daily close / admin operations); S1e splits these roles into
// separate processes.
type LocalWorker struct {
	Pool          *pgxpool.Pool
	LeaderID      string
	LeaseTTL      time.Duration
	SnapshotEvery int
}

// NewLocalWorker creates a single-node engine + settler driver.
func NewLocalWorker(pool *pgxpool.Pool) *LocalWorker {
	return &LocalWorker{
		Pool:          pool,
		LeaderID:      "local-" + NewUUID(),
		LeaseTTL:      10 * time.Second,
		SnapshotEvery: 100,
	}
}

// Drain processes all pending engine commands and then all pending settlement
// tasks for a market. It returns ErrClosePending if a shard lease is held by
// another leader (retry after that leader drains or its lease expires).
func (w *LocalWorker) Drain(ctx context.Context, marketID string) error {
	if _, err := UUIDString(marketID); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	rows, err := w.Pool.Query(ctx, `
		SELECT DISTINCT shard_id FROM market.market_symbols WHERE market_id=$1 ORDER BY shard_id`,
		uuidParam(marketID))
	if err != nil {
		return err
	}
	var shards []int
	for rows.Next() {
		var sh int
		if err := rows.Scan(&sh); err != nil {
			rows.Close()
			return err
		}
		shards = append(shards, sh)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, shard := range shards {
		host, err := NewEngineHost(w.Pool, EngineHostConfig{
			MarketID: marketID, ShardID: shard,
			LeaderID:      fmt.Sprintf("%s-s%d", w.LeaderID, shard),
			LeaseTTL:      w.LeaseTTL,
			SnapshotEvery: w.SnapshotEvery,
		})
		if err != nil {
			return err
		}
		if _, err := host.AcquireLease(ctx); err != nil {
			if errors.Is(err, ErrLeaseLost) {
				return fmt.Errorf("%w: shard %d lease held by another leader", ErrClosePending, shard)
			}
			return err
		}
		if err := host.LoadEngine(ctx); err != nil {
			_ = host.ReleaseLease(ctx)
			return err
		}
		if _, err := host.ProcessAll(ctx, 0); err != nil {
			_ = host.ReleaseLease(ctx)
			return err
		}
		if err := host.ReleaseLease(ctx); err != nil {
			return err
		}
	}
	settler := NewSettler(w.Pool)
	for {
		n, err := settler.ProcessAll(ctx)
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
	}
}
