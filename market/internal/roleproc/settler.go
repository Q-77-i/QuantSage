package roleproc

import (
	"context"
	"fmt"
	"io"
	"os"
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
	var settler *marketpg.Settler
	if shardFilter == nil {
		settler = marketpg.NewSettler(pool)
	} else {
		ids := make([]int, 0, len(shardFilter))
		for id := range shardFilter {
			ids = append(ids, id)
		}
		settler = marketpg.NewSettlerForShards(pool, ids)
	}
	fmt.Fprintf(stdout, "READY settler %s\n", id)
	for {
		n, err := settler.ProcessAll(ctx)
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
