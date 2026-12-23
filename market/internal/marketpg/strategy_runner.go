package marketpg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"quantsage/market/internal/domain"
)

// StrategyBar is one simulated daily bar sent to the Python decision service.
type StrategyBar struct {
	TradeDate   string `json:"trade_date"`
	OpenCents   int64  `json:"open_cents"`
	HighCents   int64  `json:"high_cents"`
	LowCents    int64  `json:"low_cents"`
	CloseCents  int64  `json:"close_cents"`
	Volume      int64  `json:"volume"`
	IsSuspended bool   `json:"is_suspended,omitempty"`
}

// StrategyAccountSnapshot is the account state at the decision time.
type StrategyAccountSnapshot struct {
	CashAvailableCents int64 `json:"cash_available_cents"`
	EquityCents        int64 `json:"equity_cents"`
	PositionShares     int64 `json:"position_shares"`
	AvgCostCents       int64 `json:"avg_cost_cents"`
}

// StrategyDecisionRequest is the internal HTTP contract with the Python
// strategy sandbox service.
type StrategyDecisionRequest struct {
	StrategyID           string                  `json:"strategy_id"`
	StrategyVersion      int                     `json:"strategy_version"`
	BacktestRunID        string                  `json:"backtest_run_id"`
	StrategyName         string                  `json:"strategy_name,omitempty"`
	Source               string                  `json:"source"`
	Symbol               string                  `json:"symbol"`
	DecisionDate         string                  `json:"decision_date"`
	AnchorDate           string                  `json:"anchor_date"`
	AnchorPrevCloseCents int64                   `json:"anchor_prev_close_cents"`
	Params               map[string]any          `json:"params"`
	MarketBars           []StrategyBar           `json:"market_bars"`
	Account              StrategyAccountSnapshot `json:"account"`
	LookbackBars         int                     `json:"lookback_bars"`
}

type StrategySignal struct {
	Side    string `json:"side"`
	Reason  string `json:"reason"`
	EventID string `json:"event_id,omitempty"`
}

type StrategyDecisionError struct {
	Code    string `json:"code"`
	Kind    string `json:"kind,omitempty"`
	Message string `json:"message"`
	Line    int    `json:"line,omitempty"`
}

type StrategyDecisionResponse struct {
	OK          bool                   `json:"ok"`
	Signals     []StrategySignal       `json:"signals"`
	Bars        int                    `json:"bars"`
	LastBarDate string                 `json:"last_bar_date"`
	Error       *StrategyDecisionError `json:"error"`
}

// StrategyDecisionClient abstracts the Python decision endpoint for tests.
type StrategyDecisionClient interface {
	Decide(ctx context.Context, req StrategyDecisionRequest) (StrategyDecisionResponse, error)
}

// HTTPStrategyClient calls the Python internal strategy-decision endpoint.
type HTTPStrategyClient struct {
	EndpointURL   string
	InternalToken string
	Client        *http.Client
}

func NewHTTPStrategyClient(endpointURL, internalToken string, timeout time.Duration) *HTTPStrategyClient {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &HTTPStrategyClient{
		EndpointURL: endpointURL, InternalToken: internalToken,
		Client: &http.Client{Timeout: timeout},
	}
}

