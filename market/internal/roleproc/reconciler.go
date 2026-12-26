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
	lease := newSingletonLease(pool, "reconciler", id, roleLeaseTTL(), logger)
	defer lease.releaseOnExit()
	first := true
	fmt.Fprintf(stdout, "READY reconciler %s\n", id)
	runOnce := func(c context.Context) {
		rows, err := pool.Query(c, `
			SELECT m.id::text FROM market.markets m
			JOIN market.trading_days td ON td.market_id=m.id AND td.trade_date=m.trade_date
			WHERE m.status <> 'draft'
			  AND NOT (m.phase='closed' AND td.status NOT IN ('closed','settled'))
			  AND NOT EXISTS (SELECT 1 FROM market.engine_commands ec WHERE ec.market_id=m.id AND ec.status='pending')
			  AND NOT EXISTS (SELECT 1 FROM market.settlement_tasks st WHERE st.market_id=m.id AND st.status='pending')
			ORDER BY m.id`)
		if err != nil {
			if c.Err() == nil {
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
			if c.Err() != nil {
				return
			}
			res, err := rec.Run(c, mid, "", scope, "reconciler:"+id)
			if err != nil {
				if c.Err() == nil {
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
		if ctx.Err() != nil {
			return 0
		}
		// Keep the leadership context (and its heartbeat) alive across the
		// reconcile interval; default interval 30s > lease TTL 10s, so sleeping
		// outside lead() let the lease expire between ticks.
		ran, err := lease.lead(ctx, func(c context.Context) {
			runOnce(c)
			select {
			case <-c.Done():
			case <-time.After(interval):
			}
		})
		if err != nil && ctx.Err() == nil {
			logger.Warn("reconciler lease error", "error", err.Error())
		}
		if ran {
			continue
		}
		wait := time.Second
		if interval < wait {
			wait = interval
		}
		select {
		case <-ctx.Done():
			return 0
		case <-time.After(wait):
		}
	}
}
