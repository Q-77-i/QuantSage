package marketpg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"quantsage/market/internal/domain"
)

// JoinSeason opens (or returns the existing) human account for a user in a
// market, funding it through the GENESIS_FUNDING double-entry transaction.
// The bool result is true when a new account was created.
func (s *Service) JoinSeason(ctx context.Context, marketID string, userID int64, requestID string) (AccountSummaryView, bool, error) {
	if _, err := UUIDString(marketID); err != nil {
		return AccountSummaryView{}, false, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return AccountSummaryView{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var status, tradeDate string
	if err := tx.QueryRow(ctx, `
		SELECT status, trade_date::text FROM market.markets WHERE id=$1 FOR SHARE`,
		uuidParam(marketID)).Scan(&status, &tradeDate); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AccountSummaryView{}, false, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return AccountSummaryView{}, false, err
	}
	var existing string
	err = tx.QueryRow(ctx, `
		SELECT id::text FROM market.accounts WHERE market_id=$1 AND user_id=$2`,
		uuidParam(marketID), userID).Scan(&existing)
	if err == nil {
		_ = tx.Rollback(ctx)
		sum, err := s.AccountSummary(ctx, marketID, existing)
		sum.Replayed = true
		return sum, false, err
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return AccountSummaryView{}, false, err
	}
	if status != "preopen" && status != "trading" {
		return AccountSummaryView{}, false, fmt.Errorf("%w: market status %s does not accept new accounts", ErrMarketState, status)
	}
	accountID := NewUUID()
	displayName := fmt.Sprintf("用户 #%d", userID)
	if _, err := tx.Exec(ctx, `
		INSERT INTO market.accounts (id, market_id, owner_type, owner_id, user_id, display_name, status,
			risk_tier, entry_trade_date, initial_capital)
		VALUES ($1, $2, 'user', $3, $4, $5, 'active', 'standard', $6, $7)`,
		uuidParam(accountID), uuidParam(marketID), strconv.FormatInt(userID, 10), userID, displayName,
		pgDateParam(tradeDate), domain.HumanInitialCapitalCents); err != nil {
		if isUniqueViolation(err) {
			_ = tx.Rollback(ctx)
			existingID, lookupErr := s.AccountIDForUser(ctx, marketID, userID)
			if lookupErr != nil {
				return AccountSummaryView{}, false, lookupErr
			}
			sum, err := s.AccountSummary(ctx, marketID, existingID)
			sum.Replayed = true
			return sum, false, err
		}
		return AccountSummaryView{}, false, err
	}
	if err := ensureSystemAccounts(ctx, tx, marketID); err != nil {
		return AccountSummaryView{}, false, err
	}
	rows, err := tx.Query(ctx, `
		SELECT symbol FROM market.market_symbols WHERE market_id=$1 ORDER BY symbol`, uuidParam(marketID))
	if err != nil {
		return AccountSummaryView{}, false, err
	}
	var symbols []string
	for rows.Next() {
		var sym string
		if err := rows.Scan(&sym); err != nil {
			rows.Close()
			return AccountSummaryView{}, false, err
		}
		symbols = append(symbols, sym)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return AccountSummaryView{}, false, err
	}
	cashID, _, err := ensureParticipantLedgerAccounts(ctx, tx, marketID, accountID, symbols...)
	if err != nil {
		return AccountSummaryView{}, false, err
	}
	issuerID := cashIssuerLedgerID(marketID)
	accounts, err := lockLedgerAccounts(ctx, tx, []string{issuerID, cashID})
	if err != nil {
		return AccountSummaryView{}, false, err
	}
	if err := postLedgerTx(ctx, tx, accounts, ledgerTxInput{
		ID: NewUUID(), MarketID: marketID, Type: domain.TxGenesisFunding,
		RefType: "funding", RefID: accountID, IdempotencyKey: "genesis:" + accountID,
		ActorUserID: &userID,
		Entries: []ledgerEntryInput{
			{LedgerAccountID: issuerID, Bucket: domain.BucketAvailable, Delta: -domain.HumanInitialCapitalCents},
			{LedgerAccountID: cashID, Bucket: domain.BucketAvailable, Delta: domain.HumanInitialCapitalCents},
		},
	}); err != nil {
		return AccountSummaryView{}, false, err
	}
	if err := insertAudit(ctx, tx, marketID, &userID, "ACCOUNT_JOINED", "account", accountID, requestID, "", map[string]any{
		"owner_type": "user", "entry_trade_date": tradeDate, "initial_capital_cents": domain.HumanInitialCapitalCents,
	}); err != nil {
		return AccountSummaryView{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return AccountSummaryView{}, false, err
	}
	sum, err := s.AccountSummary(ctx, marketID, accountID)
	return sum, true, err
}

// BindStrategyRequest binds a backtested daily strategy version to the user's
// season account (S1d validation skeleton; the runner arrives in S2).
type BindStrategyRequest struct {
	MarketID        string
	StrategyID      string
	StrategyVersion int
	BacktestRunID   string
	DecisionTime    string
	Params          map[string]any
	ActorUserID     int64
	RequestID       string
}

// BindStrategy validates and inserts an active strategy binding.
func (s *Service) BindStrategy(ctx context.Context, req BindStrategyRequest) (StrategyBindingView, error) {
	if _, err := UUIDString(req.MarketID); err != nil {
		return StrategyBindingView{}, fmt.Errorf("%w: invalid market_id", ErrInvalidRequest)
	}
	if _, err := UUIDString(req.StrategyID); err != nil {
		return StrategyBindingView{}, fmt.Errorf("%w: invalid strategy_id", ErrInvalidRequest)
	}
	if _, err := UUIDString(req.BacktestRunID); err != nil {
		return StrategyBindingView{}, fmt.Errorf("%w: invalid backtest_run_id", ErrInvalidRequest)
	}
	if req.StrategyVersion <= 0 {
		return StrategyBindingView{}, fmt.Errorf("%w: strategy_version must be positive", ErrInvalidRequest)
	}
	if req.DecisionTime == "" {
		req.DecisionTime = "pre_open"
	}
	if req.DecisionTime != "pre_open" {
		return StrategyBindingView{}, fmt.Errorf("%w: decision_time must be pre_open", ErrInvalidRequest)
	}
	if req.Params == nil {
		req.Params = map[string]any{}
	}
	paramsJSON := mustJSON(req.Params)
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return StrategyBindingView{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var accountID string
	if err := tx.QueryRow(ctx, `
		SELECT id::text FROM market.accounts WHERE market_id=$1 AND user_id=$2`,
		uuidParam(req.MarketID), req.ActorUserID).Scan(&accountID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return StrategyBindingView{}, ErrAccountNotJoined
		}
		return StrategyBindingView{}, err
	}
	var marketStatus string
	if err := tx.QueryRow(ctx, `SELECT status FROM market.markets WHERE id=$1 FOR SHARE`,
		uuidParam(req.MarketID)).Scan(&marketStatus); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return StrategyBindingView{}, fmt.Errorf("%w: market %s", ErrNotFound, req.MarketID)
		}
		return StrategyBindingView{}, err
	}
	if marketStatus != "preopen" && marketStatus != "trading" {
		return StrategyBindingView{}, fmt.Errorf("%w: market status %s does not accept bindings", ErrMarketState, marketStatus)
	}
	var versionExists bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM public.strategies st
			JOIN public.strategy_versions v ON v.strategy_id=st.id AND v.version_no=$2
			WHERE st.id=$1 AND st.user_id=$3)`,
		uuidParam(req.StrategyID), req.StrategyVersion, req.ActorUserID).Scan(&versionExists); err != nil {
		return StrategyBindingView{}, err
	}
	if !versionExists {
		return StrategyBindingView{}, fmt.Errorf("%w: strategy version %d not found for user", ErrNotFound, req.StrategyVersion)
	}
	var btStrategyID, taskID string
	var btVersion int
	var report []byte
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(strategy_id::text, ''), COALESCE(strategy_version, 0), report, COALESCE(task_id::text, '')
		FROM public.backtest_runs WHERE id=$1 AND user_id=$2`,
		uuidParam(req.BacktestRunID), req.ActorUserID).Scan(&btStrategyID, &btVersion, &report, &taskID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return StrategyBindingView{}, fmt.Errorf("%w: backtest run %s", ErrNotFound, req.BacktestRunID)
		}
		return StrategyBindingView{}, err
	}
	if btStrategyID != req.StrategyID || btVersion != req.StrategyVersion {
		return StrategyBindingView{}, fmt.Errorf("%w: backtest run strategy/version does not match binding", ErrInvalidRequest)
	}
	var reportMap map[string]json.RawMessage
	if err := json.Unmarshal(report, &reportMap); err != nil {
		return StrategyBindingView{}, fmt.Errorf("%w: backtest report is not valid JSON", ErrInvalidRequest)
	}
	for _, key := range []string{"metrics", "equity_curve"} {
		raw, ok := reportMap[key]
		if !ok || len(raw) == 0 || string(raw) == "null" {
			return StrategyBindingView{}, fmt.Errorf("%w: backtest report missing %s", ErrInvalidRequest, key)
		}
	}
	if taskID != "" {
		var taskStatus string
		if err := tx.QueryRow(ctx, `SELECT status FROM public.tasks WHERE id=$1`, uuidParam(taskID)).Scan(&taskStatus); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return StrategyBindingView{}, fmt.Errorf("%w: backtest task %s not found", ErrConflict, taskID)
			}
			return StrategyBindingView{}, err
		}
		if taskStatus != "done" {
			return StrategyBindingView{}, fmt.Errorf("%w: backtest task %s status %s is not done", ErrConflict, taskID, taskStatus)
		}
	}
	var existingID, existingStrategy, existingBT, existingDecision string
	var existingVersion int
	var existingParams []byte
	err = tx.QueryRow(ctx, `
		SELECT id::text, strategy_id::text, strategy_version, backtest_run_id::text, decision_time, params
		FROM market.strategy_bindings WHERE account_id=$1 AND status='active' FOR UPDATE`,
		uuidParam(accountID)).Scan(&existingID, &existingStrategy, &existingVersion, &existingBT, &existingDecision, &existingParams)
	if err == nil {
		if existingStrategy == req.StrategyID && existingVersion == req.StrategyVersion &&
			existingBT == req.BacktestRunID && existingDecision == req.DecisionTime &&
			jsonEqual(existingParams, paramsJSON) {
			_ = tx.Rollback(ctx)
			v, err := s.GetStrategyBinding(ctx, existingID)
			if err != nil {
				return StrategyBindingView{}, err
			}
			v.Replayed = true
			return v, nil
		}
		return StrategyBindingView{}, fmt.Errorf("%w: account already has an active binding", ErrStrategyBindingConflict)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return StrategyBindingView{}, err
	}
	bindingID := NewUUID()
	if _, err := tx.Exec(ctx, `
		INSERT INTO market.strategy_bindings (id, market_id, account_id, strategy_id, strategy_version,
			backtest_run_id, mode, decision_time, params, status)
		VALUES ($1, $2, $3, $4, $5, $6, 'daily_open', $7, $8, 'active')`,
		uuidParam(bindingID), uuidParam(req.MarketID), uuidParam(accountID),
		uuidParam(req.StrategyID), req.StrategyVersion, uuidParam(req.BacktestRunID),
		req.DecisionTime, paramsJSON); err != nil {
		if isUniqueViolation(err) {
			return StrategyBindingView{}, fmt.Errorf("%w: account already has an active binding", ErrStrategyBindingConflict)
		}
		return StrategyBindingView{}, err
	}
	actor := req.ActorUserID
	if err := insertAudit(ctx, tx, req.MarketID, &actor, "STRATEGY_BOUND", "strategy_binding", bindingID, req.RequestID, "", map[string]any{
		"account_id": accountID, "strategy_id": req.StrategyID, "strategy_version": req.StrategyVersion,
		"backtest_run_id": req.BacktestRunID, "decision_time": req.DecisionTime,
	}); err != nil {
		return StrategyBindingView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		if isUniqueViolation(err) {
			return StrategyBindingView{}, fmt.Errorf("%w: account already has an active binding", ErrStrategyBindingConflict)
		}
		return StrategyBindingView{}, err
	}
	return s.GetStrategyBinding(ctx, bindingID)
}

