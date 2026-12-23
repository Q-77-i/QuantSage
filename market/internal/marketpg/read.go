package marketpg

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"quantsage/market/internal/domain"
)

// ErrSeasonNotSettled marks a settlement-report query before the market is settled.
var ErrSeasonNotSettled = errors.New("season not settled")

type MarketSummary struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	SeasonNo    int     `json:"season_no"`
	SeasonLabel string  `json:"season_label"`
	Status      string  `json:"status"`
	Phase       string  `json:"phase"`
	StartDate   string  `json:"start_date"`
	EndDate     string  `json:"end_date"`
	TradeDate   string  `json:"trade_date"`
	CreatedAt   string  `json:"created_at"`
	MyAccountID *string `json:"my_account_id,omitempty"`
}

type MarketDetail struct {
	MarketSummary
	PhaseSeq             int64           `json:"phase_seq"`
	TimeScale            string          `json:"time_scale"`
	Rules                json.RawMessage `json:"rules"`
	SettlementID         *string         `json:"settlement_id"`
	OpenedAt             *string         `json:"opened_at"`
	FreezingAt           *string         `json:"freezing_at"`
	SettledAt            *string         `json:"settled_at"`
	ArchivedAt           *string         `json:"archived_at"`
	SymbolCount          int             `json:"symbol_count"`
	ParticipantCount     int             `json:"participant_count"`
	TradingDaysTotal     int             `json:"trading_days_total"`
	TradingDaysElapsed   int             `json:"trading_days_elapsed"`
	TradingDaysRemaining int             `json:"trading_days_remaining"`
}

type SymbolView struct {
	Symbol        string  `json:"symbol"`
	DisplayName   string  `json:"display_name"`
	Status        string  `json:"status"`
	HaltReason    *string `json:"halt_reason"`
	ShardID       int     `json:"shard_id"`
	BoardLimitPct float64 `json:"board_limit_pct"`
	IsST          bool    `json:"is_st"`
	PrevClose     int64   `json:"prev_close"`
	LastPrice     *int64  `json:"last_price"`
	ChangeCents   *int64  `json:"change_cents"`
	ChangePct     *string `json:"change_pct"`
	LimitUp       *int64  `json:"limit_up"`
	LimitDown     *int64  `json:"limit_down"`
	Open          *int64  `json:"open"`
	High          *int64  `json:"high"`
	Low           *int64  `json:"low"`
	Close         *int64  `json:"close"`
	Volume        int64   `json:"volume"`
	Amount        int64   `json:"amount"`
	TradeCount    int64   `json:"trade_count"`
	IssuedShares  *int64  `json:"issued_shares"`
	FloatShares   *int64  `json:"float_shares"`
}

type OrderbookLevel struct {
	Price      int64 `json:"price"`
	Qty        int64 `json:"qty"`
	OrderCount int   `json:"order_count"`
}

type OrderbookView struct {
	MarketID  string           `json:"market_id"`
	Symbol    string           `json:"symbol"`
	Seq       int64            `json:"seq"`
	Ts        string           `json:"ts"`
	PrevClose int64            `json:"prev_close"`
	LastPrice *int64           `json:"last_price"`
	Bids      []OrderbookLevel `json:"bids"`
	Asks      []OrderbookLevel `json:"asks"`
}

type TradeView struct {
	TradeID       string `json:"trade_id"`
	Symbol        string `json:"symbol"`
	Price         int64  `json:"price"`
	Qty           int64  `json:"qty"`
	AggressorSide string `json:"aggressor_side"`
	EngineSeq     int64  `json:"engine_seq"`
	TradeDate     string `json:"trade_date"`
	CreatedAt     string `json:"created_at"`
}

type BarView struct {
	Time       string `json:"time"`
	Open       int64  `json:"open"`
	High       int64  `json:"high"`
	Low        int64  `json:"low"`
	Close      int64  `json:"close"`
	Volume     int64  `json:"volume"`
	Amount     int64  `json:"amount"`
	TradeCount int    `json:"trade_count"`
}

type AccountSummaryView struct {
	AccountID           string  `json:"account_id"`
	MarketID            string  `json:"market_id"`
	Status              string  `json:"status"`
	OwnerType           string  `json:"owner_type"`
	DisplayName         string  `json:"display_name"`
	EnteredAt           string  `json:"entered_at"`
	EntryTradeDate      string  `json:"entry_trade_date"`
	InitialCapitalCents int64   `json:"initial_capital_cents"`
	CashAvailableCents  int64   `json:"cash_available_cents"`
	CashFrozenCents     int64   `json:"cash_frozen_cents"`
	MarketValueCents    int64   `json:"market_value_cents"`
	EquityCents         int64   `json:"equity_cents"`
	BuyingPowerCents    int64   `json:"buying_power_cents"`
	AbsoluteReturn      string  `json:"absolute_return"`
	NormalizedReturn    *string `json:"normalized_return"`
	ActiveDays          int     `json:"active_days"`
	SeasonDays          int     `json:"season_days"`
	SampleSufficient    bool    `json:"sample_sufficient"`
	Replayed            bool    `json:"replayed,omitempty"`
}

type PositionView struct {
	Symbol             string `json:"symbol"`
	DisplayName        string `json:"display_name"`
	TotalQty           int64  `json:"total_qty"`
	AvailableQty       int64  `json:"available_qty"`
	FrozenQty          int64  `json:"frozen_qty"`
	LockedQty          int64  `json:"locked_qty"`
	CostBasisCents     int64  `json:"cost_basis_cents"`
	AvgCostCents       int64  `json:"avg_cost_cents"`
	LastPrice          *int64 `json:"last_price"`
	MarketValueCents   int64  `json:"market_value_cents"`
	UnrealizedPnlCents int64  `json:"unrealized_pnl_cents"`
	RealizedPnlCents   int64  `json:"realized_pnl_cents"`
}

type ReservationView struct {
	CashCents      int64 `json:"cash_cents"`
	SecurityShares int64 `json:"security_shares"`
}

type OrderPublicView struct {
	OrderID       string          `json:"order_id"`
	ClientOrderID string          `json:"client_order_id"`
	MarketID      string          `json:"market_id"`
	Symbol        string          `json:"symbol"`
	Side          string          `json:"side"`
	OrderType     string          `json:"order_type"`
	TIF           string          `json:"tif"`
	Price         *int64          `json:"price"`
	Qty           int64           `json:"qty"`
	FilledQty     int64           `json:"filled_qty"`
	RemainingQty  int64           `json:"remaining_qty"`
	AvgFillPrice  *string         `json:"avg_fill_price"`
	Status        string          `json:"status"`
	StatusLabel   string          `json:"status_label"`
	Reservation   ReservationView `json:"reservation"`
	RejectCode    string          `json:"reject_code,omitempty"`
	RejectReason  string          `json:"reject_reason,omitempty"`
	Origin        string          `json:"origin"`
	CreatedAt     string          `json:"created_at"`
	UpdatedAt     string          `json:"updated_at"`
	TerminalAt    *string         `json:"terminal_at"`
	EngineSeq     *int64          `json:"engine_seq"`
	Replayed      bool            `json:"replayed,omitempty"`
	cursorTime    time.Time
}

type OrderEventView struct {
	Seq        int             `json:"seq"`
	EventType  string          `json:"event_type"`
	FromStatus *string         `json:"from_status"`
	ToStatus   *string         `json:"to_status"`
	TradeID    *string         `json:"trade_id"`
	Payload    json.RawMessage `json:"payload"`
	EngineSeq  *int64          `json:"engine_seq"`
	CreatedAt  string          `json:"created_at"`
}

type OrderDetailView struct {
	OrderPublicView
	Events []OrderEventView `json:"events"`
}

type FillView struct {
	FillID           string  `json:"fill_id"`
	TradeID          string  `json:"trade_id"`
	OrderID          string  `json:"order_id"`
	Symbol           string  `json:"symbol"`
	Side             string  `json:"side"`
	Price            int64   `json:"price"`
	Qty              int64   `json:"qty"`
	CommissionCents  int64   `json:"commission_cents"`
	StampTaxCents    int64   `json:"stamp_tax_cents"`
	CashAmountCents  int64   `json:"cash_amount_cents"`
	SettlementStatus string  `json:"settlement_status"`
	AggressorSide    string  `json:"aggressor_side"`
	TradeDate        string  `json:"trade_date"`
	CreatedAt        string  `json:"created_at"`
	SettledAt        *string `json:"settled_at"`
	cursorTime       time.Time
}

type LedgerEntryView struct {
	AssetType string  `json:"asset_type"`
	Symbol    *string `json:"symbol"`
	Bucket    string  `json:"bucket"`
	Delta     int64   `json:"delta"`
}

type LedgerTxView struct {
	TxID       string            `json:"tx_id"`
	TxType     string            `json:"tx_type"`
	RefType    string            `json:"ref_type"`
	RefID      string            `json:"ref_id"`
	CreatedAt  string            `json:"created_at"`
	Entries    []LedgerEntryView `json:"entries"`
	cursorTime time.Time
}

type EquityPointView struct {
	TradeDate          string  `json:"trade_date"`
	CashAvailableCents int64   `json:"cash_available_cents"`
	CashFrozenCents    int64   `json:"cash_frozen_cents"`
	MarketValueCents   int64   `json:"market_value_cents"`
	EquityCents        int64   `json:"equity_cents"`
	NetDepositsCents   int64   `json:"net_deposits_cents"`
	ActiveDays         int     `json:"active_days"`
	AbsoluteReturn     *string `json:"absolute_return"`
	NormalizedReturn   *string `json:"normalized_return"`
	SampleSufficient   bool    `json:"sample_sufficient"`
	PeakEquityCents    *int64  `json:"peak_equity_cents"`
	Drawdown           *string `json:"drawdown"`
	FeesPaidCents      int64   `json:"fees_paid_cents"`
	TurnoverCents      int64   `json:"turnover_cents"`
	Sharpe             *string `json:"sharpe"`
	WinRate            *string `json:"win_rate"`
}

type SeasonPerformanceView struct {
	MarketID            string  `json:"market_id"`
	Name                string  `json:"name"`
	SeasonNo            int     `json:"season_no"`
	SeasonLabel         string  `json:"season_label"`
	Status              string  `json:"status"`
	StartDate           string  `json:"start_date"`
	EndDate             string  `json:"end_date"`
	EntryTradeDate      string  `json:"entry_trade_date"`
	InitialCapitalCents int64   `json:"initial_capital_cents"`
	EquityCents         int64   `json:"equity_cents"`
	AbsoluteReturn      string  `json:"absolute_return"`
	NormalizedReturn    *string `json:"normalized_return"`
	ActiveDays          int     `json:"active_days"`
	SeasonDays          int     `json:"season_days"`
	SampleSufficient    bool    `json:"sample_sufficient"`
	Drawdown            *string `json:"drawdown"`
	Sharpe              *string `json:"sharpe"`
	WinRate             *string `json:"win_rate"`
	TurnoverCents       int64   `json:"turnover_cents"`
	FeesPaidCents       int64   `json:"fees_paid_cents"`
	StrategyID          *string `json:"strategy_id"`
	StrategyVersion     *int    `json:"strategy_version"`
	SettlementID        *string `json:"settlement_id"`
}

