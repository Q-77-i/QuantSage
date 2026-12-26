package marketpg

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"quantsage/market/internal/domain"
	"quantsage/market/internal/engine"
)

type SubmitOrderRequest struct {
	MarketID        string
	AccountID       string
	ClientOrderID   string
	Symbol          string
	Side            domain.Side
	OrderType       domain.OrderType
	TIF             domain.TIF
	PriceCents      int64
	Qty             int64
	OrderID         string
	Origin          string
	StrategyID      string
	StrategyVersion int
	BacktestRunID   string
}

type OrderView struct {
	ID            string
	MarketID      string
	AccountID     string
	ClientOrderID string
	Symbol        string
	Side          domain.Side
	OrderType     domain.OrderType
	TIF           domain.TIF
	PriceCents    int64
	Qty           int64
	FilledQty     int64
	RemainingQty  int64
	Status        domain.OrderStatus
	RejectCode    domain.RejectCode
	RejectReason  string
	ReservationID string
	ShardID       int
	TradeDate     string
	EngineSeq     int64
	Replayed      bool
}

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

const orderViewColumns = `
	id::text, market_id::text, account_id::text, client_order_id, symbol, side, order_type, tif,
	COALESCE(price, 0)::bigint, qty, filled_qty, remaining_qty, status,
	COALESCE(reject_code, ''), COALESCE(reject_reason, ''), COALESCE(reservation_id::text, ''),
	shard_id, trade_date::text, COALESCE(engine_seq, 0)::bigint`

func scanOrderView(row pgx.Row) (OrderView, error) {
	var v OrderView
	var side, orderType, tif, status string
	if err := row.Scan(&v.ID, &v.MarketID, &v.AccountID, &v.ClientOrderID, &v.Symbol,
		&side, &orderType, &tif, &v.PriceCents, &v.Qty, &v.FilledQty, &v.RemainingQty, &status,
		&v.RejectCode, &v.RejectReason, &v.ReservationID, &v.ShardID, &v.TradeDate, &v.EngineSeq); err != nil {
		return OrderView{}, err
	}
	v.Side = domain.Side(side)
	v.OrderType = domain.OrderType(orderType)
	v.TIF = domain.TIF(tif)
	v.Status = domain.OrderStatus(status)
	return v, nil
}

func queryOrderView(ctx context.Context, q rowQuerier, orderID string) (OrderView, error) {
	v, err := scanOrderView(q.QueryRow(ctx, `SELECT `+orderViewColumns+` FROM market.orders WHERE id=$1`, uuidParam(orderID)))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return OrderView{}, fmt.Errorf("%w: order %s", ErrNotFound, orderID)
		}
		return OrderView{}, err
	}
	return v, nil
}

// GetOrder returns the current persisted state of an order.
func (s *Service) GetOrder(ctx context.Context, orderID string) (OrderView, error) {
	return queryOrderView(ctx, s.Pool, orderID)
}

var clientOrderIDPattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)

func validateSubmitStructure(req *SubmitOrderRequest) error {
	if _, err := UUIDString(req.MarketID); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if _, err := UUIDString(req.AccountID); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if !clientOrderIDPattern.MatchString(req.ClientOrderID) {
		return fmt.Errorf("%w: invalid client_order_id", ErrInvalidRequest)
	}
	if req.OrderID == "" {
		req.OrderID = NewUUID()
	}
	if _, err := UUIDString(req.OrderID); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if req.Origin == "" {
		req.Origin = "manual"
	}
	switch req.Origin {
	case "manual", "strategy", "ai", "admin":
	default:
		return fmt.Errorf("%w: invalid origin %q", ErrInvalidRequest, req.Origin)
	}
	if req.Origin == "strategy" {
		if _, err := UUIDString(req.StrategyID); err != nil {
			return fmt.Errorf("%w: strategy origin requires a valid strategy_id", ErrInvalidRequest)
		}
		if req.StrategyVersion <= 0 {
			return fmt.Errorf("%w: strategy origin requires positive strategy_version", ErrInvalidRequest)
		}
		if _, err := UUIDString(req.BacktestRunID); err != nil {
			return fmt.Errorf("%w: strategy origin requires a valid backtest_run_id", ErrInvalidRequest)
		}
	} else if req.StrategyID != "" || req.StrategyVersion != 0 || req.BacktestRunID != "" {
		return fmt.Errorf("%w: strategy fields are only allowed for strategy origin", ErrInvalidRequest)
	}
	o := domain.Order{
		ID: req.OrderID, AccountID: req.AccountID, Symbol: req.Symbol,
		Side: req.Side, Type: req.OrderType, TIF: req.TIF,
		PriceCents: req.PriceCents, Qty: req.Qty, RemainingQty: req.Qty,
		Status: domain.StatusQueued, ClientOrderID: req.ClientOrderID,
	}
	if err := domain.ValidateOrderFields(&o); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	return nil
}