func jsonEqual(a, b []byte) bool {
	var va, vb any
	if err := json.Unmarshal(a, &va); err != nil {
		return false
	}
	if err := json.Unmarshal(b, &vb); err != nil {
		return false
	}
	return reflect.DeepEqual(va, vb)
}

// RevokeStrategyBinding soft-revokes an owned active binding.
func (s *Service) RevokeStrategyBinding(ctx context.Context, marketID string, userID int64, bindingID string, requestID string) (StrategyBindingView, error) {
	if _, err := UUIDString(marketID); err != nil {
		return StrategyBindingView{}, fmt.Errorf("%w: invalid market_id", ErrInvalidRequest)
	}
	if _, err := UUIDString(bindingID); err != nil {
		return StrategyBindingView{}, fmt.Errorf("%w: invalid binding_id", ErrInvalidRequest)
	}
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return StrategyBindingView{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var accountID, status string
	err = tx.QueryRow(ctx, `
		SELECT b.account_id::text, b.status
		FROM market.strategy_bindings b
		JOIN market.accounts a ON a.id=b.account_id
		WHERE b.id=$1 AND b.market_id=$2 AND a.user_id=$3 FOR UPDATE OF b`,
		uuidParam(bindingID), uuidParam(marketID), userID).Scan(&accountID, &status)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return StrategyBindingView{}, fmt.Errorf("%w: strategy binding %s", ErrNotFound, bindingID)
		}
		return StrategyBindingView{}, err
	}
	if status == "revoked" {
		_ = tx.Rollback(ctx)
		v, err := s.GetStrategyBinding(ctx, bindingID)
		if err != nil {
			return StrategyBindingView{}, err
		}
		return v, nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.strategy_bindings SET status='revoked', revoked_at=now() WHERE id=$1`,
		uuidParam(bindingID)); err != nil {
		return StrategyBindingView{}, err
	}
	actor := userID
	if err := insertAudit(ctx, tx, marketID, &actor, "STRATEGY_REVOKED", "strategy_binding", bindingID, requestID, "", map[string]any{
		"account_id": accountID, "previous_status": status,
	}); err != nil {
		return StrategyBindingView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return StrategyBindingView{}, err
	}
	return s.GetStrategyBinding(ctx, bindingID)
}

// ListStrategyBindings lists all strategy bindings for an account in a market
// (active first, then newest first). The S2e binding UI uses it to show the
// current binding and its history; revoked rows are retained for auditability.
func (s *Service) ListStrategyBindings(ctx context.Context, marketID, accountID string) ([]StrategyBindingView, error) {
	if _, err := UUIDString(marketID); err != nil {
		return nil, fmt.Errorf("%w: invalid market_id", ErrInvalidRequest)
	}
	if _, err := UUIDString(accountID); err != nil {
		return nil, fmt.Errorf("%w: invalid account_id", ErrInvalidRequest)
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT id::text, market_id::text, account_id::text, strategy_id::text, strategy_version,
		       backtest_run_id::text, mode, decision_time, params, status, created_at, revoked_at
		FROM market.strategy_bindings
		WHERE market_id=$1 AND account_id=$2
		ORDER BY (status='active') DESC, created_at DESC, id
		LIMIT 100`, uuidParam(marketID), uuidParam(accountID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []StrategyBindingView{}
	for rows.Next() {
		var v StrategyBindingView
		var params []byte
		var created time.Time
		var revoked pgtype.Timestamptz
		if err := rows.Scan(&v.BindingID, &v.MarketID, &v.AccountID, &v.StrategyID, &v.StrategyVersion,
			&v.BacktestRunID, &v.Mode, &v.DecisionTime, &params, &v.Status, &created, &revoked); err != nil {
			return nil, err
		}
		v.Params = append(json.RawMessage(nil), params...)
		v.CreatedAt = formatTS(created)
		v.RevokedAt = nts(revoked)
		out = append(out, v)
	}
	return out, rows.Err()
}