type LeaderboardRow struct {
	Rank             *int    `json:"rank"`
	AccountID        string  `json:"account_id"`
	OwnerType        string  `json:"owner_type"`
	DisplayName      string  `json:"display_name"`
	AIIdentity       string  `json:"ai_identity,omitempty"`
	AIStyle          string  `json:"ai_style,omitempty"`
	AbsoluteReturn   string  `json:"absolute_return"`
	NormalizedReturn *string `json:"normalized_return"`
	Drawdown         *string `json:"drawdown"`
	Sharpe           *string `json:"sharpe"`
	WinRate          *string `json:"win_rate"`
	TurnoverCents    int64   `json:"turnover_cents"`
	FeesPaidCents    int64   `json:"fees_paid_cents"`
	ActiveDays       int     `json:"active_days"`
	SeasonDays       int     `json:"season_days"`
	SampleSufficient bool    `json:"sample_sufficient"`
	EquityCents      int64   `json:"equity_cents"`
}

type LeaderboardView struct {
	MarketID          string           `json:"market_id"`
	Metric            string           `json:"metric"`
	GeneratedAt       string           `json:"generated_at"`
	Items             []LeaderboardRow `json:"items"`
	SufficientCount   int              `json:"sufficient_count"`
	InsufficientCount int              `json:"insufficient_count"`
}

type ParticipantView struct {
	AccountID   string `json:"account_id"`
	OwnerType   string `json:"owner_type"`
	DisplayName string `json:"display_name"`
	AIIdentity  string `json:"ai_identity,omitempty"`
	AIStyle     string `json:"ai_style,omitempty"`
	Status      string `json:"status"`
	EnteredAt   string `json:"entered_at"`
}

type SettlementReportView struct {
	SettlementID          string          `json:"settlement_id"`
	MarketID              string          `json:"market_id"`
	SeasonNo              int             `json:"season_no"`
	StartDate             string          `json:"start_date"`
	EndDate               string          `json:"end_date"`
	SettledAt             string          `json:"settled_at"`
	Report                json.RawMessage `json:"report"`
	ReportHash            string          `json:"report_hash"`
	LeaderboardSnapshotID *string         `json:"leaderboard_snapshot_id"`
	ReconciliationRunID   *string         `json:"reconciliation_run_id"`
	GeneratedBy           string          `json:"generated_by"`
}

type AdjustmentRequestView struct {
	ID                    string          `json:"id"`
	MarketID              string          `json:"market_id"`
	TargetAccountID       string          `json:"target_account_id"`
	TargetLedgerAccountID string          `json:"target_ledger_account_id"`
	ContraLedgerAccountID string          `json:"contra_ledger_account_id"`
	AdjustmentType        string          `json:"adjustment_type"`
	AssetType             string          `json:"asset_type"`
	Symbol                *string         `json:"symbol"`
	DeltaCents            int64           `json:"delta_cents"`
	Reason                string          `json:"reason"`
	RelatedRefType        string          `json:"related_ref_type"`
	RelatedRefID          string          `json:"related_ref_id"`
	BeforeBalance         json.RawMessage `json:"before_balance"`
	AfterBalance          json.RawMessage `json:"after_balance"`
	RequestedBy           *int64          `json:"requested_by"`
	RequestedAt           string          `json:"requested_at"`
	IdempotencyKey        string          `json:"idempotency_key"`
	Status                string          `json:"status"`
	ExecutedTxID          *string         `json:"executed_tx_id"`
	ExecutedAt            *string         `json:"executed_at"`
	ApprovalRequired      bool            `json:"approval_required"`
	ApprovalStatus        *string         `json:"approval_status"`
	cursorTime            time.Time
}

type SurveillanceDailyView struct {
	AccountID              string   `json:"account_id"`
	TradeDate              string   `json:"trade_date"`
	OrderCount             int      `json:"order_count"`
	CancelCount            int      `json:"cancel_count"`
	CancelRate             string   `json:"cancel_rate"`
	TradeCount             int      `json:"trade_count"`
	Volume                 int64    `json:"volume"`
	MaxOrderValue          int64    `json:"max_order_value"`
	MaxPositionRatio       string   `json:"max_position_ratio"`
	MaxSymbolPositionRatio string   `json:"max_symbol_position_ratio"`
	MaxSymbolParticipation string   `json:"max_symbol_participation"`
	SelfTradeAttempts      int      `json:"self_trade_attempt_count"`
	Alerts                 []string `json:"alerts"`
}

type SurveillanceAlertView struct {
	ID          int64           `json:"id"`
	AccountID   string          `json:"account_id"`
	Symbol      *string         `json:"symbol"`
	AlertType   string          `json:"alert_type"`
	Severity    string          `json:"severity"`
	Detail      json.RawMessage `json:"detail"`
	ActionTaken string          `json:"action_taken"`
	CreatedAt   string          `json:"created_at"`
}

type SurveillanceQueryView struct {
	MarketID   string                  `json:"market_id"`
	TradeDate  string                  `json:"trade_date,omitempty"`
	Items      []SurveillanceDailyView `json:"items"`
	Alerts     []SurveillanceAlertView `json:"alerts"`
	NextCursor string                  `json:"next_cursor"`
}

type ReconciliationBreakView struct {
	ID             int64           `json:"id"`
	CheckName      string          `json:"check_name"`
	Severity       string          `json:"severity"`
	EntityType     string          `json:"entity_type"`
	EntityID       string          `json:"entity_id"`
	Expected       json.RawMessage `json:"expected"`
	Actual         json.RawMessage `json:"actual"`
	Detail         json.RawMessage `json:"detail"`
	Status         string          `json:"status"`
	ResolutionType *string         `json:"resolution_type"`
	ResolutionNote string          `json:"resolution_note"`
	ResolvedAt     *string         `json:"resolved_at"`
}

type ReconciliationRunView struct {
	ID          string                    `json:"id"`
	MarketID    string                    `json:"market_id"`
	TradeDate   *string                   `json:"trade_date"`
	Scope       string                    `json:"scope"`
	Status      string                    `json:"status"`
	Summary     json.RawMessage           `json:"summary"`
	TriggeredBy string                    `json:"triggered_by"`
	StartedAt   string                    `json:"started_at"`
	FinishedAt  *string                   `json:"finished_at"`
	Breaks      []ReconciliationBreakView `json:"breaks"`
}

type ShardStatusView struct {
	ShardID         int     `json:"shard_id"`
	LeaderID        string  `json:"leader_id"`
	Epoch           int64   `json:"epoch"`
	LeaseExpiresAt  *string `json:"lease_expires_at"`
	LastSeq         int64   `json:"last_seq"`
	PendingCommands int64   `json:"pending_commands"`
}

type EngineStatusView struct {
	MarketID               string            `json:"market_id"`
	Status                 string            `json:"status"`
	Phase                  string            `json:"phase"`
	TradeDate              string            `json:"trade_date"`
	Shards                 []ShardStatusView `json:"shards"`
	PendingSettlementTasks int64             `json:"pending_settlement_tasks"`
	FailedSettlementTasks  int64             `json:"failed_settlement_tasks"`
	GeneratedAt            string            `json:"generated_at"`
}

type StrategyBindingView struct {
	BindingID       string          `json:"binding_id"`
	MarketID        string          `json:"market_id"`
	AccountID       string          `json:"account_id"`
	StrategyID      string          `json:"strategy_id"`
	StrategyVersion int             `json:"strategy_version"`
	BacktestRunID   string          `json:"backtest_run_id"`
	Mode            string          `json:"mode"`
	DecisionTime    string          `json:"decision_time"`
	Params          json.RawMessage `json:"params"`
	Status          string          `json:"status"`
	CreatedAt       string          `json:"created_at"`
	RevokedAt       *string         `json:"revoked_at"`
	Replayed        bool            `json:"replayed,omitempty"`
}

func ni(v pgtype.Int8) *int64 {
	if !v.Valid {
		return nil
	}
	x := v.Int64
	return &x
}

func nt(v pgtype.Text) *string {
	if !v.Valid {
		return nil
	}
	x := v.String
	return &x
}

func nts(v pgtype.Timestamptz) *string {
	if !v.Valid {
		return nil
	}
	return tsPtr(v)
}

func apiStatus(s string) string { return strings.ToLower(s) }

var statusLabels = map[string]string{
	"QUEUED":           "已受理，排队撮合",
	"OPEN":             "已挂单",
	"PARTIALLY_FILLED": "部分成交",
	"PENDING_CANCEL":   "撤单处理中",
	"FILLED":           "已成交",
	"CANCELLED":        "已撤单",
	"EXPIRED":          "已过期",
	"REJECTED":         "已拒绝",
}

func statusLabel(s string) string {
	if l, ok := statusLabels[s]; ok {
		return l
	}
	return s
}

type timeIDCursor struct {
	T  string `json:"t"`
	ID string `json:"id"`
}

func encodeTimeIDCursor(t time.Time, id string) string {
	b, _ := json.Marshal(timeIDCursor{T: t.UTC().Format(time.RFC3339Nano), ID: id})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeTimeIDCursor(s string) (time.Time, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return time.Time{}, "", fmt.Errorf("%w: invalid cursor", ErrInvalidRequest)
	}
	var c timeIDCursor
	if err := json.Unmarshal(raw, &c); err != nil {
		return time.Time{}, "", fmt.Errorf("%w: invalid cursor", ErrInvalidRequest)
	}
	t, err := time.Parse(time.RFC3339Nano, c.T)
	if err != nil {
		return time.Time{}, "", fmt.Errorf("%w: invalid cursor", ErrInvalidRequest)
	}
	if _, err := UUIDString(c.ID); err != nil {
		return time.Time{}, "", fmt.Errorf("%w: invalid cursor", ErrInvalidRequest)
	}
	return t, c.ID, nil
}

// EncodeOffsetCursor encodes an opaque offset cursor for the leaderboard.
func EncodeOffsetCursor(offset int) string {
	b, _ := json.Marshal(map[string]int{"offset": offset})
	return base64.RawURLEncoding.EncodeToString(b)
}

