package marketpg

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"quantsage/market/internal/domain"
	"quantsage/market/internal/engine"
)

func databaseURLForPool(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	cfg := pool.Config().ConnConfig
	u := url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(cfg.User, cfg.Password),
		Host:   net.JoinHostPort(cfg.Host, strconv.Itoa(int(cfg.Port))),
		Path:   "/" + cfg.Database,
	}
	q := u.Query()
	q.Set("sslmode", "disable")
	u.RawQuery = q.Encode()
	return u.String()
}

// TestEngineHostChildProcess is a subprocess helper that runs an EngineHost,
// prints its recovered seq/state hash and blocks until the parent kills it.
func TestEngineHostChildProcess(t *testing.T) {
	if os.Getenv("MARKET_TEST_CHILD") != "1" {
		t.Skip("subprocess helper")
	}
	ctx := context.Background()
	dbURL := os.Getenv("MARKET_TEST_CHILD_DB_URL")
	marketID := os.Getenv("MARKET_TEST_CHILD_MARKET")
	leader := os.Getenv("MARKET_TEST_CHILD_LEADER")
	snapshotEvery, _ := strconv.Atoi(os.Getenv("MARKET_TEST_CHILD_SNAPSHOT"))
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		fmt.Println("CHILD_ERROR", err)
		os.Exit(2)
	}
	defer pool.Close()
	host, err := NewEngineHost(pool, EngineHostConfig{
		MarketID: marketID, ShardID: 0, LeaderID: leader,
		LeaseTTL: 30 * time.Second, SnapshotEvery: snapshotEvery,
	})
	if err != nil {
		fmt.Println("CHILD_ERROR", err)
		os.Exit(2)
	}
	if _, err := host.AcquireLease(ctx); err != nil {
		fmt.Println("CHILD_ERROR", err)
		os.Exit(2)
	}
	if _, err := host.ProcessAll(ctx, 0); err != nil {
		fmt.Println("CHILD_ERROR", err)
		os.Exit(2)
	}
	hash, err := host.CurrentStateHash()
	if err != nil {
		fmt.Println("CHILD_ERROR", err)
		os.Exit(2)
	}
	fmt.Printf("READY %d %s\n", host.LastSeq(), hash)
	_ = os.Stdout.Sync()
	select {}
}

func TestEngineProcessKilledAndRecoveredFromPG(t *testing.T) {
	ctx := context.Background()
	w := newTestWorld(t, engine.PhasePreOpen, "2026-12-24")
	svc := w.svc
	mustSetPhase(t, ctx, svc, w.marketID, engine.PhaseContinuous)
	submit := func(account, client string, side domain.Side, price, qty int64) {
		t.Helper()
		if _, err := svc.SubmitOrder(ctx, SubmitOrderRequest{
			MarketID: w.marketID, AccountID: account, ClientOrderID: client,
			Symbol: w.symbol, Side: side, OrderType: domain.OrderTypeLimit,
			TIF: domain.TIFDay, PriceCents: price, Qty: qty,
		}); err != nil {
			t.Fatalf("submit %s: %v", client, err)
		}
	}
	// Commands: seq1 phase, seq2 buy, seq3 sell (match), seq4 buy, seq5 sell
	// (partial). SnapshotEvery=2 gives a snapshot before the tail (seq4), so
	// recovery must replay the journal tail.
	submit(w.buyerID, "kill-buy-1", domain.SideBuy, 1000, 100)
	submit(w.sellerID, "kill-sell-1", domain.SideSell, 1000, 100)
	submit(w.buyerID, "kill-buy-2", domain.SideBuy, 990, 200)
	submit(w.sellerID, "kill-sell-2", domain.SideSell, 990, 100)

	dbURL := databaseURLForPool(t, svc.Pool)
	cmd := exec.Command(os.Args[0], "-test.run=^TestEngineHostChildProcess$", "-test.v")
	cmd.Env = append(os.Environ(),
		"MARKET_TEST_CHILD=1",
		"MARKET_TEST_CHILD_DB_URL="+dbURL,
		"MARKET_TEST_CHILD_MARKET="+w.marketID,
		"MARKET_TEST_CHILD_LEADER=child-leader",
		"MARKET_TEST_CHILD_SNAPSHOT=2",
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	var childSeq int64
	var childHash string
	scanner := bufio.NewScanner(stdout)
	found := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "READY ") {
			if _, err := fmt.Sscanf(line, "READY %d %s", &childSeq, &childHash); err != nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				t.Fatalf("parse READY line %q: %v", line, err)
			}
			found = true
			break
		}
		if strings.HasPrefix(line, "CHILD_ERROR") {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("child error: %s", line)
		}
	}
	if !found {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("child never became ready; stderr=%s", stderr.String())
	}
	// SIGKILL the engine process without releasing the lease.
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("kill child: %v", err)
	}
	_ = cmd.Wait()
	if childSeq != 5 {
		t.Fatalf("child processed seq=%d want 5", childSeq)
	}
	// Lease expires; a new process/leader takes over and recovers.
	if _, err := svc.Pool.Exec(ctx, `
		UPDATE market.shard_leases SET expires_at = now() - interval '1 second' WHERE shard_id=0`); err != nil {
		t.Fatal(err)
	}
	host2, err := NewEngineHost(svc.Pool, EngineHostConfig{
		MarketID: w.marketID, ShardID: 0, LeaderID: "recovery-leader",
		LeaseTTL: 30 * time.Second, SnapshotEvery: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	epoch, err := host2.AcquireLease(ctx)
	if err != nil || epoch != 2 {
		t.Fatalf("recovery lease epoch=%d err=%v", epoch, err)
	}
	if err := host2.LoadEngine(ctx); err != nil {
		t.Fatalf("LoadEngine after kill: %v", err)
	}
	hash2, err := host2.CurrentStateHash()
	if err != nil || hash2 != childHash {
		t.Fatalf("recovered hash=%s want child hash=%s err=%v", hash2, childHash, err)
	}
	if host2.LastSeq() != childSeq {
		t.Fatalf("recovered seq=%d want %d", host2.LastSeq(), childSeq)
	}
	// Settle the trades produced by the killed process and reconcile.
	if _, err := NewSettler(svc.Pool).ProcessAll(ctx); err != nil {
		t.Fatalf("settler after recovery: %v", err)
	}
	assertReconciles(t, ctx, svc, w.marketID)
}