func rejectCodeFromError(err error, fallback domain.RejectCode) (domain.RejectCode, string) {
	if err == nil {
		return "", ""
	}
	if code, ok := domain.RejectCodeOf(err); ok {
		return code, err.Error()
	}
	return fallback, err.Error()
}

func rejectOrderInTx(ctx context.Context, tx pgx.Tx, orderID string, code domain.RejectCode, reason string) error {
	return rejectOrderWithDetailTx(ctx, tx, orderID, code, reason, nil)
}

func rejectOrderWithDetailTx(ctx context.Context, tx pgx.Tx, orderID string, code domain.RejectCode, reason string, detail map[string]any) error {
	if _, err := tx.Exec(ctx, `
		UPDATE market.orders
		SET status='REJECTED', remaining_qty=0, reject_code=$2, reject_reason=$3,
		    terminal_at=now(), updated_at=now(), version=version+1
		WHERE id=$1`, uuidParam(orderID), string(code), reason); err != nil {
		return err
	}
	payload := map[string]any{"reject_code": string(code), "reject_reason": reason}
	if len(detail) > 0 {
		payload["detail"] = detail
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO market.order_events (order_id, seq, event_type, from_status, to_status, payload)
		VALUES ($1, 1, 'RISK_REJECT', NULL, 'REJECTED', $2)`,
		uuidParam(orderID), mustJSON(payload))
	return err
}

func enqueueEngineCommandTx(ctx context.Context, tx pgx.Tx, marketID string, shardID int, cmd engine.Command) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO market.engine_commands (market_id, shard_id, command_type, payload)
		VALUES ($1, $2, $3, $4)`,
		uuidParam(marketID), shardID, string(cmd.Type), mustJSON(cmd))
	return err
}

