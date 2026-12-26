package bench

import (
	"context"
	"encoding/csv"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type metricRow struct {
	category string
	scope    string
	metric   string
	value    float64
}

type platformMonitor interface {
	Sample(roles []string, bin string, dt time.Duration) []metricRow
}

const defaultMonitorRoles = "api,engine,settler,ai,controller,reconciler,surveillance,strategy"

type monitorOptions struct {
	out      string
	interval time.Duration
	dsn      string
	bin      string
	roles    []string
	duration time.Duration
}

func parseMonitorOptions(args []string, stderr io.Writer) (monitorOptions, int) {
	fs := flag.NewFlagSet("monitor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	opts := monitorOptions{}
	intervalRaw := "1s"
	durationRaw := "0s"
	rolesRaw := defaultMonitorRoles
	fs.StringVar(&opts.out, "out", "", "CSV output path (required)")
	fs.StringVar(&intervalRaw, "interval", intervalRaw, "sample interval (Go duration string)")
	fs.StringVar(&opts.dsn, "dsn", "", "PostgreSQL URL for pg metrics (optional)")
	fs.StringVar(&opts.bin, "bin", "market-core", "process binary basename to match")
	fs.StringVar(&rolesRaw, "roles", rolesRaw, "comma-separated role names to sample")
	fs.StringVar(&durationRaw, "duration", durationRaw, "run duration; 0 = until signal")
	if err := fs.Parse(args); err != nil {
		return opts, 2
	}
	iv, err := time.ParseDuration(intervalRaw)
	if err != nil || iv <= 0 {
		fmt.Fprintf(stderr, "invalid --interval %q\n", intervalRaw)
		return opts, 2
	}
	opts.interval = iv
	d, err := time.ParseDuration(durationRaw)
	if err != nil || d < 0 {
		fmt.Fprintf(stderr, "invalid --duration %q\n", durationRaw)
		return opts, 2
	}
	opts.duration = d
	if strings.TrimSpace(opts.out) == "" {
		fmt.Fprintln(stderr, "--out is required")
		return opts, 2
	}
	for _, raw := range strings.Split(rolesRaw, ",") {
		if r := strings.TrimSpace(raw); r != "" {
			opts.roles = append(opts.roles, r)
		}
	}
	if len(opts.roles) == 0 {
		fmt.Fprintln(stderr, "--roles must not be empty")
		return opts, 2
	}
	return opts, 0
}

// RunMonitor implements `market-bench monitor`: long-format CSV rows
// (ts,category,scope,metric,value) sampled every interval.
func RunMonitor(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	opts, code := parseMonitorOptions(args, stderr)
	if code != 0 {
		return code
	}
	if err := os.MkdirAll(filepath.Dir(opts.out), 0o755); err != nil {
		fmt.Fprintf(stderr, "create out dir: %v\n", err)
		return 1
	}
	f, err := os.Create(opts.out)
	if err != nil {
		fmt.Fprintf(stderr, "create out: %v\n", err)
		return 1
	}
	defer f.Close()
	w := csv.NewWriter(f)
	defer w.Flush()
	_ = w.Write([]string{"ts", "category", "scope", "metric", "value"})
	w.Flush()

	var pool *pgxpool.Pool
	if strings.TrimSpace(opts.dsn) != "" {
		pool, err = benchPool(ctx, opts.dsn)
		if err != nil {
			fmt.Fprintf(stderr, "connect pg: %v\n", err)
			return 1
		}
		defer pool.Close()
		if err := pool.Ping(ctx); err != nil {
			fmt.Fprintf(stderr, "ping pg: %v\n", err)
			return 1
		}
	}
	pm := newPlatformMonitor()
	writeSample := func(dt time.Duration) error {
		ts := formatTime(time.Now())
		rows := pm.Sample(opts.roles, opts.bin, dt)
		if pool != nil {
			rows = append(rows, queryPGMetrics(ctx, pool)...)
		}
		for _, r := range rows {
			if err := w.Write([]string{ts, r.category, r.scope, r.metric, strconv.FormatFloat(r.value, 'f', 3, 64)}); err != nil {
				return err
			}
		}
		w.Flush()
		return w.Error()
	}
	start := time.Now()
	deadline := start.Add(opts.duration)
	dt := opts.interval
	if err := writeSample(dt); err != nil {
		fmt.Fprintf(stderr, "write sample: %v\n", err)
		return 1
	}
	ticker := time.NewTicker(opts.interval)
	defer ticker.Stop()
	for {
		if opts.duration > 0 && !time.Now().Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			fmt.Fprintf(stdout, "monitor stopped out=%s\n", opts.out)
			return 0
		case now := <-ticker.C:
			if opts.duration > 0 && now.After(deadline) {
				fmt.Fprintf(stdout, "monitor done out=%s\n", opts.out)
				return 0
			}
			dt = opts.interval
			if err := writeSample(dt); err != nil {
				fmt.Fprintf(stderr, "write sample: %v\n", err)
				return 1
			}
		}
	}
	fmt.Fprintf(stdout, "monitor done out=%s\n", opts.out)
	return 0
}

func queryPGMetrics(ctx context.Context, pool *pgxpool.Pool) []metricRow {
	var rows []metricRow
	var dbSize int64
	if err := pool.QueryRow(ctx, `SELECT pg_database_size(current_database())`).Scan(&dbSize); err == nil {
		rows = append(rows, metricRow{"pg", "db", "db_size_bytes", float64(dbSize)})
	}
	var walBytes int64
	if err := pool.QueryRow(ctx, `SELECT COALESCE(SUM(size), 0) FROM pg_ls_waldir()`).Scan(&walBytes); err == nil {
		rows = append(rows, metricRow{"pg", "wal", "wal_bytes", float64(walBytes)})
	}
	var xc, xr, deadlocks int64
	if err := pool.QueryRow(ctx, `
		SELECT COALESCE(xact_commit,0), COALESCE(xact_rollback,0), COALESCE(deadlocks,0)
		FROM pg_stat_database WHERE datname=current_database()`).Scan(&xc, &xr, &deadlocks); err == nil {
		rows = append(rows,
			metricRow{"pg", "db", "xact_commit", float64(xc)},
			metricRow{"pg", "db", "xact_rollback", float64(xr)},
			metricRow{"pg", "db", "deadlocks", float64(deadlocks)},
		)
	}
	var conns, active int64
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*), COUNT(*) FILTER (WHERE state='active')
		FROM pg_stat_activity WHERE datname=current_database()`).Scan(&conns, &active); err == nil {
		rows = append(rows,
			metricRow{"pg", "db", "connections", float64(conns)},
			metricRow{"pg", "db", "active_connections", float64(active)},
		)
	}
	return rows
}
