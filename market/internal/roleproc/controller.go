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

func runController(ctx context.Context, stdout, stderr io.Writer) int {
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
	id := strings.TrimSpace(os.Getenv("MARKET_CONTROLLER_ID"))
	if id == "" {
		id = "controller-" + marketpg.NewUUID()
	}
	poll := envDurationMS("MARKET_CONTROLLER_POLL_MS", 200*time.Millisecond)
	svc := marketpg.NewService(pool)
	lease := newSingletonLease(pool, "controller", id, roleLeaseTTL(), logger)
	defer lease.releaseOnExit()
	fmt.Fprintf(stdout, "READY controller %s\n", id)
	stepClock := func(c context.Context) {
		clockIDs, err := svc.MarketsWithClock(c)
		if err != nil {
			if c.Err() == nil {
				logger.Warn("controller list clock markets failed", "error", err.Error())
			}
			return
		}
		for _, marketID := range clockIDs {
			if c.Err() != nil {
				return
			}
			stepped, err := svc.StepTradingClock(c, marketID, "controller:"+id)
			if err != nil {
				if c.Err() == nil {
					logger.Warn("controller clock step failed", "market", marketID, "error", err.Error())
				}
				continue
			}
			if stepped {
				logger.Info("controller clock stepped", "market", marketID)
			}
		}
	}
	tick := func(c context.Context) {
		stepClock(c)
		ids, err := svc.MarketsAwaitingFinalize(c)
		if err != nil {
			if c.Err() == nil {
				logger.Warn("controller list markets failed", "error", err.Error())
			}
			return
		}
		for _, marketID := range ids {
			if c.Err() != nil {
				return
			}
			res, done, err := svc.FinalizeCloseDayIfReady(c, marketID, "controller:"+id)
			if err != nil {
				if c.Err() == nil {
					logger.Warn("controller finalize failed", "market", marketID, "error", err.Error())
				}
				continue
			}
			if done {
				logger.Info("controller finalized daily close", "market", marketID, "trade_date", res.TradeDate, "replayed", res.Replayed, "equity_rows", res.EquityRows)
			}
		}
		// A finalized day may immediately roll into the next day (auto_next_day).
		stepClock(c)
	}
	for {
		if ctx.Err() != nil {
			return 0
		}
		if _, err := lease.lead(ctx, tick); err != nil && ctx.Err() == nil {
			logger.Warn("controller lease error", "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return 0
		case <-time.After(poll):
		}
	}
}
