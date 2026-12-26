package marketpg

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"quantsage/market/internal/domain"
)

// Settler applies engine settlement_tasks to the ledger in ordered,
// idempotent single transactions guarded by settled_events(event_id).
// Shards, when non-empty, restricts this worker to the listed shards. Tasks
// for one shard must be processed in engine_seq order (e.g. trade settlement
// before reservation release); running several workers over the same shard
// breaks that order, while one worker per shard keeps per-shard order and
// parallelises across shards.
type Settler struct {
	Pool   *pgxpool.Pool
	Shards []int32
}

func NewSettler(pool *pgxpool.Pool) *Settler { return &Settler{Pool: pool} }

// NewSettlerForShards creates a settler restricted to the given shard ids.
func NewSettlerForShards(pool *pgxpool.Pool, shards []int) *Settler {
	ids := make([]int32, 0, len(shards))
	for _, id := range shards {
		ids = append(ids, int32(id))
	}
	return &Settler{Pool: pool, Shards: ids}
}

type settlementTask struct {
	ID            int64
	MarketID      string
	ShardID       int
	EngineSeq     int64
	EventID       string
	EngineEventID string
	TaskType      string
	TradeID       string
	OrderID       string
}

func (s *Settler) recordFailure(ctx context.Context, taskID int64, cause error) {
	recordSettlementFailure(ctx, s.Pool, taskID, cause)
}

func recordSettlementFailure(ctx context.Context, pool *pgxpool.Pool, taskID int64, cause error) {
	_, _ = pool.Exec(ctx, `
		UPDATE market.settlement_tasks
		SET attempts = attempts + 1, last_error = $2
		WHERE id = $1`, taskID, cause.Error())
}