func (c *HTTPStrategyClient) Decide(ctx context.Context, req StrategyDecisionRequest) (StrategyDecisionResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return StrategyDecisionResponse{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.EndpointURL, bytes.NewReader(body))
	if err != nil {
		return StrategyDecisionResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.InternalToken != "" {
		httpReq.Header.Set("X-Internal-Token", c.InternalToken)
	}
	resp, err := c.Client.Do(httpReq)
	if err != nil {
		return StrategyDecisionResponse{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return StrategyDecisionResponse{}, err
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 500 {
			msg = msg[:500]
		}
		return StrategyDecisionResponse{}, fmt.Errorf("strategy decision endpoint status %d: %s", resp.StatusCode, msg)
	}
	var out StrategyDecisionResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return StrategyDecisionResponse{}, fmt.Errorf("decode strategy decision response: %w", err)
	}
	return out, nil
}

type StrategyRunResult struct {
	MarketID  string `json:"market_id"`
	TradeDate string `json:"trade_date,omitempty"`
	Phase     string `json:"phase,omitempty"`
	Skipped   bool   `json:"skipped,omitempty"`
	Bindings  int    `json:"bindings"`
	Ran       int    `json:"ran"`
	Failed    int    `json:"failed"`
	Placed    int    `json:"placed"`
	Rejected  int    `json:"rejected"`
	Errors    int    `json:"errors,omitempty"`
	LastError string `json:"last_error,omitempty"`
}

// StrategySignalRecord is the persisted per-signal mapping outcome.
type StrategySignalRecord struct {
	Index         int    `json:"index"`
	Side          string `json:"side,omitempty"`
	Reason        string `json:"reason,omitempty"`
	EventID       string `json:"event_id,omitempty"`
	Status        string `json:"status"`
	SkipReason    string `json:"skip_reason,omitempty"`
	Qty           int64  `json:"qty,omitempty"`
	PriceCents    int64  `json:"price_cents,omitempty"`
	ClientOrderID string `json:"client_order_id,omitempty"`
	OrderID       string `json:"order_id,omitempty"`
	RejectCode    string `json:"reject_code,omitempty"`
	RejectReason  string `json:"reject_reason,omitempty"`
	Error         string `json:"error,omitempty"`
}

type strategyRunOutcome struct {
	Symbol        string
	SignalCount   int
	OrderCount    int
	RejectedCount int
	OrderIDs      []string
	Signals       []StrategySignalRecord
	OrderErrors   []string
}

type strategyFailure struct {
	Code    string
	Message string
}

// StrategyRunner executes the daily pre_open strategy decisions for active
// bindings through the Python sandbox endpoint and the standard order path.
type StrategyRunner struct {
	Pool         *pgxpool.Pool
	Svc          *Service
	Client       StrategyDecisionClient
	LookbackBars int
	ClaimTTL     time.Duration
}

func NewStrategyRunner(pool *pgxpool.Pool, client StrategyDecisionClient) *StrategyRunner {
	return &StrategyRunner{Pool: pool, Svc: NewService(pool), Client: client, LookbackBars: 250, ClaimTTL: 2 * time.Minute}
}

var strategySymbolPattern = regexp.MustCompile(`^\d{6}$`)

type strategyBindingRow struct {
	BindingID       string
	AccountID       string
	StrategyID      string
	StrategyVersion int
	BacktestRunID   string
	BindingParams   []byte
	DecisionTime    string
	VersionCode     string
	VersionName     string
	VersionParams   []byte
}

func (r *StrategyRunner) RunMarket(ctx context.Context, marketID string) (StrategyRunResult, error) {
	if _, err := UUIDString(marketID); err != nil {
		return StrategyRunResult{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if r.Client == nil {
		return StrategyRunResult{}, errors.New("strategy decision client is nil")
	}
	if r.LookbackBars <= 0 {
		r.LookbackBars = 250
	}
	if r.ClaimTTL <= 0 {
		r.ClaimTTL = 2 * time.Minute
	}
	res := StrategyRunResult{MarketID: marketID}
	var status, phase, tradeDate string
	if err := r.Pool.QueryRow(ctx, `
		SELECT status, phase, trade_date::text FROM market.markets WHERE id=$1`,
		uuidParam(marketID)).Scan(&status, &phase, &tradeDate); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return res, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return res, err
	}
	res.TradeDate, res.Phase = tradeDate, phase
	if (status != "preopen" && status != "trading") || (phase != "opening_auction" && phase != "continuous") {
		res.Skipped = true
		return res, nil
	}
	rows, err := r.Pool.Query(ctx, `
		SELECT b.id::text, b.account_id::text, b.strategy_id::text, b.strategy_version,
		       b.backtest_run_id::text, b.params, b.decision_time,
		       COALESCE(v.code, ''), COALESCE(v.name, ''), COALESCE(v.params, '{}'::jsonb)
		FROM market.strategy_bindings b
		JOIN market.accounts a ON a.id=b.account_id AND a.status='active'
		LEFT JOIN public.strategy_versions v
		  ON v.strategy_id=b.strategy_id AND v.version_no=b.strategy_version
		WHERE b.market_id=$1 AND b.status='active'
		ORDER BY b.id`, uuidParam(marketID))
	if err != nil {
		return res, err
	}
	var bindings []strategyBindingRow
	for rows.Next() {
		var b strategyBindingRow
		if err := rows.Scan(&b.BindingID, &b.AccountID, &b.StrategyID, &b.StrategyVersion,
			&b.BacktestRunID, &b.BindingParams, &b.DecisionTime,
			&b.VersionCode, &b.VersionName, &b.VersionParams); err != nil {
			rows.Close()
			return res, err
		}
		bindings = append(bindings, b)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}
	res.Bindings = len(bindings)
	for _, b := range bindings {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		runID, claimed, err := r.claimRun(ctx, marketID, b.BindingID, b.AccountID, tradeDate, b.DecisionTime)
		if err != nil {
			return res, err
		}
		if !claimed {
			continue
		}
		res.Ran++
		outcome, failure := r.executeRun(ctx, marketID, b, tradeDate)
		if failure != nil {
			res.Failed++
			res.Errors++
			res.LastError = failure.Code + ": " + failure.Message
			if err := r.markRunFailed(ctx, runID, outcome.Symbol, failure); err != nil {
				return res, err
			}
			continue
		}
		if len(outcome.OrderErrors) > 0 {
			res.Errors += len(outcome.OrderErrors)
			res.LastError = outcome.OrderErrors[len(outcome.OrderErrors)-1]
		}
		if err := r.markRunDone(ctx, runID, outcome); err != nil {
			return res, err
		}
		res.Placed += outcome.OrderCount
		res.Rejected += outcome.RejectedCount
	}
	return res, nil
}

func (r *StrategyRunner) claimRun(ctx context.Context, marketID, bindingID, accountID, tradeDate, decisionTime string) (string, bool, error) {
	if decisionTime == "" {
		decisionTime = "pre_open"
	}
	var runID string
	err := r.Pool.QueryRow(ctx, `
		INSERT INTO market.strategy_runs (id, market_id, binding_id, account_id, trade_date, decision_time, status)
		VALUES ($1, $2, $3, $4, $5, $6, 'running')
		ON CONFLICT (binding_id, trade_date) DO NOTHING
		RETURNING id::text`,
		uuidParam(NewUUID()), uuidParam(marketID), uuidParam(bindingID), uuidParam(accountID),
		pgDateParam(tradeDate), decisionTime).Scan(&runID)
	if err == nil {
		return runID, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", false, err
	}
	// Allow a crashed runner's stale claim to be retried after ClaimTTL.
	err = r.Pool.QueryRow(ctx, `
		UPDATE market.strategy_runs
		SET started_at=now()
		WHERE binding_id=$1 AND trade_date=$2 AND status='running'
		  AND started_at < now() - ($3 * interval '1 second')
		RETURNING id::text`,
		uuidParam(bindingID), pgDateParam(tradeDate), int(r.ClaimTTL.Seconds())).Scan(&runID)
	if err == nil {
		return runID, true, nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return "", false, err
}

func (r *StrategyRunner) executeRun(ctx context.Context, marketID string, b strategyBindingRow, tradeDate string) (strategyRunOutcome, *strategyFailure) {
	out := strategyRunOutcome{Symbol: "", Signals: []StrategySignalRecord{}, OrderIDs: []string{}}
	fail := func(code, message string) (strategyRunOutcome, *strategyFailure) {
		return out, &strategyFailure{Code: code, Message: message}
	}
	if strings.TrimSpace(b.VersionCode) == "" {
		return fail("STRATEGY_VERSION_NOT_FOUND", fmt.Sprintf("strategy version %d for %s not found", b.StrategyVersion, b.StrategyID))
	}
	// Params: saved version params overlaid by binding params.
	params := map[string]any{}
	if len(b.VersionParams) > 0 && string(b.VersionParams) != "null" {
		if err := json.Unmarshal(b.VersionParams, &params); err != nil {
			return fail("PARAMS_INVALID", "strategy version params are not a JSON object")
		}
	}
	if len(b.BindingParams) > 0 && string(b.BindingParams) != "null" {
		var override map[string]any
		if err := json.Unmarshal(b.BindingParams, &override); err != nil {
			return fail("PARAMS_INVALID", "binding params are not a JSON object")
		}
		for k, v := range override {
			params[k] = v
		}
	}
	if params == nil {
		params = map[string]any{}
	}
	// Target symbol comes from the bound backtest run (single-symbol backtest).
	var symbol string
	err := r.Pool.QueryRow(ctx, `
		SELECT COALESCE(NULLIF(request->>'symbol', ''), report->'meta'->>'symbol', '')
		FROM public.backtest_runs WHERE id=$1`, uuidParam(b.BacktestRunID)).Scan(&symbol)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fail("BACKTEST_RUN_NOT_FOUND", fmt.Sprintf("backtest run %s not found", b.BacktestRunID))
		}
		return fail("BACKTEST_LOOKUP_FAILED", err.Error())
	}
	if !strategySymbolPattern.MatchString(symbol) {
		return fail("BACKTEST_SYMBOL_MISSING", "backtest run has no valid 6-digit symbol")
	}
	out.Symbol = symbol
	// Current-day tradeability and band.
	var symbolStatus string
	var limitUp, limitDown int64
	err = r.Pool.QueryRow(ctx, `
		SELECT ms.status, sd.limit_up, sd.limit_down
		FROM market.market_symbols ms
		JOIN market.symbol_days sd
		  ON sd.market_id=ms.market_id AND sd.symbol=ms.symbol AND sd.trade_date=$3
		WHERE ms.market_id=$1 AND ms.symbol=$2`,
		uuidParam(marketID), symbol, pgDateParam(tradeDate)).Scan(&symbolStatus, &limitUp, &limitDown)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fail("SYMBOL_NOT_TRADABLE", fmt.Sprintf("symbol %s is not in market %s", symbol, marketID))
		}
		return fail("SYMBOL_LOOKUP_FAILED", err.Error())
	}
	if symbolStatus != "active" || limitUp <= 0 || limitDown <= 0 {
		return fail("SYMBOL_NOT_TRADABLE", fmt.Sprintf("symbol %s status %s or invalid band", symbol, symbolStatus))
	}
	// Market data: anchor day/prev_close, simulated bars strictly before D.
	var anchorDate string
	var anchorPrevClose int64
	if err := r.Pool.QueryRow(ctx, `
		SELECT trade_date::text, prev_close FROM market.symbol_days
		WHERE market_id=$1 AND symbol=$2 ORDER BY trade_date LIMIT 1`,
		uuidParam(marketID), symbol).Scan(&anchorDate, &anchorPrevClose); err != nil {
		return fail("SYMBOL_LOOKUP_FAILED", err.Error())
	}
	barRows, err := r.Pool.Query(ctx, `
		SELECT trade_date::text, COALESCE(open, 0), COALESCE(high, 0), COALESCE(low, 0),
		       COALESCE(close, 0), volume
		FROM market.symbol_days
		WHERE market_id=$1 AND symbol=$2 AND trade_date < $3 AND open IS NOT NULL
		ORDER BY trade_date`, uuidParam(marketID), symbol, pgDateParam(tradeDate))
	if err != nil {
		return fail("MARKET_DATA_FAILED", err.Error())
	}
	marketBars := []StrategyBar{}
	for barRows.Next() {
		var bar StrategyBar
		if err := barRows.Scan(&bar.TradeDate, &bar.OpenCents, &bar.HighCents, &bar.LowCents, &bar.CloseCents, &bar.Volume); err != nil {
			barRows.Close()
			return fail("MARKET_DATA_FAILED", err.Error())
		}
		marketBars = append(marketBars, bar)
	}
	barRows.Close()
	if err := barRows.Err(); err != nil {
		return fail("MARKET_DATA_FAILED", err.Error())
	}
	// Account snapshot.
	var cashAvail, cashFrozen, posShares, availShares, equity, avgCost int64
	if err := r.Pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(CASE WHEN b.bucket='available' THEN b.amount ELSE 0 END), 0)::bigint,
		       COALESCE(SUM(CASE WHEN b.bucket='frozen' THEN b.amount ELSE 0 END), 0)::bigint
		FROM market.ledger_accounts la
		JOIN market.balances b ON b.ledger_account_id=la.id
		WHERE la.market_id=$1 AND la.account_id=$2 AND la.asset_type='CNY'`,
		uuidParam(marketID), uuidParam(b.AccountID)).Scan(&cashAvail, &cashFrozen); err != nil {
		return fail("ACCOUNT_LOOKUP_FAILED", err.Error())
	}
	if err := r.Pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(p.total_qty * COALESCE(sd.close, ms.last_price, ms.prev_close, 0)), 0)::bigint
		FROM market.positions p
		JOIN market.market_symbols ms ON ms.market_id=p.market_id AND ms.symbol=p.symbol
		LEFT JOIN market.symbol_days sd
		  ON sd.market_id=p.market_id AND sd.symbol=p.symbol AND sd.trade_date=$2
		WHERE p.market_id=$1 AND p.account_id=$3`,
		uuidParam(marketID), pgDateParam(tradeDate), uuidParam(b.AccountID)).Scan(&equity); err != nil {
		return fail("ACCOUNT_LOOKUP_FAILED", err.Error())
	}
	equity += cashAvail + cashFrozen
	_ = r.Pool.QueryRow(ctx, `
		SELECT COALESCE(total_qty, 0), COALESCE(available_qty, 0)
		FROM market.positions WHERE market_id=$1 AND account_id=$2 AND symbol=$3`,
		uuidParam(marketID), uuidParam(b.AccountID), symbol).Scan(&posShares, &availShares)
	var costBasis, lotShares int64
	if err := r.Pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(cost_basis_remaining), 0)::bigint, COALESCE(SUM(remaining_qty), 0)::bigint
		FROM market.position_lots
		WHERE market_id=$1 AND account_id=$2 AND symbol=$3 AND remaining_qty > 0`,
		uuidParam(marketID), uuidParam(b.AccountID), symbol).Scan(&costBasis, &lotShares); err != nil {
		return fail("ACCOUNT_LOOKUP_FAILED", err.Error())
	}
	if lotShares > 0 {
		avgCost = costBasis / lotShares
	}
	var activeSymbols int64
	if err := r.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.market_symbols WHERE market_id=$1 AND status='active'`,
		uuidParam(marketID)).Scan(&activeSymbols); err != nil {
		return fail("MARKET_DATA_FAILED", err.Error())
	}
	if activeSymbols <= 0 {
		return fail("MARKET_DATA_FAILED", "market has no active symbols")
	}
	// Call the decision service.
	decisionReq := StrategyDecisionRequest{
		StrategyID: b.StrategyID, StrategyVersion: b.StrategyVersion, BacktestRunID: b.BacktestRunID,
		StrategyName: b.VersionName, Source: b.VersionCode, Symbol: symbol, DecisionDate: tradeDate,
		AnchorDate: anchorDate, AnchorPrevCloseCents: anchorPrevClose, Params: params,
		MarketBars: marketBars,
		Account: StrategyAccountSnapshot{
			CashAvailableCents: cashAvail, EquityCents: equity,
			PositionShares: posShares, AvgCostCents: avgCost,
		},
		LookbackBars: r.LookbackBars,
	}
	resp, err := r.Client.Decide(ctx, decisionReq)
	if err != nil {
		return fail("STRATEGY_DECISION_FAILED", err.Error())
	}
	if !resp.OK {
		code := "STRATEGY_FAILED"
		msg := "strategy decision failed"
		if resp.Error != nil {
			if resp.Error.Code != "" {
				code = resp.Error.Code
			}
			msg = resp.Error.Message
			if resp.Error.Line > 0 {
				msg = fmt.Sprintf("line %d: %s", resp.Error.Line, msg)
			}
		}
		return fail(code, msg)
	}
	out.SignalCount = len(resp.Signals)
	compactDate := strings.ReplaceAll(tradeDate, "-", "")
	for idx, sig := range resp.Signals {
		rec := StrategySignalRecord{Index: idx, Side: sig.Side, Reason: sig.Reason, EventID: sig.EventID}
		side := domain.Side(sig.Side)
		if !side.Valid() {
			rec.Status = "skipped"
			rec.SkipReason = "invalid_side"
			out.Signals = append(out.Signals, rec)
			continue
		}
		var qty int64
		var price int64
		if side == domain.SideBuy {
			if posShares != 0 {
				rec.Status = "skipped"
				rec.SkipReason = "position_not_flat"
				out.Signals = append(out.Signals, rec)
				continue
			}
			budget := equity / activeSymbols
			if cashAvail < budget {
				budget = cashAvail
			}
			price = limitUp
			qty = strategyBuyQty(budget, cashAvail, price)
			if qty < domain.LotSize {
				rec.Status = "skipped"
				rec.SkipReason = "insufficient_budget"
				out.Signals = append(out.Signals, rec)
				continue
			}
		} else {
			if availShares < domain.LotSize {
				rec.Status = "skipped"
				rec.SkipReason = "no_sellable_shares"
				out.Signals = append(out.Signals, rec)
				continue
			}
			qty = availShares / domain.LotSize * domain.LotSize
			price = limitDown
		}
		clientOrderID := fmt.Sprintf("strat:%s:%s:%d", shortAIID(b.BindingID), compactDate, idx)
		rec.Qty, rec.PriceCents, rec.ClientOrderID = qty, price, clientOrderID
		order, err := r.Svc.SubmitOrder(ctx, SubmitOrderRequest{
			MarketID: marketID, AccountID: b.AccountID, ClientOrderID: clientOrderID,
			Symbol: symbol, Side: side, OrderType: domain.OrderTypeLimit, TIF: domain.TIFIOC,
			PriceCents: price, Qty: qty, Origin: "strategy",
			StrategyID: b.StrategyID, StrategyVersion: b.StrategyVersion, BacktestRunID: b.BacktestRunID,
		})
		if err != nil {
			rec.Status = "error"
			rec.Error = err.Error()
			out.OrderErrors = append(out.OrderErrors, fmt.Sprintf("signal %d: %v", idx, err))
			out.Signals = append(out.Signals, rec)
			continue
		}
		rec.OrderID = order.ID
		out.OrderIDs = append(out.OrderIDs, order.ID)
		if order.Status == domain.StatusRejected {
			rec.Status = "rejected"
			rec.RejectCode = string(order.RejectCode)
			rec.RejectReason = order.RejectReason
			out.RejectedCount++
		} else {
			rec.Status = "placed"
			out.OrderCount++
		}
		out.Signals = append(out.Signals, rec)
	}
	return out, nil
}

