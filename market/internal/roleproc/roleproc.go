// Package roleproc wires the market-core process roles (api, engine, settler,
// controller, reconciler) for S1e local multi-process operation. Each role is
// an independent OS process sharing PostgreSQL as the single source of truth.
// This is local single-machine multi-process operation, not multi-machine HA.
package roleproc

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"quantsage/market/internal/marketpg"
)

// Run executes one role until its context is cancelled or it fails. It
// returns a process exit code.
func Run(ctx context.Context, role string, stdout, stderr io.Writer) int {
	switch role {
	case "api":
		return runAPI(ctx, stdout, stderr)
	case "engine":
		return runEngine(ctx, stdout, stderr)
	case "settler":
		return runSettler(ctx, stdout, stderr)
	case "controller":
		return runController(ctx, stdout, stderr)
	case "reconciler":
		return runReconciler(ctx, stdout, stderr)
	case "ai":
		return runAI(ctx, stdout, stderr)
	case "surveillance":
		return runSurveillance(ctx, stdout, stderr)
	case "strategy":
		return runStrategy(ctx, stdout, stderr)
	case "relay":
		return runRelay(ctx, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown role %q\n", role)
		return 2
	}
}

func requiredEnv(stderr io.Writer, name string) (string, bool) {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		fmt.Fprintf(stderr, "%s is required\n", name)
		return "", false
	}
	return v, true
}

func envInt(name string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

func envDurationMS(name string, fallback time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return fallback
	}
	return time.Duration(n) * time.Millisecond
}

func splitEnv(name, fallback string) []string {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		raw = fallback
	}
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func newLogger(stderr io.Writer) *slog.Logger {
	if strings.EqualFold(strings.TrimSpace(os.Getenv("MARKET_LOG_SILENT")), "1") {
		return slog.New(slog.NewJSONHandler(io.Discard, nil))
	}
	return slog.New(slog.NewJSONHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
}

type poolOpenFunc func(context.Context, *pgxpool.Config, io.Writer, io.Writer) (*pgxpool.Pool, error)

var (
	openPoolInitialBackoff              = 500 * time.Millisecond
	openPoolMaxBackoff                  = 5 * time.Second
	openPoolOnce           poolOpenFunc = defaultOpenPoolOnce
)

func defaultOpenPoolOnce(ctx context.Context, cfg *pgxpool.Config, stdout, stderr io.Writer) (*pgxpool.Pool, error) {
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect database: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	applied, err := marketpg.Migrate(ctx, pool)
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if len(applied) > 0 {
		fmt.Fprintf(stdout, "applied %d migration(s)\n", len(applied))
	}
	return pool, nil
}

// openPool connects, pings and migrates with exponential backoff so role
// processes survive database restarts / startup ordering instead of exiting.
// It returns false only when ctx is cancelled (shutdown) or the DSN is invalid.
func openPool(ctx context.Context, dsn string, stdout, stderr io.Writer) (*pgxpool.Pool, bool) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		fmt.Fprintf(stderr, "connect database: %v\n", err)
		return nil, false
	}
	applyPoolEnv(cfg)
	backoff := openPoolInitialBackoff
	var lastLog time.Time
	for {
		if ctx.Err() != nil {
			return nil, false
		}
		pool, err := openPoolOnce(ctx, cfg, stdout, stderr)
		if err == nil {
			return pool, true
		}
		if ctx.Err() != nil {
			return nil, false
		}
		if lastLog.IsZero() || time.Since(lastLog) >= 5*time.Second {
			fmt.Fprintf(stderr, "database unavailable, retrying: %v\n", err)
			lastLog = time.Now()
		}
		select {
		case <-ctx.Done():
			return nil, false
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > openPoolMaxBackoff {
			backoff = openPoolMaxBackoff
		}
	}
}

// releaseWithFreshContext gives shutdown cleanup a short independent budget
// even though the role context has already been cancelled.
func releaseWithFreshContext(fn func(context.Context) error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = fn(ctx)
}