// DecodeOffsetCursor decodes an opaque offset cursor.
func DecodeOffsetCursor(s string) (int, error) {
	if s == "" {
		return 0, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return 0, fmt.Errorf("%w: invalid cursor", ErrInvalidRequest)
	}
	var c struct {
		Offset int `json:"offset"`
	}
	if err := json.Unmarshal(raw, &c); err != nil || c.Offset < 0 {
		return 0, fmt.Errorf("%w: invalid cursor", ErrInvalidRequest)
	}
	return c.Offset, nil
}

type seqIDCursor struct {
	Seq int64  `json:"seq"`
	ID  string `json:"id"`
}

func encodeSeqIDCursor(seq int64, id string) string {
	b, _ := json.Marshal(seqIDCursor{Seq: seq, ID: id})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeSeqIDCursor(s string) (int64, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return 0, "", fmt.Errorf("%w: invalid cursor", ErrInvalidRequest)
	}
	var c seqIDCursor
	if err := json.Unmarshal(raw, &c); err != nil {
		return 0, "", fmt.Errorf("%w: invalid cursor", ErrInvalidRequest)
	}
	if _, err := UUIDString(c.ID); err != nil {
		return 0, "", fmt.Errorf("%w: invalid cursor", ErrInvalidRequest)
	}
	return c.Seq, c.ID, nil
}

// ListMarkets returns all seasons newest first with the caller's account id.
func (s *Service) ListMarkets(ctx context.Context, userID int64) ([]MarketSummary, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT m.id::text, m.name, m.season_no, m.season_label, m.status, m.phase,
		       m.start_date::text, m.end_date::text, m.trade_date::text, m.created_at,
		       COALESCE(a.id::text, '')
		FROM market.markets m
		LEFT JOIN market.accounts a ON a.market_id = m.id AND a.user_id = $1
		ORDER BY m.season_no DESC, m.created_at DESC, m.id
		LIMIT 200`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MarketSummary{}
	for rows.Next() {
		var m MarketSummary
		var created time.Time
		var acct string
		if err := rows.Scan(&m.ID, &m.Name, &m.SeasonNo, &m.SeasonLabel, &m.Status, &m.Phase,
			&m.StartDate, &m.EndDate, &m.TradeDate, &created, &acct); err != nil {
			return nil, err
		}
		m.CreatedAt = formatTS(created)
		if acct != "" {
			m.MyAccountID = &acct
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// GetMarket returns the market detail summary.
func (s *Service) GetMarket(ctx context.Context, id string) (MarketDetail, error) {
	if _, err := UUIDString(id); err != nil {
		return MarketDetail{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	var m MarketDetail
	var created time.Time
	var rules []byte
	var settlementID pgtype.Text
	var openedAt, freezingAt, settledAt, archivedAt pgtype.Timestamptz
	if err := s.Pool.QueryRow(ctx, `
		SELECT m.id::text, m.name, m.season_no, m.season_label, m.status, m.phase,
		       m.start_date::text, m.end_date::text, m.trade_date::text, m.created_at,
		       m.phase_seq, m.time_scale::text, m.rules, m.settlement_id::text,
		       m.opened_at, m.freezing_at, m.settled_at, m.archived_at,
		       (SELECT COUNT(*) FROM market.market_symbols ms WHERE ms.market_id=m.id)::int,
		       (SELECT COUNT(*) FROM market.accounts a WHERE a.market_id=m.id AND a.owner_type IN ('user','ai'))::int,
		       (SELECT COUNT(*) FROM market.trading_days td WHERE td.market_id=m.id)::int,
		       (SELECT COUNT(*) FROM market.trading_days td WHERE td.market_id=m.id AND td.status IN ('closed','settled'))::int,
		       (SELECT COUNT(*) FROM market.trading_days td WHERE td.market_id=m.id AND td.trade_date > m.trade_date AND td.trade_date <= m.end_date)::int
		FROM market.markets m WHERE m.id=$1`, uuidParam(id)).Scan(
		&m.ID, &m.Name, &m.SeasonNo, &m.SeasonLabel, &m.Status, &m.Phase,
		&m.StartDate, &m.EndDate, &m.TradeDate, &created, &m.PhaseSeq, &m.TimeScale,
		&rules, &settlementID, &openedAt, &freezingAt, &settledAt, &archivedAt,
		&m.SymbolCount, &m.ParticipantCount, &m.TradingDaysTotal, &m.TradingDaysElapsed, &m.TradingDaysRemaining); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return MarketDetail{}, fmt.Errorf("%w: market %s", ErrNotFound, id)
		}
		return MarketDetail{}, err
	}
	m.CreatedAt = formatTS(created)
	m.Rules = append(json.RawMessage(nil), rules...)
	if settlementID.Valid {
		v := settlementID.String
		m.SettlementID = &v
	}
	m.OpenedAt = nts(openedAt)
	m.FreezingAt = nts(freezingAt)
	m.SettledAt = nts(settledAt)
	m.ArchivedAt = nts(archivedAt)
	return m, nil
}

// MarketSeq returns the highest engine journal sequence across shards.
func (s *Service) MarketSeq(ctx context.Context, marketID string) (int64, error) {
	var seq pgtype.Int8
	if err := s.Pool.QueryRow(ctx, `
		SELECT MAX(seq) FROM market.engine_journal WHERE market_id=$1`,
		uuidParam(marketID)).Scan(&seq); err != nil {
		return 0, err
	}
	return seq.Int64, nil
}

// AccountIDForUser resolves a user's account in a market (ErrNotFound when absent).
func (s *Service) AccountIDForUser(ctx context.Context, marketID string, userID int64) (string, error) {
	var id string
	if err := s.Pool.QueryRow(ctx, `
		SELECT id::text FROM market.accounts WHERE market_id=$1 AND user_id=$2`,
		uuidParam(marketID), userID).Scan(&id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", fmt.Errorf("%w: account for market %s", ErrNotFound, marketID)
		}
		return "", err
	}
	return id, nil
}

// ListSymbols returns the market symbol tape for the current trade date.
func (s *Service) ListSymbols(ctx context.Context, marketID string) ([]SymbolView, error) {
	if _, err := UUIDString(marketID); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	var exists bool
	if err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM market.markets WHERE id=$1)`,
		uuidParam(marketID)).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT ms.symbol, ms.display_name, ms.status, ms.halt_reason, ms.shard_id,
		       COALESCE(ms.board_limit_pct::float8, 0), ms.is_st, ms.prev_close, ms.issued_shares, ms.float_shares,
		       ms.last_price,
		       sd.limit_up, sd.limit_down, sd.open, sd.high, sd.low, sd.close, sd.volume, sd.amount, sd.trade_count
		FROM market.market_symbols ms
		LEFT JOIN market.symbol_days sd ON sd.market_id=ms.market_id AND sd.symbol=ms.symbol
		 AND sd.trade_date=(SELECT trade_date FROM market.markets WHERE id=$1)
		WHERE ms.market_id=$1 ORDER BY ms.symbol`, uuidParam(marketID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SymbolView{}
	for rows.Next() {
		var v SymbolView
		var halt pgtype.Text
		var issued, float, last, limitUp, limitDown, open, high, low, close pgtype.Int8
		var volume, amount, tradeCount int64
		if err := rows.Scan(&v.Symbol, &v.DisplayName, &v.Status, &halt, &v.ShardID,
			&v.BoardLimitPct, &v.IsST, &v.PrevClose, &issued, &float, &last,
			&limitUp, &limitDown, &open, &high, &low, &close, &volume, &amount, &tradeCount); err != nil {
			return nil, err
		}
		v.HaltReason = nt(halt)
		v.IssuedShares = ni(issued)
		v.FloatShares = ni(float)
		v.LastPrice = ni(last)
		v.LimitUp = ni(limitUp)
		v.LimitDown = ni(limitDown)
		v.Open = ni(open)
		v.High = ni(high)
		v.Low = ni(low)
		v.Close = ni(close)
		v.Volume = volume
		v.Amount = amount
		v.TradeCount = tradeCount
		if v.LastPrice != nil && v.PrevClose > 0 {
			chg := *v.LastPrice - v.PrevClose
			v.ChangeCents = &chg
			r := big.NewRat(chg*100, v.PrevClose)
			pct := r.FloatString(4)
			v.ChangePct = &pct
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Orderbook aggregates resting orders for a symbol from the PG projection.
func (s *Service) Orderbook(ctx context.Context, marketID, symbol string, depth int) (OrderbookView, error) {
	if _, err := UUIDString(marketID); err != nil {
		return OrderbookView{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if depth <= 0 {
		depth = 10
	}
	if depth > 100 {
		depth = 100
	}
	var tradeDate string
	var shardID int
	var prevClose int64
	var lastPrice pgtype.Int8
	err := s.Pool.QueryRow(ctx, `
		SELECT m.trade_date::text, ms.shard_id, ms.prev_close, ms.last_price
		FROM market.markets m JOIN market.market_symbols ms ON ms.market_id=m.id AND ms.symbol=$2
		WHERE m.id=$1`, uuidParam(marketID), symbol).Scan(&tradeDate, &shardID, &prevClose, &lastPrice)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return OrderbookView{}, fmt.Errorf("%w: symbol %s in market %s", ErrNotFound, symbol, marketID)
		}
		return OrderbookView{}, err
	}
	view := OrderbookView{
		MarketID: marketID, Symbol: symbol, PrevClose: prevClose,
		LastPrice: ni(lastPrice), Bids: []OrderbookLevel{}, Asks: []OrderbookLevel{},
	}
	var journalSeq pgtype.Int8
	var journalAt pgtype.Timestamptz
	if err := s.Pool.QueryRow(ctx, `
		SELECT seq, created_at FROM market.engine_journal
		WHERE market_id=$1 AND shard_id=$2 ORDER BY seq DESC LIMIT 1`,
		uuidParam(marketID), shardID).Scan(&journalSeq, &journalAt); err == nil {
		view.Seq = journalSeq.Int64
		if journalAt.Valid {
			view.Ts = formatTS(journalAt.Time)
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return OrderbookView{}, err
	}
	if view.Ts == "" {
		view.Ts = formatTS(time.Now().UTC())
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT side, price, SUM(remaining_qty)::bigint, COUNT(*)::int
		FROM market.orders
		WHERE market_id=$1 AND symbol=$2 AND trade_date=$3
		  AND status IN ('OPEN','PARTIALLY_FILLED','PENDING_CANCEL')
		  AND price IS NOT NULL AND remaining_qty > 0
		GROUP BY side, price ORDER BY price`, uuidParam(marketID), symbol, pgDateParam(tradeDate))
	if err != nil {
		return OrderbookView{}, err
	}
	defer rows.Close()
	var bids, asks []OrderbookLevel
	for rows.Next() {
		var side string
		var lvl OrderbookLevel
		if err := rows.Scan(&side, &lvl.Price, &lvl.Qty, &lvl.OrderCount); err != nil {
			return OrderbookView{}, err
		}
		if side == "buy" {
			bids = append(bids, lvl)
		} else {
			asks = append(asks, lvl)
		}
	}
	if err := rows.Err(); err != nil {
		return OrderbookView{}, err
	}
	sort.Slice(bids, func(i, j int) bool { return bids[i].Price > bids[j].Price })
	sort.Slice(asks, func(i, j int) bool { return asks[i].Price < asks[j].Price })
	if len(bids) > depth {
		bids = bids[:depth]
	}
	if len(asks) > depth {
		asks = asks[:depth]
	}
	if bids == nil {
		bids = []OrderbookLevel{}
	}
	if asks == nil {
		asks = []OrderbookLevel{}
	}
	view.Bids = bids
	view.Asks = asks
	return view, nil
}