func strategyBuyQty(budgetCash, availableCash, priceCents int64) int64 {
	if budgetCash <= 0 || availableCash <= 0 || priceCents <= 0 {
		return 0
	}
	unit := priceCents * domain.LotSize
	if unit <= 0 {
		return 0
	}
	qty := budgetCash / unit * domain.LotSize
	for qty >= domain.LotSize {
		reserve, err := domain.BuyReserveCents(qty, priceCents)
		if err == nil && reserve <= availableCash {
			return qty
		}
		qty -= domain.LotSize
	}
	return 0
}

func (r *StrategyRunner) markRunDone(ctx context.Context, runID string, out strategyRunOutcome) error {
	orderIDsJSON := out.OrderIDs
	if orderIDsJSON == nil {
		orderIDsJSON = []string{}
	}
	signalsJSON := out.Signals
	if signalsJSON == nil {
		signalsJSON = []StrategySignalRecord{}
	}
	errMsg := ""
	if len(out.OrderErrors) > 0 {
		errMsg = strings.Join(out.OrderErrors, "; ")
		if len(errMsg) > 1000 {
			errMsg = errMsg[:1000]
		}
	}
	_, err := r.Pool.Exec(ctx, `
		UPDATE market.strategy_runs
		SET status='done', symbol=$2, signal_count=$3, order_count=$4, rejected_count=$5,
		    signals=$6, order_ids=$7, error_message=$8, finished_at=now()
		WHERE id=$1`,
		uuidParam(runID), out.Symbol, out.SignalCount, out.OrderCount, out.RejectedCount,
		mustJSON(signalsJSON), mustJSON(orderIDsJSON), errMsg)
	return err
}

func (r *StrategyRunner) markRunFailed(ctx context.Context, runID, symbol string, failure *strategyFailure) error {
	msg := failure.Message
	if len(msg) > 1000 {
		msg = msg[:1000]
	}
	_, err := r.Pool.Exec(ctx, `
		UPDATE market.strategy_runs
		SET status='failed', symbol=$2, error_code=$3, error_message=$4, finished_at=now()
		WHERE id=$1`, uuidParam(runID), symbol, failure.Code, msg)
	return err
}

// MarketsWithPendingStrategy lists markets with active strategy bindings in a
// tradable phase.
func (r *StrategyRunner) MarketsWithPendingStrategy(ctx context.Context) ([]string, error) {
	rows, err := r.Pool.Query(ctx, `
		SELECT DISTINCT m.id::text FROM market.markets m
		JOIN market.strategy_bindings b ON b.market_id=m.id AND b.status='active'
		WHERE m.status IN ('preopen','trading') AND m.phase IN ('opening_auction','continuous')
		ORDER BY m.id::text`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
