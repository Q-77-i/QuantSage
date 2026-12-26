package marketpg

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"quantsage/market/internal/domain"
	"quantsage/market/internal/engine"
)

type ReconcileBreak struct {
	CheckName  string `json:"check_name"`
	Severity   string `json:"severity"`
	EntityType string `json:"entity_type"`
	EntityID   string `json:"entity_id"`
	Expected   any    `json:"expected,omitempty"`
	Actual     any    `json:"actual,omitempty"`
	Detail     any    `json:"detail,omitempty"`
}

type ReconcileResult struct {
	RunID  string           `json:"run_id"`
	Passed bool             `json:"passed"`
	Breaks []ReconcileBreak `json:"breaks"`
	Checks map[string]int   `json:"checks"`
}

type Reconciler struct {
	Pool *pgxpool.Pool
}

func NewReconciler(pool *pgxpool.Pool) *Reconciler { return &Reconciler{Pool: pool} }

// Run executes the I1–I14 reconciliation checks against the PostgreSQL market
// state, records a reconciliation_runs row and one reconciliation_breaks row
// per discrepancy, and fails the run when any break is found.
func (r *Reconciler) Run(ctx context.Context, marketID, tradeDate, scope, triggeredBy string) (ReconcileResult, error) {
	if scope == "" {
		scope = "on_demand"
	}
	switch scope {
	case "daily", "on_demand", "startup", "season_close":
	default:
		return ReconcileResult{}, fmt.Errorf("%w: invalid reconciliation scope %q", ErrInvalidRequest, scope)
	}
	tx, err := r.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return ReconcileResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var marketPhase, marketTradeDate string
	if err := tx.QueryRow(ctx, `
		SELECT phase, trade_date::text FROM market.markets WHERE id=$1`,
		uuidParam(marketID)).Scan(&marketPhase, &marketTradeDate); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ReconcileResult{}, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return ReconcileResult{}, err
	}
	if tradeDate == "" {
		tradeDate = marketTradeDate
	}
	runID := NewUUID()
	var runTradeDate any
	if tradeDate != "" {
		runTradeDate = pgDateParam(tradeDate)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO market.reconciliation_runs (id, market_id, trade_date, scope, status, triggered_by)
		VALUES ($1, $2, $3, $4, 'running', $5)`,
		uuidParam(runID), uuidParam(marketID), runTradeDate, scope, triggeredBy); err != nil {
		return ReconcileResult{}, err
	}
	result := ReconcileResult{RunID: runID, Checks: make(map[string]int)}
	add := func(check, severity, entityType, entityID string, expected, actual, detail any) {
		result.Checks[check]++
		result.Breaks = append(result.Breaks, ReconcileBreak{
			CheckName: check, Severity: severity, EntityType: entityType,
			EntityID: entityID, Expected: expected, Actual: actual, Detail: detail,
		})
	}

	if err := checkI1(ctx, tx, marketID, add); err != nil {
		return ReconcileResult{}, err
	}
	if err := checkI2(ctx, tx, marketID, add); err != nil {
		return ReconcileResult{}, err
	}
	if err := checkI3I4I10(ctx, tx, marketID, tradeDate, scope, add); err != nil {
		return ReconcileResult{}, err
	}
	if err := checkI5(ctx, tx, marketID, add); err != nil {
		return ReconcileResult{}, err
	}
	if err := checkI6(ctx, tx, marketID, add); err != nil {
		return ReconcileResult{}, err
	}
	if err := checkI7(ctx, tx, marketID, scope, add); err != nil {
		return ReconcileResult{}, err
	}
	if err := checkI8(ctx, tx, marketID, add); err != nil {
		return ReconcileResult{}, err
	}
	if err := checkI9(ctx, tx, marketID, add); err != nil {
		return ReconcileResult{}, err
	}
	if err := checkI11(ctx, tx, marketID, add); err != nil {
		return ReconcileResult{}, err
	}
	if err := checkI12(ctx, tx, marketID, add); err != nil {
		return ReconcileResult{}, err
	}
	if err := checkI13(ctx, tx, marketID, marketPhase, scope, add); err != nil {
		return ReconcileResult{}, err
	}
	if err := checkI14(ctx, tx, marketID, add); err != nil {
		return ReconcileResult{}, err
	}
	if scope == "season_close" {
		if err := checkSeasonExtras(ctx, tx, marketID, add); err != nil {
			return ReconcileResult{}, err
		}
	}

	result.Passed = len(result.Breaks) == 0
	for _, b := range result.Breaks {
		var expectedJSON, actualJSON any
		if b.Expected != nil {
			expectedJSON = mustJSON(b.Expected)
		}
		if b.Actual != nil {
			actualJSON = mustJSON(b.Actual)
		}
		detail := b.Detail
		if detail == nil {
			detail = map[string]any{}
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO market.reconciliation_breaks (run_id, check_name, severity, entity_type, entity_id,
				expected, actual, detail, status)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'open')`,
			uuidParam(runID), b.CheckName, b.Severity, b.EntityType, b.EntityID,
			expectedJSON, actualJSON, mustJSON(detail)); err != nil {
			return ReconcileResult{}, err
		}
	}
	status := "passed"
	if !result.Passed {
		status = "failed"
	}
	summary := map[string]any{
		"checks": result.Checks, "total_breaks": len(result.Breaks),
		"phase": marketPhase, "trade_date": tradeDate,
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.reconciliation_runs
		SET status=$2, summary=$3, finished_at=now()
		WHERE id=$1`, uuidParam(runID), status, mustJSON(summary)); err != nil {
		return ReconcileResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ReconcileResult{}, err
	}
	if !result.Passed {
		if err := pauseMarketOnReconcileBreak(ctx, r.Pool, marketID, runID, scope, triggeredBy, len(result.Breaks)); err != nil {
			return result, fmt.Errorf("reconciliation run %s recorded breaks but auto-pause failed: %w", runID, err)
		}
	}
	return result, nil
}

type addBreakFunc func(check, severity, entityType, entityID string, expected, actual, detail any)

func checkI1(ctx context.Context, tx pgx.Tx, marketID string, add addBreakFunc) error {
	rows, err := tx.Query(ctx, `
		SELECT lt.id::text, COALESCE(la.asset_type, 'MISSING'), COALESCE(SUM(le.delta), 0)::bigint, COUNT(le.id)
		FROM market.ledger_tx lt
		LEFT JOIN market.ledger_entries le ON le.tx_id = lt.id
		LEFT JOIN market.ledger_accounts la ON la.id = le.ledger_account_id
		WHERE lt.market_id = $1
		GROUP BY lt.id, la.asset_type
		HAVING COUNT(le.id) = 0 OR COALESCE(SUM(le.delta), 0) <> 0`, uuidParam(marketID))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var txID, asset string
		var sum, entries int64
		if err := rows.Scan(&txID, &asset, &sum, &entries); err != nil {
			return err
		}
		add("I1", "error", "ledger_tx", txID, map[string]any{"asset": asset, "sum": 0},
			map[string]any{"asset": asset, "sum": sum, "entries": entries}, nil)
	}
	return rows.Err()
}

func checkI2(ctx context.Context, tx pgx.Tx, marketID string, add addBreakFunc) error {
	rows, err := tx.Query(ctx, `
		SELECT la.id::text, la.account_id::text, la.asset_type, COALESCE(la.symbol, ''), b.bucket, b.amount
		FROM market.balances b
		JOIN market.ledger_accounts la ON la.id = b.ledger_account_id
		WHERE la.market_id = $1 AND la.account_id IS NOT NULL AND b.amount < 0`, uuidParam(marketID))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var ledgerID, accountID, asset, symbol, bucket string
		var amount int64
		if err := rows.Scan(&ledgerID, &accountID, &asset, &symbol, &bucket, &amount); err != nil {
			return err
		}
		add("I2", "error", "balance", ledgerID, map[string]any{"min": 0},
			map[string]any{"account_id": accountID, "asset": asset, "symbol": symbol, "bucket": bucket, "amount": amount}, nil)
	}
	return rows.Err()
}

func checkI3I4I10(ctx context.Context, tx pgx.Tx, marketID, tradeDate, scope string, add addBreakFunc) error {
	// In live (on_demand / startup) reconciles, a terminal order whose release
	// reservation task is still pending has not been released by the async
	// settler yet; that in-flight state is not an I5 break. daily /
	// season_close reconciles still require every terminal reservation released.
	allowPendingRelease := scope == "on_demand" || scope == "startup"
	// 1) balances == projection of ledger_entries.
	type balKey struct{ id, bucket string }
	stored := make(map[balKey]int64)
	rows, err := tx.Query(ctx, `
		SELECT b.ledger_account_id::text, b.bucket, b.amount
		FROM market.balances b
		JOIN market.ledger_accounts la ON la.id = b.ledger_account_id
		WHERE la.market_id = $1`, uuidParam(marketID))
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, bucket string
		var amount int64
		if err := rows.Scan(&id, &bucket, &amount); err != nil {
			rows.Close()
			return err
		}
		stored[balKey{id, bucket}] = amount
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	projected := make(map[balKey]int64)
	rows, err = tx.Query(ctx, `
		SELECT le.ledger_account_id::text, le.bucket, COALESCE(SUM(le.delta), 0)::bigint
		FROM market.ledger_entries le
		JOIN market.ledger_tx lt ON lt.id = le.tx_id
		WHERE lt.market_id = $1
		GROUP BY le.ledger_account_id, le.bucket`, uuidParam(marketID))
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, bucket string
		var amount int64
		if err := rows.Scan(&id, &bucket, &amount); err != nil {
			rows.Close()
			return err
		}
		projected[balKey{id, bucket}] = amount
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	allKeys := make(map[balKey]bool)
	for k := range stored {
		allKeys[k] = true
	}
	for k := range projected {
		allKeys[k] = true
	}
	for k := range allKeys {
		want, have := projected[k], stored[k]
		if k.bucket == "" || want != have {
			add("I10", "error", "balance", k.id, map[string]any{"bucket": k.bucket, "amount": want},
				map[string]any{"bucket": k.bucket, "amount": have}, nil)
		}
	}

	// 2) lots -> expected position / security ledger buckets.
	type ownerSymbol struct{ account, symbol string }
	type lotAgg struct {
		total, frozen, sellableRem, lockedRem int64
	}
	lots := make(map[ownerSymbol]lotAgg)
	rows, err = tx.Query(ctx, `
		SELECT pl.account_id::text, pl.symbol,
		       COALESCE(SUM(pl.remaining_qty), 0)::bigint,
		       COALESCE(SUM(pl.frozen_qty), 0)::bigint,
		       COALESCE(SUM(CASE WHEN pl.sellable_date <= $2::date THEN pl.remaining_qty ELSE 0 END), 0)::bigint,
		       COALESCE(SUM(CASE WHEN pl.sellable_date > $2::date THEN pl.remaining_qty ELSE 0 END), 0)::bigint
		FROM market.position_lots pl
		WHERE pl.market_id = $1
		GROUP BY pl.account_id, pl.symbol`, uuidParam(marketID), pgDateParam(tradeDate))
	if err != nil {
		return err
	}
	for rows.Next() {
		var key ownerSymbol
		var agg lotAgg
		if err := rows.Scan(&key.account, &key.symbol, &agg.total, &agg.frozen, &agg.sellableRem, &agg.lockedRem); err != nil {
			rows.Close()
			return err
		}
		lots[key] = agg
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	type posAgg struct{ total, available, frozen, locked int64 }
	positions := make(map[ownerSymbol]posAgg)
	rows, err = tx.Query(ctx, `
		SELECT account_id::text, symbol, total_qty, available_qty, frozen_qty, locked_qty
		FROM market.positions WHERE market_id=$1`, uuidParam(marketID))
	if err != nil {
		return err
	}
	for rows.Next() {
		var key ownerSymbol
		var p posAgg
		if err := rows.Scan(&key.account, &key.symbol, &p.total, &p.available, &p.frozen, &p.locked); err != nil {
			rows.Close()
			return err
		}
		positions[key] = p
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	type secAgg struct{ available, frozen, locked int64 }
	security := make(map[ownerSymbol]secAgg)
	rows, err = tx.Query(ctx, `
		SELECT la.account_id::text, la.symbol,
		       COALESCE(SUM(CASE WHEN b.bucket='available' THEN b.amount ELSE 0 END), 0)::bigint,
		       COALESCE(SUM(CASE WHEN b.bucket='frozen' THEN b.amount ELSE 0 END), 0)::bigint,
		       COALESCE(SUM(CASE WHEN b.bucket='locked' THEN b.amount ELSE 0 END), 0)::bigint
		FROM market.ledger_accounts la
		LEFT JOIN market.balances b ON b.ledger_account_id = la.id
		WHERE la.market_id=$1 AND la.account_id IS NOT NULL AND la.asset_type='STOCK'
		GROUP BY la.account_id, la.symbol`, uuidParam(marketID))
	if err != nil {
		return err
	}
	for rows.Next() {
		var key ownerSymbol
		var s secAgg
		if err := rows.Scan(&key.account, &key.symbol, &s.available, &s.frozen, &s.locked); err != nil {
			rows.Close()
			return err
		}
		security[key] = s
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	heldSellFrozen := make(map[ownerSymbol]int64)
	rows, err = tx.Query(ctx, `
		SELECT r.account_id::text, r.symbol, COALESCE(SUM(rl.qty - rl.consumed_qty), 0)::bigint
		FROM market.reservations r
		JOIN market.reservation_lots rl ON rl.reservation_id = r.id
		WHERE r.market_id=$1 AND r.status='held' AND r.side='sell'
		GROUP BY r.account_id, r.symbol`, uuidParam(marketID))
	if err != nil {
		return err
	}
	for rows.Next() {
		var key ownerSymbol
		var qty int64
		if err := rows.Scan(&key.account, &key.symbol, &qty); err != nil {
			rows.Close()
			return err
		}
		heldSellFrozen[key] = qty
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	keys := make(map[ownerSymbol]bool)
	for k := range lots {
		keys[k] = true
	}
	for k := range positions {
		keys[k] = true
	}
	for k := range security {
		keys[k] = true
	}
	for k := range heldSellFrozen {
		keys[k] = true
	}
	for k := range keys {
		agg := lots[k]
		expectedAvail := agg.sellableRem - agg.frozen
		if expectedAvail < 0 {
			add("I4", "error", "position_lots", k.account+":"+k.symbol,
				map[string]any{"sellable_remaining_minus_frozen": ">=0"},
				map[string]any{"sellable_remaining": agg.sellableRem, "frozen": agg.frozen}, nil)
			expectedAvail = 0
		}
		want := posAgg{total: agg.total, available: expectedAvail, frozen: agg.frozen, locked: agg.lockedRem}
		if p, ok := positions[k]; ok {
			if p != want {
				add("I3", "error", "position", k.account+":"+k.symbol, want, p, nil)
			}
		} else if want != (posAgg{}) {
			add("I3", "error", "position", k.account+":"+k.symbol, want, nil, map[string]any{"exists": false})
		}
		wantSec := secAgg{available: want.available, frozen: want.frozen, locked: want.locked}
		if s, ok := security[k]; ok {
			if s != wantSec {
				add("I3", "error", "security_balance", k.account+":"+k.symbol, wantSec, s, nil)
			}
		} else if wantSec != (secAgg{}) {
			add("I3", "error", "security_balance", k.account+":"+k.symbol, wantSec, nil, map[string]any{"exists": false})
		}
		if agg.frozen != heldSellFrozen[k] {
			add("I4", "error", "lot_frozen", k.account+":"+k.symbol,
				map[string]any{"frozen": heldSellFrozen[k]}, map[string]any{"frozen": agg.frozen}, nil)
		}
	}

	// 3) Reservation remaining vs order status and exact reservation lot sums.
	rows, err = tx.Query(ctx, `
		SELECT r.id::text, r.account_id::text, r.symbol, r.security_remaining,
		       COALESCE(SUM(rl.qty - rl.consumed_qty), 0)::bigint
		FROM market.reservations r
		LEFT JOIN market.reservation_lots rl ON rl.reservation_id = r.id
		WHERE r.market_id=$1 AND r.status='held' AND r.side='sell'
		GROUP BY r.id
		HAVING r.security_remaining <> COALESCE(SUM(rl.qty - rl.consumed_qty), 0)`, uuidParam(marketID))
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, account, symbol string
		var remaining, lotSum int64
		if err := rows.Scan(&id, &account, &symbol, &remaining, &lotSum); err != nil {
			rows.Close()
			return err
		}
		add("I4", "error", "reservation", id, map[string]any{"security_remaining": lotSum},
			map[string]any{"security_remaining": remaining, "account_id": account, "symbol": symbol}, nil)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `
		SELECT o.id::text, o.status, COALESCE(r.status, ''), COALESCE(r.cash_remaining, 0), COALESCE(r.security_remaining, 0)
		FROM market.orders o
		LEFT JOIN market.reservations r ON r.order_id = o.id
		WHERE o.market_id=$1 AND o.status <> 'REJECTED'
		  AND NOT ($2::boolean
		           AND o.status IN ('FILLED','CANCELLED','EXPIRED')
		           AND COALESCE(r.status, '') <> 'released'
		           AND EXISTS (SELECT 1 FROM market.settlement_tasks st
		                       WHERE st.market_id=o.market_id AND st.order_id=o.id
		                         AND st.task_type='RELEASE_RESERVATION' AND st.status='pending'))
		  AND (r.id IS NULL
		       OR (o.status IN ('FILLED','CANCELLED','EXPIRED') AND r.status <> 'released')
		       OR (o.status NOT IN ('FILLED','CANCELLED','EXPIRED') AND r.status <> 'held'))`,
		uuidParam(marketID), allowPendingRelease)
	if err != nil {
		return err
	}
	for rows.Next() {
		var orderID, orderStatus, resStatus string
		var cashRem, secRem int64
		if err := rows.Scan(&orderID, &orderStatus, &resStatus, &cashRem, &secRem); err != nil {
			rows.Close()
			return err
		}
		terminal := orderStatus == "FILLED" || orderStatus == "CANCELLED" || orderStatus == "EXPIRED"
		want := "held"
		if terminal {
			want = "released"
		}
		add("I5", "error", "order_reservation", orderID,
			map[string]any{"order_status": orderStatus, "reservation_status": want},
			map[string]any{"order_status": orderStatus, "reservation_status": resStatus,
				"cash_remaining": cashRem, "security_remaining": secRem}, nil)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	// 4) Frozen cash balance == sum of held reservation cash remaining.
	type accountAgg struct{ frozenCash, reservedCash int64 }
	cashAgg := make(map[string]*accountAgg)
	rows, err = tx.Query(ctx, `
		SELECT la.account_id::text,
		       COALESCE(SUM(CASE WHEN b.bucket='frozen' THEN b.amount ELSE 0 END), 0)::bigint
		FROM market.ledger_accounts la
		LEFT JOIN market.balances b ON b.ledger_account_id = la.id
		WHERE la.market_id=$1 AND la.account_id IS NOT NULL AND la.asset_type='CNY'
		GROUP BY la.account_id`, uuidParam(marketID))
	if err != nil {
		return err
	}
	for rows.Next() {
		var account string
		var frozen int64
		if err := rows.Scan(&account, &frozen); err != nil {
			rows.Close()
			return err
		}
		cashAgg[account] = &accountAgg{frozenCash: frozen}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `
		SELECT account_id::text, COALESCE(SUM(cash_remaining), 0)::bigint
		FROM market.reservations WHERE market_id=$1 AND status='held'
		GROUP BY account_id`, uuidParam(marketID))
	if err != nil {
		return err
	}
	for rows.Next() {
		var account string
		var reserved int64
		if err := rows.Scan(&account, &reserved); err != nil {
			rows.Close()
			return err
		}
		agg := cashAgg[account]
		if agg == nil {
			agg = &accountAgg{}
			cashAgg[account] = agg
		}
		agg.reservedCash = reserved
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for account, agg := range cashAgg {
		if agg.frozenCash != agg.reservedCash {
			add("I5", "error", "cash_frozen", account,
				map[string]any{"frozen": agg.reservedCash}, map[string]any{"frozen": agg.frozenCash}, nil)
		}
	}
	return nil
}

func checkI5(ctx context.Context, tx pgx.Tx, marketID string, add addBreakFunc) error {
	feesCharged := make(map[string]int64)
	rows, err := tx.Query(ctx, `
		SELECT of.order_id::text, COALESCE(SUM(of.commission + of.stamp_tax), 0)::bigint
		FROM market.order_fills of
		JOIN market.trades t ON t.id = of.trade_id
		WHERE t.market_id=$1 AND t.settlement_status='settled'
		GROUP BY of.order_id`, uuidParam(marketID))
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		var fees int64
		if err := rows.Scan(&id, &fees); err != nil {
			rows.Close()
			return err
		}
		feesCharged[id] = fees
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `
		SELECT o.id::text, o.symbol, o.order_type, COALESCE(o.price, 0), o.qty, o.filled_qty, o.remaining_qty,
		       o.trade_date::text, COALESCE(r.cash_remaining, 0), COALESCE(sd.limit_up, 0)
		FROM market.orders o
		JOIN market.reservations r ON r.order_id = o.id AND r.status='held'
		LEFT JOIN market.symbol_days sd
		  ON sd.market_id=o.market_id AND sd.symbol=o.symbol AND sd.trade_date=o.trade_date
		WHERE o.market_id=$1 AND o.side='buy'
		  AND o.status NOT IN ('FILLED','CANCELLED','EXPIRED','REJECTED')`, uuidParam(marketID))
	if err != nil {
		return err
	}
	type rowData struct {
		id, symbol, orderType, tradeDate                      string
		price, qty, filled, remaining, cashRemaining, limitUp int64
	}
	var active []rowData
	for rows.Next() {
		var d rowData
		if err := rows.Scan(&d.id, &d.symbol, &d.orderType, &d.price, &d.qty, &d.filled, &d.remaining,
			&d.tradeDate, &d.cashRemaining, &d.limitUp); err != nil {
			rows.Close()
			return err
		}
		active = append(active, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, d := range active {
		reservePrice := d.price
		if d.orderType == "market" {
			reservePrice = d.limitUp
		}
		if reservePrice <= 0 {
			add("I5", "error", "order", d.id, map[string]any{"reserve_price_positive": true},
				map[string]any{"reserve_price": reservePrice}, nil)
			continue
		}
		initialReserve, err := domain.BuyReserveCents(d.qty, reservePrice)
		if err != nil {
			return err
		}
		feeCeiling := initialReserve - d.qty*reservePrice
		remainingFeeAllowance := feeCeiling - feesCharged[d.id]
		if remainingFeeAllowance < 0 {
			remainingFeeAllowance = 0
		}
		minFrozen := d.remaining*reservePrice + remainingFeeAllowance
		if d.cashRemaining < minFrozen {
			add("I5", "error", "order", d.id, map[string]any{"cash_remaining_min": minFrozen},
				map[string]any{"cash_remaining": d.cashRemaining, "remaining_qty": d.remaining,
					"reserve_price": reservePrice, "fees_charged": feesCharged[d.id]}, nil)
		}
	}
	return nil
}

func checkI6(ctx context.Context, tx pgx.Tx, marketID string, add addBreakFunc) error {
	rows, err := tx.Query(ctx, `
		SELECT o.id::text, o.qty, o.filled_qty, o.remaining_qty, o.status,
		       COALESCE((SELECT SUM(of.qty) FROM market.order_fills of WHERE of.order_id=o.id), 0)::bigint
		FROM market.orders o WHERE o.market_id=$1`, uuidParam(marketID))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, status string
		var qty, filled, remaining, fillSum int64
		if err := rows.Scan(&id, &qty, &filled, &remaining, &status, &fillSum); err != nil {
			return err
		}
		terminal := status == "FILLED" || status == "CANCELLED" || status == "EXPIRED" || status == "REJECTED"
		ok := filled == fillSum && filled >= 0 && filled <= qty && remaining >= 0 && filled+remaining <= qty
		if terminal {
			ok = ok && remaining == 0
		} else {
			ok = ok && remaining == qty-filled
		}
		if !ok {
			add("I6", "error", "order", id,
				map[string]any{"filled_qty": fillSum, "terminal_remaining": 0},
				map[string]any{"qty": qty, "filled_qty": filled, "remaining_qty": remaining,
					"status": status, "fill_sum": fillSum}, nil)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// Every order's persisted event timeline must be a legal state-machine path.
	evRows, err := tx.Query(ctx, `
		SELECT oe.order_id::text, oe.seq, oe.event_type, COALESCE(oe.from_status,''), COALESCE(oe.to_status,'')
		FROM market.order_events oe
		JOIN market.orders o ON o.id = oe.order_id
		WHERE o.market_id=$1
		ORDER BY oe.order_id, oe.seq`, uuidParam(marketID))
	if err != nil {
		return err
	}
	defer evRows.Close()
	var curOrder, prevTo string
	var prevSeq int
	for evRows.Next() {
		var orderID, event, from, to string
		var seq int
		if err := evRows.Scan(&orderID, &seq, &event, &from, &to); err != nil {
			return err
		}
		if orderID != curOrder {
			curOrder, prevTo, prevSeq = orderID, "", 0
		}
		invalid := false
		if seq != prevSeq+1 {
			invalid = true
		} else if prevSeq == 0 {
			if from != "" {
				invalid = true
			} else if !((event == "QUEUED" && to == "QUEUED") || (event == "RISK_REJECT" && to == "REJECTED")) {
				invalid = true
			}
		} else if from != prevTo {
			invalid = true
		} else if event == "CANCEL_REJECTED" {
			if from != to || !domain.OrderStatus(from).IsTerminal() {
				invalid = true
			}
		} else {
			next, ok := domain.Transition(domain.OrderStatus(from), domain.OrderEvent(event))
			if !ok || string(next) != to {
				invalid = true
			}
		}
		if invalid {
			add("I6", "error", "order_event", orderID,
				map[string]any{"legal_state_machine_path": true},
				map[string]any{"seq": seq, "event": event, "from_status": from, "to_status": to,
					"prev_to_status": prevTo}, nil)
		}
		prevTo, prevSeq = to, seq
	}
	return evRows.Err()
}

func checkI7(ctx context.Context, tx pgx.Tx, marketID, scope string, add addBreakFunc) error {
	// In live (on_demand / startup) reconciles, a trade with a pending
	// SETTLE_TRADE task is still in flight, not a break (the async settler has
	// not processed it yet); daily / season_close reconciles still require all
	// trades settled.
	allowPendingSettlement := scope == "on_demand" || scope == "startup"
	// Trades must be settled with exactly one settle_trade ledger transaction.
	rows, err := tx.Query(ctx, `
		SELECT t.id::text, t.settlement_status, COUNT(lt.id)
		FROM market.trades t
		LEFT JOIN market.ledger_tx lt
		  ON lt.market_id=t.market_id AND lt.tx_type='settle_trade' AND lt.ref_id=t.id::text
		WHERE t.market_id=$1
		  AND (NOT $2::boolean OR NOT EXISTS (
		      SELECT 1 FROM market.settlement_tasks st
		      WHERE st.market_id=t.market_id AND st.trade_id=t.id
		        AND st.task_type='SETTLE_TRADE' AND st.status='pending'))
		GROUP BY t.id
		HAVING t.settlement_status <> 'settled' OR COUNT(lt.id) <> 1`, uuidParam(marketID), allowPendingSettlement)
	if err != nil {
		return err
	}
	for rows.Next() {
		var tradeID, status string
		var txCount int64
		if err := rows.Scan(&tradeID, &status, &txCount); err != nil {
			rows.Close()
			return err
		}
		add("I7", "error", "trade", tradeID, map[string]any{"settlement_status": "settled", "settle_tx_count": 1},
			map[string]any{"settlement_status": status, "settle_tx_count": txCount}, nil)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `
		SELECT lt.id::text, lt.ref_id
		FROM market.ledger_tx lt
		LEFT JOIN market.trades t ON t.id::text = lt.ref_id AND t.market_id = lt.market_id
		WHERE lt.market_id=$1 AND lt.tx_type='settle_trade' AND t.id IS NULL`, uuidParam(marketID))
	if err != nil {
		return err
	}
	for rows.Next() {
		var txID, refID string
		if err := rows.Scan(&txID, &refID); err != nil {
			rows.Close()
			return err
		}
		add("I7", "error", "ledger_tx", txID, map[string]any{"trade_ref": "exists"}, map[string]any{"ref_id": refID}, nil)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `
		SELECT of.id::text, of.trade_id::text, of.settlement_status, COALESCE(of.settled_tx_id::text, '')
		FROM market.order_fills of
		JOIN market.trades t ON t.id = of.trade_id
		WHERE t.market_id=$1
		  AND (NOT $2::boolean OR NOT EXISTS (
		      SELECT 1 FROM market.settlement_tasks st
		      WHERE st.market_id=t.market_id AND st.trade_id=t.id
		        AND st.task_type='SETTLE_TRADE' AND st.status='pending'))
		  AND (of.settlement_status <> 'settled' OR of.settled_tx_id IS NULL
		       OR NOT EXISTS (SELECT 1 FROM market.ledger_tx lt
		                      WHERE lt.id=of.settled_tx_id AND lt.tx_type='settle_trade' AND lt.ref_id=t.id::text))`,
		uuidParam(marketID), allowPendingSettlement)
	if err != nil {
		return err
	}
	for rows.Next() {
		var fillID, tradeID, status, txID string
		if err := rows.Scan(&fillID, &tradeID, &status, &txID); err != nil {
			rows.Close()
			return err
		}
		add("I7", "error", "order_fill", fillID,
			map[string]any{"settlement_status": "settled", "settled_tx_matches_trade": true},
			map[string]any{"trade_id": tradeID, "settlement_status": status, "settled_tx_id": txID}, nil)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `
		SELECT t.id::text, COUNT(of.id)
		FROM market.trades t
		LEFT JOIN market.order_fills of ON of.trade_id = t.id
		WHERE t.market_id=$1
		GROUP BY t.id
		HAVING COUNT(of.id) <> 2`, uuidParam(marketID))
	if err != nil {
		return err
	}
	for rows.Next() {
		var tradeID string
		var fills int64
		if err := rows.Scan(&tradeID, &fills); err != nil {
			rows.Close()
			return err
		}
		add("I7", "error", "trade", tradeID, map[string]any{"fills": 2}, map[string]any{"fills": fills}, nil)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `
		SELECT st.id::text, st.event_id::text, st.status
		FROM market.settlement_tasks st
		LEFT JOIN market.settled_events se ON se.event_id = st.event_id
		WHERE st.market_id=$1 AND st.status='done' AND se.event_id IS NULL`, uuidParam(marketID))
	if err != nil {
		return err
	}
	for rows.Next() {
		var taskID, eventID, status string
		if err := rows.Scan(&taskID, &eventID, &status); err != nil {
			rows.Close()
			return err
		}
		add("I7", "error", "settlement_task", taskID, map[string]any{"settled_event": true},
			map[string]any{"event_id": eventID, "status": status}, nil)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `
		SELECT id::text, status, attempts, last_error FROM market.settlement_tasks
		WHERE market_id=$1 AND status='failed'`, uuidParam(marketID))
	if err != nil {
		return err
	}
	for rows.Next() {
		var taskID, status, lastErr string
		var attempts int
		if err := rows.Scan(&taskID, &status, &attempts, &lastErr); err != nil {
			rows.Close()
			return err
		}
		add("I7", "error", "settlement_task", taskID, map[string]any{"status": "pending/done"},
			map[string]any{"status": status, "attempts": attempts, "last_error": lastErr}, nil)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if scope == "daily" || scope == "season_close" {
		var pending int64
		if err := tx.QueryRow(ctx, `
			SELECT COUNT(*) FROM market.settlement_tasks WHERE market_id=$1 AND status='pending'`,
			uuidParam(marketID)).Scan(&pending); err != nil {
			return err
		}
		if pending > 0 {
			add("I7", "error", "settlement_tasks", marketID, map[string]any{"pending": 0}, map[string]any{"pending": pending}, nil)
		}
	}
	return nil
}

func checkI8(ctx context.Context, tx pgx.Tx, marketID string, add addBreakFunc) error {
	rows, err := tx.Query(ctx, `
		SELECT shard_id, COUNT(*), MIN(seq), MAX(seq)
		FROM market.engine_journal WHERE market_id=$1
		GROUP BY shard_id ORDER BY shard_id`, uuidParam(marketID))
	if err != nil {
		return err
	}
	type journalBounds struct{ count, minSeq, maxSeq int64 }
	bounds := make(map[int]journalBounds)
	for rows.Next() {
		var shard int
		var b journalBounds
		if err := rows.Scan(&shard, &b.count, &b.minSeq, &b.maxSeq); err != nil {
			rows.Close()
			return err
		}
		if b.minSeq != 1 || b.maxSeq != b.count {
			add("I8", "error", "engine_journal", fmt.Sprintf("shard:%d", shard),
				map[string]any{"min_seq": 1, "max_seq": b.count},
				map[string]any{"min_seq": b.minSeq, "max_seq": b.maxSeq, "count": b.count}, nil)
		}
		bounds[shard] = b
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	// Verify every snapshot hash and restore cumulative snapshots; to keep the
	// check bounded, verify all hashes and replay the journal tail from the
	// latest snapshot per shard.
	snapRows, err := tx.Query(ctx, `
		SELECT shard_id, seq, state, state_hash FROM market.engine_snapshots
		WHERE market_id=$1 ORDER BY shard_id, seq`, uuidParam(marketID))
	if err != nil {
		return err
	}
	type snap struct {
		shard  int
		seq    int64
		state  []byte
		hashed string
	}
	var snaps []snap
	for snapRows.Next() {
		var s snap
		if err := snapRows.Scan(&s.shard, &s.seq, &s.state, &s.hashed); err != nil {
			snapRows.Close()
			return err
		}
		snaps = append(snaps, s)
	}
	snapRows.Close()
	if err := snapRows.Err(); err != nil {
		return err
	}
	latest := make(map[int]snap)
	for _, s := range snaps {
		sum := sha256.Sum256(s.state)
		if hex.EncodeToString(sum[:]) != s.hashed {
			add("I8", "error", "engine_snapshot", fmt.Sprintf("shard:%d:seq:%d", s.shard, s.seq),
				map[string]any{"state_hash": "sha256(state)"}, map[string]any{"state_hash": s.hashed}, nil)
			continue
		}
		eng, err := engine.RestoreSnapshot(s.state)
		if err != nil {
			add("I8", "error", "engine_snapshot", fmt.Sprintf("shard:%d:seq:%d", s.shard, s.seq),
				map[string]any{"restore": "ok"}, map[string]any{"error": err.Error()}, nil)
			continue
		}
		if eng.LastSeq() != s.seq {
			add("I8", "error", "engine_snapshot", fmt.Sprintf("shard:%d:seq:%d", s.shard, s.seq),
				map[string]any{"engine_seq": s.seq}, map[string]any{"engine_seq": eng.LastSeq()}, nil)
			continue
		}
		latest[s.shard] = s
	}
	shards := make([]int, 0, len(latest))
	for shard := range latest {
		shards = append(shards, shard)
	}
	sort.Ints(shards)
	for _, shard := range shards {
		s := latest[shard]
		eng, err := engine.RestoreSnapshot(s.state)
		if err != nil {
			continue
		}
		rows, err := tx.Query(ctx, `
			SELECT seq, payload FROM market.engine_journal
			WHERE market_id=$1 AND shard_id=$2 AND seq > $3 ORDER BY seq`,
			uuidParam(marketID), shard, s.seq)
		if err != nil {
			return err
		}
		var entries []engine.JournalEntry
		for rows.Next() {
			var seq int64
			var payload []byte
			if err := rows.Scan(&seq, &payload); err != nil {
				rows.Close()
				return err
			}
			var entry engine.JournalEntry
			if err := json.Unmarshal(payload, &entry); err != nil {
				rows.Close()
				add("I8", "error", "engine_journal", fmt.Sprintf("shard:%d:seq:%d", shard, seq),
					map[string]any{"payload": "valid JSON"}, map[string]any{"error": err.Error()}, nil)
				continue
			}
			if entry.Seq != seq {
				rows.Close()
				add("I8", "error", "engine_journal", fmt.Sprintf("shard:%d:seq:%d", shard, seq),
					map[string]any{"payload_seq": seq}, map[string]any{"payload_seq": entry.Seq}, nil)
				continue
			}
			entries = append(entries, entry)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if err := engine.ReplayEntries(eng, entries); err != nil {
			add("I8", "error", "engine_journal", fmt.Sprintf("shard:%d", shard),
				map[string]any{"replay": "consistent"}, map[string]any{"error": err.Error()}, nil)
			continue
		}
		if err := eng.CheckInvariants(); err != nil {
			add("I8", "error", "engine_journal", fmt.Sprintf("shard:%d", shard),
				map[string]any{"engine_invariants": "ok"}, map[string]any{"error": err.Error()}, nil)
		}
		if b, ok := bounds[shard]; ok && eng.LastSeq() != b.maxSeq {
			add("I8", "error", "engine_journal", fmt.Sprintf("shard:%d", shard),
				map[string]any{"replayed_seq": b.maxSeq}, map[string]any{"replayed_seq": eng.LastSeq()}, nil)
		}
	}
	return nil
}

func checkI9(ctx context.Context, tx pgx.Tx, marketID string, add addBreakFunc) error {
	rows, err := tx.Query(ctx, `
		SELECT t.id::text, t.symbol, t.price, t.qty, COALESCE(sd.limit_down, 0), COALESCE(sd.limit_up, 0)
		FROM market.trades t
		LEFT JOIN market.symbol_days sd
		  ON sd.market_id=t.market_id AND sd.symbol=t.symbol AND sd.trade_date=t.trade_date
		WHERE t.market_id=$1
		  AND (sd.symbol IS NULL OR t.price < sd.limit_down OR t.price > sd.limit_up
		       OR t.qty <= 0 OR t.qty % 100 <> 0)`, uuidParam(marketID))
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, symbol string
		var price, qty, down, up int64
		if err := rows.Scan(&id, &symbol, &price, &qty, &down, &up); err != nil {
			rows.Close()
			return err
		}
		add("I9", "error", "trade", id,
			map[string]any{"band": []int64{down, up}, "qty_multiple_of": 100},
			map[string]any{"symbol": symbol, "price": price, "qty": qty}, nil)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `
		SELECT id::text, qty, status FROM market.orders
		WHERE market_id=$1 AND status <> 'REJECTED' AND (qty <= 0 OR qty % 100 <> 0)`, uuidParam(marketID))
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, status string
		var qty int64
		if err := rows.Scan(&id, &qty, &status); err != nil {
			rows.Close()
			return err
		}
		add("I9", "error", "order", id, map[string]any{"qty_multiple_of": 100},
			map[string]any{"qty": qty, "status": status}, nil)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `
		SELECT rl.reservation_id::text, rl.lot_id::text, o.trade_date::text, pl.sellable_date::text
		FROM market.reservation_lots rl
		JOIN market.reservations r ON r.id = rl.reservation_id
		JOIN market.orders o ON o.id = r.order_id
		JOIN market.position_lots pl ON pl.id = rl.lot_id
		WHERE r.market_id=$1 AND r.side='sell' AND pl.sellable_date > o.trade_date`, uuidParam(marketID))
	if err != nil {
		return err
	}
	for rows.Next() {
		var resID, lotID, orderDate, sellableDate string
		if err := rows.Scan(&resID, &lotID, &orderDate, &sellableDate); err != nil {
			rows.Close()
			return err
		}
		add("I9", "error", "reservation", resID, map[string]any{"lot_sellable_on_or_before": orderDate},
			map[string]any{"lot_id": lotID, "sellable_date": sellableDate}, nil)
	}
	rows.Close()
	return rows.Err()
}

func checkI11(ctx context.Context, tx pgx.Tx, marketID string, add addBreakFunc) error {
	rows, err := tx.Query(ctx, `
		SELECT account_id::text, client_order_id, COUNT(*)
		FROM market.orders WHERE market_id=$1
		GROUP BY account_id, client_order_id HAVING COUNT(*) > 1`, uuidParam(marketID))
	if err != nil {
		return err
	}
	for rows.Next() {
		var account, clientID string
		var count int64
		if err := rows.Scan(&account, &clientID, &count); err != nil {
			rows.Close()
			return err
		}
		add("I11", "error", "order_idempotency", account+":"+clientID, map[string]any{"count": 1}, map[string]any{"count": count}, nil)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `
		SELECT idempotency_key, COUNT(*) FROM market.ledger_tx
		WHERE market_id=$1 GROUP BY idempotency_key HAVING COUNT(*) > 1`, uuidParam(marketID))
	if err != nil {
		return err
	}
	for rows.Next() {
		var key string
		var count int64
		if err := rows.Scan(&key, &count); err != nil {
			rows.Close()
			return err
		}
		add("I11", "error", "ledger_idempotency", key, map[string]any{"count": 1}, map[string]any{"count": count}, nil)
	}
	rows.Close()
	return rows.Err()
}

func checkI12(ctx context.Context, tx pgx.Tx, marketID string, add addBreakFunc) error {
	rows, err := tx.Query(ctx, `
		SELECT la.asset_type, COALESCE(SUM(b.amount), 0)::bigint
		FROM market.ledger_accounts la
		JOIN market.balances b ON b.ledger_account_id = la.id
		WHERE la.market_id=$1
		GROUP BY la.asset_type
		HAVING COALESCE(SUM(b.amount), 0) <> 0`, uuidParam(marketID))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var asset string
		var sum int64
		if err := rows.Scan(&asset, &sum); err != nil {
			return err
		}
		add("I12", "error", "asset_conservation", asset, map[string]any{"sum": 0}, map[string]any{"sum": sum}, nil)
	}
	return rows.Err()
}

func checkI13(ctx context.Context, tx pgx.Tx, marketID, phase, scope string, add addBreakFunc) error {
	if phase != "closed" && scope != "season_close" {
		return nil
	}
	var nonTerminal, heldReservations, pendingTasks int64
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.orders
		WHERE market_id=$1 AND status NOT IN ('FILLED','CANCELLED','EXPIRED','REJECTED')`,
		uuidParam(marketID)).Scan(&nonTerminal); err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.reservations WHERE market_id=$1 AND status='held'`,
		uuidParam(marketID)).Scan(&heldReservations); err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.settlement_tasks WHERE market_id=$1 AND status IN ('pending','failed')`,
		uuidParam(marketID)).Scan(&pendingTasks); err != nil {
		return err
	}
	if nonTerminal != 0 {
		add("I13", "error", "orders", marketID, map[string]any{"non_terminal": 0}, map[string]any{"non_terminal": nonTerminal}, nil)
	}
	if heldReservations != 0 {
		add("I13", "error", "reservations", marketID, map[string]any{"held": 0}, map[string]any{"held": heldReservations}, nil)
	}
	if pendingTasks != 0 {
		add("I13", "error", "settlement_tasks", marketID, map[string]any{"unfinished": 0}, map[string]any{"unfinished": pendingTasks}, nil)
	}
	return nil
}