// SymbolTrades returns the public trade tape newest first.
func (s *Service) SymbolTrades(ctx context.Context, marketID, symbol, cursor string, limit int) ([]TradeView, string, error) {
	if _, err := UUIDString(marketID); err != nil {
		return nil, "", fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 200 {
		limit = 200
	}
	var exists bool
	if err := s.Pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM market.market_symbols WHERE market_id=$1 AND symbol=$2)`,
		uuidParam(marketID), symbol).Scan(&exists); err != nil {
		return nil, "", err
	}
	if !exists {
		return nil, "", fmt.Errorf("%w: symbol %s", ErrNotFound, symbol)
	}
	args := []any{uuidParam(marketID), symbol}
	where := `market_id=$1 AND symbol=$2`
	if cursor != "" {
		seq, id, err := decodeSeqIDCursor(cursor)
		if err != nil {
			return nil, "", err
		}
		args = append(args, seq, uuidParam(id))
		where += ` AND (engine_seq, id) < ($3, $4)`
	}
	args = append(args, limit+1)
	rows, err := s.Pool.Query(ctx, `
		SELECT id::text, symbol, price, qty, aggressor_side, engine_seq, trade_date::text, created_at
		FROM market.trades WHERE `+where+`
		ORDER BY engine_seq DESC, id DESC LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []TradeView{}
	for rows.Next() {
		var t TradeView
		var created time.Time
		if err := rows.Scan(&t.TradeID, &t.Symbol, &t.Price, &t.Qty, &t.AggressorSide, &t.EngineSeq, &t.TradeDate, &created); err != nil {
			return nil, "", err
		}
		t.CreatedAt = formatTS(created)
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		next = encodeSeqIDCursor(last.EngineSeq, last.TradeID)
	}
	return out, next, nil
}

// SymbolBars returns simulated 1d (symbol_days) or 1m (trade aggregation) bars.
func (s *Service) SymbolBars(ctx context.Context, marketID, symbol, interval, fromStr, toStr string) ([]BarView, error) {
	if _, err := UUIDString(marketID); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	var startDate, endDate, tradeDate string
	if err := s.Pool.QueryRow(ctx, `
		SELECT start_date::text, end_date::text, trade_date::text FROM market.markets WHERE id=$1`,
		uuidParam(marketID)).Scan(&startDate, &endDate, &tradeDate); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return nil, err
	}
	var exists bool
	if err := s.Pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM market.market_symbols WHERE market_id=$1 AND symbol=$2)`,
		uuidParam(marketID), symbol).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, fmt.Errorf("%w: symbol %s", ErrNotFound, symbol)
	}
	out := []BarView{}
	switch interval {
	case "1d", "":
		from := startDate
		to := tradeDate
		if fromStr != "" {
			from = fromStr
		}
		if toStr != "" {
			to = toStr
		}
		fromT, err := parseDate(from)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid from date", ErrInvalidRequest)
		}
		toT, err := parseDate(to)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid to date", ErrInvalidRequest)
		}
		if toT.Before(fromT) {
			return nil, fmt.Errorf("%w: to before from", ErrInvalidRequest)
		}
		if toT.Sub(fromT) > 366*24*time.Hour {
			return nil, fmt.Errorf("%w: date range exceeds 366 days", ErrInvalidRequest)
		}
		rows, err := s.Pool.Query(ctx, `
			SELECT trade_date::text, open, high, low, close, volume, amount, trade_count
			FROM market.symbol_days
			WHERE market_id=$1 AND symbol=$2 AND trade_date BETWEEN $3 AND $4 AND open IS NOT NULL
			ORDER BY trade_date LIMIT 500`, uuidParam(marketID), symbol, pgDateParam(from), pgDateParam(to))
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var b BarView
			var open, high, low, close pgtype.Int8
			if err := rows.Scan(&b.Time, &open, &high, &low, &close, &b.Volume, &b.Amount, &b.TradeCount); err != nil {
				return nil, err
			}
			if open.Valid {
				b.Open = open.Int64
			}
			if high.Valid {
				b.High = high.Int64
			}
			if low.Valid {
				b.Low = low.Int64
			}
			if close.Valid {
				b.Close = close.Int64
			}
			out = append(out, b)
		}
		return out, rows.Err()
	case "1m":
		now := time.Now().UTC()
		fromT := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
		toT := now
		if fromStr != "" {
			t, err := parseTimeBound(fromStr, false)
			if err != nil {
				return nil, fmt.Errorf("%w: invalid from time", ErrInvalidRequest)
			}
			fromT = t
		}
		if toStr != "" {
			t, err := parseTimeBound(toStr, true)
			if err != nil {
				return nil, fmt.Errorf("%w: invalid to time", ErrInvalidRequest)
			}
			toT = t
		}
		if toT.Before(fromT) {
			return nil, fmt.Errorf("%w: to before from", ErrInvalidRequest)
		}
		if toT.Sub(fromT) > 7*24*time.Hour {
			return nil, fmt.Errorf("%w: 1m range exceeds 7 days", ErrInvalidRequest)
		}
		rows, err := s.Pool.Query(ctx, `
			SELECT date_trunc('minute', created_at),
			       (array_agg(price ORDER BY engine_seq, id))[1]::bigint,
			       MAX(price)::bigint, MIN(price)::bigint,
			       (array_agg(price ORDER BY engine_seq DESC, id DESC))[1]::bigint,
			       SUM(qty)::bigint, SUM(price * qty)::bigint, COUNT(*)::int
			FROM market.trades
			WHERE market_id=$1 AND symbol=$2 AND created_at >= $3 AND created_at <= $4
			GROUP BY 1 ORDER BY 1 LIMIT 500`,
			uuidParam(marketID), symbol, fromT, toT)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var b BarView
			var bucket time.Time
			if err := rows.Scan(&bucket, &b.Open, &b.High, &b.Low, &b.Close, &b.Volume, &b.Amount, &b.TradeCount); err != nil {
				return nil, err
			}
			b.Time = formatTS(bucket)
			out = append(out, b)
		}
		return out, rows.Err()
	default:
		return nil, fmt.Errorf("%w: interval must be 1m or 1d", ErrInvalidRequest)
	}
}

func parseTimeBound(s string, endOfDay bool) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	if d, err := parseDate(s); err == nil {
		if endOfDay {
			return d.Add(24*time.Hour - time.Millisecond), nil
		}
		return d, nil
	}
	return time.Time{}, fmt.Errorf("invalid time %q", s)
}

// AccountSummary returns the live account summary for an account.
func (s *Service) AccountSummary(ctx context.Context, marketID, accountID string) (AccountSummaryView, error) {
	if _, err := UUIDString(marketID); err != nil {
		return AccountSummaryView{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if _, err := UUIDString(accountID); err != nil {
		return AccountSummaryView{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	var v AccountSummaryView
	var entered time.Time
	if err := s.Pool.QueryRow(ctx, `
		SELECT a.id::text, a.market_id::text, a.status, a.owner_type, a.display_name,
		       a.entered_at, a.entry_trade_date::text, a.initial_capital
		FROM market.accounts a WHERE a.id=$1 AND a.market_id=$2`,
		uuidParam(accountID), uuidParam(marketID)).Scan(
		&v.AccountID, &v.MarketID, &v.Status, &v.OwnerType, &v.DisplayName,
		&entered, &v.EntryTradeDate, &v.InitialCapitalCents); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AccountSummaryView{}, fmt.Errorf("%w: account %s", ErrNotFound, accountID)
		}
		return AccountSummaryView{}, err
	}
	v.EnteredAt = formatTS(entered)
	if err := s.Pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(CASE WHEN b.bucket='available' THEN b.amount ELSE 0 END), 0)::bigint,
		       COALESCE(SUM(CASE WHEN b.bucket='frozen' THEN b.amount ELSE 0 END), 0)::bigint
		FROM market.ledger_accounts la
		JOIN market.balances b ON b.ledger_account_id=la.id
		WHERE la.market_id=$1 AND la.account_id=$2 AND la.asset_type='CNY'`,
		uuidParam(marketID), uuidParam(accountID)).Scan(&v.CashAvailableCents, &v.CashFrozenCents); err != nil {
		return AccountSummaryView{}, err
	}
	if err := s.Pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(p.total_qty * COALESCE(sd.close, ms.last_price, sd.prev_close, ms.prev_close, 0)), 0)::bigint
		FROM market.positions p
		JOIN market.market_symbols ms ON ms.market_id=p.market_id AND ms.symbol=p.symbol
		LEFT JOIN market.symbol_days sd ON sd.market_id=p.market_id AND sd.symbol=p.symbol
		 AND sd.trade_date=(SELECT trade_date FROM market.markets WHERE id=$1)
		WHERE p.market_id=$1 AND p.account_id=$2`,
		uuidParam(marketID), uuidParam(accountID)).Scan(&v.MarketValueCents); err != nil {
		return AccountSummaryView{}, err
	}
	v.EquityCents = v.CashAvailableCents + v.CashFrozenCents + v.MarketValueCents
	v.BuyingPowerCents = v.CashAvailableCents
	zero := "0.00000000"
	v.AbsoluteReturn = zero
	if v.InitialCapitalCents > 0 {
		r, err := domain.AbsoluteReturnCents(v.InitialCapitalCents, v.EquityCents)
		if err != nil {
			return AccountSummaryView{}, err
		}
		v.AbsoluteReturn = r
	}
	if err := s.Pool.QueryRow(ctx, `
		SELECT COUNT(*)::int FROM market.trading_days WHERE market_id=$1`,
		uuidParam(marketID)).Scan(&v.SeasonDays); err != nil {
		return AccountSummaryView{}, err
	}
	if err := s.Pool.QueryRow(ctx, `
		SELECT COUNT(*)::int FROM market.trading_days
		WHERE market_id=$1 AND status IN ('closed','settled') AND trade_date >= $2
		  AND trade_date <= (SELECT trade_date FROM market.markets WHERE id=$1)`,
		uuidParam(marketID), pgDateParam(v.EntryTradeDate)).Scan(&v.ActiveDays); err != nil {
		return AccountSummaryView{}, err
	}
	if v.ActiveDays > 0 && v.SeasonDays > 0 {
		norm, err := domain.NormalizedReturn(v.ActiveDays, v.SeasonDays, v.AbsoluteReturn)
		if err == nil {
			v.NormalizedReturn = norm
		}
	}
	v.SampleSufficient = domain.SampleSufficient(v.ActiveDays, v.SeasonDays)
	return v, nil
}

// AccountSummaryByUser resolves the caller's account and returns its summary.
func (s *Service) AccountSummaryByUser(ctx context.Context, marketID string, userID int64) (AccountSummaryView, error) {
	accountID, err := s.AccountIDForUser(ctx, marketID, userID)
	if err != nil {
		return AccountSummaryView{}, err
	}
	return s.AccountSummary(ctx, marketID, accountID)
}

// Positions lists an account's non-zero positions ordered by symbol.
func (s *Service) Positions(ctx context.Context, marketID, accountID, cursor string, limit int) ([]PositionView, string, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	args := []any{uuidParam(marketID), uuidParam(accountID)}
	where := `p.market_id=$1 AND p.account_id=$2 AND p.total_qty > 0`
	if cursor != "" {
		args = append(args, cursor)
		where += ` AND p.symbol > $3`
	}
	args = append(args, limit+1)
	rows, err := s.Pool.Query(ctx, `
		SELECT p.symbol, ms.display_name, p.total_qty, p.available_qty, p.frozen_qty, p.locked_qty,
		       p.realized_pnl,
		       COALESCE((SELECT SUM(l.remaining_qty) FROM market.position_lots l
		                 WHERE l.account_id=p.account_id AND l.symbol=p.symbol AND l.remaining_qty > 0), 0)::bigint,
		       COALESCE((SELECT SUM(l.cost_basis_remaining) FROM market.position_lots l
		                 WHERE l.account_id=p.account_id AND l.symbol=p.symbol AND l.remaining_qty > 0), 0)::bigint,
		       COALESCE(sd.close, ms.last_price, sd.prev_close, ms.prev_close)::bigint
		FROM market.positions p
		JOIN market.market_symbols ms ON ms.market_id=p.market_id AND ms.symbol=p.symbol
		LEFT JOIN market.symbol_days sd ON sd.market_id=p.market_id AND sd.symbol=p.symbol
		 AND sd.trade_date=(SELECT trade_date FROM market.markets WHERE id=$1)
		WHERE `+where+`
		ORDER BY p.symbol LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []PositionView{}
	for rows.Next() {
		var v PositionView
		var lotQty, costBasis int64
		var mark pgtype.Int8
		if err := rows.Scan(&v.Symbol, &v.DisplayName, &v.TotalQty, &v.AvailableQty, &v.FrozenQty, &v.LockedQty,
			&v.RealizedPnlCents, &lotQty, &costBasis, &mark); err != nil {
			return nil, "", err
		}
		v.CostBasisCents = costBasis
		if lotQty > 0 {
			v.AvgCostCents = (costBasis + lotQty/2) / lotQty
		}
		v.LastPrice = ni(mark)
		if mark.Valid {
			v.MarketValueCents = v.TotalQty * mark.Int64
		}
		v.UnrealizedPnlCents = v.MarketValueCents - costBasis
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		next = out[len(out)-1].Symbol
	}
	return out, next, nil
}

