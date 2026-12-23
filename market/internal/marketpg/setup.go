package marketpg

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"quantsage/market/internal/domain"
	"quantsage/market/internal/engine"
)

type CreateMarketRequest struct {
	ID          string
	Name        string
	SeasonNo    int
	Status      string
	StartDate   string
	EndDate     string
	TradeDate   string
	Phase       engine.Phase
	Rules       map[string]any
	SeasonLabel string
}

// CreateMarket inserts a market (season) row and its trading_days row.
func (s *Service) CreateMarket(ctx context.Context, req CreateMarketRequest) (string, error) {
	if req.Name == "" {
		return "", fmt.Errorf("%w: market name is required", ErrInvalidRequest)
	}
	id := req.ID
	if id == "" {
		id = NewUUID()
	}
	if _, err := UUIDString(id); err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if !req.Phase.Valid() {
		return "", fmt.Errorf("%w: invalid phase %q", ErrInvalidRequest, req.Phase)
	}
	if req.Status == "" {
		switch req.Phase {
		case engine.PhasePreOpen:
			req.Status = "preopen"
		case engine.PhaseClosed:
			req.Status = "closed"
		default:
			req.Status = "trading"
		}
	}
	switch req.Status {
	case "draft", "preopen", "trading", "closing_freezing", "closed", "settled", "archived":
	default:
		return "", fmt.Errorf("%w: invalid market status %q", ErrInvalidRequest, req.Status)
	}
	if req.SeasonNo <= 0 {
		req.SeasonNo = 1
	}
	if req.TradeDate == "" {
		req.TradeDate = req.StartDate
	}
	start, err := parseDate(req.StartDate)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	end, err := parseDate(req.EndDate)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	tradeDate, err := parseDate(req.TradeDate)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if end.Before(start) {
		return "", fmt.Errorf("%w: end_date before start_date", ErrInvalidRequest)
	}
	rules := req.Rules
	if rules == nil {
		rules = map[string]any{}
	}
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		INSERT INTO market.markets (id, name, season_no, status, start_date, end_date, trade_date, phase, rules, season_label)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		uuidParam(id), req.Name, req.SeasonNo, req.Status,
		pgtype.Date{Time: start, Valid: true}, pgtype.Date{Time: end, Valid: true},
		pgtype.Date{Time: tradeDate, Valid: true}, string(req.Phase), mustJSON(rules), req.SeasonLabel); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO market.trading_days (market_id, trade_date, status, phase)
		VALUES ($1, $2, 'open', $3)
		ON CONFLICT (market_id, trade_date) DO NOTHING`,
		uuidParam(id), pgtype.Date{Time: tradeDate, Valid: true}, string(req.Phase)); err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return id, nil
}

type AddSymbolRequest struct {
	MarketID       string
	Symbol         string
	DisplayName    string
	ShardID        int
	Status         string
	BoardLimitPct  float64
	IsST           bool
	PrevCloseCents int64
	LimitUpCents   int64
	LimitDownCents int64
	IssuedShares   int64
	FloatShares    int64
}

// AddSymbol registers a tradable symbol plus its symbol_days row for the
// market's current trade_date. Unknown boards / invalid bands are rejected.
func (s *Service) AddSymbol(ctx context.Context, req AddSymbolRequest) error {
	if req.Symbol == "" {
		return fmt.Errorf("%w: symbol is required", ErrInvalidRequest)
	}
	if req.ShardID < 0 {
		return fmt.Errorf("%w: shard_id must be non-negative", ErrInvalidRequest)
	}
	if req.PrevCloseCents <= 0 || req.LimitDownCents <= 0 || req.LimitUpCents < req.LimitDownCents {
		return fmt.Errorf("%w: invalid price band", ErrInvalidRequest)
	}
	if req.PrevCloseCents < req.LimitDownCents || req.PrevCloseCents > req.LimitUpCents {
		return fmt.Errorf("%w: prev_close outside band", ErrInvalidRequest)
	}
	status := req.Status
	if status == "" {
		status = "active"
	}
	switch status {
	case "active", "halted", "delisted":
	default:
		return fmt.Errorf("%w: invalid symbol status %q", ErrInvalidRequest, status)
	}
	display := req.DisplayName
	if display == "" {
		display = req.Symbol
	}
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var tradeDateText string
	if err := tx.QueryRow(ctx, `SELECT trade_date::text FROM market.markets WHERE id=$1 FOR SHARE`, uuidParam(req.MarketID)).Scan(&tradeDateText); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: market %s", ErrNotFound, req.MarketID)
		}
		return err
	}
	tradeDate, err := parseDate(tradeDateText)
	if err != nil {
		return err
	}
	var issued, float any
	if req.IssuedShares > 0 {
		issued = req.IssuedShares
	}
	if req.FloatShares > 0 {
		float = req.FloatShares
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO market.market_symbols (market_id, symbol, display_name, shard_id, status, board_limit_pct,
			is_st, prev_close, issued_shares, float_shares)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		uuidParam(req.MarketID), req.Symbol, display, req.ShardID, status, req.BoardLimitPct,
		req.IsST, req.PrevCloseCents, issued, float); err != nil {
		if isUniqueViolation(err) {
			return fmt.Errorf("%w: symbol %s already exists", ErrConflict, req.Symbol)
		}
		return err
	}
	symbolDayStatus := "active"
	if status == "halted" {
		symbolDayStatus = "halted"
	} else if status == "delisted" {
		symbolDayStatus = "closed"
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO market.symbol_days (market_id, symbol, trade_date, prev_close, limit_up, limit_down, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		uuidParam(req.MarketID), req.Symbol, pgtype.Date{Time: tradeDate, Valid: true},
		req.PrevCloseCents, req.LimitUpCents, req.LimitDownCents, symbolDayStatus); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

type OpenAccountRequest struct {
	ID              string
	MarketID        string
	OwnerType       string
	OwnerID         string
	UserID          *int64
	DisplayName     string
	Status          string
	RiskTier        string
	EntryTradeDate  string
	InitialCapital  int64
	InitialSetupAll bool
}

// OpenAccount creates a participant account and performs its GENESIS_FUNDING
// ledger transaction. The ledger entry is the only source of initial cash.
func (s *Service) OpenAccount(ctx context.Context, req OpenAccountRequest) (string, error) {
	id := req.ID
	if id == "" {
		id = NewUUID()
	}
	if _, err := UUIDString(id); err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	switch req.OwnerType {
	case "user", "ai", "system":
	default:
		return "", fmt.Errorf("%w: invalid owner_type %q", ErrInvalidRequest, req.OwnerType)
	}
	if req.OwnerID == "" {
		return "", fmt.Errorf("%w: owner_id is required", ErrInvalidRequest)
	}
	if req.OwnerType == "user" && req.UserID == nil {
		return "", fmt.Errorf("%w: user_id is required for user accounts", ErrInvalidRequest)
	}
	status := req.Status
	if status == "" {
		status = "active"
	}
	switch status {
	case "active", "frozen", "retired":
	default:
		return "", fmt.Errorf("%w: invalid account status %q", ErrInvalidRequest, status)
	}
	riskTier := req.RiskTier
	if riskTier == "" {
		riskTier = "standard"
	}
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var tradeDateText string
	if err := tx.QueryRow(ctx, `SELECT trade_date::text FROM market.markets WHERE id=$1 FOR SHARE`, uuidParam(req.MarketID)).Scan(&tradeDateText); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", fmt.Errorf("%w: market %s", ErrNotFound, req.MarketID)
		}
		return "", err
	}
	if req.EntryTradeDate == "" {
		req.EntryTradeDate = tradeDateText
	}
	entryDate, err := parseDate(req.EntryTradeDate)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	capital := req.InitialCapital
	if capital == 0 && req.OwnerType == "user" {
		capital = domain.HumanInitialCapitalCents
	}
	if capital < 0 {
		return "", fmt.Errorf("%w: initial capital must be non-negative", ErrInvalidRequest)
	}
	var userID any
	if req.UserID != nil {
		userID = *req.UserID
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO market.accounts (id, market_id, owner_type, owner_id, user_id, display_name, status,
			risk_tier, entry_trade_date, initial_capital)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		uuidParam(id), uuidParam(req.MarketID), req.OwnerType, req.OwnerID, userID,
		req.DisplayName, status, riskTier, pgtype.Date{Time: entryDate, Valid: true}, capital); err != nil {
		if isUniqueViolation(err) {
			return "", fmt.Errorf("%w: account already exists for %s/%s", ErrConflict, req.OwnerType, req.OwnerID)
		}
		return "", err
	}
	if err := ensureSystemAccounts(ctx, tx, req.MarketID); err != nil {
		return "", err
	}
	rows, err := tx.Query(ctx, `SELECT symbol FROM market.market_symbols WHERE market_id=$1 ORDER BY symbol`, uuidParam(req.MarketID))
	if err != nil {
		return "", err
	}
	var symbols []string
	for rows.Next() {
		var symbol string
		if err := rows.Scan(&symbol); err != nil {
			rows.Close()
			return "", err
		}
		symbols = append(symbols, symbol)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", err
	}
	cashID, _, err := ensureParticipantLedgerAccounts(ctx, tx, req.MarketID, id, symbols...)
	if err != nil {
		return "", err
	}
	if capital > 0 {
		issuerID := cashIssuerLedgerID(req.MarketID)
		accounts, err := lockLedgerAccounts(ctx, tx, []string{issuerID, cashID})
		if err != nil {
			return "", err
		}
		if err := postLedgerTx(ctx, tx, accounts, ledgerTxInput{
			ID: NewUUID(), MarketID: req.MarketID, Type: domain.TxGenesisFunding,
			RefType: "funding", RefID: id, IdempotencyKey: "genesis:" + id,
			Entries: []ledgerEntryInput{
				{LedgerAccountID: issuerID, Bucket: domain.BucketAvailable, Delta: -capital},
				{LedgerAccountID: cashID, Bucket: domain.BucketAvailable, Delta: capital},
			},
		}); err != nil {
			return "", err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return id, nil
}

type IssueInitialSharesRequest struct {
	MarketID       string
	AccountID      string
	Symbol         string
	Qty            int64
	BuyDate        string
	SellableDate   string
	LotID          string
	IdempotencyKey string
}

// IssueInitialShares moves shares from the securities issuer account to a
// participant's available bucket and creates the initial FIFO position lot.
func (s *Service) IssueInitialShares(ctx context.Context, req IssueInitialSharesRequest) (string, error) {
	if req.Qty <= 0 {
		return "", fmt.Errorf("%w: qty must be positive", ErrInvalidRequest)
	}
	if req.BuyDate == "" || req.SellableDate == "" {
		return "", fmt.Errorf("%w: buy_date and sellable_date are required", ErrInvalidRequest)
	}
	buyDate, err := parseDate(req.BuyDate)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	sellableDate, err := parseDate(req.SellableDate)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if sellableDate.Before(buyDate) {
		return "", fmt.Errorf("%w: sellable_date before buy_date", ErrInvalidRequest)
	}
	lotID := req.LotID
	if lotID == "" {
		lotID = NewUUID()
	}
	if _, err := UUIDString(lotID); err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	idem := req.IdempotencyKey
	if idem == "" {
		idem = "initial_allocation:" + req.AccountID + ":" + req.Symbol + ":" + lotID
	}
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var owner string
	if err := tx.QueryRow(ctx, `SELECT owner_type FROM market.accounts WHERE id=$1 AND market_id=$2 FOR SHARE`,
		uuidParam(req.AccountID), uuidParam(req.MarketID)).Scan(&owner); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", fmt.Errorf("%w: account %s", ErrNotFound, req.AccountID)
		}
		return "", err
	}
	var symbolExists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM market.market_symbols WHERE market_id=$1 AND symbol=$2)`,
		uuidParam(req.MarketID), req.Symbol).Scan(&symbolExists); err != nil {
		return "", err
	}
	if !symbolExists {
		return "", fmt.Errorf("%w: symbol %s in market %s", ErrNotFound, req.Symbol, req.MarketID)
	}
	if err := ensureSystemAccounts(ctx, tx, req.MarketID); err != nil {
		return "", err
	}
	issuerID, err := ensureSecuritiesIssuer(ctx, tx, req.MarketID, req.Symbol)
	if err != nil {
		return "", err
	}
	_, stockIDs, err := ensureParticipantLedgerAccounts(ctx, tx, req.MarketID, req.AccountID, req.Symbol)
	if err != nil {
		return "", err
	}
	stockID := stockIDs[req.Symbol]
	accounts, err := lockLedgerAccounts(ctx, tx, []string{issuerID, stockID})
	if err != nil {
		return "", err
	}
	if err := postLedgerTx(ctx, tx, accounts, ledgerTxInput{
		ID: NewUUID(), MarketID: req.MarketID, Type: domain.TxInitialAllocation,
		RefType: "allocation", RefID: req.AccountID, IdempotencyKey: idem,
		Entries: []ledgerEntryInput{
			{LedgerAccountID: issuerID, Bucket: domain.BucketAvailable, Delta: -req.Qty},
			{LedgerAccountID: stockID, Bucket: domain.BucketAvailable, Delta: req.Qty},
		},
	}); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO market.position_lots (id, market_id, account_id, symbol, buy_date, sellable_date,
			qty, remaining_qty, frozen_qty, cost_price, cost_fees, cost_basis_remaining, realized_pnl, unlocked_qty)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $7, 0, 0, 0, 0, 0, $7)`,
		uuidParam(lotID), uuidParam(req.MarketID), uuidParam(req.AccountID), req.Symbol,
		pgtype.Date{Time: buyDate, Valid: true}, pgtype.Date{Time: sellableDate, Valid: true}, req.Qty); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO market.positions (account_id, symbol, market_id, total_qty, available_qty, frozen_qty, locked_qty, version)
		VALUES ($1, $2, $3, $4, $4, 0, 0, 0)
		ON CONFLICT (account_id, symbol) DO UPDATE
		SET total_qty = market.positions.total_qty + EXCLUDED.total_qty,
		    available_qty = market.positions.available_qty + EXCLUDED.available_qty,
		    version = market.positions.version + 1,
		    updated_at = now()`,
		uuidParam(req.AccountID), req.Symbol, uuidParam(req.MarketID), req.Qty); err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return lotID, nil
}

func isUniqueViolation(err error) bool {
	return errorHasSQLState(err, "23505")
}

func errorHasSQLState(err error, code string) bool {
	for err != nil {
		if e, ok := err.(interface{ SQLState() string }); ok && e.SQLState() == code {
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}
