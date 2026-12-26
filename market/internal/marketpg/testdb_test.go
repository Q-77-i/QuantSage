package marketpg

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// newTestDB creates a fresh temporary PostgreSQL database from
// MARKET_TEST_DATABASE_URL, applies all market migrations, and drops it after
// the test. Tests are skipped when the environment variable is not set so the
// default offline unit suite still works.
func newTestDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	adminURL := os.Getenv("MARKET_TEST_DATABASE_URL")
	if adminURL == "" {
		t.Skip("MARKET_TEST_DATABASE_URL not set; skipping real-PG integration test")
	}
	ctx := context.Background()
	adminPool, err := pgxpool.New(ctx, adminURL)
	if err != nil {
		t.Fatalf("connect admin db: %v", err)
	}
	if err := adminPool.Ping(ctx); err != nil {
		adminPool.Close()
		t.Fatalf("ping admin db: %v", err)
	}
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		adminPool.Close()
		t.Fatalf("rand: %v", err)
	}
	dbName := "qs_market_test_" + time.Now().UTC().Format("20060102150405") + "_" + hex.EncodeToString(suffix[:])
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{dbName}.Sanitize()); err != nil {
		adminPool.Close()
		t.Fatalf("create temp database: %v", err)
	}
	parsed, err := url.Parse(adminURL)
	if err != nil {
		adminPool.Close()
		t.Fatalf("parse MARKET_TEST_DATABASE_URL: %v", err)
	}
	parsed.Path = "/" + dbName
	pool, err := pgxpool.New(ctx, parsed.String())
	if err != nil {
		adminPool.Close()
		t.Fatalf("connect temp database: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _ = adminPool.Exec(dropCtx, "DROP DATABASE IF EXISTS "+pgx.Identifier{dbName}.Sanitize()+" WITH (FORCE)")
		adminPool.Close()
	})
	if _, err := pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS public.users (
		id BIGSERIAL PRIMARY KEY,
		email TEXT UNIQUE,
		role TEXT NOT NULL DEFAULT 'user'
	)`); err != nil {
		t.Fatalf("create public.users: %v", err)
	}
	if _, err := Migrate(ctx, pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return pool
}

func TestMigrateIsIdempotentAndCreatesSchema(t *testing.T) {
	pool := newTestDB(t)
	ctx := context.Background()
	version, err := MigrationVersion(ctx, pool)
	if err != nil {
		t.Fatalf("migration version: %v", err)
	}
	if version != 8 {
		t.Fatalf("version = %d want 8", version)
	}
	// Running again must be a no-op (no new migrations).
	applied, err := Migrate(ctx, pool)
	if err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if len(applied) != 0 {
		t.Fatalf("second migrate applied %d migrations, want 0", len(applied))
	}
	tables := []string{
		"markets", "market_symbols", "symbol_days", "accounts", "ledger_accounts", "balances",
		"ledger_tx", "ledger_entries", "orders", "order_events", "trades", "order_fills",
		"reservations", "reservation_lots", "positions", "position_lots", "settlement_tasks",
		"settled_events", "engine_commands", "engine_journal", "engine_snapshots", "shard_leases",
		"adjustment_requests", "admin_audit", "reconciliation_runs", "reconciliation_breaks",
		"surveillance_daily", "surveillance_alerts", "season_settlements", "leaderboard_snapshots",
		"account_equity_daily", "ai_runner_state", "strategy_runs",
	}
	for _, table := range tables {
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM information_schema.tables WHERE table_schema='market' AND table_name=$1
		)`, table).Scan(&exists); err != nil {
			t.Fatalf("check table %s: %v", table, err)
		}
		if !exists {
			t.Fatalf("table market.%s missing", table)
		}
	}
}
