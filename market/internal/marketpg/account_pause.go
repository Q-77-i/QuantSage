package marketpg

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"quantsage/market/internal/engine"
)

// AccountPauseResult is returned by PauseAccount / ResumeAccount.
type AccountPauseResult struct {
	MarketID        string `json:"market_id"`
	AccountID       string `json:"account_id"`
	Status          string `json:"status"`
	Replayed        bool   `json:"replayed,omitempty"`
	CancelledOrders int    `json:"cancelled_orders,omitempty"`
}

// cancelActiveOrdersTx moves every non-terminal order of the account to
// PENDING_CANCEL and enqueues engine CANCEL_ORDER commands. Reservations are
// released by the normal engine / settler flow.
func cancelActiveOrdersTx(ctx context.Context, tx pgx.Tx, marketID, accountID, reason string) (int, error) {
	rows, err := tx.Query(ctx, `
		SELECT id::text, shard_id, status FROM market.orders
		WHERE market_id=$1 AND account_id=$2 AND status IN ('QUEUED','OPEN','PARTIALLY_FILLED')
		ORDER BY id FOR UPDATE`, uuidParam(marketID), uuidParam(accountID))
	if err != nil {
		return 0, err
	}
	type openOrder struct {
		id, status string
		shardID    int
	}
	var open []openOrder
	for rows.Next() {
		var o openOrder
		if err := rows.Scan(&o.id, &o.shardID, &o.status); err != nil {
			rows.Close()
			return 0, err
		}
		open = append(open, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, o := range open {
		if _, err := tx.Exec(ctx, `
			UPDATE market.orders SET status='PENDING_CANCEL', updated_at=now(), version=version+1
			WHERE id=$1`, uuidParam(o.id)); err != nil {
			return 0, err
		}
		var nextSeq int
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE(MAX(seq), 0) + 1 FROM market.order_events WHERE order_id=$1`,
			uuidParam(o.id)).Scan(&nextSeq); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO market.order_events (order_id, seq, event_type, from_status, to_status, payload)
			VALUES ($1, $2, 'CANCEL_REQUEST', $3, 'PENDING_CANCEL', $4)`,
			uuidParam(o.id), nextSeq, o.status, mustJSON(map[string]any{"reason": reason})); err != nil {
			return 0, err
		}
		if err := enqueueEngineCommandTx(ctx, tx, marketID, o.shardID, engine.Command{
			Type: engine.CommandCancelOrder, OrderID: o.id,
		}); err != nil {
			return 0, err
		}
	}
	return len(open), nil
}

func pauseAccountTx(ctx context.Context, tx pgx.Tx, marketID, accountID string, actorUserID int64, requestID, reason string, auto bool) (AccountPauseResult, bool, error) {
	var status, ownerType string
	if err := tx.QueryRow(ctx, `
		SELECT status, owner_type FROM market.accounts
		WHERE id=$1 AND market_id=$2 FOR UPDATE`, uuidParam(accountID), uuidParam(marketID)).Scan(&status, &ownerType); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AccountPauseResult{}, false, fmt.Errorf("%w: account %s", ErrNotFound, accountID)
		}
		return AccountPauseResult{}, false, err
	}
	if status == "retired" {
		return AccountPauseResult{}, false, fmt.Errorf("%w: retired account %s cannot be paused", ErrMarketState, accountID)
	}
	if status == "frozen" {
		return AccountPauseResult{MarketID: marketID, AccountID: accountID, Status: "frozen", Replayed: true}, false, nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.accounts SET status='frozen' WHERE id=$1 AND market_id=$2`,
		uuidParam(accountID), uuidParam(marketID)); err != nil {
		return AccountPauseResult{}, false, err
	}
	if ownerType == "ai" {
		if _, err := tx.Exec(ctx, `
			UPDATE market.ai_participants SET status='paused'
			WHERE account_id=$1 AND market_id=$2 AND status='active'`,
			uuidParam(accountID), uuidParam(marketID)); err != nil {
			return AccountPauseResult{}, false, err
		}
	}
	cancelled, err := cancelActiveOrdersTx(ctx, tx, marketID, accountID, reason)
	if err != nil {
		return AccountPauseResult{}, false, err
	}
	if err := insertAudit(ctx, tx, marketID, actorPtrFor(actorUserID), "ACCOUNT_PAUSED", "account", accountID, requestID, reason, map[string]any{
		"account_id": accountID, "owner_type": ownerType, "reason": reason,
		"auto": auto, "cancelled_orders": cancelled,
	}); err != nil {
		return AccountPauseResult{}, false, err
	}
	if err := emitOutboxTx(ctx, tx, marketID, OutboxTopicAccount, "", accountID); err != nil {
		return AccountPauseResult{}, false, err
	}
	return AccountPauseResult{MarketID: marketID, AccountID: accountID, Status: "frozen", CancelledOrders: cancelled}, true, nil
}

// PauseAccount freezes a participant's new orders and cancels its resting
// orders; positions and funds stay untouched. Idempotent when already frozen.
func (s *Service) PauseAccount(ctx context.Context, marketID, accountID string, actorUserID int64, requestID, reason string) (AccountPauseResult, error) {
	if _, err := UUIDString(marketID); err != nil {
		return AccountPauseResult{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if _, err := UUIDString(accountID); err != nil {
		return AccountPauseResult{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if reason == "" {
		reason = "admin pause"
	}
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return AccountPauseResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	res, changed, err := pauseAccountTx(ctx, tx, marketID, accountID, actorUserID, requestID, reason, false)
	if err != nil {
		return AccountPauseResult{}, err
	}
	if changed {
		if err := tx.Commit(ctx); err != nil {
			return AccountPauseResult{}, err
		}
	}
	return res, nil
}

// ResumeAccount restores a frozen participant to active. Retired accounts
// cannot be resumed.
func (s *Service) ResumeAccount(ctx context.Context, marketID, accountID string, actorUserID int64, requestID string) (AccountPauseResult, error) {
	if _, err := UUIDString(marketID); err != nil {
		return AccountPauseResult{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if _, err := UUIDString(accountID); err != nil {
		return AccountPauseResult{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return AccountPauseResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var status, ownerType string
	if err := tx.QueryRow(ctx, `
		SELECT status, owner_type FROM market.accounts
		WHERE id=$1 AND market_id=$2 FOR UPDATE`, uuidParam(accountID), uuidParam(marketID)).Scan(&status, &ownerType); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AccountPauseResult{}, fmt.Errorf("%w: account %s", ErrNotFound, accountID)
		}
		return AccountPauseResult{}, err
	}
	if status == "retired" {
		return AccountPauseResult{}, fmt.Errorf("%w: retired account %s cannot be resumed", ErrMarketState, accountID)
	}
	if status == "active" {
		return AccountPauseResult{MarketID: marketID, AccountID: accountID, Status: "active", Replayed: true}, nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.accounts SET status='active' WHERE id=$1 AND market_id=$2`,
		uuidParam(accountID), uuidParam(marketID)); err != nil {
		return AccountPauseResult{}, err
	}
	if ownerType == "ai" {
		if _, err := tx.Exec(ctx, `
			UPDATE market.ai_participants SET status='active'
			WHERE account_id=$1 AND market_id=$2 AND status='paused'`,
			uuidParam(accountID), uuidParam(marketID)); err != nil {
			return AccountPauseResult{}, err
		}
	}
	if err := insertAudit(ctx, tx, marketID, actorPtrFor(actorUserID), "ACCOUNT_RESUMED", "account", accountID, requestID, "", map[string]any{
		"account_id": accountID, "owner_type": ownerType,
	}); err != nil {
		return AccountPauseResult{}, err
	}
	if err := emitOutboxTx(ctx, tx, marketID, OutboxTopicAccount, "", accountID); err != nil {
		return AccountPauseResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return AccountPauseResult{}, err
	}
	return AccountPauseResult{MarketID: marketID, AccountID: accountID, Status: "active"}, nil
}
