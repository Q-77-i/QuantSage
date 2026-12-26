package roleproc

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"quantsage/market/internal/marketpg"
)

const defaultRoleLeaseTTL = 10 * time.Second

// roleLeaseTTL reads MARKET_ROLE_LEASE_TTL_MS (milliseconds) with a 10s
// default, matching the engine lease TTL. Invalid / non-positive values fall
// back to the default.
func roleLeaseTTL() time.Duration {
	return envDurationMS("MARKET_ROLE_LEASE_TTL_MS", defaultRoleLeaseTTL)
}

// singletonLease elects one active process for a global control-plane role
// (controller / ai / surveillance / strategy / reconciler). It acquires or
// renews the role_leases row, heartbeats while a tick runs, and steps down
// when the lease is lost.
type singletonLease struct {
	pool     *pgxpool.Pool
	role     string
	leaderID string
	ttl      time.Duration
	logger   *slog.Logger

	mu    sync.Mutex
	epoch int64
	held  bool
}

func newSingletonLease(pool *pgxpool.Pool, role, leaderID string, ttl time.Duration, logger *slog.Logger) *singletonLease {
	if ttl <= 0 {
		ttl = defaultRoleLeaseTTL
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &singletonLease{pool: pool, role: role, leaderID: leaderID, ttl: ttl, logger: logger}
}

// ensure makes this process the leader or renews an already-held lease.
func (l *singletonLease) ensure(ctx context.Context) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.held {
		ok, err := marketpg.RenewRoleLease(ctx, l.pool, l.role, marketpg.GlobalRoleMarketID, -1, l.leaderID, l.epoch, l.ttl)
		if err != nil {
			return false, err
		}
		if ok {
			return true, nil
		}
		l.held = false
		l.logger.Info("role lease lost", "role", l.role, "leader", l.leaderID, "epoch", l.epoch)
	}
	epoch, acquired, err := marketpg.AcquireRoleLease(ctx, l.pool, l.role, marketpg.GlobalRoleMarketID, -1, l.leaderID, l.ttl)
	if err != nil {
		return false, err
	}
	if !acquired {
		return false, nil
	}
	l.epoch = epoch
	l.held = true
	l.logger.Info("role lease acquired", "role", l.role, "leader", l.leaderID, "epoch", epoch)
	return true, nil
}

func (l *singletonLease) renew(ctx context.Context) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.held {
		return false, nil
	}
	ok, err := marketpg.RenewRoleLease(ctx, l.pool, l.role, marketpg.GlobalRoleMarketID, -1, l.leaderID, l.epoch, l.ttl)
	if err != nil {
		return false, err
	}
	if !ok {
		l.held = false
		l.logger.Info("role lease lost", "role", l.role, "leader", l.leaderID, "epoch", l.epoch)
	}
	return ok, nil
}

func (l *singletonLease) release(ctx context.Context) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.held {
		return
	}
	if err := marketpg.ReleaseRoleLease(ctx, l.pool, l.role, marketpg.GlobalRoleMarketID, -1, l.leaderID, l.epoch); err != nil {
		l.logger.Warn("role lease release failed", "role", l.role, "leader", l.leaderID, "error", err.Error())
	}
	l.held = false
}

func (l *singletonLease) releaseOnExit() {
	releaseWithFreshContext(func(c context.Context) error {
		l.release(c)
		return nil
	})
}

func (l *singletonLease) heartbeatInterval() time.Duration {
	interval := l.ttl / 3
	if interval < 50*time.Millisecond {
		interval = 50 * time.Millisecond
	}
	return interval
}

// lead runs fn only while this process holds the role lease. A background
// heartbeat renews the lease during fn; when the lease is lost the leadership
// context is cancelled so in-flight ticks stop issuing new writes. It returns
// true when fn ran as leader and false when another process holds the lease.
func (l *singletonLease) lead(ctx context.Context, fn func(context.Context)) (bool, error) {
	leader, err := l.ensure(ctx)
	if err != nil {
		return false, err
	}
	if !leader {
		return false, nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(l.heartbeatInterval())
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				ok, err := l.renew(runCtx)
				if err != nil {
					if runCtx.Err() == nil {
						l.logger.Warn("role lease heartbeat failed", "role", l.role, "leader", l.leaderID, "error", err.Error())
					}
					continue
				}
				if !ok {
					cancel()
					return
				}
			}
		}
	}()
	fn(runCtx)
	cancel()
	wg.Wait()
	return true, nil
}
