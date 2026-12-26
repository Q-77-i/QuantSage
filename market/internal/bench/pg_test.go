package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSeedAndCleanupPG(t *testing.T) {
	dsn := os.Getenv("MARKET_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("MARKET_TEST_DATABASE_URL not set; skipping real-PG bench test")
	}
	ctx := context.Background()
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := RunSeed(ctx, []string{
		"--admin-dsn", dsn, "--out-dir", dir, "--symbols", "2", "--humans", "2",
		"--ai-total", "2", "--seed-shares", "1000", "--jwt-secret", "0123456789abcdef0123456789abcdef",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("RunSeed code=%d stderr=%s", code, stderr.String())
	}
	if strings.Contains(stdout.String(), "postgres://") || strings.Contains(stdout.String(), "qs_session") {
		t.Fatalf("seed stdout leaked sensitive data: %s", stdout.String())
	}
	seedPath := filepath.Join(dir, "seed.json")
	info, err := os.Stat(seedPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("seed.json mode = %v, want 0600", info.Mode().Perm())
	}
	sf, err := readSeedFile(seedPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sf.DatabaseName, "qs_market_bench_") || sf.MarketID == "" || sf.AdminToken == "" {
		t.Fatalf("seed file = %+v", sf)
	}
	if strings.Contains(stdout.String(), sf.AdminToken) || (len(sf.Humans) > 0 && strings.Contains(stdout.String(), sf.Humans[0].Token)) {
		t.Fatalf("seed stdout leaked tokens")
	}
	if len(sf.Symbols) != 2 || len(sf.Humans) != 2 || sf.Symbols[0].Symbol != "600001" || sf.Symbols[1].Symbol != "600002" {
		t.Fatalf("seed fixture = %+v", sf)
	}
	if sf.Symbols[0].LimitUp != 1100 || sf.Symbols[0].LimitDown != 900 {
		t.Fatalf("limit band = %+v", sf.Symbols[0])
	}
	if sf.SeedShares != 1000 {
		t.Fatalf("seed_shares = %d, want 1000", sf.SeedShares)
	}
	pool, err := benchPool(ctx, sf.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	var status, phase string
	if err := pool.QueryRow(ctx, `SELECT status, phase FROM market.markets WHERE id=$1::uuid`, sf.MarketID).Scan(&status, &phase); err != nil {
		t.Fatal(err)
	}
	if status != "trading" || phase != "continuous" {
		t.Fatalf("market = %s/%s", status, phase)
	}
	var aiCount, humanAccounts int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.ai_participants WHERE status='active'`).Scan(&aiCount); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.accounts WHERE owner_type='user'`).Scan(&humanAccounts); err != nil {
		t.Fatal(err)
	}
	if aiCount != 2 || humanAccounts != 2 {
		t.Fatalf("ai=%d humans=%d, want 2/2", aiCount, humanAccounts)
	}
	var seededShares int64
	if err := pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(p.available_qty), 0)
		FROM market.positions p JOIN market.accounts a ON a.id=p.account_id
		WHERE a.owner_type='user' AND p.symbol='600001'`).Scan(&seededShares); err != nil {
		t.Fatal(err)
	}
	if seededShares != 2000 {
		t.Fatalf("seeded human shares = %d, want 2000", seededShares)
	}
	pool.Close()

	var out2, err2 bytes.Buffer
	code = RunCleanup(ctx, []string{"--seed-file", seedPath}, &out2, &err2)
	if code != 0 {
		t.Fatalf("RunCleanup code=%d stderr=%s", code, err2.String())
	}
	adminPool, err := adminConnect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer adminPool.Close()
	var exists bool
	if err := adminPool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname=$1)`, sf.DatabaseName).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Fatalf("database %s still exists after cleanup", sf.DatabaseName)
	}
}

func TestReplayPGMode(t *testing.T) {
	dsn := os.Getenv("MARKET_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("MARKET_TEST_DATABASE_URL not set; skipping real-PG replay test")
	}
	out := filepath.Join(t.TempDir(), "replay-pg.json")
	var stdout, stderr bytes.Buffer
	code := RunReplay(context.Background(), []string{
		"--mode", "pg", "--commands", "200", "--snapshot-tail", "20", "--admin-dsn", dsn, "--out", out,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("RunReplay pg code=%d stderr=%s", code, stderr.String())
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var res ReplayResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	if !res.StateHashMatch || res.LoadEngineMS == nil || res.RestoreMS != nil || res.ReplayMS != nil {
		t.Fatalf("replay pg result = %+v", res)
	}
	if res.SnapshotSeq != 180 || res.TailEntries != 20 {
		t.Fatalf("replay pg counts = %+v", res)
	}
}
