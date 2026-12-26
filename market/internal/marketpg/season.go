package marketpg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"quantsage/market/internal/domain"
	"quantsage/market/internal/engine"
)

var (
	// ErrMarketState marks an illegal market / season lifecycle transition.
	ErrMarketState = errors.New("market state conflict")
	// ErrClosePending marks a daily close that still has queued engine commands
	// or settlement tasks (retry after the workers drain).
	ErrClosePending = errors.New("close pending")
	// ErrAccountNotJoined marks a trading request from a user without a season account.
	ErrAccountNotJoined = errors.New("account not joined")
	// ErrStrategyBindingConflict marks a second active strategy binding or a
	// conflicting idempotent rebind.
	ErrStrategyBindingConflict = errors.New("strategy binding conflict")
)

// SeasonSymbolRequest is one symbol in an admin create-season request.
type SeasonSymbolRequest struct {
	Symbol         string
	DisplayName    string
	ShardID        int
	IsST           bool
	PrevCloseCents int64
	IssuedShares   int64
	FloatShares    int64
}

// CreateSeasonRequest creates a draft market / season with its trading days
// and symbol configuration.
type CreateSeasonRequest struct {
	ID                  string
	Name                string
	SeasonNo            int
	SeasonLabel         string
	StartDate           string
	EndDate             string
	TradingDays         []string
	InitialCapitalCents int64
	Rules               map[string]any
	Symbols             []SeasonSymbolRequest
	ActorUserID         int64
	RequestID           string
}

// MarketStateView is the lifecycle state returned by admin market operations.
type MarketStateView struct {
	MarketID  string  `json:"market_id"`
	Status    string  `json:"status"`
	Phase     string  `json:"phase"`
	PhaseSeq  int64   `json:"phase_seq"`
	TradeDate string  `json:"trade_date"`
	OpenedAt  *string `json:"opened_at"`
	Freezing  *string `json:"freezing_at"`
	Replayed  bool    `json:"replayed"`
}

// CloseDayResult summarizes a daily close / season freeze step.
type CloseDayResult struct {
	MarketID               string           `json:"market_id"`
	TradeDate              string           `json:"trade_date"`
	Status                 string           `json:"status"`
	Phase                  string           `json:"phase"`
	PhaseSeq               int64            `json:"phase_seq"`
	IsLastDay              bool             `json:"is_last_day"`
	Replayed               bool             `json:"replayed"`
	FreezingAt             *string          `json:"freezing_at"`
	EquityRows             int              `json:"equity_rows"`
	Reconciliation         *ReconcileResult `json:"reconciliation,omitempty"`
	SurveillanceAlertCount int              `json:"surveillance_alert_count"`
}

// DrainFunc runs pending engine commands and settlement tasks for a market.
type DrainFunc func(ctx context.Context, marketID string) error

