package roleproc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"quantsage/market/internal/engine"
	"quantsage/market/internal/marketpg"
)

func TestSingletonLeaseElectsAndStepsDownOnLoss(t *testing.T) {
	env := newMPEnv(t)
	ctx := context.Background()
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	ttl := 300 * time.Millisecond
	l1 := newSingletonLease(env.pool, "controller", "ctrl-1", ttl, logger)
	l2 := newSingletonLease(env.pool, "controller", "ctrl-2", ttl, logger)

	started := make(chan struct{})
	stopped := make(chan struct{})
	leadErr := make(chan error, 1)
	go func() {
		defer close(stopped)
		ran, err := l1.lead(ctx, func(c context.Context) {
			close(started)
			<-c.Done()
		})
		if err == nil && !ran {
			err = context.Canceled
		}
		leadErr <- err
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("ctrl-1 did not become leader")
	}

	// While ctrl-1 holds the live lease, ctrl-2 must not run as leader.
	ran2, err := l2.lead(ctx, func(c context.Context) {
		t.Errorf("ctrl-2 ran as leader while ctrl-1 holds the lease")
	})
	if err != nil || ran2 {
		t.Fatalf("ctrl-2 lead while held = ran %v err %v, want false/nil", ran2, err)
	}

	// Expire the lease: the heartbeat must detect the loss and cancel ctrl-1's
	// leadership context so its in-flight tick stops.
	if _, err := env.pool.Exec(ctx, `
		UPDATE market.role_leases SET expires_at = now() - interval '1 second'
		WHERE role='controller'`); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("ctrl-1 did not step down after lease expiry")
	}
	if err := <-leadErr; err != nil {
		t.Fatalf("ctrl-1 lead error: %v", err)
	}

	// ctrl-2 now acquires the expired lease (epoch 2) and runs the tick.
	ranCtx := make(chan struct{}, 1)
	ran2, err = l2.lead(ctx, func(c context.Context) { ranCtx <- struct{}{} })
	if err != nil || !ran2 {
		t.Fatalf("ctrl-2 takeover = ran %v err %v, want true/nil", ran2, err)
	}
	select {
	case <-ranCtx:
	default:
		t.Fatal("ctrl-2 leadership callback did not run")
	}
	var leader string
	var epoch int64
	if err := env.pool.QueryRow(ctx, `
		SELECT leader_id, epoch FROM market.role_leases WHERE role='controller'`).Scan(&leader, &epoch); err != nil {
		t.Fatal(err)
	}
	if leader != "ctrl-2" || epoch != 2 {
		t.Fatalf("lease after takeover = %s epoch %d, want ctrl-2/2", leader, epoch)
	}
	// Graceful release frees the lease for the next leader.
	l2.release(ctx)
	acquired, err := newSingletonLease(env.pool, "controller", "ctrl-1", ttl, logger).ensure(ctx)
	if err != nil || !acquired {
		t.Fatalf("ctrl-1 re-acquire after release = %v err %v", acquired, err)
	}
	var gotEpoch int64
	if err := env.pool.QueryRow(ctx, `
		SELECT epoch FROM market.role_leases WHERE role='controller'`).Scan(&gotEpoch); err != nil {
		t.Fatal(err)
	}
	if gotEpoch != 3 {
		t.Fatalf("lease epoch after release/re-acquire = %d want 3", gotEpoch)
	}
}

func TestTwoControllerProcessesElectOneLeaderAndTakeOver(t *testing.T) {
	env := newMPEnv(t)
	ctx := context.Background()
	ctrl1 := env.startChild("controller", map[string]string{
		"MARKET_CONTROLLER_ID":      "ctrl-1",
		"MARKET_CONTROLLER_POLL_MS": "50",
		"MARKET_ROLE_LEASE_TTL_MS":  "400",
		"MARKET_LOG_SILENT":         "1",
	})
	ctrl2 := env.startChild("controller", map[string]string{
		"MARKET_CONTROLLER_ID":      "ctrl-2",
		"MARKET_CONTROLLER_POLL_MS": "50",
		"MARKET_ROLE_LEASE_TTL_MS":  "400",
		"MARKET_LOG_SILENT":         "1",
	})
	readLeader := func() (string, int64, int) {
		var leader string
		var epoch int64
		var rows int
		if err := env.pool.QueryRow(ctx, `
			SELECT COUNT(*) OVER (), leader_id, epoch FROM market.role_leases WHERE role='controller'`).
			Scan(&rows, &leader, &epoch); err != nil {
			return "", 0, 0
		}
		return leader, epoch, rows
	}
	var leader string
	waitFor(t, 5*time.Second, "one controller leader", func() (bool, error) {
		l, _, rows := readLeader()
		if rows == 0 {
			return false, nil
		}
		leader = l
		return rows == 1, nil
	})
	if leader != ctrl1.id && leader != ctrl2.id {
		t.Fatalf("unexpected controller leader %q (ids %q/%q)", leader, ctrl1.id, ctrl2.id)
	}
	leaderProc, standbyProc := ctrl1, ctrl2
	if leader == ctrl2.id {
		leaderProc, standbyProc = ctrl2, ctrl1
	}
	leaderProc.kill()
	start := time.Now()
	var newLeader string
	var epoch int64
	waitFor(t, 5*time.Second, "controller lease takeover", func() (bool, error) {
		l, e, rows := readLeader()
		if rows != 1 {
			return false, nil
		}
		newLeader, epoch = l, e
		return l == standbyProc.id && e >= 2, nil
	})
	t.Logf("[drill] controller leader %s killed; standby %s took over epoch %d after %s",
		leader, newLeader, epoch, time.Since(start))
}

