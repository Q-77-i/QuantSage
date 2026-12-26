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

func runAI(ctx context.Context, stdout, stderr io.Writer) int {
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
	id := strings.TrimSpace(os.Getenv("MARKET_AI_ID"))
	if id == "" {
		id = "ai-" + marketpg.NewUUID()
	}
	poll := envDurationMS("MARKET_AI_POLL_MS", 500*time.Millisecond)
	runner := marketpg.NewAIRunner(pool)
	lease := newSingletonLease(pool, "ai", id, roleLeaseTTL(), logger)
	defer lease.releaseOnExit()
	fmt.Fprintf(stdout, "READY ai %s\n", id)
	tick := func(c context.Context) {
		ids, err := runner.MarketsWithActiveAI(c)
		if err != nil {
			if c.Err() == nil {
				logger.Warn("ai list markets failed", "error", err.Error())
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
					logger.Warn("ai run market failed", "market", marketID, "error", err.Error())
				}
				continue
			}
			if res.Decisions > 0 && (res.Placed > 0 || res.Cancelled > 0 || res.Rejected > 0 || res.Errors > 0) {
				logger.Info("ai cycle", "market", marketID, "trade_date", res.TradeDate,
					"ais", res.AIs, "decisions", res.Decisions, "placed", res.Placed,
					"rejected", res.Rejected, "cancelled", res.Cancelled, "errors", res.Errors)
			}
			if res.LastError != "" {
				logger.Warn("ai last error", "market", marketID, "error", res.LastError)
			}
		}
	}
	for {
		if ctx.Err() != nil {
			return 0
		}
		if _, err := lease.lead(ctx, tick); err != nil && ctx.Err() == nil {
			logger.Warn("ai lease error", "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return 0
		case <-time.After(poll):
		}
	}
}
