package marketpg

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// GlobalRoleMarketID is the sentinel market_id used by global singleton role
// leases (controller, ai, surveillance, strategy, reconciler).
const GlobalRoleMarketID = "00000000-0000-0000-0000-000000000000"

var (
	// ErrRoleLeaseLost is returned when a role lease is held by another leader,
	// has expired, or fencing rejects a stale leader.
	ErrRoleLeaseLost = errors.New("role lease lost")
	// ErrRoleLeaseNotHeld is returned when renewing without a held lease.
	ErrRoleLeaseNotHeld = errors.New("role lease not held")
)

const defaultRoleLeaseTTL = 10 * time.Second

func normalizeRoleLeaseTTL(ttl time.Duration) time.Duration {
	if ttl <= 0 {
		return defaultRoleLeaseTTL
	}
	return ttl
}

func roleLeaseMarketID(marketID string) string {
	if marketID == "" {
		return GlobalRoleMarketID
	}
	return marketID
}

// AcquireRoleLease takes or steals an expired role lease and returns its epoch.
// acquired is false when another live leader holds the lease. Acquiring always
// increments epoch; use RenewRoleLease for renewals by the current leader.
func AcquireRoleLease(ctx context.Context, pool *pgxpool.Pool, role, marketID string, shardID int, leaderID string, ttl time.Duration) (int64, bool, error) {
	marketID = roleLeaseMarketID(marketID)
	ttlMS := normalizeRoleLeaseTTL(ttl).Milliseconds()
	var epoch int64
	err := pool.QueryRow(ctx, `
		INSERT INTO market.role_leases (role, market_id, shard_id, leader_id, epoch, expires_at, updated_at)
		VALUES ($1, $2, $3, $4, 1, now() + ($5 * interval '1 millisecond'), now())
		ON CONFLICT (role, market_id, shard_id) DO UPDATE
		SET leader_id = EXCLUDED.leader_id,
		    epoch = market.role_leases.epoch + 1,
		    expires_at = EXCLUDED.expires_at,
		    updated_at = now()
		WHERE market.role_leases.expires_at < now()
		   OR market.role_leases.leader_id = EXCLUDED.leader_id
		RETURNING epoch`,
		role, uuidParam(marketID), shardID, leaderID, ttlMS).Scan(&epoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return epoch, true, nil
}

// RenewRoleLease extends the current leader's lease. It returns false (and no
// error) when the lease expired or another leader took over.
func RenewRoleLease(ctx context.Context, pool *pgxpool.Pool, role, marketID string, shardID int, leaderID string, epoch int64, ttl time.Duration) (bool, error) {
	marketID = roleLeaseMarketID(marketID)
	ttlMS := normalizeRoleLeaseTTL(ttl).Milliseconds()
	tag, err := pool.Exec(ctx, `
		UPDATE market.role_leases
		SET expires_at = now() + ($6 * interval '1 millisecond'), updated_at = now()
		WHERE role=$1 AND market_id=$2 AND shard_id=$3 AND leader_id=$4 AND epoch=$5 AND expires_at > now()`,
		role, uuidParam(marketID), shardID, leaderID, epoch, ttlMS)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// ReleaseRoleLease expires the lease immediately for graceful shutdown.
func ReleaseRoleLease(ctx context.Context, pool *pgxpool.Pool, role, marketID string, shardID int, leaderID string, epoch int64) error {
	marketID = roleLeaseMarketID(marketID)
	_, err := pool.Exec(ctx, `
		UPDATE market.role_leases
		SET expires_at = now(), updated_at = now()
		WHERE role=$1 AND market_id=$2 AND shard_id=$3 AND leader_id=$4 AND epoch=$5`,
		role, uuidParam(marketID), shardID, leaderID, epoch)
	return err
}

// FenceAndRenewRoleLeaseTx validates the caller still owns the lease inside tx
// and extends it. It locks the lease row FOR UPDATE for the rest of the
// transaction, so a competing leader's acquire blocks until this transaction
// finishes (preserving per-shard ordering) while a stale leader is rejected
// with ErrRoleLeaseLost when the lease has expired or was taken over.
func FenceAndRenewRoleLeaseTx(ctx context.Context, tx pgx.Tx, role, marketID string, shardID int, leaderID string, epoch int64, ttl time.Duration) error {
	marketID = roleLeaseMarketID(marketID)
	ttlMS := normalizeRoleLeaseTTL(ttl).Milliseconds()
	var got int64
	err := tx.QueryRow(ctx, `
		UPDATE market.role_leases
		SET expires_at = now() + ($6 * interval '1 millisecond'), updated_at = now()
		WHERE role=$1 AND market_id=$2 AND shard_id=$3 AND leader_id=$4 AND epoch=$5 AND expires_at > now()
		RETURNING epoch`,
		role, uuidParam(marketID), shardID, leaderID, epoch, ttlMS).Scan(&got)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrRoleLeaseLost
	}
	if err != nil {
		return err
	}
	return nil
}

// RoleLeaseView is the read-only admin view of a role lease row.
type RoleLeaseView struct {
	Role      string  `json:"role"`
	MarketID  string  `json:"market_id"`
	ShardID   int     `json:"shard_id"`
	LeaderID  string  `json:"leader_id"`
	Epoch     int64   `json:"epoch"`
	ExpiresAt *string `json:"expires_at"`
	UpdatedAt *string `json:"updated_at"`
}

// ListRoleLeases returns all role lease rows ordered by (role, market_id, shard_id).
func ListRoleLeases(ctx context.Context, pool *pgxpool.Pool) ([]RoleLeaseView, error) {
	rows, err := pool.Query(ctx, `
		SELECT role, market_id::text, shard_id, leader_id, epoch, expires_at, updated_at
		FROM market.role_leases
		ORDER BY role, market_id, shard_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RoleLeaseView
	for rows.Next() {
		var v RoleLeaseView
		var exp, upd pgtype.Timestamptz
		if err := rows.Scan(&v.Role, &v.MarketID, &v.ShardID, &v.LeaderID, &v.Epoch, &exp, &upd); err != nil {
			return nil, err
		}
		v.ExpiresAt = nts(exp)
		v.UpdatedAt = nts(upd)
		out = append(out, v)
	}
	return out, rows.Err()
}
