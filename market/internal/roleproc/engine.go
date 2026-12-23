package roleproc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"quantsage/market/internal/marketpg"
)

type shardKey struct {
	market string
	shard  int
}

func pendingShards(ctx context.Context, pool *pgxpool.Pool) ([]shardKey, error) {
	rows, err := pool.Query(ctx, `
		SELECT DISTINCT market_id::text, shard_id FROM market.engine_commands
		WHERE status='pending' ORDER BY market_id, shard_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []shardKey
	for rows.Next() {
		var k shardKey
		if err := rows.Scan(&k.market, &k.shard); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func runEngine(ctx context.Context, stdout, stderr io.Writer) int {
	dsn, ok := requiredEnv(stderr, "MARKET_DATABASE_URL")
	if !ok {
		return 2
	}
	pool, ok := openPool(ctx, dsn, stdout, stderr)
	if !ok {
		return 1
	}
	defer pool.Close()
	logger := newLogger(stderr)
	leaderID := strings.TrimSpace(os.Getenv("MARKET_ENGINE_ID"))
	if leaderID == "" {
		leaderID = "engine-" + marketpg.NewUUID()
	}
	leaseTTL := envDurationMS("MARKET_LEASE_TTL_MS", 10*time.Second)
	poll := envDurationMS("MARKET_ENGINE_POLL_MS", 100*time.Millisecond)
	snapshotEvery := envInt("MARKET_SNAPSHOT_EVERY", 100)
	batch := envInt("MARKET_ENGINE_BATCH", 100)
	hosts := map[shardKey]*marketpg.EngineHost{}
	defer func() {
		releaseWithFreshContext(func(c context.Context) error {
			for _, h := range hosts {
				_ = h.ReleaseLease(c)
			}
			return nil
		})
	}()
	tick := func() {
		pending, err := pendingShards(ctx, pool)
		if err != nil {
			if ctx.Err() == nil {
				logger.Warn("engine list pending shards failed", "error", err.Error())
			}
			return
		}
		keys := map[shardKey]bool{}
		for _, k := range pending {
			keys[k] = true
		}
		for k := range hosts {
			keys[k] = true
		}
		ordered := make([]shardKey, 0, len(keys))
		for k := range keys {
			ordered = append(ordered, k)
		}
		sort.Slice(ordered, func(i, j int) bool {
			if ordered[i].market != ordered[j].market {
				return ordered[i].market < ordered[j].market
			}
			return ordered[i].shard < ordered[j].shard
		})
		for _, key := range ordered {
			if ctx.Err() != nil {
				return
			}
			host := hosts[key]
			if host == nil {
				h, err := marketpg.NewEngineHost(pool, marketpg.EngineHostConfig{
					MarketID: key.market, ShardID: key.shard, LeaderID: leaderID,
					LeaseTTL: leaseTTL, SnapshotEvery: snapshotEvery,
				})
				if err != nil {
					logger.Warn("engine host init failed", "market", key.market, "shard", key.shard, "error", err.Error())
					continue
				}
				if _, err := h.AcquireLease(ctx); err != nil {
					if !errors.Is(err, marketpg.ErrLeaseLost) && ctx.Err() == nil {
						logger.Warn("engine acquire lease failed", "market", key.market, "shard", key.shard, "error", err.Error())
					}
					continue
				}
				hosts[key] = h
				host = h
				logger.Info("engine lease acquired", "leader", leaderID, "market", key.market, "shard", key.shard, "epoch", h.Epoch())
			} else if err := host.RenewLease(ctx); err != nil {
				if errors.Is(err, marketpg.ErrLeaseLost) {
					delete(hosts, key)
					logger.Info("engine lease lost", "leader", leaderID, "market", key.market, "shard", key.shard)
					continue
				}
				if ctx.Err() == nil {
					logger.Warn("engine renew lease failed", "market", key.market, "shard", key.shard, "error", err.Error())
				}
				continue
			}
			for {
				n, err := host.ProcessAll(ctx, batch)
				if err != nil {
					if errors.Is(err, marketpg.ErrLeaseLost) {
						delete(hosts, key)
						logger.Info("engine fencing rejected stale leader", "leader", leaderID, "market", key.market, "shard", key.shard)
					} else if ctx.Err() == nil {
						logger.Warn("engine process failed", "market", key.market, "shard", key.shard, "error", err.Error())
					}
					break
				}
				if n < batch {
					break
				}
			}
		}
	}
	fmt.Fprintf(stdout, "READY engine %s\n", leaderID)
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		tick()
		select {
		case <-ctx.Done():
			return 0
		case <-ticker.C:
		}
	}
}