const orderPublicSelect = `
	SELECT o.id::text, o.client_order_id, o.market_id::text, o.symbol, o.side, o.order_type, o.tif,
	       o.price, o.qty, o.filled_qty, o.remaining_qty, o.avg_fill_price::text, o.status,
	       COALESCE(o.reject_code, ''), COALESCE(o.reject_reason, ''), o.origin,
	       o.created_at, o.updated_at, o.terminal_at, o.engine_seq,
	       COALESCE(r.cash_remaining, 0)::bigint, COALESCE(r.security_remaining, 0)::bigint
	FROM market.orders o LEFT JOIN market.reservations r ON r.order_id=o.id`

func scanOrderPublic(row pgx.Row) (OrderPublicView, error) {
	var v OrderPublicView
	var price, engineSeq, resCash, resSec pgtype.Int8
	var avg pgtype.Text
	var terminal pgtype.Timestamptz
	var created, updated time.Time
	if err := row.Scan(&v.OrderID, &v.ClientOrderID, &v.MarketID, &v.Symbol, &v.Side, &v.OrderType, &v.TIF,
		&price, &v.Qty, &v.FilledQty, &v.RemainingQty, &avg, &v.Status,
		&v.RejectCode, &v.RejectReason, &v.Origin,
		&created, &updated, &terminal, &engineSeq,
		&resCash, &resSec); err != nil {
		return OrderPublicView{}, err
	}
	v.Price = ni(price)
	v.AvgFillPrice = nt(avg)
	v.EngineSeq = ni(engineSeq)
	v.CreatedAt = formatTS(created)
	v.UpdatedAt = formatTS(updated)
	v.TerminalAt = nts(terminal)
	v.Reservation = ReservationView{CashCents: resCash.Int64, SecurityShares: resSec.Int64}
	v.Status = apiStatus(v.Status)
	v.StatusLabel = statusLabel(strings.ToUpper(v.Status))
	v.cursorTime = created
	return v, nil
}

// OrderPublicByID returns the public order view by id.
func (s *Service) OrderPublicByID(ctx context.Context, orderID string) (OrderPublicView, error) {
	if _, err := UUIDString(orderID); err != nil {
		return OrderPublicView{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	v, err := scanOrderPublic(s.Pool.QueryRow(ctx, orderPublicSelect+` WHERE o.id=$1`, uuidParam(orderID)))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return OrderPublicView{}, fmt.Errorf("%w: order %s", ErrNotFound, orderID)
		}
		return OrderPublicView{}, err
	}
	return v, nil
}

func (s *Service) orderEvents(ctx context.Context, orderID string) ([]OrderEventView, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT seq, event_type, from_status, to_status, trade_id::text, payload, engine_seq, created_at
		FROM market.order_events WHERE order_id=$1 ORDER BY seq`, uuidParam(orderID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OrderEventView{}
	for rows.Next() {
		var v OrderEventView
		var from, to, tradeID pgtype.Text
		var payload []byte
		var engineSeq pgtype.Int8
		var created time.Time
		if err := rows.Scan(&v.Seq, &v.EventType, &from, &to, &tradeID, &payload, &engineSeq, &created); err != nil {
			return nil, err
		}
		v.FromStatus = nt(from)
		v.ToStatus = nt(to)
		if v.FromStatus != nil {
			x := apiStatus(*v.FromStatus)
			v.FromStatus = &x
		}
		if v.ToStatus != nil {
			x := apiStatus(*v.ToStatus)
			v.ToStatus = &x
		}
		v.TradeID = nt(tradeID)
		v.Payload = append(json.RawMessage(nil), payload...)
		v.EngineSeq = ni(engineSeq)
		v.CreatedAt = formatTS(created)
		out = append(out, v)
	}
	return out, rows.Err()
}

// OrderDetailForUser returns an order + events only when it belongs to userID.
func (s *Service) OrderDetailForUser(ctx context.Context, orderID string, userID int64) (OrderDetailView, error) {
	if _, err := UUIDString(orderID); err != nil {
		return OrderDetailView{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	var exists bool
	if err := s.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM market.orders o JOIN market.accounts a ON a.id=o.account_id
			WHERE o.id=$1 AND a.user_id=$2)`, uuidParam(orderID), userID).Scan(&exists); err != nil {
		return OrderDetailView{}, err
	}
	if !exists {
		return OrderDetailView{}, fmt.Errorf("%w: order %s", ErrNotFound, orderID)
	}
	pub, err := s.OrderPublicByID(ctx, orderID)
	if err != nil {
		return OrderDetailView{}, err
	}
	events, err := s.orderEvents(ctx, orderID)
	if err != nil {
		return OrderDetailView{}, err
	}
	return OrderDetailView{OrderPublicView: pub, Events: events}, nil
}

// OrderEventsForUser returns the order timeline only when owned by userID.
func (s *Service) OrderEventsForUser(ctx context.Context, orderID string, userID int64) ([]OrderEventView, error) {
	detail, err := s.OrderDetailForUser(ctx, orderID, userID)
	if err != nil {
		return nil, err
	}
	return detail.Events, nil
}

// OrderOwnership returns the market / account / status of an order owned by userID.
func (s *Service) OrderOwnership(ctx context.Context, orderID string, userID int64) (marketID, accountID, status string, err error) {
	if _, err := UUIDString(orderID); err != nil {
		return "", "", "", fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if err := s.Pool.QueryRow(ctx, `
		SELECT o.market_id::text, o.account_id::text, o.status
		FROM market.orders o JOIN market.accounts a ON a.id=o.account_id
		WHERE o.id=$1 AND a.user_id=$2`, uuidParam(orderID), userID).Scan(&marketID, &accountID, &status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", "", "", fmt.Errorf("%w: order %s", ErrNotFound, orderID)
		}
		return "", "", "", err
	}
	return marketID, accountID, status, nil
}

