package roleproc

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestOpenPoolRetriesUntilContextCancelled(t *testing.T) {
	oldOnce, oldInit, oldMax := openPoolOnce, openPoolInitialBackoff, openPoolMaxBackoff
	defer func() {
		openPoolOnce, openPoolInitialBackoff, openPoolMaxBackoff = oldOnce, oldInit, oldMax
	}()
	openPoolInitialBackoff = 10 * time.Millisecond
	openPoolMaxBackoff = 20 * time.Millisecond
	attempts := 0
	openPoolOnce = func(ctx context.Context, cfg *pgxpool.Config, stdout, stderr io.Writer) (*pgxpool.Pool, error) {
		attempts++
		return nil, errors.New("connection refused")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	pool, ok := openPool(ctx, "postgres://user:pass@127.0.0.1:1/db?sslmode=disable", io.Discard, io.Discard)
	if ok || pool != nil {
		t.Fatalf("openPool while DB down = ok %v pool %v, want false/nil after ctx cancel", ok, pool)
	}
	if attempts < 2 {
		t.Fatalf("openPool attempts = %d, want at least 2 retries", attempts)
	}
}

func TestOpenPoolInvalidDSNDoesNotLoop(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if pool, ok := openPool(ctx, "://not-a-dsn", io.Discard, io.Discard); ok || pool != nil {
		t.Fatalf("invalid DSN returned ok pool")
	}
	if time.Since(start) > 150*time.Millisecond {
		t.Fatalf("invalid DSN retried instead of failing fast: %s", time.Since(start))
	}
}

func TestOpenPoolRetriesThenSucceeds(t *testing.T) {
	dsn := os.Getenv("MARKET_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("MARKET_TEST_DATABASE_URL not set; skipping real-PG retry test")
	}
	oldOnce, oldInit, oldMax := openPoolOnce, openPoolInitialBackoff, openPoolMaxBackoff
	defer func() {
		openPoolOnce, openPoolInitialBackoff, openPoolMaxBackoff = oldOnce, oldInit, oldMax
	}()
	openPoolInitialBackoff = 10 * time.Millisecond
	openPoolMaxBackoff = 20 * time.Millisecond
	attempts := 0
	openPoolOnce = func(ctx context.Context, cfg *pgxpool.Config, stdout, stderr io.Writer) (*pgxpool.Pool, error) {
		attempts++
		if attempts < 3 {
			return nil, errors.New("database starting")
		}
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			return nil, err
		}
		if err := pool.Ping(ctx); err != nil {
			pool.Close()
			return nil, err
		}
		return pool, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pool, ok := openPool(ctx, dsn, io.Discard, io.Discard)
	if !ok || pool == nil {
		t.Fatalf("openPool did not recover after retries (attempts=%d)", attempts)
	}
	defer pool.Close()
	if attempts != 3 {
		t.Fatalf("attempts = %d want 3", attempts)
	}
}
