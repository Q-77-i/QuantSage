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

func runStrategy(ctx context.Context, stdout, stderr io.Writer) int {
	dsn, ok := requiredEnv(stderr, "MARKET_DATABASE_URL")
	if !ok {
		return 2
	}
	endpoint, ok := requiredEnv(stderr, "MARKET_STRATEGY_ENDPOINT")
	if !ok {
		return 2
	}
	pool, ok := openPool(ctx, dsn, stdout, stderr)
	if !ok {
		return 1
	}
	defer pool.Close()
	logger := newLogger(stderr)
	id := strings.TrimSpace(os.Getenv("MARKET_STRATEGY_ID"))
	if id == "" {
		id = "strategy-" + marketpg.NewUUID()
	}
	poll := envDurationMS("MARKET_STRATEGY_POLL_MS", 500*time.Millisecond)
	timeout := envDurationMS("MARKET_STRATEGY_TIMEOUT_MS", 30*time.Second)
	token := strings.TrimSpace(os.Getenv("MARKET_INTERNAL_TOKEN"))
	client := marketpg.NewHTTPStrategyClient(endpoint, token, timeout)
	runner := marketpg.NewStrategyRunner(pool, client)
	lease := newSingletonLease(pool, "strategy", id, roleLeaseTTL(), logger)
	defer lease.releaseOnExit()
	fmt.Fprintf(stdout, "READY strategy %s\n", id)
	tick := func(c context.Context) {
		ids, err := runner.MarketsWithPendingStrategy(c)
		if err != nil {
			if c.Err() == nil {
				logger.Warn("strategy list markets failed", "error", err.Error())
			}
			return
		}
		for _, marketID := range ids {
			if c.Err() != nil {
				return
			}
			res, err := runner.RunMarket(c, marketID)
			if err != nil {
				if c.Err() == nil {
					logger.Warn("strategy run market failed", "market", marketID, "error", err.Error())
				}
				continue
			}
			if res.Ran > 0 || res.Failed > 0 || res.Errors > 0 {
				logger.Info("strategy cycle", "market", marketID, "trade_date", res.TradeDate,
					"bindings", res.Bindings, "ran", res.Ran, "failed", res.Failed,
					"placed", res.Placed, "rejected", res.Rejected, "errors", res.Errors)
			}
			if res.LastError != "" {
				logger.Warn("strategy last error", "market", marketID, "error", res.LastError)
			}
		}
	}
	for {
		if ctx.Err() != nil {
			return 0
		}
		if _, err := lease.lead(ctx, tick); err != nil && ctx.Err() == nil {
			logger.Warn("strategy lease error", "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return 0
		case <-time.After(poll):
		}
	}
}
