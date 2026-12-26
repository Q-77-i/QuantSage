package marketpg

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"quantsage/market/internal/engine"
)

// pauseMarketOnReconcileBreak implements SPEC §5.13 (D9): when a reconciliation
// run found breaks and the market is in a live tradable phase, pause it
// (lunch_break) exactly like PauseMarket, with a system audit row (actor NULL,
// request_id reconcile:<run_id>, payload previous_phase / run_id / breaks).
// Non-tradable or already-paused/closed markets are a no-op.
func pauseMarketOnReconcileBreak(ctx context.Context, pool *pgxpool.Pool, marketID, runID, scope, triggeredBy string, breaks int) error {
	if _, err := UUIDString(marketID); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	svc := NewService(pool)
	tx, err := beginTx(ctx, pool)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var status, current, tradeDate string
	if err := tx.QueryRow(ctx, `
		SELECT status, phase, trade_date::text FROM market.markets WHERE id=$1 FOR UPDATE`,
		uuidParam(marketID)).Scan(&status, &current, &tradeDate); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return err
	}
	pausablePhase := current == string(engine.PhaseOpeningAuction) ||
		current == string(engine.PhaseContinuous) ||
		current == string(engine.PhaseClosingAuction)
	if !(status == "trading" || status == "preopen") || !pausablePhase {
		return nil
	}
	target := string(engine.PhaseLunchBreak)
	if _, err := tx.Exec(ctx, `
		UPDATE market.markets SET phase=$2, phase_seq=phase_seq+1,
		    phase_started_at=now(), updated_at=now() WHERE id=$1`,
		uuidParam(marketID), target); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.trading_days SET phase=$3 WHERE market_id=$1 AND trade_date=$2`,
		uuidParam(marketID), pgDateParam(tradeDate), target); err != nil {
		return err
	}
	if _, err := enqueuePhaseTx(ctx, tx, svc, marketID, engine.Phase(target)); err != nil {
		return err
	}
	payload := map[string]any{
		"previous_phase": current,
		"source":         "reconciler",
		"run_id":         runID,
		"scope":          scope,
		"triggered_by":   triggeredBy,
		"breaks":         breaks,
	}
	if err := insertAudit(ctx, tx, marketID, nil, "MARKET_PAUSED", "market", marketID, "reconcile:"+runID, "", payload); err != nil {
		return err
	}
	if err := emitOutboxTx(ctx, tx, marketID, OutboxTopicMarket, "", ""); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
