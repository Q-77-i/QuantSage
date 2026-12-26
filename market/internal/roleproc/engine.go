package roleproc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"quantsage/market/internal/marketpg"
)

type shardKey struct {
	market string
	shard  int
}

// parseShardFilter parses the optional MARKET_ENGINE_SHARDS filter (comma
// separated non-negative shard ids). Empty means all shards (legacy behavior).
func parseShardFilter(raw string) (map[int]bool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	out := map[int]bool{}
	for _, part := range strings.Split(raw, ",") {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("invalid MARKET_ENGINE_SHARDS entry %q", p)
		}
		out[n] = true
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("MARKET_ENGINE_SHARDS has no shard ids")
	}
	return out, nil
}

func pendingShards(ctx context.Context, pool *pgxpool.Pool, allowed map[int]bool) ([]shardKey, error) {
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
		if allowed != nil && !allowed[k.shard] {
			continue
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// engineBatchHost is the subset of *marketpg.EngineHost used by the engine
// role's batch drain loop.
type engineBatchHost interface {
	RenewLease(context.Context) error
	ProcessAll(context.Context, int) (int, error)
}

// drainPendingBatches processes pending commands in batches and renews the
// shard lease before every batch. Renewing only once per poll tick lets a
// sustained backlog outlive the lease TTL (observed on the S3b cloud host:
// lease loss + fencing reload every ~10s while backlog kept the inner loop
// busy), so renewal must happen inside this loop.
func drainPendingBatches(ctx context.Context, host engineBatchHost, batch int) error {
	for {
		if err := host.RenewLease(ctx); err != nil {
			return err
		}
		n, err := host.ProcessAll(ctx, batch)
		if err != nil {
			return err
		}
		if n < batch {
			return nil
		}
	}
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
	shardFilter, err := parseShardFilter(os.Getenv("MARKET_ENGINE_SHARDS"))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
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
		pending, err := pendingShards(ctx, pool, shardFilter)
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
			if err := drainPendingBatches(ctx, host, batch); err != nil {
				if errors.Is(err, marketpg.ErrLeaseLost) {
					delete(hosts, key)
					logger.Info("engine fencing rejected stale leader", "leader", leaderID, "market", key.market, "shard", key.shard)
				} else if ctx.Err() == nil {
					logger.Warn("engine process failed", "market", key.market, "shard", key.shard, "error", err.Error())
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
