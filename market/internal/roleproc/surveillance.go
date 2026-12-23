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

func runSurveillance(ctx context.Context, stdout, stderr io.Writer) int {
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
	id := strings.TrimSpace(os.Getenv("MARKET_SURVEILLANCE_ID"))
	if id == "" {
		id = "surveillance-" + marketpg.NewUUID()
	}
	interval := envDurationMS("MARKET_SURVEILLANCE_INTERVAL_MS", 5*time.Second)
	surv := marketpg.NewSurveillance(pool)
	fmt.Fprintf(stdout, "READY surveillance %s\n", id)
	tick := func() {
		ids, err := marketpg.MarketsForSurveillance(ctx, pool)
		if err != nil {
			if ctx.Err() == nil {
				logger.Warn("surveillance list markets failed", "error", err.Error())
			}
			return
		}
		for _, marketID := range ids {
			if ctx.Err() != nil {
				return
			}
			report, err := surv.RunForMarket(ctx, marketID)
			if err != nil {
				if ctx.Err() == nil {
					logger.Warn("surveillance run failed", "market", marketID, "error", err.Error())
				}
				continue
			}
			if report.AlertCount > 0 {
				logger.Info("surveillance alerts", "market", marketID, "trade_date", report.TradeDate,
					"rows", len(report.Rows), "alerts", report.AlertCount)
			}
		}
	}
	for {
		tick()
		select {
		case <-ctx.Done():
			return 0
		case <-time.After(interval):
		}
	}
}
