package marketpg

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TestConcurrentMigrateStartup mirrors several market-core roles starting at
// once against a fresh database; the advisory lock must serialize bootstrap.
func TestConcurrentMigrateStartup(t *testing.T) {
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
	_, _ = rand.Read(suffix[:])
	dbName := "qs_market_migrate_test_" + time.Now().UTC().Format("20060102150405") + "_" + hex.EncodeToString(suffix[:])
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{dbName}.Sanitize()); err != nil {
		adminPool.Close()
		t.Fatalf("create temp database: %v", err)
	}
	parsed, _ := url.Parse(adminURL)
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
	if _, err := pool.Exec(ctx, `CREATE TABLE public.users (id BIGSERIAL PRIMARY KEY, email TEXT UNIQUE)`); err != nil {
		t.Fatalf("create public.users: %v", err)
	}
	const workers = 6
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := Migrate(ctx, pool)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent migrate error: %v", err)
		}
	}
	version, err := MigrationVersion(ctx, pool)
	if err != nil {
		t.Fatalf("migration version: %v", err)
	}
	if version != 4 {
		t.Fatalf("version = %d want 4", version)
	}
	applied, err := Migrate(ctx, pool)
	if err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if len(applied) != 0 {
		t.Fatalf("second migrate applied %d migrations, want 0", len(applied))
	}
}
