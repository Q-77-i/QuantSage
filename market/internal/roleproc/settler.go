package roleproc

import (
	"context"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"quantsage/market/internal/marketpg"
)

func runSettler(ctx context.Context, stdout, stderr io.Writer) int {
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
	id := strings.TrimSpace(os.Getenv("MARKET_SETTLER_ID"))
	if id == "" {
		id = "settler-" + marketpg.NewUUID()
	}
	poll := envDurationMS("MARKET_SETTLER_POLL_MS", 100*time.Millisecond)
	shardFilter, err := parseShardFilter(os.Getenv("MARKET_SETTLER_SHARDS"))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	var shards []int32
	for shard := range shardFilter {
		shards = append(shards, int32(shard))
	}
	sort.Slice(shards, func(i, j int) bool { return shards[i] < shards[j] })
	settler := marketpg.NewLeasedSettler(pool, id, roleLeaseTTL(), shards)
	defer releaseWithFreshContext(func(c context.Context) error {
		settler.ReleaseAll(c)
		return nil
	})
	fmt.Fprintf(stdout, "READY settler %s\n", id)
	for {
		if ctx.Err() != nil {
			return 0
		}
		n, events, err := settler.RunOnce(ctx)
		for _, ev := range events {
			switch ev.Action {
			case "acquired":
				logger.Info("settler lease acquired", "leader", id, "market", ev.MarketID, "shard", ev.ShardID, "epoch", ev.Epoch)
			case "lost":
				logger.Info("settler lease lost", "leader", id, "market", ev.MarketID, "shard", ev.ShardID, "epoch", ev.Epoch)
			case "released":
				logger.Info("settler lease released", "leader", id, "market", ev.MarketID, "shard", ev.ShardID, "epoch", ev.Epoch)
			}
		}
		if err != nil {
			if ctx.Err() != nil {
				return 0
			}
			logger.Warn("settler process failed", "error", err.Error(), "processed", n)
			select {
			case <-ctx.Done():
				return 0
			case <-time.After(poll):
			}
			continue
		}
		if n > 0 {
			continue
		}
		select {
		case <-ctx.Done():
			return 0
		case <-time.After(poll):
		}
	}
}