// SubmitOrder is the PG admission transaction for SPEC §3.2: idempotency by
// (account_id, client_order_id), validation, balance/lot freeze, reservation,
// ledger freeze posting, order row and engine command in one transaction.
func (s *Service) SubmitOrder(ctx context.Context, req SubmitOrderRequest) (OrderView, error) {
	if err := validateSubmitStructure(&req); err != nil {
		return OrderView{}, err
	}
	fingerprint := requestFingerprint(req)
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return OrderView{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Lock the market row in SHARE mode so phase changes serialize with intake.
	var tradeDateText, phaseText string
	var rulesRaw []byte
	if err := tx.QueryRow(ctx, `
		SELECT trade_date::text, phase, rules FROM market.markets WHERE id=$1 FOR SHARE`,
		uuidParam(req.MarketID)).Scan(&tradeDateText, &phaseText, &rulesRaw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return OrderView{}, fmt.Errorf("%w: market %s", ErrNotFound, req.MarketID)
		}
		return OrderView{}, err
	}
	tradeDate, err := parseDate(tradeDateText)
	if err != nil {
		return OrderView{}, err
	}
	var accountStatus, ownerType, riskTier string
	if err := tx.QueryRow(ctx, `
		SELECT status, owner_type, risk_tier FROM market.accounts
		WHERE id=$1 AND market_id=$2 FOR SHARE`,
		uuidParam(req.AccountID), uuidParam(req.MarketID)).Scan(&accountStatus, &ownerType, &riskTier); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return OrderView{}, fmt.Errorf("%w: account %s", ErrNotFound, req.AccountID)
		}
		return OrderView{}, err
	}
	var aiConfigRaw []byte
	if ownerType == "ai" {
		err := tx.QueryRow(ctx, `
			SELECT config FROM market.ai_participants WHERE account_id=$1 AND market_id=$2`,
			uuidParam(req.AccountID), uuidParam(req.MarketID)).Scan(&aiConfigRaw)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return OrderView{}, err
		}
	}
	// Lock symbol metadata if it exists.
	var symbolStatus string
	var shardID int
	var floatShares int64
	symbolFound := true
	if err := tx.QueryRow(ctx, `
		SELECT status, shard_id, COALESCE(float_shares, 0)::bigint FROM market.market_symbols
		WHERE market_id=$1 AND symbol=$2 FOR SHARE`,
		uuidParam(req.MarketID), req.Symbol).Scan(&symbolStatus, &shardID, &floatShares); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			symbolFound = false
		} else {
			return OrderView{}, err
		}
	}
	var prevClose, limitUp, limitDown int64
	var symbolDayStatus string
	symbolDayFound := false
	if symbolFound {
		err := tx.QueryRow(ctx, `
			SELECT prev_close, limit_up, limit_down, status FROM market.symbol_days
			WHERE market_id=$1 AND symbol=$2 AND trade_date=$3`,
			uuidParam(req.MarketID), req.Symbol, pgtype.Date{Time: tradeDate, Valid: true}).
			Scan(&prevClose, &limitUp, &limitDown, &symbolDayStatus)
		if err == nil {
			symbolDayFound = true
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return OrderView{}, err
		}
	}

	// Reserve the idempotency key by inserting the order row first. A
	// concurrent request with the same (account_id, client_order_id) blocks on
	// the unique index and then observes this row after commit.
	var insertedID string
	var strategyIDArg, strategyVersionArg, backtestRunIDArg any
	if req.Origin == "strategy" {
		strategyIDArg = uuidParam(req.StrategyID)
		strategyVersionArg = req.StrategyVersion
		backtestRunIDArg = uuidParam(req.BacktestRunID)
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO market.orders (
			id, market_id, account_id, client_order_id, request_fingerprint, symbol, shard_id,
			trade_date, side, order_type, tif, price, qty, remaining_qty, status, origin,
			strategy_id, strategy_version, backtest_run_id
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $13, 'QUEUED', $14, $15, $16, $17)
		ON CONFLICT (account_id, client_order_id) DO NOTHING
		RETURNING id::text`,
		uuidParam(req.OrderID), uuidParam(req.MarketID), uuidParam(req.AccountID), req.ClientOrderID,
		fingerprint, req.Symbol, shardID, pgtype.Date{Time: tradeDate, Valid: true},
		string(req.Side), string(req.OrderType), string(req.TIF), nullablePrice(req), req.Qty, req.Origin,
		strategyIDArg, strategyVersionArg, backtestRunIDArg).
		Scan(&insertedID)
	if errors.Is(err, pgx.ErrNoRows) {
		// Existing order for this idempotency key: return same-body replay or conflict.
		var existingID, existingFP string
		if err := tx.QueryRow(ctx, `
			SELECT id::text, request_fingerprint FROM market.orders
			WHERE account_id=$1 AND client_order_id=$2`,
			uuidParam(req.AccountID), req.ClientOrderID).Scan(&existingID, &existingFP); err != nil {
			return OrderView{}, err
		}
		if existingFP != fingerprint {
			return OrderView{}, fmt.Errorf("%w: CLIENT_ORDER_ID_CONFLICT", ErrConflict)
		}
		view, err := queryOrderView(ctx, tx, existingID)
		if err != nil {
			return OrderView{}, err
		}
		view.Replayed = true
		if err := tx.Commit(ctx); err != nil {
			return OrderView{}, err
		}
		return view, nil
	}
	if err != nil {
		return OrderView{}, err
	}

	rejectOrder := func(code domain.RejectCode, reason string, detail map[string]any) (OrderView, error) {
		if err := rejectOrderWithDetailTx(ctx, tx, req.OrderID, code, reason, detail); err != nil {
			return OrderView{}, err
		}
		if err := emitOutboxTx(ctx, tx, req.MarketID, OutboxTopicAccount, "", req.AccountID); err != nil {
			return OrderView{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return OrderView{}, err
		}
		view, err := s.GetOrder(ctx, req.OrderID)
		if err != nil {
			return OrderView{}, err
		}
		return view, nil
	}
	reject := func(code domain.RejectCode, reason string) (OrderView, error) {
		return rejectOrder(code, reason, nil)
	}
	rejectWithDetail := func(code domain.RejectCode, reason string, detail map[string]any) (OrderView, error) {
		return rejectOrder(code, reason, detail)
	}

	// Business validation (persisted as rejected orders).
	phase := engine.Phase(phaseText)
	switch phase {
	case engine.PhaseOpeningAuction, engine.PhaseContinuous, engine.PhaseClosingAuction:
	default:
		return reject(domain.RejectInvalidState, fmt.Sprintf("phase %s does not accept orders", phase))
	}
	if accountStatus != "active" {
		return reject(domain.RejectInvalidState, fmt.Sprintf("account status %s is not active", accountStatus))
	}
	if !symbolFound {
		return reject(domain.RejectSymbolDisabled, fmt.Sprintf("unknown symbol %s", req.Symbol))
	}
	if symbolStatus == "halted" {
		return reject(domain.RejectSuspended, fmt.Sprintf("symbol %s is halted", req.Symbol))
	}
	if symbolStatus != "active" {
		return reject(domain.RejectSymbolDisabled, fmt.Sprintf("symbol %s status %s", req.Symbol, symbolStatus))
	}
	if !symbolDayFound || prevClose <= 0 || limitDown <= 0 || limitUp < limitDown {
		return reject(domain.RejectSymbolDisabled, fmt.Sprintf("symbol %s has no valid daily band", req.Symbol))
	}
	if err := domain.ValidateOrderQty(req.Side, req.Qty); err != nil {
		code, reason := rejectCodeFromError(err, domain.RejectLot)
		return reject(code, reason)
	}
	band := domain.LimitBand{UpCents: limitUp, DownCents: limitDown}
	if req.OrderType == domain.OrderTypeMarket {
		if phase == engine.PhaseOpeningAuction || phase == engine.PhaseClosingAuction {
			return reject(domain.RejectInvalidOrder, "market order is not accepted in call auction")
		}
	} else if !domain.PriceWithinBand(req.PriceCents, band) {
		return reject(domain.RejectPriceBand, fmt.Sprintf("price %d outside band [%d,%d]", req.PriceCents, limitDown, limitUp))
	}
	reservePrice := req.PriceCents
	if req.OrderType == domain.OrderTypeMarket {
		if req.Side == domain.SideBuy {
			reservePrice = limitUp
		} else {
			reservePrice = limitDown
		}
	}
	// Pre-trade hard risk limits (read-only; rejected orders never freeze or
	// mutate the ledger / reservations).
	limits := resolveRiskLimits(rulesRaw, ownerType, riskTier, aiConfigRaw)
	violation, err := checkRiskLimitsTx(ctx, tx, req, tradeDateText, reservePrice, floatShares, limits)
	if err != nil {
		return OrderView{}, err
	}
	if violation != nil {
		if err := insertRiskRejectAlertTx(ctx, tx, req.MarketID, req.AccountID, req.Symbol, req.OrderID, violation); err != nil {
			return OrderView{}, err
		}
		return rejectWithDetail(domain.RejectRiskLimit, violation.Reason, violation.Detail)
	}

	if err := ensureSystemAccounts(ctx, tx, req.MarketID); err != nil {
		return OrderView{}, err
	}
	cashID, stockIDs, err := ensureParticipantLedgerAccounts(ctx, tx, req.MarketID, req.AccountID, req.Symbol)
	if err != nil {
		return OrderView{}, err
	}
	stockID := stockIDs[req.Symbol]
	reservationID := NewUUID()

	if req.Side == domain.SideBuy {
		reserve, err := domain.BuyReserveCents(req.Qty, reservePrice)
		if err != nil {
			return OrderView{}, err
		}
		accounts, err := lockLedgerAccounts(ctx, tx, []string{cashID})
		if err != nil {
			return OrderView{}, err
		}
		available := accounts[cashID].Balances[string(domain.BucketAvailable)]
		if available == nil || available.Amount < reserve {
			return reject(domain.RejectInsufficient, "insufficient available cash for buy reservation")
		}
		if err := postLedgerTx(ctx, tx, accounts, ledgerTxInput{
			ID: NewUUID(), MarketID: req.MarketID, Type: domain.TxFreezeBuy,
			RefType: "order", RefID: req.OrderID, IdempotencyKey: "freeze:" + req.OrderID,
			Entries: []ledgerEntryInput{
				{LedgerAccountID: cashID, Bucket: domain.BucketAvailable, Delta: -reserve},
				{LedgerAccountID: cashID, Bucket: domain.BucketFrozen, Delta: reserve},
			},
		}); err != nil {
			return OrderView{}, err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO market.reservations (id, order_id, market_id, account_id, side, symbol,
				cash_reserved, cash_remaining, security_reserved, security_remaining, status)
			VALUES ($1, $2, $3, $4, 'buy', $5, $6, $6, 0, 0, 'held')`,
			uuidParam(reservationID), uuidParam(req.OrderID), uuidParam(req.MarketID),
			uuidParam(req.AccountID), req.Symbol, reserve); err != nil {
			return OrderView{}, err
		}
	} else {
		cashReserve, err := domain.SellFeeCashReserveCents(req.Qty, reservePrice)
		if err != nil {
			return OrderView{}, err
		}
		lockIDs := []string{stockID}
		if cashReserve > 0 {
			lockIDs = append(lockIDs, cashID)
		}
		accounts, err := lockLedgerAccounts(ctx, tx, lockIDs)
		if err != nil {
			return OrderView{}, err
		}
		stockAvail := accounts[stockID].Balances[string(domain.BucketAvailable)]
		if stockAvail == nil || stockAvail.Amount < req.Qty {
			return rejectOrderForInsufficientSell(ctx, tx, req, pgtype.Date{Time: tradeDate, Valid: true}, reject)
		}
		if cashReserve > 0 {
			cashAvail := accounts[cashID].Balances[string(domain.BucketAvailable)]
			if cashAvail == nil || cashAvail.Amount < cashReserve {
				return reject(domain.RejectInsufficient, "insufficient cash for sell fee reserve")
			}
		}
		// Select sellable FIFO lots and lock them.
		lotRows, err := tx.Query(ctx, `
			SELECT id::text, (remaining_qty - frozen_qty)::bigint
			FROM market.position_lots
			WHERE account_id=$1 AND symbol=$2 AND remaining_qty > frozen_qty AND sellable_date <= $3
			ORDER BY buy_date, lot_seq
			FOR UPDATE`,
			uuidParam(req.AccountID), req.Symbol, pgtype.Date{Time: tradeDate, Valid: true})
		if err != nil {
			return OrderView{}, err
		}
		type lotAlloc struct {
			id  string
			qty int64
		}
		var allocations []lotAlloc
		need := req.Qty
		for lotRows.Next() {
			var lotID string
			var availableQty int64
			if err := lotRows.Scan(&lotID, &availableQty); err != nil {
				lotRows.Close()
				return OrderView{}, err
			}
			if need == 0 {
				continue
			}
			take := availableQty
			if take > need {
				take = need
			}
			allocations = append(allocations, lotAlloc{id: lotID, qty: take})
			need -= take
		}
		lotRows.Close()
		if err := lotRows.Err(); err != nil {
			return OrderView{}, err
		}
		if need != 0 {
			return rejectOrderForInsufficientSell(ctx, tx, req, pgtype.Date{Time: tradeDate, Valid: true}, reject)
		}
		entries := []ledgerEntryInput{
			{LedgerAccountID: stockID, Bucket: domain.BucketAvailable, Delta: -req.Qty},
			{LedgerAccountID: stockID, Bucket: domain.BucketFrozen, Delta: req.Qty},
		}
		if cashReserve > 0 {
			entries = append(entries,
				ledgerEntryInput{LedgerAccountID: cashID, Bucket: domain.BucketAvailable, Delta: -cashReserve},
				ledgerEntryInput{LedgerAccountID: cashID, Bucket: domain.BucketFrozen, Delta: cashReserve},
			)
		}
		if err := postLedgerTx(ctx, tx, accounts, ledgerTxInput{
			ID: NewUUID(), MarketID: req.MarketID, Type: domain.TxFreezeSell,
			RefType: "order", RefID: req.OrderID, IdempotencyKey: "freeze:" + req.OrderID,
			Entries: entries,
		}); err != nil {
			return OrderView{}, err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO market.reservations (id, order_id, market_id, account_id, side, symbol,
				cash_reserved, cash_remaining, security_reserved, security_remaining, status)
			VALUES ($1, $2, $3, $4, 'sell', $5, $6, $6, $7, $7, 'held')`,
			uuidParam(reservationID), uuidParam(req.OrderID), uuidParam(req.MarketID),
			uuidParam(req.AccountID), req.Symbol, cashReserve, req.Qty); err != nil {
			return OrderView{}, err
		}
		for _, alloc := range allocations {
			if _, err := tx.Exec(ctx, `
				INSERT INTO market.reservation_lots (reservation_id, lot_id, qty, consumed_qty)
				VALUES ($1, $2, $3, 0)`,
				uuidParam(reservationID), uuidParam(alloc.id), alloc.qty); err != nil {
				return OrderView{}, err
			}
			if _, err := tx.Exec(ctx, `
				UPDATE market.position_lots SET frozen_qty = frozen_qty + $1 WHERE id=$2`,
				alloc.qty, uuidParam(alloc.id)); err != nil {
				return OrderView{}, err
			}
		}
		tag, err := tx.Exec(ctx, `
			UPDATE market.positions
			SET available_qty=available_qty-$3, frozen_qty=frozen_qty+$3,
			    version=version+1, updated_at=now()
			WHERE account_id=$1 AND symbol=$2 AND available_qty >= $3`,
			uuidParam(req.AccountID), req.Symbol, req.Qty)
		if err != nil {
			return OrderView{}, err
		}
		if tag.RowsAffected() != 1 {
			return OrderView{}, fmt.Errorf("%w: position %s/%s cannot freeze %d shares", ErrConflict, req.AccountID, req.Symbol, req.Qty)
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE market.orders
		SET reservation_id=$2, queued_at=now(), updated_at=now(), version=version+1
		WHERE id=$1`, uuidParam(req.OrderID), uuidParam(reservationID)); err != nil {
		return OrderView{}, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO market.order_events (order_id, seq, event_type, from_status, to_status, payload)
		VALUES ($1, 1, 'QUEUED', NULL, 'QUEUED', $2)`,
		uuidParam(req.OrderID), mustJSON(map[string]any{"client_order_id": req.ClientOrderID})); err != nil {
		return OrderView{}, err
	}
	cmd := engine.Command{
		Type: engine.CommandSubmitOrder,
		Order: engine.SubmitOrder{
			OrderID: req.OrderID, ClientOrderID: req.ClientOrderID, AccountID: req.AccountID,
			Symbol: req.Symbol, Side: req.Side, Type: req.OrderType, TIF: req.TIF,
			PriceCents: req.PriceCents, Qty: req.Qty,
		},
	}
	if err := enqueueEngineCommandTx(ctx, tx, req.MarketID, shardID, cmd); err != nil {
		return OrderView{}, err
	}
	if err := emitOutboxTx(ctx, tx, req.MarketID, OutboxTopicAccount, "", req.AccountID); err != nil {
		return OrderView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return OrderView{}, err
	}
	return s.GetOrder(ctx, req.OrderID)
}

func nullablePrice(req SubmitOrderRequest) any {
	if req.OrderType == domain.OrderTypeMarket {
		return nil
	}
	return req.PriceCents
}

// rejectOrderForInsufficientSell distinguishes T+1 locked shares from an
// outright lack of sellable shares.
func rejectOrderForInsufficientSell(
	ctx context.Context,
	tx pgx.Tx,
	req SubmitOrderRequest,
	tradeDate pgtype.Date,
	reject func(domain.RejectCode, string) (OrderView, error),
) (OrderView, error) {
	var hasLocked bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM market.position_lots
			WHERE account_id=$1 AND symbol=$2 AND remaining_qty > frozen_qty AND sellable_date > $3
		)`, uuidParam(req.AccountID), req.Symbol, tradeDate).Scan(&hasLocked); err != nil {
		return OrderView{}, err
	}
	if hasLocked {
		return reject(domain.RejectT1, "T+1 locked shares are not sellable today")
	}
	return reject(domain.RejectInsufficient, "insufficient sellable shares")
}