func TestReconcilerRenewsLeaseAcrossLongInterval(t *testing.T) {
	env := newMPEnv(t)
	ctx := context.Background()
	// Default reconciler interval (30s) is longer than the role lease TTL (10s):
	// the heartbeat must keep the lease fresh while the role waits for its next
	// tick, otherwise role-leases shows no active reconciler leader between
	// ticks. Use a scaled-down TTL/interval to exercise the same gap quickly.
	env.startChild("reconciler", map[string]string{
		"MARKET_RECONCILER_ID":         "rec-long",
		"MARKET_RECONCILE_INTERVAL_MS": "1500",
		"MARKET_ROLE_LEASE_TTL_MS":     "400",
		"MARKET_LOG_SILENT":            "1",
	})
	var firstEpoch int64
	waitFor(t, 3*time.Second, "reconciler lease acquired", func() (bool, error) {
		var active bool
		err := env.pool.QueryRow(ctx, `
			SELECT epoch, expires_at > now() FROM market.role_leases
			WHERE role='reconciler' AND leader_id='rec-long'`).Scan(&firstEpoch, &active)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return active, nil
	})
	// 900ms > TTL 400ms, still within the 1500ms interval.
	time.Sleep(900 * time.Millisecond)
	var leader string
	var epoch int64
	var active bool
	if err := env.pool.QueryRow(ctx, `
		SELECT leader_id, epoch, expires_at > now() FROM market.role_leases
		WHERE role='reconciler'`).Scan(&leader, &epoch, &active); err != nil {
		t.Fatalf("query reconciler lease: %v", err)
	}
	if leader != "rec-long" || epoch != firstEpoch || !active {
		t.Fatalf("reconciler lease not kept across long interval: leader=%s epoch=%d (first %d) active=%v",
			leader, epoch, firstEpoch, active)
	}
}

func TestTwoReconcilerProcessesElectOneLeaderAndTakeOver(t *testing.T) {
	env := newMPEnv(t)
	ctx := context.Background()
	svc := marketpg.NewService(env.pool)
	if _, err := svc.CreateMarket(ctx, marketpg.CreateMarketRequest{
		Name: "reconciler-lease", SeasonNo: 1, Phase: engine.PhasePreOpen,
		StartDate: "2026-12-24", EndDate: "2026-12-24", TradeDate: "2026-12-24",
	}); err != nil {
		t.Fatalf("CreateMarket: %v", err)
	}
	start := func(id string) *childProc {
		return env.startChild("reconciler", map[string]string{
			"MARKET_RECONCILER_ID":         id,
			"MARKET_RECONCILE_INTERVAL_MS": "100",
			"MARKET_ROLE_LEASE_TTL_MS":     "400",
			"MARKET_LOG_SILENT":            "1",
		})
	}
	rec1 := start("rec-1")
	rec2 := start("rec-2")
	triggers := func() (map[string]bool, string, int64, error) {
		rows, err := env.pool.Query(ctx, `
			SELECT DISTINCT triggered_by FROM market.reconciliation_runs
			WHERE triggered_by LIKE 'reconciler:%'`)
		if err != nil {
			return nil, "", 0, err
		}
		defer rows.Close()
		out := map[string]bool{}
		for rows.Next() {
			var tb string
			if err := rows.Scan(&tb); err != nil {
				return nil, "", 0, err
			}
			out[tb] = true
		}
		if err := rows.Err(); err != nil {
			return nil, "", 0, err
		}
		var leader string
		var epoch int64
		if err := env.pool.QueryRow(ctx, `
			SELECT leader_id, epoch FROM market.role_leases WHERE role='reconciler'`).Scan(&leader, &epoch); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return out, "", 0, nil
			}
			return nil, "", 0, err
		}
		return out, leader, epoch, nil
	}
	var leader string
	waitFor(t, 5*time.Second, "one reconciler process runs as leader", func() (bool, error) {
		tr, l, _, err := triggers()
		if err != nil || len(tr) == 0 {
			return false, nil
		}
		if len(tr) != 1 {
			return false, fmt.Errorf("both reconciler processes ran: %v", tr)
		}
		leader = l
		want := "reconciler:rec-1"
		if leader == "rec-2" {
			want = "reconciler:rec-2"
		}
		if !tr[want] {
			return false, fmt.Errorf("leader %s does not match runs %v", leader, tr)
		}
		return true, nil
	})
	leaderProc := rec1
	standbyID := "rec-2"
	if leader == "rec-2" {
		leaderProc = rec2
		standbyID = "rec-1"
	}
	leaderProc.kill()
	var epoch int64
	waitFor(t, 5*time.Second, "standby reconciler takes over and runs", func() (bool, error) {
		tr, l, e, err := triggers()
		if err != nil {
			return false, nil
		}
		epoch = e
		return l == standbyID && e >= 2 && len(tr) == 2 && tr["reconciler:"+standbyID], nil
	})
	t.Logf("[drill] reconciler leader %s killed; standby %s took over epoch %d", leader, standbyID, epoch)
}