// applyClaimedTask applies one claimed task inside tx and marks it done. The
// settled_events unique constraint is the idempotency gate: only the
// transaction that inserts the event applies it; a duplicate is acknowledged
// without touching balances.
func applyClaimedTask(ctx context.Context, tx pgx.Tx, settler *Settler, task *settlementTask) error {
	var inserted string
	err := tx.QueryRow(ctx, `
		INSERT INTO market.settled_events (event_id) VALUES ($1)
		ON CONFLICT (event_id) DO NOTHING
		RETURNING event_id::text`, uuidParam(task.EventID)).Scan(&inserted)
	if errors.Is(err, pgx.ErrNoRows) {
		_, err := tx.Exec(ctx, `
			UPDATE market.settlement_tasks
			SET status='done', attempts=attempts+1, processed_at=now()
			WHERE id=$1`, task.ID)
		return err
	}
	if err != nil {
		return err
	}
	switch task.TaskType {
	case "SETTLE_TRADE":
		err = settler.settleTradeTx(ctx, tx, task)
	case "RELEASE_RESERVATION":
		err = settler.releaseReservationTx(ctx, tx, task)
	default:
		err = fmt.Errorf("unsupported settlement task %s", task.TaskType)
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		UPDATE market.settlement_tasks
		SET status='done', attempts=attempts+1, last_error='', processed_at=now()
		WHERE id=$1`, task.ID)
	return err
}

// ProcessNext claims the next pending task (ordered by shard, engine_seq, id),
// applies it atomically, and marks it done. If the task's event_id was already
// settled it is acknowledged without applying again.
func (s *Settler) ProcessNext(ctx context.Context) error {
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var task settlementTask
	query := `
		SELECT id, market_id::text, shard_id, engine_seq, event_id::text, engine_event_id,
		       task_type, COALESCE(trade_id::text, ''), COALESCE(order_id::text, '')
		FROM market.settlement_tasks
		WHERE status='pending'
		ORDER BY shard_id, engine_seq, id
		LIMIT 1
		FOR UPDATE SKIP LOCKED`
	var args []any
	if len(s.Shards) > 0 {
		query = `
		SELECT id, market_id::text, shard_id, engine_seq, event_id::text, engine_event_id,
		       task_type, COALESCE(trade_id::text, ''), COALESCE(order_id::text, '')
		FROM market.settlement_tasks
		WHERE status='pending' AND shard_id = ANY($1)
		ORDER BY engine_seq, id
		LIMIT 1
		FOR UPDATE SKIP LOCKED`
		args = append(args, s.Shards)
	}
	err = tx.QueryRow(ctx, query, args...).Scan(
		&task.ID, &task.MarketID, &task.ShardID, &task.EngineSeq, &task.EventID,
		&task.EngineEventID, &task.TaskType, &task.TradeID, &task.OrderID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoWork
		}
		return err
	}
	if err := applyClaimedTask(ctx, tx, s, &task); err != nil {
		_ = tx.Rollback(ctx)
		s.recordFailure(ctx, task.ID, err)
		return err
	}
	return tx.Commit(ctx)
}

// ProcessAll applies pending tasks until the queue is empty.
func (s *Settler) ProcessAll(ctx context.Context) (int, error) {
	count := 0
	for {
		err := s.ProcessNext(ctx)
		if errors.Is(err, ErrNoWork) {
			return count, nil
		}
		if err != nil {
			return count, err
		}
		count++
	}
}

func proportionalPositive(total, part, whole int64) (int64, error) {
	if whole <= 0 || part < 0 || part > whole || total < 0 {
		return 0, fmt.Errorf("invalid proportional args total=%d part=%d whole=%d", total, part, whole)
	}
	if part == whole {
		return total, nil
	}
	num, ok := safeMul(total, part)
	if !ok {
		return 0, fmt.Errorf("overflow in proportional")
	}
	return roundHalfUpInt(num, whole), nil
}

func proportionalSigned(total, part, whole int64) (int64, error) {
	if whole <= 0 || part < 0 || part > whole {
		return 0, fmt.Errorf("invalid proportional args total=%d part=%d whole=%d", total, part, whole)
	}
	if part == whole || total == 0 {
		return total, nil
	}
	negative := total < 0
	absTotal := total
	if negative {
		absTotal = -absTotal
	}
	num, ok := safeMul(absTotal, part)
	if !ok {
		return 0, fmt.Errorf("overflow in proportional")
	}
	share := roundHalfUpInt(num, whole)
	if negative {
		return -share, nil
	}
	return share, nil
}

func safeMul(a, b int64) (int64, bool) {
	if a < 0 || b < 0 {
		return 0, false
	}
	if a == 0 || b == 0 {
		return 0, true
	}
	if a > (1<<63-1)/b {
		return 0, false
	}
	return a * b, true
}

func roundHalfUpInt(num, den int64) int64 {
	if den <= 0 {
		return 0
	}
	return (num + den/2) / den
}

type tradeRow struct {
	ID              string
	MarketID        string
	ShardID         int
	Symbol          string
	TradeDate       string
	PriceCents      int64
	Qty             int64
	BuyOrderID      string
	SellOrderID     string
	BuyAccountID    string
	SellAccountID   string
	AggressorSide   string
	EngineTradeID   string
	EngineSeq       int64
	SettlementState string
}

type reservationRow struct {
	ID                string
	Side              string
	Symbol            string
	CashReserved      int64
	CashRemaining     int64
	SecurityReserved  int64
	SecurityRemaining int64
	Status            string
}

type fillRow struct {
	ID               string
	OrderID          string
	AccountID        string
	Side             string
	PriceCents       int64
	Qty              int64
	SettlementStatus string
}

func (s *Settler) settleTradeTx(ctx context.Context, tx pgx.Tx, task *settlementTask) error {
	if task.TradeID == "" {
		return fmt.Errorf("SETTLE_TRADE task %d missing trade_id", task.ID)
	}
	var tr tradeRow
	if err := tx.QueryRow(ctx, `
		SELECT id::text, market_id::text, shard_id, symbol, trade_date::text, price, qty,
		       buy_order_id::text, sell_order_id::text, buy_account_id::text, sell_account_id::text,
		       aggressor_side, engine_trade_id, engine_seq, settlement_status
		FROM market.trades WHERE id=$1 FOR UPDATE`, uuidParam(task.TradeID)).Scan(
		&tr.ID, &tr.MarketID, &tr.ShardID, &tr.Symbol, &tr.TradeDate, &tr.PriceCents, &tr.Qty,
		&tr.BuyOrderID, &tr.SellOrderID, &tr.BuyAccountID, &tr.SellAccountID,
		&tr.AggressorSide, &tr.EngineTradeID, &tr.EngineSeq, &tr.SettlementState); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: trade %s", ErrNotFound, task.TradeID)
		}
		return err
	}
	if tr.SettlementState != "pending" {
		return fmt.Errorf("trade %s is already %s", tr.ID, tr.SettlementState)
	}
	if tr.MarketID != task.MarketID {
		return fmt.Errorf("trade %s market mismatch", tr.ID)
	}
	buyRes, err := loadReservationForOrder(ctx, tx, tr.BuyOrderID)
	if err != nil {
		return err
	}
	sellRes, err := loadReservationForOrder(ctx, tx, tr.SellOrderID)
	if err != nil {
		return err
	}
	if buyRes.Status != "held" || sellRes.Status != "held" || buyRes.Side != "buy" || sellRes.Side != "sell" ||
		buyRes.Symbol != tr.Symbol || sellRes.Symbol != tr.Symbol {
		return fmt.Errorf("trade %s reservations invalid/closed", tr.ID)
	}
	fills, err := loadTradeFills(ctx, tx, tr.ID)
	if err != nil {
		return err
	}
	if len(fills) != 2 {
		return fmt.Errorf("trade %s expected 2 fills, got %d", tr.ID, len(fills))
	}
	var buyFill, sellFill *fillRow
	for i := range fills {
		switch fills[i].OrderID {
		case tr.BuyOrderID:
			buyFill = &fills[i]
		case tr.SellOrderID:
			sellFill = &fills[i]
		}
	}
	if buyFill == nil || sellFill == nil {
		return fmt.Errorf("trade %s missing buy/sell fill rows", tr.ID)
	}
	if buyFill.SettlementStatus != "pending" || sellFill.SettlementStatus != "pending" {
		return fmt.Errorf("trade %s fills already settled", tr.ID)
	}
	if buyFill.Side != "buy" || sellFill.Side != "sell" ||
		buyFill.PriceCents != tr.PriceCents || sellFill.PriceCents != tr.PriceCents ||
		buyFill.Qty != tr.Qty || sellFill.Qty != tr.Qty ||
		buyFill.AccountID != tr.BuyAccountID || sellFill.AccountID != tr.SellAccountID {
		return fmt.Errorf("trade %s fill rows inconsistent", tr.ID)
	}

	buyerCash := participantCashLedgerID(tr.MarketID, tr.BuyAccountID)
	sellerCash := participantCashLedgerID(tr.MarketID, tr.SellAccountID)
	buyerStock := participantStockLedgerID(tr.MarketID, tr.BuyAccountID, tr.Symbol)
	sellerStock := participantStockLedgerID(tr.MarketID, tr.SellAccountID, tr.Symbol)
	feeIncome := feeIncomeLedgerID(tr.MarketID)
	accounts, err := lockLedgerAccounts(ctx, tx, []string{buyerCash, sellerCash, buyerStock, sellerStock, feeIncome})
	if err != nil {
		return err
	}
	gross, ok := safeMul(tr.PriceCents, tr.Qty)
	if !ok {
		return fmt.Errorf("trade %s gross overflow", tr.ID)
	}
	buyPrev, err := priorOrderFeeState(ctx, tx, tr.BuyOrderID, tr.ID)
	if err != nil {
		return err
	}
	sellPrev, err := priorOrderFeeState(ctx, tx, tr.SellOrderID, tr.ID)
	if err != nil {
		return err
	}
	_, buyFees, err := domain.AdvanceOrderFees(domain.SideBuy, buyPrev, gross)
	if err != nil {
		return err
	}
	_, sellFees, err := domain.AdvanceOrderFees(domain.SideSell, sellPrev, gross)
	if err != nil {
		return err
	}
	buyerDebit := gross + buyFees.CommissionCents + buyFees.StampTaxCents
	sellerCredit := gross - sellFees.CommissionCents - sellFees.StampTaxCents
	feeIncomeCents := buyFees.CommissionCents + buyFees.StampTaxCents + sellFees.CommissionCents + sellFees.StampTaxCents
	sellerDeficit := int64(0)
	if sellerCredit < 0 {
		sellerDeficit = -sellerCredit
	}
	if buyerDebit > buyRes.CashRemaining {
		return fmt.Errorf("trade %s: buyer reservation %d < debit %d", tr.ID, buyRes.CashRemaining, buyerDebit)
	}
	if tr.Qty > sellRes.SecurityRemaining {
		return fmt.Errorf("trade %s: sell reservation shares %d < qty %d", tr.ID, sellRes.SecurityRemaining, tr.Qty)
	}
	if sellerDeficit > sellRes.CashRemaining {
		return fmt.Errorf("trade %s: sell fee reserve %d < deficit %d", tr.ID, sellRes.CashRemaining, sellerDeficit)
	}

	entries := make([]ledgerEntryInput, 0, 7)
	entries = append(entries, ledgerEntryInput{LedgerAccountID: buyerCash, Bucket: domain.BucketFrozen, Delta: -buyerDebit})
	if sellerCredit >= 0 {
		if sellerCredit > 0 {
			entries = append(entries, ledgerEntryInput{LedgerAccountID: sellerCash, Bucket: domain.BucketAvailable, Delta: sellerCredit})
		}
	} else {
		entries = append(entries, ledgerEntryInput{LedgerAccountID: sellerCash, Bucket: domain.BucketFrozen, Delta: -sellerDeficit})
	}
	if feeIncomeCents > 0 {
		entries = append(entries, ledgerEntryInput{LedgerAccountID: feeIncome, Bucket: domain.BucketAvailable, Delta: feeIncomeCents})
	}
	entries = append(entries,
		ledgerEntryInput{LedgerAccountID: sellerStock, Bucket: domain.BucketFrozen, Delta: -tr.Qty},
		ledgerEntryInput{LedgerAccountID: buyerStock, Bucket: domain.BucketLocked, Delta: tr.Qty},
	)
	txID := NewUUID()
	engineSeq := task.EngineSeq
	if err := postLedgerTx(ctx, tx, accounts, ledgerTxInput{
		ID: txID, MarketID: tr.MarketID, Type: domain.TxSettleTrade,
		RefType: "trade", RefID: tr.ID, IdempotencyKey: "settle:" + tr.ID,
		EngineSeq: &engineSeq, Entries: entries,
	}); err != nil {
		return fmt.Errorf("trade %s ledger post: %w", tr.ID, err)
	}

	// Update reservations (locked above by order_id).
	if _, err := tx.Exec(ctx, `
		UPDATE market.reservations
		SET cash_remaining = cash_remaining - $2, updated_at = now()
		WHERE id = $1`, uuidParam(buyRes.ID), buyerDebit); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.reservations
		SET security_remaining = security_remaining - $2,
		    cash_remaining = cash_remaining - $3, updated_at = now()
		WHERE id = $1`, uuidParam(sellRes.ID), tr.Qty, sellerDeficit); err != nil {
		return err
	}
	// Update order fills with incremental fees and settlement references.
	if _, err := tx.Exec(ctx, `
		UPDATE market.order_fills
		SET commission=$2, stamp_tax=$3, cash_amount=$4, settled_tx_id=$5,
		    settlement_status='settled', settled_at=now()
		WHERE id=$1`,
		uuidParam(buyFill.ID), buyFees.CommissionCents, buyFees.StampTaxCents, buyerDebit, uuidParam(txID)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.order_fills
		SET commission=$2, stamp_tax=$3, cash_amount=$4, settled_tx_id=$5,
		    settlement_status='settled', settled_at=now()
		WHERE id=$1`,
		uuidParam(sellFill.ID), sellFees.CommissionCents, sellFees.StampTaxCents, sellerCredit, uuidParam(txID)); err != nil {
		return err
	}
	// Buyer position lot (T+1 locked until next trading day) + projection.
	sellableDate, err := nextSellableDate(ctx, tx, tr.MarketID, tr.TradeDate)
	if err != nil {
		return err
	}
	lotID := DeterministicUUID("market:"+tr.MarketID+":lot", "buy:"+tr.ID)
	if _, err := tx.Exec(ctx, `
		INSERT INTO market.position_lots (id, market_id, account_id, symbol, trade_id, buy_fill_id,
			buy_date, sellable_date, qty, remaining_qty, frozen_qty, cost_price, cost_fees,
			cost_basis_remaining, realized_pnl)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $9, 0, $10, $11, $12, 0)`,
		uuidParam(lotID), uuidParam(tr.MarketID), uuidParam(tr.BuyAccountID), tr.Symbol,
		uuidParam(tr.ID), uuidParam(buyFill.ID), pgDateParam(tr.TradeDate), pgDateParam(sellableDate),
		tr.Qty, tr.PriceCents, buyFees.CommissionCents+buyFees.StampTaxCents, buyerDebit); err != nil {
		return fmt.Errorf("insert buyer lot: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO market.positions (account_id, symbol, market_id, total_qty, available_qty, frozen_qty, locked_qty, version)
		VALUES ($1, $2, $3, $4, 0, 0, $4, 0)
		ON CONFLICT (account_id, symbol) DO UPDATE
		SET total_qty = market.positions.total_qty + EXCLUDED.total_qty,
		    locked_qty = market.positions.locked_qty + EXCLUDED.locked_qty,
		    version = market.positions.version + 1,
		    updated_at = now()`,
		uuidParam(tr.BuyAccountID), tr.Symbol, uuidParam(tr.MarketID), tr.Qty); err != nil {
		return fmt.Errorf("update buyer position: %w", err)
	}

	// Seller FIFO lots consumption + realized P&L.
	type lotAlloc struct {
		LotID        string
		Qty          int64
		ConsumedQty  int64
		RemainingQty int64
		CostBasis    int64
		BuyDate      string
		LotSeq       int64
	}
	rows, err := tx.Query(ctx, `
		SELECT rl.lot_id::text, rl.qty, rl.consumed_qty, pl.remaining_qty, pl.cost_basis_remaining,
		       pl.buy_date::text, pl.lot_seq
		FROM market.reservation_lots rl
		JOIN market.position_lots pl ON pl.id = rl.lot_id
		WHERE rl.reservation_id = $1
		ORDER BY pl.buy_date, pl.lot_seq
		FOR UPDATE OF pl`, uuidParam(sellRes.ID))
	if err != nil {
		return err
	}
	var allocs []lotAlloc
	for rows.Next() {
		var a lotAlloc
		if err := rows.Scan(&a.LotID, &a.Qty, &a.ConsumedQty, &a.RemainingQty, &a.CostBasis, &a.BuyDate, &a.LotSeq); err != nil {
			rows.Close()
			return err
		}
		allocs = append(allocs, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	remainingQty := tr.Qty
	proceedsLeft := sellerCredit
	realizedTotal := int64(0)
	for _, a := range allocs {
		if remainingQty == 0 {
			break
		}
		avail := a.Qty - a.ConsumedQty
		if avail <= 0 {
			continue
		}
		take := avail
		if take > remainingQty {
			take = remainingQty
		}
		if a.RemainingQty < take {
			return fmt.Errorf("seller lot %s remaining %d < take %d", a.LotID, a.RemainingQty, take)
		}
		costBasisTake, err := proportionalPositive(a.CostBasis, take, a.RemainingQty)
		if err != nil {
			return err
		}
		var proceedsTake int64
		if take == remainingQty {
			proceedsTake = proceedsLeft
		} else {
			proceedsTake, err = proportionalSigned(sellerCredit, take, tr.Qty)
			if err != nil {
				return err
			}
		}
		proceedsLeft -= proceedsTake
		realized := proceedsTake - costBasisTake
		realizedTotal += realized
		if _, err := tx.Exec(ctx, `
			UPDATE market.position_lots
			SET remaining_qty = remaining_qty - $2, frozen_qty = frozen_qty - $2,
			    cost_basis_remaining = cost_basis_remaining - $3,
			    realized_pnl = realized_pnl + $4
			WHERE id = $1`, uuidParam(a.LotID), take, costBasisTake, realized); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE market.reservation_lots
			SET consumed_qty = consumed_qty + $3
			WHERE reservation_id = $1 AND lot_id = $2`,
			uuidParam(sellRes.ID), uuidParam(a.LotID), take); err != nil {
			return err
		}
		remainingQty -= take
	}
	if remainingQty != 0 {
		return fmt.Errorf("sell reservation %s lots short by %d shares", sellRes.ID, remainingQty)
	}
	tag, err := tx.Exec(ctx, `
		UPDATE market.positions
		SET total_qty = total_qty - $3, frozen_qty = frozen_qty - $3,
		    realized_pnl = realized_pnl + $4, version = version + 1, updated_at = now()
		WHERE account_id=$1 AND symbol=$2 AND total_qty >= $3 AND frozen_qty >= $3`,
		uuidParam(tr.SellAccountID), tr.Symbol, tr.Qty, realizedTotal)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("seller position update failed for %s/%s", tr.SellAccountID, tr.Symbol)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.trades
		SET buy_commission=$2, buy_stamp_tax=$3, sell_commission=$4, sell_stamp_tax=$5,
		    sell_realized_pnl=$6, settlement_status='settled', settled_at=now()
		WHERE id=$1`,
		uuidParam(tr.ID), buyFees.CommissionCents, buyFees.StampTaxCents,
		sellFees.CommissionCents, sellFees.StampTaxCents, realizedTotal); err != nil {
		return err
	}
	if err := emitOutboxTx(ctx, tx, tr.MarketID, OutboxTopicAccount, "", tr.BuyAccountID); err != nil {
		return err
	}
	if tr.SellAccountID != tr.BuyAccountID {
		if err := emitOutboxTx(ctx, tx, tr.MarketID, OutboxTopicAccount, "", tr.SellAccountID); err != nil {
			return err
		}
	}
	return nil
}

func loadReservationForOrder(ctx context.Context, tx pgx.Tx, orderID string) (reservationRow, error) {
	var r reservationRow
	err := tx.QueryRow(ctx, `
		SELECT id::text, side, symbol, cash_reserved, cash_remaining,
		       security_reserved, security_remaining, status
		FROM market.reservations WHERE order_id=$1 FOR UPDATE`, uuidParam(orderID)).Scan(
		&r.ID, &r.Side, &r.Symbol, &r.CashReserved, &r.CashRemaining,
		&r.SecurityReserved, &r.SecurityRemaining, &r.Status)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return reservationRow{}, fmt.Errorf("%w: reservation for order %s", ErrNotFound, orderID)
		}
		return reservationRow{}, err
	}
	return r, nil
}