func formatTS(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func tsPtr(v pgtype.Timestamptz) *string {
	if !v.Valid {
		return nil
	}
	s := formatTS(v.Time)
	return &s
}

func defaultSeasonRules(initialCapital int64) map[string]any {
	return map[string]any{
		"human_initial_capital_cents": initialCapital,
		"fees_version":                "v5.3",
		"commission_rate":             "25/100000",
		"commission_min_cents":        500,
		"stamp_tax_rate":              "5/10000",
		"lot_size":                    domain.LotSize,
		"t_plus_one":                  true,
		"season": map[string]any{
			"weeks": 8,
		},
		"normalized_return": map[string]any{
			"formula":                      "(prod(1 + r_t)) ^ (season_days / active_days) - 1",
			"min_active_days":              domain.MinActiveDays,
			"min_active_ratio_numerator":   domain.MinActiveRatioNumerator,
			"min_active_ratio_denominator": domain.MinActiveRatioDenominator,
			"ratio_is_strict_less_than":    true,
		},
		"leaderboard": map[string]any{
			"default_metric":          "normalized_return",
			"display_absolute_return": true,
			"display_risk_metrics":    true,
			"insufficient_separate":   true,
		},
		"strategy_decision_time": "pre_open",
		"strategy_validation": map[string]any{
			"requires_backtest_run":           true,
			"match_strategy_id_and_version":   true,
			"report_required_keys":            []string{"metrics", "equity_curve"},
			"task_id_present_requires_status": "done",
			"legacy_without_task_id":          "accept_if_report_valid_and_version_matches",
		},
		"self_trade_policy": "cancel_passive",
		"universe": map[string]any{
			"symbol_format":                       "6-digit numeric",
			"limit_pct_must_be_known":             true,
			"prev_close_required":                 true,
			"unknown_board_or_missing_prev_close": "symbol_disabled_reject_REJECT_SYMBOL_DISABLED",
		},
		"llm_allowed_for_ai": false,
	}
}

// loadCalendarSessions locates and parses the frozen trading calendar JSON.
func loadCalendarSessions() ([]string, error) {
	candidates := []string{}
	if p := os.Getenv("MARKET_CALENDAR_PATH"); p != "" {
		candidates = append(candidates, p)
	}
	candidates = append(candidates,
		"../backend/app/data/trading_calendar.json",
		"backend/app/data/trading_calendar.json",
		"../../backend/app/data/trading_calendar.json",
		"../../../backend/app/data/trading_calendar.json",
	)
	for _, p := range candidates {
		abs, err := filepath.Abs(p)
		if err != nil {
			continue
		}
		raw, err := os.ReadFile(abs)
		if err != nil {
			continue
		}
		var payload struct {
			Sessions []string `json:"sessions"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			return nil, fmt.Errorf("parse trading calendar %s: %w", abs, err)
		}
		if len(payload.Sessions) == 0 {
			return nil, fmt.Errorf("trading calendar %s has no sessions", abs)
		}
		sort.Strings(payload.Sessions)
		return payload.Sessions, nil
	}
	return nil, fmt.Errorf("%w: trading_days not supplied and trading calendar not found (set MARKET_CALENDAR_PATH)", ErrInvalidRequest)
}

func resolveTradingDays(start, end string, supplied []string) ([]string, error) {
	var days []string
	if len(supplied) > 0 {
		seen := make(map[string]bool, len(supplied))
		for _, d := range supplied {
			t, err := parseDate(d)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
			}
			ds := dateText(t)
			if ds < start || ds > end {
				return nil, fmt.Errorf("%w: trading day %s outside [%s,%s]", ErrInvalidRequest, ds, start, end)
			}
			if seen[ds] {
				return nil, fmt.Errorf("%w: duplicate trading day %s", ErrInvalidRequest, ds)
			}
			seen[ds] = true
			days = append(days, ds)
		}
		sort.Strings(days)
	} else {
		all, err := loadCalendarSessions()
		if err != nil {
			return nil, err
		}
		for _, d := range all {
			if d >= start && d <= end {
				days = append(days, d)
			}
		}
	}
	if len(days) == 0 {
		return nil, fmt.Errorf("%w: no trading days in [%s,%s]", ErrInvalidRequest, start, end)
	}
	if days[0] != start || days[len(days)-1] != end {
		return nil, fmt.Errorf("%w: start_date/end_date must be trading days covering the season", ErrInvalidRequest)
	}
	return days, nil
}

// CreateSeason creates a draft market with trading days, symbols and audit.
func (s *Service) CreateSeason(ctx context.Context, req CreateSeasonRequest) (MarketSummary, error) {
	if strings.TrimSpace(req.Name) == "" {
		return MarketSummary{}, fmt.Errorf("%w: name is required", ErrInvalidRequest)
	}
	id := req.ID
	if id == "" {
		id = NewUUID()
	}
	if _, err := UUIDString(id); err != nil {
		return MarketSummary{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if req.SeasonNo <= 0 {
		req.SeasonNo = 1
	}
	start, err := parseDate(req.StartDate)
	if err != nil {
		return MarketSummary{}, fmt.Errorf("%w: start_date %v", ErrInvalidRequest, err)
	}
	end, err := parseDate(req.EndDate)
	if err != nil {
		return MarketSummary{}, fmt.Errorf("%w: end_date %v", ErrInvalidRequest, err)
	}
	if end.Before(start) {
		return MarketSummary{}, fmt.Errorf("%w: end_date before start_date", ErrInvalidRequest)
	}
	if end.Sub(start) > 56*24*time.Hour {
		return MarketSummary{}, fmt.Errorf("%w: season span exceeds 8 weeks", ErrInvalidRequest)
	}
	capital := req.InitialCapitalCents
	if capital == 0 {
		capital = domain.HumanInitialCapitalCents
	}
	if capital != domain.HumanInitialCapitalCents {
		return MarketSummary{}, fmt.Errorf("%w: human initial capital must be %d cents", ErrInvalidRequest, domain.HumanInitialCapitalCents)
	}
	days, err := resolveTradingDays(dateText(start), dateText(end), req.TradingDays)
	if err != nil {
		return MarketSummary{}, err
	}
	if len(req.Symbols) == 0 {
		return MarketSummary{}, fmt.Errorf("%w: at least one symbol is required", ErrInvalidRequest)
	}
	type symbolRow struct {
		req       SeasonSymbolRequest
		boardPct  float64
		limitUp   int64
		limitDown int64
	}
	seenSymbols := make(map[string]bool, len(req.Symbols))
	rows := make([]symbolRow, 0, len(req.Symbols))
	for _, sr := range req.Symbols {
		if seenSymbols[sr.Symbol] {
			return MarketSummary{}, fmt.Errorf("%w: duplicate symbol %s", ErrInvalidRequest, sr.Symbol)
		}
		seenSymbols[sr.Symbol] = true
		if err := domain.ValidateSymbol(sr.Symbol, sr.IsST, sr.PrevCloseCents); err != nil {
			return MarketSummary{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
		}
		if sr.IssuedShares <= 0 || sr.FloatShares <= 0 || sr.FloatShares > sr.IssuedShares {
			return MarketSummary{}, fmt.Errorf("%w: symbol %s requires positive issued_shares/float_shares (float <= issued)", ErrInvalidRequest, sr.Symbol)
		}
		if sr.ShardID < 0 {
			return MarketSummary{}, fmt.Errorf("%w: symbol %s shard_id must be non-negative", ErrInvalidRequest, sr.Symbol)
		}
		band, err := domain.LimitBandFor(sr.Symbol, sr.IsST, sr.PrevCloseCents)
		if err != nil {
			return MarketSummary{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
		}
		bps, _ := domain.LimitPctBps(sr.Symbol, sr.IsST)
		rows = append(rows, symbolRow{req: sr, boardPct: float64(bps) / 100, limitUp: band.UpCents, limitDown: band.DownCents})
	}
	rules := defaultSeasonRules(capital)
	for k, v := range req.Rules {
		rules[k] = v
	}
	if req.SeasonLabel == "" {
		req.SeasonLabel = fmt.Sprintf("S%d", req.SeasonNo)
	}
	finalDays := days
	tradeDate := finalDays[0]
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return MarketSummary{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		INSERT INTO market.markets (id, name, season_no, status, start_date, end_date, trade_date, phase, rules, season_label)
		VALUES ($1, $2, $3, 'draft', $4, $5, $6, 'pre_open', $7, $8)`,
		uuidParam(id), req.Name, req.SeasonNo,
		pgtype.Date{Time: start, Valid: true}, pgtype.Date{Time: end, Valid: true},
		pgtype.Date{Time: mustParseDate(tradeDate), Valid: true}, mustJSON(rules), req.SeasonLabel); err != nil {
		return MarketSummary{}, err
	}
	for _, d := range finalDays {
		if _, err := tx.Exec(ctx, `
			INSERT INTO market.trading_days (market_id, trade_date, status)
			VALUES ($1, $2, 'scheduled')`,
			uuidParam(id), pgtype.Date{Time: mustParseDate(d), Valid: true}); err != nil {
			return MarketSummary{}, err
		}
	}
	for _, r := range rows {
		sr := r.req
		display := sr.DisplayName
		if display == "" {
			display = sr.Symbol
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO market.market_symbols (market_id, symbol, display_name, shard_id, status, board_limit_pct,
				is_st, prev_close, issued_shares, float_shares)
			VALUES ($1, $2, $3, $4, 'active', $5, $6, $7, $8, $9)`,
			uuidParam(id), sr.Symbol, display, sr.ShardID, r.boardPct,
			sr.IsST, sr.PrevCloseCents, sr.IssuedShares, sr.FloatShares); err != nil {
			return MarketSummary{}, err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO market.symbol_days (market_id, symbol, trade_date, prev_close, limit_up, limit_down, status)
			VALUES ($1, $2, $3, $4, $5, $6, 'active')`,
			uuidParam(id), sr.Symbol, pgtype.Date{Time: mustParseDate(tradeDate), Valid: true},
			sr.PrevCloseCents, r.limitUp, r.limitDown); err != nil {
			return MarketSummary{}, err
		}
	}
	actor := req.ActorUserID
	if err := insertAudit(ctx, tx, id, &actor, "MARKET_CREATED", "market", id, req.RequestID, "", map[string]any{
		"name": req.Name, "season_no": req.SeasonNo, "start_date": dateText(start), "end_date": dateText(end),
		"trading_days": len(finalDays), "symbols": len(rows), "initial_capital_cents": capital,
	}); err != nil {
		return MarketSummary{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return MarketSummary{}, err
	}
	detail, err := s.GetMarket(ctx, id)
	if err != nil {
		return MarketSummary{}, err
	}
	return detail.MarketSummary, nil
}

func mustParseDate(s string) time.Time {
	t, err := parseDate(s)
	if err != nil {
		panic("invalid date: " + s)
	}
	return t
}

func (s *Service) loadMarketStateTx(ctx context.Context, q rowQuerier, marketID string) (MarketStateView, error) {
	var v MarketStateView
	var opened, freezing pgtype.Timestamptz
	if err := q.QueryRow(ctx, `
		SELECT id::text, status, phase, phase_seq, trade_date::text, opened_at, freezing_at
		FROM market.markets WHERE id=$1`, uuidParam(marketID)).Scan(
		&v.MarketID, &v.Status, &v.Phase, &v.PhaseSeq, &v.TradeDate, &opened, &freezing); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return MarketStateView{}, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return MarketStateView{}, err
	}
	v.OpenedAt = tsPtr(opened)
	v.Freezing = tsPtr(freezing)
	return v, nil
}

func enqueuePhaseTx(ctx context.Context, tx pgx.Tx, s *Service, marketID string, phase engine.Phase) (int, error) {
	shards, err := s.marketShardsTx(ctx, tx, marketID)
	if err != nil {
		return 0, err
	}
	for _, shard := range shards {
		if err := enqueueEngineCommandTx(ctx, tx, marketID, shard, engine.Command{
			Type: engine.CommandSessionPhase, Phase: phase,
		}); err != nil {
			return 0, err
		}
	}
	return len(shards), nil
}

// OpenMarket moves a draft / preopen market into preopen or trading and
// enqueues SESSION_PHASE for every shard.
func (s *Service) OpenMarket(ctx context.Context, marketID, phase string, actorUserID int64, requestID string) (MarketStateView, error) {
	if _, err := UUIDString(marketID); err != nil {
		return MarketStateView{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if phase == "" {
		phase = string(engine.PhaseContinuous)
	}
	switch phase {
	case string(engine.PhasePreOpen):
	case string(engine.PhaseOpeningAuction), string(engine.PhaseContinuous):
	default:
		return MarketStateView{}, fmt.Errorf("%w: phase %q is not an open phase", ErrInvalidRequest, phase)
	}
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return MarketStateView{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var status, currentPhase, tradeDate string
	if err := tx.QueryRow(ctx, `
		SELECT status, phase, trade_date::text FROM market.markets WHERE id=$1 FOR UPDATE`,
		uuidParam(marketID)).Scan(&status, &currentPhase, &tradeDate); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return MarketStateView{}, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return MarketStateView{}, err
	}
	if status == "trading" || (status == "preopen" && phase == currentPhase) {
		_ = tx.Rollback(ctx)
		v, err := s.loadMarketStateTx(ctx, s.Pool, marketID)
		if err != nil {
			return MarketStateView{}, err
		}
		v.Replayed = true
		return v, nil
	}
	if status != "draft" && status != "preopen" {
		return MarketStateView{}, fmt.Errorf("%w: market status %s cannot open", ErrMarketState, status)
	}
	var symbolCount, badSymbols int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*),
		       COUNT(*) FILTER (WHERE issued_shares IS NULL OR issued_shares <= 0
		                          OR float_shares IS NULL OR float_shares <= 0
		                          OR prev_close IS NULL OR prev_close <= 0)
		FROM market.market_symbols WHERE market_id=$1`, uuidParam(marketID)).Scan(&symbolCount, &badSymbols); err != nil {
		return MarketStateView{}, err
	}
	if symbolCount == 0 || badSymbols > 0 {
		return MarketStateView{}, fmt.Errorf("%w: market symbols / issuance not configured (symbols=%d bad=%d)", ErrMarketState, symbolCount, badSymbols)
	}
	var dayCount int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.symbol_days
		WHERE market_id=$1 AND trade_date=$2`, uuidParam(marketID), pgDateParam(tradeDate)).Scan(&dayCount); err != nil {
		return MarketStateView{}, err
	}
	if dayCount != symbolCount {
		return MarketStateView{}, fmt.Errorf("%w: symbol day bands missing for %s", ErrMarketState, tradeDate)
	}
	newStatus := "trading"
	if phase == string(engine.PhasePreOpen) {
		newStatus = "preopen"
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.markets
		SET status=$2, phase=$3, phase_seq=phase_seq+1,
		    opened_at=COALESCE(opened_at, now()), phase_started_at=now(), updated_at=now()
		WHERE id=$1`, uuidParam(marketID), newStatus, phase); err != nil {
		return MarketStateView{}, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.trading_days
		SET status='open', opened_at=COALESCE(opened_at, now()), phase=$3
		WHERE market_id=$1 AND trade_date=$2`, uuidParam(marketID), pgDateParam(tradeDate), phase); err != nil {
		return MarketStateView{}, err
	}
	aiRes, err := s.applyAIPopulationAtBoundaryTx(ctx, tx, marketID, tradeDate, actorUserID, requestID)
	if err != nil {
		return MarketStateView{}, err
	}
	shards, err := enqueuePhaseTx(ctx, tx, s, marketID, engine.Phase(phase))
	if err != nil {
		return MarketStateView{}, err
	}
	actor := actorUserID
	if err := insertAudit(ctx, tx, marketID, &actor, "MARKET_OPENED", "market", marketID, requestID, "", map[string]any{
		"status": newStatus, "phase": phase, "trade_date": tradeDate, "shards": shards,
		"ai_created": aiRes.Created, "ai_retired": aiRes.Retired,
	}); err != nil {
		return MarketStateView{}, err
	}
	if err := emitOutboxTx(ctx, tx, marketID, OutboxTopicMarket, "", ""); err != nil {
		return MarketStateView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return MarketStateView{}, err
	}
	return s.loadMarketStateTx(ctx, s.Pool, marketID)
}

func validManualPhaseTransition(from, to string) bool {
	if from == to {
		return true
	}
	switch from {
	case string(engine.PhasePreOpen):
		return to == string(engine.PhaseOpeningAuction) || to == string(engine.PhaseContinuous)
	case string(engine.PhaseOpeningAuction):
		return to == string(engine.PhaseContinuous) || to == string(engine.PhaseLunchBreak) || to == string(engine.PhaseClosingAuction)
	case string(engine.PhaseContinuous):
		return to == string(engine.PhaseLunchBreak) || to == string(engine.PhaseClosingAuction)
	case string(engine.PhaseLunchBreak):
		return to == string(engine.PhaseContinuous) || to == string(engine.PhaseClosingAuction)
	default:
		return false
	}
}

// SetMarketPhase is the S1d manual phase switch (opening auction / continuous /
// lunch break / closing auction) with audit and per-shard SESSION_PHASE.
func (s *Service) SetMarketPhase(ctx context.Context, marketID, phase string, actorUserID int64, requestID string) (MarketStateView, error) {
	if _, err := UUIDString(marketID); err != nil {
		return MarketStateView{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	switch phase {
	case string(engine.PhaseOpeningAuction), string(engine.PhaseContinuous),
		string(engine.PhaseLunchBreak), string(engine.PhaseClosingAuction):
	default:
		return MarketStateView{}, fmt.Errorf("%w: phase %q cannot be set manually (use /close for closed)", ErrInvalidRequest, phase)
	}
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return MarketStateView{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var status, current, tradeDate string
	if err := tx.QueryRow(ctx, `
		SELECT status, phase, trade_date::text FROM market.markets WHERE id=$1 FOR UPDATE`,
		uuidParam(marketID)).Scan(&status, &current, &tradeDate); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return MarketStateView{}, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return MarketStateView{}, err
	}
	if status != "preopen" && status != "trading" {
		return MarketStateView{}, fmt.Errorf("%w: market status %s cannot change phase", ErrMarketState, status)
	}
	if current == phase {
		_ = tx.Rollback(ctx)
		v, err := s.loadMarketStateTx(ctx, s.Pool, marketID)
		if err != nil {
			return MarketStateView{}, err
		}
		v.Replayed = true
		return v, nil
	}
	if !validManualPhaseTransition(current, phase) {
		return MarketStateView{}, fmt.Errorf("%w: phase transition %s -> %s is not allowed", ErrMarketState, current, phase)
	}
	newStatus := status
	if status == "preopen" {
		newStatus = "trading"
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.markets SET phase=$2, status=$3, phase_seq=phase_seq+1,
		    phase_started_at=now(), updated_at=now()
		WHERE id=$1`, uuidParam(marketID), phase, newStatus); err != nil {
		return MarketStateView{}, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.trading_days SET phase=$3 WHERE market_id=$1 AND trade_date=$2`,
		uuidParam(marketID), pgDateParam(tradeDate), phase); err != nil {
		return MarketStateView{}, err
	}
	if _, err := enqueuePhaseTx(ctx, tx, s, marketID, engine.Phase(phase)); err != nil {
		return MarketStateView{}, err
	}
	actor := actorUserID
	if err := insertAudit(ctx, tx, marketID, &actor, "MARKET_PHASE_CHANGED", "market", marketID, requestID, "", map[string]any{
		"from": current, "to": phase, "trade_date": tradeDate,
	}); err != nil {
		return MarketStateView{}, err
	}
	if err := emitOutboxTx(ctx, tx, marketID, OutboxTopicMarket, "", ""); err != nil {
		return MarketStateView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return MarketStateView{}, err
	}
	return s.loadMarketStateTx(ctx, s.Pool, marketID)
}

// PauseMarket pauses new orders by moving the session to lunch_break while
// preserving resting orders and recording the previous phase for resume.
func (s *Service) PauseMarket(ctx context.Context, marketID string, actorUserID int64, requestID string) (MarketStateView, error) {
	return s.togglePause(ctx, marketID, actorUserID, requestID, true)
}

// ResumeMarket restores the phase captured by the most recent PauseMarket.
func (s *Service) ResumeMarket(ctx context.Context, marketID string, actorUserID int64, requestID string) (MarketStateView, error) {
	return s.togglePause(ctx, marketID, actorUserID, requestID, false)
}

func (s *Service) togglePause(ctx context.Context, marketID string, actorUserID int64, requestID string, pause bool) (MarketStateView, error) {
	if _, err := UUIDString(marketID); err != nil {
		return MarketStateView{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return MarketStateView{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var status, current, tradeDate string
	if err := tx.QueryRow(ctx, `
		SELECT status, phase, trade_date::text FROM market.markets WHERE id=$1 FOR UPDATE`,
		uuidParam(marketID)).Scan(&status, &current, &tradeDate); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return MarketStateView{}, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return MarketStateView{}, err
	}
	if status != "trading" && status != "preopen" {
		return MarketStateView{}, fmt.Errorf("%w: market status %s cannot pause/resume", ErrMarketState, status)
	}
	var target, action string
	payload := map[string]any{}
	if pause {
		switch current {
		case string(engine.PhaseOpeningAuction), string(engine.PhaseContinuous):
		case string(engine.PhaseLunchBreak):
			_ = tx.Rollback(ctx)
			v, err := s.loadMarketStateTx(ctx, s.Pool, marketID)
			if err != nil {
				return MarketStateView{}, err
			}
			v.Replayed = true
			return v, nil
		default:
			return MarketStateView{}, fmt.Errorf("%w: phase %s cannot pause", ErrMarketState, current)
		}
		target = string(engine.PhaseLunchBreak)
		action = "MARKET_PAUSED"
		payload["previous_phase"] = current
	} else {
		if current != string(engine.PhaseLunchBreak) {
			_ = tx.Rollback(ctx)
			v, err := s.loadMarketStateTx(ctx, s.Pool, marketID)
			if err != nil {
				return MarketStateView{}, err
			}
			v.Replayed = true
			return v, nil
		}
		target = string(engine.PhaseContinuous)
		var prev *string
		if err := tx.QueryRow(ctx, `
			SELECT payload->>'previous_phase' FROM market.admin_audit
			WHERE market_id=$1 AND action='MARKET_PAUSED'
			ORDER BY created_at DESC, id DESC LIMIT 1`, uuidParam(marketID)).Scan(&prev); err == nil && prev != nil {
			switch *prev {
			case string(engine.PhaseOpeningAuction), string(engine.PhaseContinuous), string(engine.PhaseClosingAuction):
				target = *prev
			}
		}
		action = "MARKET_RESUMED"
		payload["phase"] = target
		payload["previous_phase"] = current
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.markets SET phase=$2, phase_seq=phase_seq+1,
		    phase_started_at=now(), updated_at=now() WHERE id=$1`,
		uuidParam(marketID), target); err != nil {
		return MarketStateView{}, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.trading_days SET phase=$3 WHERE market_id=$1 AND trade_date=$2`,
		uuidParam(marketID), pgDateParam(tradeDate), target); err != nil {
		return MarketStateView{}, err
	}
	if _, err := enqueuePhaseTx(ctx, tx, s, marketID, engine.Phase(target)); err != nil {
		return MarketStateView{}, err
	}
	actor := actorUserID
	if err := insertAudit(ctx, tx, marketID, &actor, action, "market", marketID, requestID, "", payload); err != nil {
		return MarketStateView{}, err
	}
	if err := emitOutboxTx(ctx, tx, marketID, OutboxTopicMarket, "", ""); err != nil {
		return MarketStateView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return MarketStateView{}, err
	}
	return s.loadMarketStateTx(ctx, s.Pool, marketID)
}

// RequestCloseDay marks the market closed and enqueues SESSION_PHASE(closed)
// plus EXPIRE_DAY for every shard. Engine / settler workers drain the queue and
// the controller (or CloseMarketDay in local mode) finalizes the day.
func (s *Service) RequestCloseDay(ctx context.Context, marketID string, actorUserID int64, requestID string) (CloseDayResult, error) {
	if _, err := UUIDString(marketID); err != nil {
		return CloseDayResult{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return CloseDayResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var status, phase, tradeDate, endDate string
	var phaseSeq int64
	var freezing pgtype.Timestamptz
	if err := tx.QueryRow(ctx, `
		SELECT status, phase, phase_seq, trade_date::text, end_date::text, freezing_at
		FROM market.markets WHERE id=$1 FOR UPDATE`, uuidParam(marketID)).Scan(
		&status, &phase, &phaseSeq, &tradeDate, &endDate, &freezing); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return CloseDayResult{}, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return CloseDayResult{}, err
	}
	if status == "draft" {
		return CloseDayResult{}, fmt.Errorf("%w: market has not opened", ErrMarketState)
	}
	var dayStatus string
	if err := tx.QueryRow(ctx, `
		SELECT status FROM market.trading_days WHERE market_id=$1 AND trade_date=$2 FOR UPDATE`,
		uuidParam(marketID), pgDateParam(tradeDate)).Scan(&dayStatus); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return CloseDayResult{}, fmt.Errorf("%w: trading day %s missing", ErrMarketState, tradeDate)
		}
		return CloseDayResult{}, err
	}
	var maxDate string
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(MAX(trade_date)::text, '') FROM market.trading_days WHERE market_id=$1`,
		uuidParam(marketID)).Scan(&maxDate); err != nil {
		return CloseDayResult{}, err
	}
	isLast := tradeDate >= endDate || (maxDate != "" && tradeDate >= maxDate)
	result := CloseDayResult{
		MarketID: marketID, TradeDate: tradeDate, Status: status, Phase: phase,
		PhaseSeq: phaseSeq, IsLastDay: isLast, FreezingAt: tsPtr(freezing),
	}
	if dayStatus == "closed" || dayStatus == "settled" || status == "settled" || status == "archived" {
		result.Replayed = true
		_ = tx.Rollback(ctx)
		// Attach the latest daily reconciliation run when available.
		if rec, err := s.latestReconciliationForDay(ctx, marketID, tradeDate); err == nil {
			result.Reconciliation = &rec
		}
		return result, nil
	}
	if phase != string(engine.PhaseClosed) {
		shards, err := s.marketShardsTx(ctx, tx, marketID)
		if err != nil {
			return CloseDayResult{}, err
		}
		for _, shard := range shards {
			if err := enqueueEngineCommandTx(ctx, tx, marketID, shard, engine.Command{
				Type: engine.CommandSessionPhase, Phase: engine.PhaseClosed,
			}); err != nil {
				return CloseDayResult{}, err
			}
			if err := enqueueEngineCommandTx(ctx, tx, marketID, shard, engine.Command{
				Type: engine.CommandExpireDay,
			}); err != nil {
				return CloseDayResult{}, err
			}
		}
		newStatus := status
		if isLast {
			newStatus = "closing_freezing"
		}
		if _, err := tx.Exec(ctx, `
			UPDATE market.markets
			SET phase='closed', phase_seq=phase_seq+1, status=$2,
			    freezing_at=CASE WHEN $3 THEN COALESCE(freezing_at, now()) ELSE freezing_at END,
			    phase_started_at=now(), updated_at=now()
			WHERE id=$1`, uuidParam(marketID), newStatus, isLast); err != nil {
			return CloseDayResult{}, err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE market.trading_days SET phase='closed' WHERE market_id=$1 AND trade_date=$2`,
			uuidParam(marketID), pgDateParam(tradeDate)); err != nil {
			return CloseDayResult{}, err
		}
		var actorPtr *int64
		if actorUserID != 0 {
			actorPtr = &actorUserID
		}
		if err := insertAudit(ctx, tx, marketID, actorPtr, "DAY_CLOSE_REQUESTED", "market", marketID, requestID, "", map[string]any{
			"trade_date": tradeDate, "is_last_day": isLast, "shards": len(shards), "status": newStatus,
		}); err != nil {
			return CloseDayResult{}, err
		}
	} else if isLast && status == "trading" {
		if _, err := tx.Exec(ctx, `
			UPDATE market.markets SET status='closing_freezing', freezing_at=COALESCE(freezing_at, now()), updated_at=now()
			WHERE id=$1`, uuidParam(marketID)); err != nil {
			return CloseDayResult{}, err
		}
	}
	if err := tx.QueryRow(ctx, `
		SELECT status, phase, phase_seq, freezing_at FROM market.markets WHERE id=$1`, uuidParam(marketID)).Scan(
		&result.Status, &result.Phase, &result.PhaseSeq, &freezing); err != nil {
		return CloseDayResult{}, err
	}
	result.FreezingAt = tsPtr(freezing)
	if err := emitOutboxTx(ctx, tx, marketID, OutboxTopicMarket, "", ""); err != nil {
		return CloseDayResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CloseDayResult{}, err
	}
	return result, nil
}

// CloseMarketDay performs the full single-process daily close: request the
// close, drain engine / settler when a drain function is supplied, then
// finalize with surveillance and reconciliation.
func (s *Service) CloseMarketDay(ctx context.Context, marketID string, actorUserID int64, requestID string, drain DrainFunc) (CloseDayResult, error) {
	result, err := s.RequestCloseDay(ctx, marketID, actorUserID, requestID)
	if err != nil {
		return result, err
	}
	if result.Replayed {
		return result, nil
	}
	if drain != nil {
		if err := drain(ctx, marketID); err != nil {
			return result, err
		}
	}
	return s.finalizeAndFinishDay(ctx, marketID, actorUserID, requestID, fmt.Sprintf("close:%d", actorUserID))
}

func (s *Service) latestReconciliationForDay(ctx context.Context, marketID, tradeDate string) (ReconcileResult, error) {
	var res ReconcileResult
	var status string
	var summary []byte
	var runID string
	err := s.Pool.QueryRow(ctx, `
		SELECT id::text, status, summary FROM market.reconciliation_runs
		WHERE market_id=$1 AND trade_date=$2 AND scope='daily'
		ORDER BY started_at DESC LIMIT 1`, uuidParam(marketID), pgDateParam(tradeDate)).Scan(&runID, &status, &summary)
	if err != nil {
		return res, err
	}
	res.RunID = runID
	res.Passed = status == "passed"
	res.Checks = map[string]int{}
	_ = json.Unmarshal(summary, &res)
	return res, nil
}

func (s *Service) finalizeDayClose(ctx context.Context, marketID string, actorUserID int64, requestID string) (CloseDayResult, error) {
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return CloseDayResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var status, phase, tradeDate, endDate string
	var phaseSeq int64
	var freezing pgtype.Timestamptz
	if err := tx.QueryRow(ctx, `
		SELECT status, phase, phase_seq, trade_date::text, end_date::text, freezing_at
		FROM market.markets WHERE id=$1 FOR UPDATE`, uuidParam(marketID)).Scan(
		&status, &phase, &phaseSeq, &tradeDate, &endDate, &freezing); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return CloseDayResult{}, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return CloseDayResult{}, err
	}
	if phase != string(engine.PhaseClosed) {
		return CloseDayResult{}, fmt.Errorf("%w: market phase %s is not closed", ErrClosePending, phase)
	}
	var dayStatus string
	if err := tx.QueryRow(ctx, `
		SELECT status FROM market.trading_days WHERE market_id=$1 AND trade_date=$2 FOR UPDATE`,
		uuidParam(marketID), pgDateParam(tradeDate)).Scan(&dayStatus); err != nil {
		return CloseDayResult{}, err
	}
	var maxDate string
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(MAX(trade_date)::text, '') FROM market.trading_days WHERE market_id=$1`,
		uuidParam(marketID)).Scan(&maxDate); err != nil {
		return CloseDayResult{}, err
	}
	isLast := tradeDate >= endDate || (maxDate != "" && tradeDate >= maxDate)
	result := CloseDayResult{
		MarketID: marketID, TradeDate: tradeDate, Status: status, Phase: phase,
		PhaseSeq: phaseSeq, IsLastDay: isLast, FreezingAt: tsPtr(freezing),
	}
	if dayStatus == "closed" || dayStatus == "settled" {
		result.Replayed = true
		_ = tx.Rollback(ctx)
		if rec, err := s.latestReconciliationForDay(ctx, marketID, tradeDate); err == nil {
			result.Reconciliation = &rec
		}
		return result, nil
	}
	var pendingCmd, pendingTask int64
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.engine_commands WHERE market_id=$1 AND status='pending'`,
		uuidParam(marketID)).Scan(&pendingCmd); err != nil {
		return CloseDayResult{}, err
	}
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.settlement_tasks WHERE market_id=$1 AND status='pending'`,
		uuidParam(marketID)).Scan(&pendingTask); err != nil {
		return CloseDayResult{}, err
	}
	if pendingCmd > 0 || pendingTask > 0 {
		return CloseDayResult{}, fmt.Errorf("%w: pending_commands=%d pending_tasks=%d", ErrClosePending, pendingCmd, pendingTask)
	}
	// Load trading days for season_days / active_days.
	type dayRow struct {
		date   string
		status string
	}
	dayRows, err := tx.Query(ctx, `
		SELECT trade_date::text, status FROM market.trading_days WHERE market_id=$1 ORDER BY trade_date`,
		uuidParam(marketID))
	if err != nil {
		return CloseDayResult{}, err
	}
	var days []dayRow
	for dayRows.Next() {
		var d dayRow
		if err := dayRows.Scan(&d.date, &d.status); err != nil {
			dayRows.Close()
			return CloseDayResult{}, err
		}
		days = append(days, d)
	}
	dayRows.Close()
	if err := dayRows.Err(); err != nil {
		return CloseDayResult{}, err
	}
	seasonDays := len(days)
	type accountRow struct {
		id      string
		initial int64
		entry   string
	}
	accRows, err := tx.Query(ctx, `
		SELECT id::text, initial_capital, entry_trade_date::text
		FROM market.accounts WHERE market_id=$1 ORDER BY id`, uuidParam(marketID))
	if err != nil {
		return CloseDayResult{}, err
	}
	var accounts []accountRow
	for accRows.Next() {
		var a accountRow
		if err := accRows.Scan(&a.id, &a.initial, &a.entry); err != nil {
			accRows.Close()
			return CloseDayResult{}, err
		}
		accounts = append(accounts, a)
	}
	accRows.Close()
	if err := accRows.Err(); err != nil {
		return CloseDayResult{}, err
	}
	cash := make(map[string][2]int64)
	rows, err := tx.Query(ctx, `
		SELECT la.account_id::text,
		       COALESCE(SUM(CASE WHEN b.bucket='available' THEN b.amount ELSE 0 END), 0)::bigint,
		       COALESCE(SUM(CASE WHEN b.bucket='frozen' THEN b.amount ELSE 0 END), 0)::bigint
		FROM market.ledger_accounts la
		JOIN market.balances b ON b.ledger_account_id = la.id
		WHERE la.market_id=$1 AND la.account_id IS NOT NULL AND la.asset_type='CNY'
		GROUP BY la.account_id`, uuidParam(marketID))
	if err != nil {
		return CloseDayResult{}, err
	}
	for rows.Next() {
		var id string
		var avail, frozen int64
		if err := rows.Scan(&id, &avail, &frozen); err != nil {
			rows.Close()
			return CloseDayResult{}, err
		}
		cash[id] = [2]int64{avail, frozen}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return CloseDayResult{}, err
	}
	mktValue := make(map[string]int64)
	rows, err = tx.Query(ctx, `
		SELECT p.account_id::text,
		       COALESCE(SUM(p.total_qty * COALESCE(sd.close, ms.last_price, sd.prev_close, ms.prev_close, 0)), 0)::bigint
		FROM market.positions p
		JOIN market.market_symbols ms ON ms.market_id=p.market_id AND ms.symbol=p.symbol
		LEFT JOIN market.symbol_days sd ON sd.market_id=p.market_id AND sd.symbol=p.symbol AND sd.trade_date=$2
		WHERE p.market_id=$1 GROUP BY p.account_id`, uuidParam(marketID), pgDateParam(tradeDate))
	if err != nil {
		return CloseDayResult{}, err
	}
	for rows.Next() {
		var id string
		var v int64
		if err := rows.Scan(&id, &v); err != nil {
			rows.Close()
			return CloseDayResult{}, err
		}
		mktValue[id] = v
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return CloseDayResult{}, err
	}
	type feesRow struct{ fees, turnover int64 }
	fees := make(map[string]feesRow)
	rows, err = tx.Query(ctx, `
		SELECT f.account_id::text,
		       COALESCE(SUM(f.commission + f.stamp_tax), 0)::bigint,
		       COALESCE(SUM(f.price * f.qty), 0)::bigint
		FROM market.order_fills f
		JOIN market.trades t ON t.id=f.trade_id
		WHERE t.market_id=$1 AND t.trade_date <= $2
		GROUP BY f.account_id`, uuidParam(marketID), pgDateParam(tradeDate))
	if err != nil {
		return CloseDayResult{}, err
	}
	for rows.Next() {
		var id string
		var f feesRow
		if err := rows.Scan(&id, &f.fees, &f.turnover); err != nil {
			rows.Close()
			return CloseDayResult{}, err
		}
		fees[id] = f
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return CloseDayResult{}, err
	}
	type winRow struct{ sells, wins int64 }
	winStats := make(map[string]winRow)
	rows, err = tx.Query(ctx, `
		SELECT sell_account_id::text, COUNT(*)::bigint,
		       COUNT(*) FILTER (WHERE sell_realized_pnl > 0)::bigint
		FROM market.trades
		WHERE market_id=$1 AND trade_date <= $2 AND settlement_status='settled'
		GROUP BY sell_account_id`, uuidParam(marketID), pgDateParam(tradeDate))
	if err != nil {
		return CloseDayResult{}, err
	}
	for rows.Next() {
		var id string
		var w winRow
		if err := rows.Scan(&id, &w.sells, &w.wins); err != nil {
			rows.Close()
			return CloseDayResult{}, err
		}
		winStats[id] = w
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return CloseDayResult{}, err
	}
	type peakRow struct{ peak, equity int64 }
	prior := make(map[string]peakRow)
	rows, err = tx.Query(ctx, `
		SELECT DISTINCT ON (account_id) account_id::text, COALESCE(peak_equity, equity), equity
		FROM market.account_equity_daily
		WHERE market_id=$1 AND trade_date < $2
		ORDER BY account_id, trade_date DESC`, uuidParam(marketID), pgDateParam(tradeDate))
	if err != nil {
		return CloseDayResult{}, err
	}
	for rows.Next() {
		var id string
		var p peakRow
		if err := rows.Scan(&id, &p.peak, &p.equity); err != nil {
			rows.Close()
			return CloseDayResult{}, err
		}
		prior[id] = p
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return CloseDayResult{}, err
	}
	equityHistory := make(map[string][]int64)
	rows, err = tx.Query(ctx, `
		SELECT account_id::text, equity FROM market.account_equity_daily
		WHERE market_id=$1 AND trade_date < $2
		ORDER BY account_id, trade_date`, uuidParam(marketID), pgDateParam(tradeDate))
	if err != nil {
		return CloseDayResult{}, err
	}
	for rows.Next() {
		var id string
		var eq int64
		if err := rows.Scan(&id, &eq); err != nil {
			rows.Close()
			return CloseDayResult{}, err
		}
		equityHistory[id] = append(equityHistory[id], eq)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return CloseDayResult{}, err
	}
	zero := "0.00000000"
	eqRows := 0
	for _, a := range accounts {
		c := cash[a.id]
		equity := c[0] + c[1] + mktValue[a.id]
		absReturn := zero
		if a.initial > 0 {
			absReturn, err = domain.AbsoluteReturnCents(a.initial, equity)
			if err != nil {
				return CloseDayResult{}, err
			}
		}
		activeDays := 0
		for _, d := range days {
			if d.date < a.entry || d.date > tradeDate {
				continue
			}
			if d.status == "closed" || d.status == "settled" || d.date == tradeDate {
				activeDays++
			}
		}
		var norm *string
		if activeDays > 0 && seasonDays > 0 {
			norm, err = domain.NormalizedReturn(activeDays, seasonDays, absReturn)
			if err != nil {
				return CloseDayResult{}, err
			}
		}
		sample := domain.SampleSufficient(activeDays, seasonDays)
		peak := equity
		if p, ok := prior[a.id]; ok && p.peak > peak {
			peak = p.peak
		}
		draw := zero
		if peak > 0 {
			r := big.NewRat(peak-equity, peak)
			draw = r.FloatString(8)
		}
		absNum, err := pgNumericFromString(absReturn)
		if err != nil {
			return CloseDayResult{}, err
		}
		normNum := pgtype.Numeric{}
		if norm != nil {
			normNum, err = pgNumericFromString(*norm)
			if err != nil {
				return CloseDayResult{}, err
			}
		}
		drawNum, err := pgNumericFromString(draw)
		if err != nil {
			return CloseDayResult{}, err
		}
		f := fees[a.id]
		var winRate *string
		w := winStats[a.id]
		if w.sells > 0 {
			s := strconv.FormatFloat(float64(w.wins)/float64(w.sells), 'f', 8, 64)
			winRate = &s
		}
		equities := append(append([]int64(nil), equityHistory[a.id]...), equity)
		sharpe := computeSharpe(equities)
		winNum := pgtype.Numeric{}
		if winRate != nil {
			winNum, err = pgNumericFromString(*winRate)
			if err != nil {
				return CloseDayResult{}, err
			}
		}
		sharpeNum := pgtype.Numeric{}
		if sharpe != nil {
			sharpeNum, err = pgNumericFromString(*sharpe)
			if err != nil {
				return CloseDayResult{}, err
			}
		}
		var peakArg any
		if peak > 0 || equity != 0 {
			peakArg = peak
		}
		var entryArg any = a.entry
		if a.entry == "" {
			entryArg = nil
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO market.account_equity_daily (
				account_id, trade_date, market_id, cash_available, cash_frozen, market_value, equity,
				net_deposits, entry_trade_date, active_days, absolute_return_pct, normalized_return_pct,
				sample_sufficient, peak_equity, drawdown_pct, fees_paid, turnover, sharpe, win_rate)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19)
			ON CONFLICT (account_id, trade_date) DO NOTHING`,
			uuidParam(a.id), pgDateParam(tradeDate), uuidParam(marketID), c[0], c[1], mktValue[a.id], equity,
			a.initial, entryArg, activeDays, absNum, normNum, sample, peakArg, drawNum, f.fees, f.turnover,
			sharpeNum, winNum)
		if err != nil {
			return CloseDayResult{}, err
		}
		eqRows += int(tag.RowsAffected())
	}
	newStatus := status
	if isLast {
		newStatus = "closed"
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.trading_days SET status='closed', closed_at=now(), phase='closed'
		WHERE market_id=$1 AND trade_date=$2`, uuidParam(marketID), pgDateParam(tradeDate)); err != nil {
		return CloseDayResult{}, err
	}
	if isLast {
		if _, err := tx.Exec(ctx, `
			UPDATE market.markets
			SET status='closed', phase='closed', freezing_at=COALESCE(freezing_at, now()), updated_at=now()
			WHERE id=$1`, uuidParam(marketID)); err != nil {
			return CloseDayResult{}, err
		}
	}
	var actorPtr *int64
	if actorUserID != 0 {
		actorPtr = &actorUserID
	}
	if err := insertAudit(ctx, tx, marketID, actorPtr, "MARKET_DAY_CLOSED", "market", marketID, requestID, "", map[string]any{
		"trade_date": tradeDate, "is_last_day": isLast, "accounts": len(accounts), "equity_rows": eqRows, "status": newStatus,
	}); err != nil {
		return CloseDayResult{}, err
	}
	if err := emitOutboxTx(ctx, tx, marketID, OutboxTopicMarket, "", ""); err != nil {
		return CloseDayResult{}, err
	}
	if err := tx.QueryRow(ctx, `
		SELECT status, phase, phase_seq, freezing_at FROM market.markets WHERE id=$1`, uuidParam(marketID)).Scan(
		&result.Status, &result.Phase, &result.PhaseSeq, &freezing); err != nil {
		return CloseDayResult{}, err
	}
	result.FreezingAt = tsPtr(freezing)
	result.EquityRows = eqRows
	result.TradeDate = tradeDate
	if err := tx.Commit(ctx); err != nil {
		return CloseDayResult{}, err
	}
	return result, nil
}

func (s *Service) finalizeAndFinishDay(ctx context.Context, marketID string, actorUserID int64, requestID, triggeredBy string) (CloseDayResult, error) {
	final, err := s.finalizeDayClose(ctx, marketID, actorUserID, requestID)
	if err != nil {
		return final, err
	}
	if final.Replayed {
		return final, nil
	}
	var alerts int
	if report, err := NewSurveillance(s.Pool).Run(ctx, marketID, final.TradeDate, nil); err != nil {
		return final, err
	} else {
		alerts = report.AlertCount
	}
	rec, err := NewReconciler(s.Pool).Run(ctx, marketID, final.TradeDate, "daily", triggeredBy)
	if err != nil {
		return final, err
	}
	final.Reconciliation = &rec
	final.SurveillanceAlertCount = alerts
	return final, nil
}

// MarketsAwaitingFinalize lists markets whose close was requested, the current
// trading day is still open, and no engine commands / settlement tasks remain.
func (s *Service) MarketsAwaitingFinalize(ctx context.Context) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT m.id::text FROM market.markets m
		JOIN market.trading_days td ON td.market_id=m.id AND td.trade_date=m.trade_date
		WHERE m.status <> 'draft' AND (
			(m.phase='closed' AND td.status NOT IN ('closed','settled')
			 AND NOT EXISTS (SELECT 1 FROM market.engine_commands ec WHERE ec.market_id=m.id AND ec.status='pending')
			 AND NOT EXISTS (SELECT 1 FROM market.settlement_tasks st WHERE st.market_id=m.id AND st.status='pending'))
			OR (td.status IN ('closed','settled')
			 AND NOT EXISTS (SELECT 1 FROM market.reconciliation_runs r
			                 WHERE r.market_id=m.id AND r.trade_date=td.trade_date AND r.scope='daily'))
		)
		ORDER BY m.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// FinalizeCloseDayIfReady finalizes a requested daily close when the engine
// and settlement queues are empty. It is idempotent and safe to call from
// multiple controller processes (row locks + trading_days.status guard).
func (s *Service) FinalizeCloseDayIfReady(ctx context.Context, marketID, triggeredBy string) (CloseDayResult, bool, error) {
	final, err := s.finalizeDayClose(ctx, marketID, 0, "")
	if err != nil {
		if errors.Is(err, ErrClosePending) {
			return CloseDayResult{}, false, nil
		}
		return CloseDayResult{}, false, err
	}
	if final.Replayed {
		// Crash recovery: the day was finalized but the daily reconciliation
		// may not have completed yet.
		if rec, err := s.latestReconciliationForDay(ctx, marketID, final.TradeDate); err == nil {
			final.Reconciliation = &rec
			return final, true, nil
		}
	}
	var alerts int
	if report, err := NewSurveillance(s.Pool).Run(ctx, marketID, final.TradeDate, nil); err != nil {
		return final, true, err
	} else {
		alerts = report.AlertCount
	}
	if triggeredBy == "" {
		triggeredBy = "controller"
	}
	rec, err := NewReconciler(s.Pool).Run(ctx, marketID, final.TradeDate, "daily", triggeredBy)
	if err != nil {
		return final, true, err
	}
	final.Reconciliation = &rec
	final.SurveillanceAlertCount = alerts
	return final, true, nil
}

// WaitForDayClose polls until the controller finalizes the trading day or the
// timeout / context expires.
func (s *Service) WaitForDayClose(ctx context.Context, marketID, tradeDate string, timeout time.Duration) (CloseDayResult, error) {
	deadline := time.Now().Add(timeout)
	for {
		var result CloseDayResult
		var phase string
		var phaseSeq int64
		var status, dayStatus string
		var freezing pgtype.Timestamptz
		err := s.Pool.QueryRow(ctx, `
			SELECT m.status, m.phase, m.phase_seq, m.trade_date::text, m.freezing_at, td.status
			FROM market.markets m
			JOIN market.trading_days td ON td.market_id=m.id AND td.trade_date=m.trade_date
			WHERE m.id=$1`, uuidParam(marketID)).Scan(
			&status, &phase, &phaseSeq, &result.TradeDate, &freezing, &dayStatus)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return CloseDayResult{}, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
			}
			return CloseDayResult{}, err
		}
		if dayStatus == "closed" || dayStatus == "settled" {
			checkDate := tradeDate
			if checkDate == "" {
				checkDate = result.TradeDate
			}
			// Wait for the controller's daily reconciliation before reporting
			// the close as complete (the day row commits first).
			if rec, err := s.latestReconciliationForDay(ctx, marketID, checkDate); err == nil {
				var maxDate, endDate string
				_ = s.Pool.QueryRow(ctx, `SELECT COALESCE(MAX(trade_date)::text,'') FROM market.trading_days WHERE market_id=$1`, uuidParam(marketID)).Scan(&maxDate)
				_ = s.Pool.QueryRow(ctx, `SELECT end_date::text FROM market.markets WHERE id=$1`, uuidParam(marketID)).Scan(&endDate)
				result.MarketID = marketID
				result.Status = status
				result.Phase = phase
				result.PhaseSeq = phaseSeq
				result.FreezingAt = tsPtr(freezing)
				result.IsLastDay = result.TradeDate >= endDate || (maxDate != "" && result.TradeDate >= maxDate)
				_ = s.Pool.QueryRow(ctx, `
					SELECT COUNT(*)::int FROM market.account_equity_daily WHERE market_id=$1 AND trade_date=$2`,
					uuidParam(marketID), pgDateParam(checkDate)).Scan(&result.EquityRows)
				result.Reconciliation = &rec
				return result, nil
			}
		}
		if timeout <= 0 || time.Now().After(deadline) {
			return CloseDayResult{}, fmt.Errorf("%w: waiting for controller to finalize %s", ErrClosePending, tradeDate)
		}
		select {
		case <-ctx.Done():
			return CloseDayResult{}, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// computeSharpe returns the annualized Sharpe ratio (rf=0) of a daily equity
// series, using sample standard deviation (ddof=1) and 252 trading days.
// Series with fewer than 2 returns or zero variance return nil.
func computeSharpe(equities []int64) *string {
	returns := make([]float64, 0, len(equities))
	for i := 1; i < len(equities); i++ {
		if equities[i-1] <= 0 {
			continue
		}
		returns = append(returns, float64(equities[i])/float64(equities[i-1])-1)
	}
	if len(returns) < 2 {
		return nil
	}
	mean := 0.0
	for _, r := range returns {
		mean += r
	}
	mean /= float64(len(returns))
	variance := 0.0
	for _, r := range returns {
		d := r - mean
		variance += d * d
	}
	variance /= float64(len(returns) - 1)
	if variance <= 0 {
		return nil
	}
	v := mean / math.Sqrt(variance) * math.Sqrt(252)
	s := strconv.FormatFloat(v, 'f', 8, 64)
	return &s
}

func pgNumericFromString(s string) (pgtype.Numeric, error) {
	var n pgtype.Numeric
	if err := n.Scan(s); err != nil {
		return pgtype.Numeric{}, fmt.Errorf("invalid numeric %q: %w", s, err)
	}
	return n, nil
}
