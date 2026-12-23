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

func runReconciler(ctx context.Context, stdout, stderr io.Writer) int {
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
	id := strings.TrimSpace(os.Getenv("MARKET_RECONCILER_ID"))
	if id == "" {
		id = "reconciler-" + marketpg.NewUUID()
	}
	interval := envDurationMS("MARKET_RECONCILE_INTERVAL_MS", 30*time.Second)
	rec := marketpg.NewReconciler(pool)
	first := true
	fmt.Fprintf(stdout, "READY reconciler %s\n", id)
	runOnce := func() {
		rows, err := pool.Query(ctx, `
			SELECT m.id::text FROM market.markets m
			JOIN market.trading_days td ON td.market_id=m.id AND td.trade_date=m.trade_date
			WHERE m.status <> 'draft'
			  AND NOT (m.phase='closed' AND td.status NOT IN ('closed','settled'))
			ORDER BY m.id`)
		if err != nil {
			if ctx.Err() == nil {
				logger.Warn("reconciler list markets failed", "error", err.Error())
			}
			return
		}
		var ids []string
		for rows.Next() {
			var mid string
			if err := rows.Scan(&mid); err != nil {
				rows.Close()
				logger.Warn("reconciler scan market failed", "error", err.Error())
				return
			}
			ids = append(ids, mid)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			logger.Warn("reconciler list markets failed", "error", err.Error())
			return
		}
		scope := "on_demand"
		if first {
			scope = "startup"
		}
		for _, mid := range ids {
			if ctx.Err() != nil {
				return
			}
			res, err := rec.Run(ctx, mid, "", scope, "reconciler:"+id)
			if err != nil {
				if ctx.Err() == nil {
					logger.Warn("reconciler run failed", "market", mid, "error", err.Error())
				}
				continue
			}
			if !res.Passed {
				logger.Warn("reconciler found breaks", "market", mid, "run_id", res.RunID, "breaks", len(res.Breaks))
			}
		}
		first = false
	}
	for {
		runOnce()
		select {
		case <-ctx.Done():
			return 0
		case <-time.After(interval):
		}
	}
}