// checkSeasonExtras runs the season_close specific checks: every participant
// account's genesis funding equals its initial capital, and every participant
// has a final-day equity snapshot.
func checkSeasonExtras(ctx context.Context, tx pgx.Tx, marketID string, add addBreakFunc) error {
	rows, err := tx.Query(ctx, `
		SELECT a.id::text, a.initial_capital,
		       (SELECT COUNT(*) FROM market.ledger_tx lt
		        WHERE lt.market_id=a.market_id AND lt.tx_type='genesis_funding' AND lt.ref_id=a.id::text),
		       COALESCE((SELECT SUM(le.delta)
		                 FROM market.ledger_entries le
		                 JOIN market.ledger_tx lt ON lt.id=le.tx_id
		                 JOIN market.ledger_accounts la ON la.id=le.ledger_account_id
		                 WHERE lt.market_id=a.market_id AND lt.tx_type='genesis_funding'
		                   AND lt.ref_id=a.id::text AND la.account_id=a.id
		                   AND la.asset_type='CNY' AND le.bucket='available'), 0)::bigint
		FROM market.accounts a
		WHERE a.market_id=$1 AND a.owner_type IN ('user','ai') AND a.initial_capital > 0
		ORDER BY a.id`, uuidParam(marketID))
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		var initial, txCount, funded int64
		if err := rows.Scan(&id, &initial, &txCount, &funded); err != nil {
			rows.Close()
			return err
		}
		if txCount != 1 || funded != initial {
			add("I12", "error", "account_funding", id,
				map[string]any{"genesis_tx": 1, "funded_cents": initial},
				map[string]any{"genesis_tx": txCount, "funded_cents": funded}, nil)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `
		SELECT a.id::text FROM market.accounts a
		WHERE a.market_id=$1 AND a.owner_type IN ('user','ai')
		  AND NOT EXISTS (
		      SELECT 1 FROM market.account_equity_daily d
		      WHERE d.market_id=a.market_id AND d.account_id=a.id
		        AND d.trade_date=(SELECT MAX(trade_date) FROM market.trading_days WHERE market_id=a.market_id))
		ORDER BY a.id`, uuidParam(marketID))
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		add("I13", "error", "account_equity_daily", id,
			map[string]any{"final_snapshot": true}, map[string]any{"final_snapshot": false}, nil)
	}
	rows.Close()
	return rows.Err()
}