func loadTradeFills(ctx context.Context, tx pgx.Tx, tradeID string) ([]fillRow, error) {
	rows, err := tx.Query(ctx, `
		SELECT id::text, order_id::text, account_id::text, side, price, qty, settlement_status
		FROM market.order_fills WHERE trade_id=$1 ORDER BY side FOR UPDATE`, uuidParam(tradeID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []fillRow
	for rows.Next() {
		var f fillRow
		if err := rows.Scan(&f.ID, &f.OrderID, &f.AccountID, &f.Side, &f.PriceCents, &f.Qty, &f.SettlementStatus); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func priorOrderFeeState(ctx context.Context, tx pgx.Tx, orderID, excludeTradeID string) (domain.OrderFeeState, error) {
	var state domain.OrderFeeState
	err := tx.QueryRow(ctx, `
		SELECT COALESCE(SUM(of.price * of.qty), 0),
		       COALESCE(SUM(of.commission), 0),
		       COALESCE(SUM(of.stamp_tax), 0)
		FROM market.order_fills of
		JOIN market.trades t ON t.id = of.trade_id
		WHERE of.order_id = $1 AND of.trade_id <> $2 AND t.settlement_status = 'settled'`,
		uuidParam(orderID), uuidParam(excludeTradeID)).Scan(
		&state.FilledGrossCents, &state.CommissionCents, &state.StampTaxCents)
	return state, err
}

func nextSellableDate(ctx context.Context, tx pgx.Tx, marketID, tradeDate string) (string, error) {
	var next string
	err := tx.QueryRow(ctx, `
		SELECT COALESCE(MIN(trade_date)::text, '') FROM market.trading_days
		WHERE market_id=$1 AND trade_date > $2`, uuidParam(marketID), pgDateParam(tradeDate)).Scan(&next)
	if err == nil && next != "" {
		return next, nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	t, err := parseDate(tradeDate)
	if err != nil {
		return "", err
	}
	return dateText(t.AddDate(0, 0, 1)), nil
}

func (s *Settler) releaseReservationTx(ctx context.Context, tx pgx.Tx, task *settlementTask) error {
	if task.OrderID == "" {
		return fmt.Errorf("RELEASE_RESERVATION task %d missing order_id", task.ID)
	}
	var res struct {
		ID                string
		MarketID          string
		AccountID         string
		Side              string
		Symbol            string
		CashReserved      int64
		CashRemaining     int64
		SecurityReserved  int64
		SecurityRemaining int64
		Status            string
	}
	err := tx.QueryRow(ctx, `
		SELECT id::text, market_id::text, account_id::text, side, symbol,
		       cash_reserved, cash_remaining, security_reserved, security_remaining, status
		FROM market.reservations WHERE order_id=$1 FOR UPDATE`, uuidParam(task.OrderID)).Scan(
		&res.ID, &res.MarketID, &res.AccountID, &res.Side, &res.Symbol,
		&res.CashReserved, &res.CashRemaining, &res.SecurityReserved, &res.SecurityRemaining, &res.Status)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: reservation for order %s", ErrNotFound, task.OrderID)
		}
		return err
	}
	if res.Status == "released" {
		return nil
	}
	if res.MarketID != task.MarketID {
		return fmt.Errorf("reservation %s market mismatch", res.ID)
	}
	cashID := participantCashLedgerID(res.MarketID, res.AccountID)
	stockID := participantStockLedgerID(res.MarketID, res.AccountID, res.Symbol)
	lockIDs := make([]string, 0, 2)
	if res.CashRemaining > 0 {
		lockIDs = append(lockIDs, cashID)
	}
	if res.SecurityRemaining > 0 {
		lockIDs = append(lockIDs, stockID)
	}
	var accounts map[string]*lockedLedgerAccount
	if len(lockIDs) > 0 {
		accounts, err = lockLedgerAccounts(ctx, tx, lockIDs)
		if err != nil {
			return err
		}
	} else {
		accounts = map[string]*lockedLedgerAccount{}
	}
	entries := make([]ledgerEntryInput, 0, 4)
	if res.SecurityRemaining > 0 {
		entries = append(entries,
			ledgerEntryInput{LedgerAccountID: stockID, Bucket: domain.BucketFrozen, Delta: -res.SecurityRemaining},
			ledgerEntryInput{LedgerAccountID: stockID, Bucket: domain.BucketAvailable, Delta: res.SecurityRemaining},
		)
	}
	if res.CashRemaining > 0 {
		entries = append(entries,
			ledgerEntryInput{LedgerAccountID: cashID, Bucket: domain.BucketFrozen, Delta: -res.CashRemaining},
			ledgerEntryInput{LedgerAccountID: cashID, Bucket: domain.BucketAvailable, Delta: res.CashRemaining},
		)
	}
	if len(entries) > 0 {
		engineSeq := task.EngineSeq
		if err := postLedgerTx(ctx, tx, accounts, ledgerTxInput{
			ID: NewUUID(), MarketID: res.MarketID, Type: domain.TxRelease,
			RefType: "order", RefID: task.OrderID,
			IdempotencyKey: fmt.Sprintf("release:%s:%d", task.OrderID, task.EngineSeq),
			EngineSeq:      &engineSeq, Entries: entries,
		}); err != nil {
			return err
		}
	}
	if res.Side == "sell" && res.SecurityRemaining > 0 {
		type allocRow struct {
			LotID       string
			Qty         int64
			ConsumedQty int64
		}
		rows, err := tx.Query(ctx, `
			SELECT rl.lot_id::text, rl.qty, rl.consumed_qty
			FROM market.reservation_lots rl
			JOIN market.position_lots pl ON pl.id = rl.lot_id
			WHERE rl.reservation_id = $1
			ORDER BY pl.buy_date, pl.lot_seq
			FOR UPDATE OF pl`, uuidParam(res.ID))
		if err != nil {
			return err
		}
		var allocs []allocRow
		for rows.Next() {
			var a allocRow
			if err := rows.Scan(&a.LotID, &a.Qty, &a.ConsumedQty); err != nil {
				rows.Close()
				return err
			}
			allocs = append(allocs, a)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		sumUnconsumed := int64(0)
		for _, a := range allocs {
			unconsumed := a.Qty - a.ConsumedQty
			if unconsumed <= 0 {
				continue
			}
			sumUnconsumed += unconsumed
			if _, err := tx.Exec(ctx, `
				UPDATE market.position_lots SET frozen_qty = frozen_qty - $2 WHERE id=$1`,
				uuidParam(a.LotID), unconsumed); err != nil {
				return err
			}
		}
		if sumUnconsumed != res.SecurityRemaining {
			return fmt.Errorf("release lots unconsumed %d != reservation remaining %d", sumUnconsumed, res.SecurityRemaining)
		}
		tag, err := tx.Exec(ctx, `
			UPDATE market.positions
			SET frozen_qty = frozen_qty - $3, available_qty = available_qty + $3,
			    version = version + 1, updated_at = now()
			WHERE account_id=$1 AND symbol=$2 AND frozen_qty >= $3`,
			uuidParam(res.AccountID), res.Symbol, res.SecurityRemaining)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("seller position release failed for %s/%s", res.AccountID, res.Symbol)
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.reservations
		SET cash_remaining=0, security_remaining=0, status='released', updated_at=now()
		WHERE id=$1`, uuidParam(res.ID)); err != nil {
		return err
	}
	if err := emitOutboxTx(ctx, tx, res.MarketID, OutboxTopicAccount, "", res.AccountID); err != nil {
		return err
	}
	return nil
}