// AccountOrders lists one account's orders with optional filters and cursor.
func (s *Service) AccountOrders(ctx context.Context, marketID, accountID, statusFilter, symbol, fromStr, toStr, cursor string, limit int) ([]OrderPublicView, string, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	args := []any{uuidParam(marketID), uuidParam(accountID)}
	where := ` WHERE o.market_id=$1 AND o.account_id=$2`
	if statusFilter != "" {
		codes := strings.Split(statusFilter, ",")
		phs := []string{}
		for _, c := range codes {
			c = strings.ToUpper(strings.TrimSpace(c))
			switch c {
			case "QUEUED", "OPEN", "PARTIALLY_FILLED", "PENDING_CANCEL", "FILLED", "CANCELLED", "EXPIRED", "REJECTED":
			default:
				return nil, "", fmt.Errorf("%w: invalid status %q", ErrInvalidRequest, c)
			}
			args = append(args, c)
			phs = append(phs, "$"+strconv.Itoa(len(args)))
		}
		where += ` AND o.status IN (` + strings.Join(phs, ",") + `)`
	}
	if symbol != "" {
		args = append(args, symbol)
		where += ` AND o.symbol=$` + strconv.Itoa(len(args))
	}
	if fromStr != "" {
		t, err := parseTimeBound(fromStr, false)
		if err != nil {
			return nil, "", fmt.Errorf("%w: invalid from", ErrInvalidRequest)
		}
		args = append(args, t)
		where += ` AND o.created_at >= $` + strconv.Itoa(len(args))
	}
	if toStr != "" {
		t, err := parseTimeBound(toStr, true)
		if err != nil {
			return nil, "", fmt.Errorf("%w: invalid to", ErrInvalidRequest)
		}
		args = append(args, t)
		where += ` AND o.created_at <= $` + strconv.Itoa(len(args))
	}
	if cursor != "" {
		t, id, err := decodeTimeIDCursor(cursor)
		if err != nil {
			return nil, "", err
		}
		args = append(args, t, uuidParam(id))
		where += ` AND (o.created_at, o.id) < ($` + strconv.Itoa(len(args)-1) + `, $` + strconv.Itoa(len(args)) + `)`
	}
	args = append(args, limit+1)
	rows, err := s.Pool.Query(ctx, orderPublicSelect+where+` ORDER BY o.created_at DESC, o.id DESC LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []OrderPublicView{}
	for rows.Next() {
		v, err := scanOrderPublic(rows)
		if err != nil {
			return nil, "", err
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		next = encodeTimeIDCursor(last.cursorTime, last.OrderID)
	}
	return out, next, nil
}

// AccountFills lists one account's fill details with optional symbol/date filters.
func (s *Service) AccountFills(ctx context.Context, marketID, accountID, symbol, cursor string, limit int) ([]FillView, string, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	args := []any{uuidParam(accountID), uuidParam(marketID)}
	where := ` WHERE f.account_id=$1 AND t.market_id=$2`
	if symbol != "" {
		args = append(args, symbol)
		where += ` AND t.symbol=$3`
	}
	if cursor != "" {
		t, id, err := decodeTimeIDCursor(cursor)
		if err != nil {
			return nil, "", err
		}
		args = append(args, t, uuidParam(id))
		where += ` AND (f.created_at, f.id) < ($` + strconv.Itoa(len(args)-1) + `, $` + strconv.Itoa(len(args)) + `)`
	}
	args = append(args, limit+1)
	rows, err := s.Pool.Query(ctx, `
		SELECT f.id::text, f.trade_id::text, f.order_id::text, t.symbol, f.side, f.price, f.qty,
		       f.commission, f.stamp_tax, f.cash_amount, f.settlement_status, t.aggressor_side,
		       t.trade_date::text, f.created_at, f.settled_at
		FROM market.order_fills f JOIN market.trades t ON t.id=f.trade_id`+where+`
		ORDER BY f.created_at DESC, f.id DESC LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []FillView{}
	for rows.Next() {
		var v FillView
		var created time.Time
		var settled pgtype.Timestamptz
		if err := rows.Scan(&v.FillID, &v.TradeID, &v.OrderID, &v.Symbol, &v.Side, &v.Price, &v.Qty,
			&v.CommissionCents, &v.StampTaxCents, &v.CashAmountCents, &v.SettlementStatus, &v.AggressorSide,
			&v.TradeDate, &created, &settled); err != nil {
			return nil, "", err
		}
		v.CreatedAt = formatTS(created)
		v.SettledAt = nts(settled)
		v.cursorTime = created
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		next = encodeTimeIDCursor(last.cursorTime, last.FillID)
	}
	return out, next, nil
}

// AccountLedger lists ledger transactions affecting an account with entry summaries.
func (s *Service) AccountLedger(ctx context.Context, marketID, accountID, txType, cursor string, limit int) ([]LedgerTxView, string, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	args := []any{uuidParam(marketID), uuidParam(accountID)}
	where := ` WHERE lt.market_id=$1 AND la.account_id=$2`
	if txType != "" {
		args = append(args, txType)
		where += ` AND lt.tx_type=$3`
	}
	if cursor != "" {
		t, id, err := decodeTimeIDCursor(cursor)
		if err != nil {
			return nil, "", err
		}
		args = append(args, t, uuidParam(id))
		where += ` AND (lt.created_at, lt.id) < ($` + strconv.Itoa(len(args)-1) + `, $` + strconv.Itoa(len(args)) + `)`
	}
	args = append(args, limit+1)
	rows, err := s.Pool.Query(ctx, `
		SELECT lt.id::text, lt.tx_type, lt.ref_type, lt.ref_id, lt.created_at,
		       json_agg(json_build_object(
		         'asset_type', la.asset_type,
		         'symbol', la.symbol,
		         'bucket', le.bucket,
		         'delta', le.delta) ORDER BY le.line_no) AS entries
		FROM market.ledger_tx lt
		JOIN market.ledger_entries le ON le.tx_id=lt.id
		JOIN market.ledger_accounts la ON la.id=le.ledger_account_id`+where+`
		GROUP BY lt.id
		ORDER BY lt.created_at DESC, lt.id DESC LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []LedgerTxView{}
	for rows.Next() {
		var v LedgerTxView
		var created time.Time
		var entries []byte
		if err := rows.Scan(&v.TxID, &v.TxType, &v.RefType, &v.RefID, &created, &entries); err != nil {
			return nil, "", err
		}
		v.CreatedAt = formatTS(created)
		if err := json.Unmarshal(entries, &v.Entries); err != nil {
			return nil, "", err
		}
		if v.Entries == nil {
			v.Entries = []LedgerEntryView{}
		}
		v.cursorTime = created
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		next = encodeTimeIDCursor(last.cursorTime, last.TxID)
	}
	return out, next, nil
}

// AccountEquity reads daily equity snapshots for an account.
func (s *Service) AccountEquity(ctx context.Context, marketID, accountID, fromStr, toStr string, limit int) ([]EquityPointView, error) {
	if limit <= 0 {
		limit = 200
	}
	if limit > 500 {
		limit = 500
	}
	args := []any{uuidParam(marketID), uuidParam(accountID)}
	where := ` WHERE market_id=$1 AND account_id=$2`
	if fromStr != "" {
		if _, err := parseDate(fromStr); err != nil {
			return nil, fmt.Errorf("%w: invalid from date", ErrInvalidRequest)
		}
		args = append(args, pgDateParam(fromStr))
		where += ` AND trade_date >= $` + strconv.Itoa(len(args))
	}
	if toStr != "" {
		if _, err := parseDate(toStr); err != nil {
			return nil, fmt.Errorf("%w: invalid to date", ErrInvalidRequest)
		}
		args = append(args, pgDateParam(toStr))
		where += ` AND trade_date <= $` + strconv.Itoa(len(args))
	}
	args = append(args, limit)
	rows, err := s.Pool.Query(ctx, `
		SELECT trade_date::text, cash_available, cash_frozen, market_value, equity, net_deposits,
		       active_days, absolute_return_pct::text, normalized_return_pct::text, sample_sufficient,
		       peak_equity, drawdown_pct::text, fees_paid, turnover, sharpe::text, win_rate::text
		FROM market.account_equity_daily`+where+`
		ORDER BY trade_date LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EquityPointView{}
	for rows.Next() {
		var v EquityPointView
		var abs, norm, draw, sharpe, win pgtype.Text
		var peak pgtype.Int8
		if err := rows.Scan(&v.TradeDate, &v.CashAvailableCents, &v.CashFrozenCents, &v.MarketValueCents,
			&v.EquityCents, &v.NetDepositsCents, &v.ActiveDays, &abs, &norm, &v.SampleSufficient,
			&peak, &draw, &v.FeesPaidCents, &v.TurnoverCents, &sharpe, &win); err != nil {
			return nil, err
		}
		v.AbsoluteReturn = nt(abs)
		v.NormalizedReturn = nt(norm)
		v.PeakEquityCents = ni(peak)
		v.Drawdown = nt(draw)
		v.Sharpe = nt(sharpe)
		v.WinRate = nt(win)
		out = append(out, v)
	}
	return out, rows.Err()
}

// UserSeasons aggregates a user's cross-season performance.
func (s *Service) UserSeasons(ctx context.Context, userID int64) ([]SeasonPerformanceView, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT m.id::text, m.name, m.season_no, m.season_label, m.status,
		       m.start_date::text, m.end_date::text, a.id::text, a.entry_trade_date::text,
		       COALESCE(sb.strategy_id::text, ''), COALESCE(sb.strategy_version, 0),
		       m.settlement_id::text
		FROM market.accounts a
		JOIN market.markets m ON m.id=a.market_id
		LEFT JOIN LATERAL (
			SELECT strategy_id, strategy_version FROM market.strategy_bindings b
			WHERE b.account_id=a.id ORDER BY (b.status='active') DESC, b.created_at DESC LIMIT 1
		) sb ON true
		WHERE a.user_id=$1 ORDER BY m.season_no DESC, m.created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	type row struct {
		view     SeasonPerformanceView
		account  string
		strategy string
		version  int
	}
	var list []row
	for rows.Next() {
		var r row
		var settlementID pgtype.Text
		if err := rows.Scan(&r.view.MarketID, &r.view.Name, &r.view.SeasonNo, &r.view.SeasonLabel, &r.view.Status,
			&r.view.StartDate, &r.view.EndDate, &r.account, &r.view.EntryTradeDate,
			&r.strategy, &r.version, &settlementID); err != nil {
			rows.Close()
			return nil, err
		}
		r.view.SettlementID = nt(settlementID)
		list = append(list, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]SeasonPerformanceView, 0, len(list))
	for _, r := range list {
		v := r.view
		sum, err := s.AccountSummary(ctx, v.MarketID, r.account)
		if err != nil {
			return nil, err
		}
		v.InitialCapitalCents = sum.InitialCapitalCents
		v.EquityCents = sum.EquityCents
		v.AbsoluteReturn = sum.AbsoluteReturn
		v.NormalizedReturn = sum.NormalizedReturn
		v.ActiveDays = sum.ActiveDays
		v.SeasonDays = sum.SeasonDays
		v.SampleSufficient = sum.SampleSufficient
		v.EntryTradeDate = sum.EntryTradeDate
		// Latest daily snapshot metrics when available.
		var draw, sharpe, win pgtype.Text
		var turnover, fees int64
		err = s.Pool.QueryRow(ctx, `
			SELECT drawdown_pct::text, sharpe::text, win_rate::text, turnover, fees_paid
			FROM market.account_equity_daily
			WHERE market_id=$1 AND account_id=$2 ORDER BY trade_date DESC LIMIT 1`,
			uuidParam(v.MarketID), uuidParam(r.account)).Scan(&draw, &sharpe, &win, &turnover, &fees)
		if err == nil {
			v.Drawdown = nt(draw)
			v.Sharpe = nt(sharpe)
			v.WinRate = nt(win)
			v.TurnoverCents = turnover
			v.FeesPaidCents = fees
		}
		if r.strategy != "" {
			sid := r.strategy
			v.StrategyID = &sid
			sv := r.version
			v.StrategyVersion = &sv
		}
		out = append(out, v)
	}
	return out, nil
}

// Leaderboard computes the live leaderboard sorted by metric with sample
// sufficiency handling (sufficient ranked, insufficient appended).
func (s *Service) Leaderboard(ctx context.Context, marketID, metric string) (LeaderboardView, error) {
	switch metric {
	case "", "normalized_return", "absolute_return", "risk_adjusted":
	default:
		return LeaderboardView{}, fmt.Errorf("%w: invalid metric %q", ErrInvalidRequest, metric)
	}
	if metric == "" {
		metric = "normalized_return"
	}
	var mktStatus string
	if err := s.Pool.QueryRow(ctx, `SELECT status FROM market.markets WHERE id=$1`,
		uuidParam(marketID)).Scan(&mktStatus); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return LeaderboardView{}, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return LeaderboardView{}, err
	}
	if mktStatus == "settled" || mktStatus == "archived" {
		var rowsRaw []byte
		var generated time.Time
		err := s.Pool.QueryRow(ctx, `
			SELECT rows, generated_at FROM market.leaderboard_snapshots
			WHERE market_id=$1 AND scope='season_final'
			ORDER BY generated_at DESC LIMIT 1`, uuidParam(marketID)).Scan(&rowsRaw, &generated)
		if err == nil {
			var snapRows []LeaderboardRow
			if err := json.Unmarshal(rowsRaw, &snapRows); err != nil {
				return LeaderboardView{}, err
			}
			ranked := rankLeaderboardRows(snapRows, metric)
			view := LeaderboardView{MarketID: marketID, Metric: metric, GeneratedAt: formatTS(generated), Items: ranked}
			for _, r := range ranked {
				if r.SampleSufficient {
					view.SufficientCount++
				} else {
					view.InsufficientCount++
				}
			}
			return view, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return LeaderboardView{}, err
		}
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT a.id::text, a.owner_type, a.display_name,
		       COALESCE(ap.identity, ''), COALESCE(ap.style, ''), COALESCE(ap.name, '')
		FROM market.accounts a
		LEFT JOIN market.ai_participants ap ON ap.account_id=a.id
		WHERE a.market_id=$1 AND a.owner_type IN ('user','ai')
		ORDER BY a.id`, uuidParam(marketID))
	if err != nil {
		return LeaderboardView{}, err
	}
	type acct struct {
		id, ownerType, display, identity, style, aiName string
	}
	var accounts []acct
	for rows.Next() {
		var a acct
		if err := rows.Scan(&a.id, &a.ownerType, &a.display, &a.identity, &a.style, &a.aiName); err != nil {
			rows.Close()
			return LeaderboardView{}, err
		}
		accounts = append(accounts, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return LeaderboardView{}, err
	}
	view := LeaderboardView{MarketID: marketID, Metric: metric, GeneratedAt: formatTS(time.Now().UTC())}
	for _, a := range accounts {
		sum, err := s.AccountSummary(ctx, marketID, a.id)
		if err != nil {
			return LeaderboardView{}, err
		}
		row := LeaderboardRow{
			AccountID: a.id, OwnerType: a.ownerType, DisplayName: a.aiName,
			AIIdentity: a.identity, AIStyle: a.style,
			AbsoluteReturn: sum.AbsoluteReturn, NormalizedReturn: sum.NormalizedReturn,
			ActiveDays: sum.ActiveDays, SeasonDays: sum.SeasonDays,
			SampleSufficient: sum.SampleSufficient, EquityCents: sum.EquityCents,
		}
		if row.OwnerType == "user" {
			row.OwnerType = "human"
			row.DisplayName = a.display
		}
		if row.DisplayName == "" {
			row.DisplayName = a.display
		}
		var draw, sharpe, win pgtype.Text
		err = s.Pool.QueryRow(ctx, `
			SELECT drawdown_pct::text, sharpe::text, win_rate::text, turnover, fees_paid
			FROM market.account_equity_daily
			WHERE market_id=$1 AND account_id=$2 ORDER BY trade_date DESC LIMIT 1`,
			uuidParam(marketID), uuidParam(a.id)).Scan(&draw, &sharpe, &win, &row.TurnoverCents, &row.FeesPaidCents)
		if err == nil {
			row.Drawdown = nt(draw)
			row.Sharpe = nt(sharpe)
			row.WinRate = nt(win)
		}
		view.Items = append(view.Items, row)
	}
	view.Items = rankLeaderboardRows(view.Items, metric)
	for _, r := range view.Items {
		if r.SampleSufficient {
			view.SufficientCount++
		} else {
			view.InsufficientCount++
		}
	}
	return view, nil
}

// Participants lists public participant summaries (no PII / seeds / configs).
func (s *Service) Participants(ctx context.Context, marketID, cursor string, limit int) ([]ParticipantView, string, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	args := []any{uuidParam(marketID)}
	where := ` WHERE a.market_id=$1 AND a.owner_type IN ('user','ai')`
	if cursor != "" {
		if _, err := UUIDString(cursor); err != nil {
			return nil, "", fmt.Errorf("%w: invalid cursor", ErrInvalidRequest)
		}
		args = append(args, uuidParam(cursor))
		where += ` AND a.id > $2`
	}
	args = append(args, limit+1)
	rows, err := s.Pool.Query(ctx, `
		SELECT a.id::text, a.owner_type, a.display_name, COALESCE(ap.identity, ''), COALESCE(ap.style, ''),
		       COALESCE(ap.name, ''), a.status, a.entered_at
		FROM market.accounts a
		LEFT JOIN market.ai_participants ap ON ap.account_id=a.id`+where+`
		ORDER BY a.id LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []ParticipantView{}
	for rows.Next() {
		var v ParticipantView
		var aiName string
		var entered time.Time
		if err := rows.Scan(&v.AccountID, &v.OwnerType, &v.DisplayName, &v.AIIdentity, &v.AIStyle, &aiName, &v.Status, &entered); err != nil {
			return nil, "", err
		}
		if aiName != "" {
			v.DisplayName = aiName
		}
		if v.OwnerType == "user" {
			v.OwnerType = "human"
		}
		v.EnteredAt = formatTS(entered)
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		next = out[len(out)-1].AccountID
	}
	return out, next, nil
}

// SettlementReport returns the immutable season settlement report.
func (s *Service) SettlementReport(ctx context.Context, marketID string) (SettlementReportView, error) {
	if _, err := UUIDString(marketID); err != nil {
		return SettlementReportView{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	var status string
	if err := s.Pool.QueryRow(ctx, `SELECT status FROM market.markets WHERE id=$1`,
		uuidParam(marketID)).Scan(&status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SettlementReportView{}, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return SettlementReportView{}, err
	}
	if status != "settled" && status != "archived" {
		return SettlementReportView{}, ErrSeasonNotSettled
	}
	var v SettlementReportView
	var report []byte
	var settled time.Time
	var board, recon pgtype.Text
	err := s.Pool.QueryRow(ctx, `
		SELECT id::text, market_id::text, season_no, start_date::text, end_date::text, settled_at,
		       report, report_hash, leaderboard_snapshot_id::text, reconciliation_run_id::text, generated_by
		FROM market.season_settlements WHERE market_id=$1`, uuidParam(marketID)).Scan(
		&v.SettlementID, &v.MarketID, &v.SeasonNo, &v.StartDate, &v.EndDate, &settled,
		&report, &v.ReportHash, &board, &recon, &v.GeneratedBy)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SettlementReportView{}, fmt.Errorf("%w: settlement for market %s", ErrNotFound, marketID)
		}
		return SettlementReportView{}, err
	}
	v.SettledAt = formatTS(settled)
	v.Report = append(json.RawMessage(nil), report...)
	v.LeaderboardSnapshotID = nt(board)
	v.ReconciliationRunID = nt(recon)
	return v, nil
}

// ListAdjustmentRequests lists admin adjustment requests newest first.
func (s *Service) ListAdjustmentRequests(ctx context.Context, marketID, accountID, cursor string, limit int) ([]AdjustmentRequestView, string, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	args := []any{uuidParam(marketID)}
	where := ` WHERE market_id=$1`
	if accountID != "" {
		if _, err := UUIDString(accountID); err != nil {
			return nil, "", fmt.Errorf("%w: invalid account_id", ErrInvalidRequest)
		}
		args = append(args, uuidParam(accountID))
		where += ` AND target_account_id=$` + strconv.Itoa(len(args))
	}
	if cursor != "" {
		t, id, err := decodeTimeIDCursor(cursor)
		if err != nil {
			return nil, "", err
		}
		args = append(args, t, uuidParam(id))
		where += ` AND (requested_at, id) < ($` + strconv.Itoa(len(args)-1) + `, $` + strconv.Itoa(len(args)) + `)`
	}
	args = append(args, limit+1)
	rows, err := s.Pool.Query(ctx, `
		SELECT id::text, market_id::text, target_account_id::text, target_ledger_account_id::text,
		       contra_ledger_account_id::text, adjustment_type, asset_type, symbol, delta_amount, reason,
		       related_ref_type, related_ref_id, before_balance, after_balance, requested_by, requested_at,
		       idempotency_key, status, executed_tx_id::text, executed_at, approval_required, approval_status
		FROM market.adjustment_requests`+where+`
		ORDER BY requested_at DESC, id DESC LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []AdjustmentRequestView{}
	for rows.Next() {
		var v AdjustmentRequestView
		var symbol, execTx, apprStatus pgtype.Text
		var reqBy pgtype.Int8
		var reqAt time.Time
		var execAt pgtype.Timestamptz
		var before, after []byte
		if err := rows.Scan(&v.ID, &v.MarketID, &v.TargetAccountID, &v.TargetLedgerAccountID,
			&v.ContraLedgerAccountID, &v.AdjustmentType, &v.AssetType, &symbol, &v.DeltaCents, &v.Reason,
			&v.RelatedRefType, &v.RelatedRefID, &before, &after, &reqBy, &reqAt,
			&v.IdempotencyKey, &v.Status, &execTx, &execAt, &v.ApprovalRequired, &apprStatus); err != nil {
			return nil, "", err
		}
		v.Symbol = nt(symbol)
		v.BeforeBalance = append(json.RawMessage(nil), before...)
		v.AfterBalance = append(json.RawMessage(nil), after...)
		v.RequestedBy = ni(reqBy)
		v.RequestedAt = formatTS(reqAt)
		v.ExecutedTxID = nt(execTx)
		v.ExecutedAt = nts(execAt)
		v.ApprovalStatus = nt(apprStatus)
		v.cursorTime = reqAt
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		next = encodeTimeIDCursor(last.cursorTime, last.ID)
	}
	return out, next, nil
}

// QuerySurveillance returns daily surveillance metrics and alerts.
func (s *Service) QuerySurveillance(ctx context.Context, marketID, tradeDate, accountID, cursor string, limit int) (SurveillanceQueryView, error) {
	if _, err := UUIDString(marketID); err != nil {
		return SurveillanceQueryView{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 200 {
		limit = 200
	}
	view := SurveillanceQueryView{MarketID: marketID, TradeDate: tradeDate, Items: []SurveillanceDailyView{}, Alerts: []SurveillanceAlertView{}}
	args := []any{uuidParam(marketID)}
	where := ` WHERE market_id=$1`
	if tradeDate != "" {
		if _, err := parseDate(tradeDate); err != nil {
			return SurveillanceQueryView{}, fmt.Errorf("%w: invalid trade_date", ErrInvalidRequest)
		}
		args = append(args, pgDateParam(tradeDate))
		where += ` AND trade_date=$` + strconv.Itoa(len(args))
	}
	if accountID != "" {
		if _, err := UUIDString(accountID); err != nil {
			return SurveillanceQueryView{}, fmt.Errorf("%w: invalid account_id", ErrInvalidRequest)
		}
		args = append(args, uuidParam(accountID))
		where += ` AND account_id=$` + strconv.Itoa(len(args))
	}
	if cursor != "" {
		if _, err := UUIDString(cursor); err != nil {
			return SurveillanceQueryView{}, fmt.Errorf("%w: invalid cursor", ErrInvalidRequest)
		}
		args = append(args, uuidParam(cursor))
		where += ` AND account_id > $` + strconv.Itoa(len(args))
	}
	args = append(args, limit+1)
	rows, err := s.Pool.Query(ctx, `
		SELECT account_id::text, trade_date::text, order_count, cancel_count, cancel_rate::text, trade_count,
		       volume, max_order_value, max_position_ratio::text, max_symbol_position_ratio::text,
		       max_symbol_participation::text, self_trade_attempt_count, alerts
		FROM market.surveillance_daily`+where+`
		ORDER BY account_id, trade_date DESC LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return SurveillanceQueryView{}, err
	}
	for rows.Next() {
		var v SurveillanceDailyView
		var alerts []byte
		if err := rows.Scan(&v.AccountID, &v.TradeDate, &v.OrderCount, &v.CancelCount, &v.CancelRate, &v.TradeCount,
			&v.Volume, &v.MaxOrderValue, &v.MaxPositionRatio, &v.MaxSymbolPositionRatio, &v.MaxSymbolParticipation,
			&v.SelfTradeAttempts, &alerts); err != nil {
			rows.Close()
			return SurveillanceQueryView{}, err
		}
		_ = json.Unmarshal(alerts, &v.Alerts)
		if v.Alerts == nil {
			v.Alerts = []string{}
		}
		view.Items = append(view.Items, v)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return SurveillanceQueryView{}, err
	}
	if len(view.Items) > limit {
		view.Items = view.Items[:limit]
		view.NextCursor = view.Items[len(view.Items)-1].AccountID
	}
	aArgs := []any{uuidParam(marketID)}
	aWhere := ` WHERE a.market_id=$1`
	if accountID != "" {
		aArgs = append(aArgs, uuidParam(accountID))
		aWhere += ` AND a.account_id=$2`
	}
	aRows, err := s.Pool.Query(ctx, `
		SELECT a.id, a.account_id::text, a.symbol, a.alert_type, a.severity, a.detail, a.action_taken, a.created_at
		FROM market.surveillance_alerts a`+aWhere+`
		ORDER BY a.created_at DESC, a.id DESC LIMIT 200`, aArgs...)
	if err != nil {
		return SurveillanceQueryView{}, err
	}
	defer aRows.Close()
	for aRows.Next() {
		var v SurveillanceAlertView
		var symbol pgtype.Text
		var detail []byte
		var created time.Time
		if err := aRows.Scan(&v.ID, &v.AccountID, &symbol, &v.AlertType, &v.Severity, &detail, &v.ActionTaken, &created); err != nil {
			return SurveillanceQueryView{}, err
		}
		v.Symbol = nt(symbol)
		v.Detail = append(json.RawMessage(nil), detail...)
		v.CreatedAt = formatTS(created)
		view.Alerts = append(view.Alerts, v)
	}
	return view, aRows.Err()
}

// GetReconciliationRun returns one reconciliation run and its breaks.
func (s *Service) GetReconciliationRun(ctx context.Context, runID string) (ReconciliationRunView, error) {
	if _, err := UUIDString(runID); err != nil {
		return ReconciliationRunView{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	var v ReconciliationRunView
	var tradeDate pgtype.Text
	var summary []byte
	var started time.Time
	var finished pgtype.Timestamptz
	err := s.Pool.QueryRow(ctx, `
		SELECT id::text, market_id::text, trade_date::text, scope, status, summary, triggered_by, started_at, finished_at
		FROM market.reconciliation_runs WHERE id=$1`, uuidParam(runID)).Scan(
		&v.ID, &v.MarketID, &tradeDate, &v.Scope, &v.Status, &summary, &v.TriggeredBy, &started, &finished)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ReconciliationRunView{}, fmt.Errorf("%w: reconciliation %s", ErrNotFound, runID)
		}
		return ReconciliationRunView{}, err
	}
	v.TradeDate = nt(tradeDate)
	v.Summary = append(json.RawMessage(nil), summary...)
	v.StartedAt = formatTS(started)
	v.FinishedAt = nts(finished)
	rows, err := s.Pool.Query(ctx, `
		SELECT id, check_name, severity, entity_type, entity_id, expected, actual, detail, status,
		       resolution_type, resolution_note, resolved_at
		FROM market.reconciliation_breaks WHERE run_id=$1 ORDER BY id`, uuidParam(runID))
	if err != nil {
		return ReconciliationRunView{}, err
	}
	defer rows.Close()
	v.Breaks = []ReconciliationBreakView{}
	for rows.Next() {
		var b ReconciliationBreakView
		var expected, actual, detail []byte
		var resType pgtype.Text
		var resolvedAt pgtype.Timestamptz
		if err := rows.Scan(&b.ID, &b.CheckName, &b.Severity, &b.EntityType, &b.EntityID, &expected, &actual, &detail, &b.Status,
			&resType, &b.ResolutionNote, &resolvedAt); err != nil {
			return ReconciliationRunView{}, err
		}
		b.Expected = append(json.RawMessage(nil), expected...)
		b.Actual = append(json.RawMessage(nil), actual...)
		b.Detail = append(json.RawMessage(nil), detail...)
		b.ResolutionType = nt(resType)
		b.ResolvedAt = nts(resolvedAt)
		v.Breaks = append(v.Breaks, b)
	}
	return v, rows.Err()
}

// EngineStatus returns shard lease / journal / queue status for a market.
func (s *Service) EngineStatus(ctx context.Context, marketID string) (EngineStatusView, error) {
	if _, err := UUIDString(marketID); err != nil {
		return EngineStatusView{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	var v EngineStatusView
	v.MarketID = marketID
	if err := s.Pool.QueryRow(ctx, `
		SELECT status, phase, trade_date::text FROM market.markets WHERE id=$1`,
		uuidParam(marketID)).Scan(&v.Status, &v.Phase, &v.TradeDate); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return EngineStatusView{}, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return EngineStatusView{}, err
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT DISTINCT shard_id FROM market.market_symbols WHERE market_id=$1 ORDER BY shard_id`,
		uuidParam(marketID))
	if err != nil {
		return EngineStatusView{}, err
	}
	var shards []int
	for rows.Next() {
		var sh int
		if err := rows.Scan(&sh); err != nil {
			rows.Close()
			return EngineStatusView{}, err
		}
		shards = append(shards, sh)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return EngineStatusView{}, err
	}
	for _, sh := range shards {
		st := ShardStatusView{ShardID: sh}
		var leader pgtype.Text
		var epoch pgtype.Int8
		var expires pgtype.Timestamptz
		err := s.Pool.QueryRow(ctx, `
			SELECT leader_id, epoch, expires_at FROM market.shard_leases
			WHERE shard_id=$1 AND market_id=$2`, sh, uuidParam(marketID)).Scan(&leader, &epoch, &expires)
		if err == nil {
			st.LeaderID = leader.String
			st.Epoch = epoch.Int64
			st.LeaseExpiresAt = nts(expires)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return EngineStatusView{}, err
		}
		var lastSeq pgtype.Int8
		_ = s.Pool.QueryRow(ctx, `
			SELECT MAX(seq) FROM market.engine_journal WHERE market_id=$1 AND shard_id=$2`,
			uuidParam(marketID), sh).Scan(&lastSeq)
		st.LastSeq = lastSeq.Int64
		_ = s.Pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM market.engine_commands
			WHERE market_id=$1 AND shard_id=$2 AND status='pending'`,
			uuidParam(marketID), sh).Scan(&st.PendingCommands)
		v.Shards = append(v.Shards, st)
	}
	if v.Shards == nil {
		v.Shards = []ShardStatusView{}
	}
	_ = s.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.settlement_tasks WHERE market_id=$1 AND status='pending'`,
		uuidParam(marketID)).Scan(&v.PendingSettlementTasks)
	_ = s.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM market.settlement_tasks WHERE market_id=$1 AND status='failed'`,
		uuidParam(marketID)).Scan(&v.FailedSettlementTasks)
	v.GeneratedAt = formatTS(time.Now().UTC())
	return v, nil
}

// GetStrategyBinding loads a strategy binding row.
func (s *Service) GetStrategyBinding(ctx context.Context, bindingID string) (StrategyBindingView, error) {
	var v StrategyBindingView
	var params []byte
	var created time.Time
	var revoked pgtype.Timestamptz
	err := s.Pool.QueryRow(ctx, `
		SELECT id::text, market_id::text, account_id::text, strategy_id::text, strategy_version,
		       backtest_run_id::text, mode, decision_time, params, status, created_at, revoked_at
		FROM market.strategy_bindings WHERE id=$1`, uuidParam(bindingID)).Scan(
		&v.BindingID, &v.MarketID, &v.AccountID, &v.StrategyID, &v.StrategyVersion,
		&v.BacktestRunID, &v.Mode, &v.DecisionTime, &params, &v.Status, &created, &revoked)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return StrategyBindingView{}, fmt.Errorf("%w: strategy binding %s", ErrNotFound, bindingID)
		}
		return StrategyBindingView{}, err
	}
	v.Params = append(json.RawMessage(nil), params...)
	v.CreatedAt = formatTS(created)
	v.RevokedAt = nts(revoked)
	return v, nil
}