func checkI14(ctx context.Context, tx pgx.Tx, marketID string, add addBreakFunc) error {
	rows, err := tx.Query(ctx, `
		SELECT ar.id::text, ar.status, COALESCE(ar.executed_tx_id::text, ''),
		       COALESCE(lt.tx_type, ''), COALESCE(lt.adjustment_request_id::text, ''),
		       EXISTS (SELECT 1 FROM market.admin_audit a
		               WHERE a.market_id=ar.market_id AND a.target_type='adjustment_request'
		                 AND a.target_id=ar.id::text)
		FROM market.adjustment_requests ar
		LEFT JOIN market.ledger_tx lt ON lt.id = ar.executed_tx_id
		WHERE ar.market_id=$1 AND ar.status='applied'`, uuidParam(marketID))
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, status, txID, txType, txReq string
		var hasAudit bool
		if err := rows.Scan(&id, &status, &txID, &txType, &txReq, &hasAudit); err != nil {
			rows.Close()
			return err
		}
		if txID == "" || txType != "adjustment" || txReq != id || !hasAudit {
			add("I14", "error", "adjustment_request", id,
				map[string]any{"executed_tx": "adjustment", "request_link": true, "audit": true},
				map[string]any{"status": status, "executed_tx_id": txID, "tx_type": txType,
					"tx_request_id": txReq, "audit": hasAudit}, nil)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `
		SELECT id::text FROM market.ledger_tx
		WHERE market_id=$1 AND tx_type='adjustment' AND adjustment_request_id IS NULL`, uuidParam(marketID))
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		add("I14", "error", "ledger_tx", id, map[string]any{"adjustment_request_id": "required"}, map[string]any{"adjustment_request_id": ""}, nil)
	}
	rows.Close()
	return rows.Err()
}