// RequestCancel implements the intake half of SPEC §3.4: lock the order row,
// validate ownership/status, move active orders to PENDING_CANCEL, append the
// CANCEL_REQUEST event and enqueue CANCEL_ORDER in the same transaction.
// Repeated cancels are idempotent; terminal non-CANCELLED orders return
// ErrNotCancelable.
func (s *Service) RequestCancel(ctx context.Context, marketID, accountID, orderID string) (OrderView, error) {
	if _, err := UUIDString(marketID); err != nil {
		return OrderView{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if _, err := UUIDString(accountID); err != nil {
		return OrderView{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if _, err := UUIDString(orderID); err != nil {
		return OrderView{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return OrderView{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	view, err := scanOrderView(tx.QueryRow(ctx, `
		SELECT `+orderViewColumns+` FROM market.orders
		WHERE id=$1 AND market_id=$2 FOR UPDATE`, uuidParam(orderID), uuidParam(marketID)))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return OrderView{}, fmt.Errorf("%w: order %s", ErrNotFound, orderID)
		}
		return OrderView{}, err
	}
	if view.AccountID != accountID {
		return OrderView{}, fmt.Errorf("%w: order %s", ErrNotFound, orderID)
	}
	switch view.Status {
	case domain.StatusCancelled:
		return view, nil
	case domain.StatusFilled, domain.StatusExpired, domain.StatusRejected:
		return OrderView{}, &NotCancelableError{Status: view.Status}
	case domain.StatusPendingCancel:
		return view, nil
	case domain.StatusQueued, domain.StatusOpen, domain.StatusPartiallyFilled:
	default:
		return OrderView{}, fmt.Errorf("%w: unexpected status %s", ErrConflict, view.Status)
	}
	from := view.Status
	if _, err := tx.Exec(ctx, `
		UPDATE market.orders
		SET status='PENDING_CANCEL', updated_at=now(), version=version+1
		WHERE id=$1`, uuidParam(orderID)); err != nil {
		return OrderView{}, err
	}
	var nextSeq int
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(MAX(seq), 0) + 1 FROM market.order_events WHERE order_id=$1`,
		uuidParam(orderID)).Scan(&nextSeq); err != nil {
		return OrderView{}, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO market.order_events (order_id, seq, event_type, from_status, to_status, payload)
		VALUES ($1, $2, 'CANCEL_REQUEST', $3, 'PENDING_CANCEL', '{}')`,
		uuidParam(orderID), nextSeq, string(from)); err != nil {
		return OrderView{}, err
	}
	cmd := engine.Command{Type: engine.CommandCancelOrder, OrderID: orderID}
	if err := enqueueEngineCommandTx(ctx, tx, marketID, view.ShardID, cmd); err != nil {
		return OrderView{}, err
	}
	if err := emitOutboxTx(ctx, tx, marketID, OutboxTopicAccount, "", accountID); err != nil {
		return OrderView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return OrderView{}, err
	}
	return s.GetOrder(ctx, orderID)
}

func (s *Service) marketShardsTx(ctx context.Context, tx pgx.Tx, marketID string) ([]int, error) {
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT shard_id FROM market.market_symbols
		WHERE market_id=$1 ORDER BY shard_id`, uuidParam(marketID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var shards []int
	for rows.Next() {
		var shard int
		if err := rows.Scan(&shard); err != nil {
			return nil, err
		}
		shards = append(shards, shard)
	}
	return shards, rows.Err()
}

// SetPhase updates markets.phase/status and enqueues SESSION_PHASE for every
// active shard in the same transaction (controller command).
func (s *Service) SetPhase(ctx context.Context, marketID string, phase engine.Phase) error {
	if _, err := UUIDString(marketID); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if !phase.Valid() {
		return fmt.Errorf("%w: invalid phase %q", ErrInvalidRequest, phase)
	}
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var currentStatus string
	if err := tx.QueryRow(ctx, `SELECT status FROM market.markets WHERE id=$1 FOR UPDATE`,
		uuidParam(marketID)).Scan(&currentStatus); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return err
	}
	newStatus := currentStatus
	switch phase {
	case engine.PhasePreOpen:
		if currentStatus == "draft" {
			newStatus = "preopen"
		}
	case engine.PhaseOpeningAuction, engine.PhaseContinuous, engine.PhaseLunchBreak, engine.PhaseClosingAuction:
		if currentStatus == "draft" || currentStatus == "preopen" {
			newStatus = "trading"
		}
	case engine.PhaseClosed:
		if currentStatus == "draft" || currentStatus == "preopen" || currentStatus == "trading" {
			newStatus = "closed"
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.markets
		SET phase=$2, status=$3, phase_seq=phase_seq+1,
		    opened_at=COALESCE(opened_at, CASE WHEN $3='trading' THEN now() ELSE NULL END),
		    phase_started_at=now(), updated_at=now()
		WHERE id=$1`, uuidParam(marketID), string(phase), newStatus); err != nil {
		return err
	}
	shards, err := s.marketShardsTx(ctx, tx, marketID)
	if err != nil {
		return err
	}
	for _, shard := range shards {
		if err := enqueueEngineCommandTx(ctx, tx, marketID, shard, engine.Command{
			Type: engine.CommandSessionPhase, Phase: phase,
		}); err != nil {
			return err
		}
	}
	if err := emitOutboxTx(ctx, tx, marketID, OutboxTopicMarket, "", ""); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// HaltSymbol marks a symbol halted and enqueues HALT_SYMBOL on its shard.
func (s *Service) HaltSymbol(ctx context.Context, marketID, symbol, reason string) error {
	return s.setSymbolStatus(ctx, marketID, symbol, "halted", reason, engine.Command{
		Type: engine.CommandHaltSymbol, Symbol: symbol,
	}, "", nil, "")
}

// HaltSymbolAudited is HaltSymbol with an admin audit row in the same transaction.
func (s *Service) HaltSymbolAudited(ctx context.Context, marketID, symbol, reason string, actorUserID int64, requestID string) error {
	return s.setSymbolStatus(ctx, marketID, symbol, "halted", reason, engine.Command{
		Type: engine.CommandHaltSymbol, Symbol: symbol,
	}, "SYMBOL_HALTED", &actorUserID, requestID)
}

// ResumeSymbol marks a symbol active and enqueues RESUME_SYMBOL on its shard.
func (s *Service) ResumeSymbol(ctx context.Context, marketID, symbol string) error {
	return s.setSymbolStatus(ctx, marketID, symbol, "active", "", engine.Command{
		Type: engine.CommandResumeSymbol, Symbol: symbol,
	}, "", nil, "")
}

// ResumeSymbolAudited is ResumeSymbol with an admin audit row.
func (s *Service) ResumeSymbolAudited(ctx context.Context, marketID, symbol string, actorUserID int64, requestID string) error {
	return s.setSymbolStatus(ctx, marketID, symbol, "active", "", engine.Command{
		Type: engine.CommandResumeSymbol, Symbol: symbol,
	}, "SYMBOL_RESUMED", &actorUserID, requestID)
}

func (s *Service) setSymbolStatus(ctx context.Context, marketID, symbol, status, reason string, cmd engine.Command, auditAction string, actorUserID *int64, requestID string) error {
	if _, err := UUIDString(marketID); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if symbol == "" {
		return fmt.Errorf("%w: symbol is required", ErrInvalidRequest)
	}
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var shardID int
	if err := tx.QueryRow(ctx, `
		SELECT shard_id FROM market.market_symbols
		WHERE market_id=$1 AND symbol=$2 FOR UPDATE`,
		uuidParam(marketID), symbol).Scan(&shardID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: symbol %s", ErrNotFound, symbol)
		}
		return err
	}
	var haltReason any
	if reason == "" {
		haltReason = nil
	} else {
		haltReason = reason
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.market_symbols SET status=$3, halt_reason=$4
		WHERE market_id=$1 AND symbol=$2`,
		uuidParam(marketID), symbol, status, haltReason); err != nil {
		return err
	}
	symbolDayStatus := status
	if status == "active" {
		symbolDayStatus = "active"
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.symbol_days SET status=$3
		WHERE market_id=$1 AND symbol=$2 AND trade_date=(SELECT trade_date FROM market.markets WHERE id=$1)`,
		uuidParam(marketID), symbol, symbolDayStatus); err != nil {
		return err
	}
	if err := enqueueEngineCommandTx(ctx, tx, marketID, shardID, cmd); err != nil {
		return err
	}
	if auditAction != "" {
		if err := insertAudit(ctx, tx, marketID, actorUserID, auditAction, "symbol", symbol, requestID, reason, map[string]any{
			"symbol": symbol, "status": status, "reason": reason,
		}); err != nil {
			return err
		}
	}
	if err := emitOutboxTx(ctx, tx, marketID, OutboxTopicSymbol, symbol, ""); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ExpireDay enqueues EXPIRE_DAY for every shard.
func (s *Service) ExpireDay(ctx context.Context, marketID string) error {
	if _, err := UUIDString(marketID); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM market.markets WHERE id=$1)`, uuidParam(marketID)).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("%w: market %s", ErrNotFound, marketID)
	}
	shards, err := s.marketShardsTx(ctx, tx, marketID)
	if err != nil {
		return err
	}
	for _, shard := range shards {
		if err := enqueueEngineCommandTx(ctx, tx, marketID, shard, engine.Command{Type: engine.CommandExpireDay}); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
