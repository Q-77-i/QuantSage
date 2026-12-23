// Package domain contains the pure, deterministic P6-Sm market rules and
// accounting kernel. It has no database, network, or clock dependencies so the
// same code can be replayed by the matching engine and checked against the S0
// golden vectors.
package domain

import (
	"errors"
	"fmt"
)

// Date is an ISO-8601 calendar date (YYYY-MM-DD). Lexicographic comparison is
// chronological for this format; the calendar itself is supplied by the caller.
type Date string

// LotSize and TickSizeCents are the A-share simulation trading units.
const (
	LotSize       int64 = 100
	TickSizeCents int64 = 1
)

// S0-frozen participant and policy constants (see docs/specs/P6-Sm.md §2.3/§2.6).
const (
	SeasonWeeksDefault              = 8
	DefaultLeaderboardMetric        = "normalized_return"
	DecisionTimePreOpen             = "pre_open"
	SelfTradePolicy                 = "cancel_passive"
	LLMAllowedForAI                 = false
	MinActiveDays                   = 5
	MinActiveRatioNumerator         = 1
	MinActiveRatioDenominator       = 10
	HumanInitialCapitalCents  int64 = 100_000_000 // 1,000,000.00 CNY
)

type Side string

const (
	SideBuy  Side = "buy"
	SideSell Side = "sell"
)

func (s Side) Valid() bool { return s == SideBuy || s == SideSell }

type OrderType string

const (
	OrderTypeLimit  OrderType = "limit"
	OrderTypeMarket OrderType = "market"
)

func (t OrderType) Valid() bool { return t == OrderTypeLimit || t == OrderTypeMarket }

type TIF string

const (
	TIFDay TIF = "day"
	TIFIOC TIF = "ioc"
)

func (t TIF) Valid() bool { return t == TIFDay || t == TIFIOC }

type OrderStatus string

const (
	StatusQueued          OrderStatus = "QUEUED"
	StatusOpen            OrderStatus = "OPEN"
	StatusPartiallyFilled OrderStatus = "PARTIALLY_FILLED"
	StatusPendingCancel   OrderStatus = "PENDING_CANCEL"
	StatusFilled          OrderStatus = "FILLED"
	StatusCancelled       OrderStatus = "CANCELLED"
	StatusExpired         OrderStatus = "EXPIRED"
	StatusRejected        OrderStatus = "REJECTED"
)

func (s OrderStatus) IsTerminal() bool {
	switch s {
	case StatusFilled, StatusCancelled, StatusExpired, StatusRejected:
		return true
	default:
		return false
	}
}

func (s OrderStatus) Valid() bool {
	switch s {
	case StatusQueued, StatusOpen, StatusPartiallyFilled, StatusPendingCancel,
		StatusFilled, StatusCancelled, StatusExpired, StatusRejected:
		return true
	default:
		return false
	}
}

type OrderEvent string

const (
	EventAcceptOpen      OrderEvent = "ACCEPT_OPEN"
	EventAcceptPartial   OrderEvent = "ACCEPT_PARTIAL"
	EventAcceptFull      OrderEvent = "ACCEPT_FULL"
	EventAcceptIOCCancel OrderEvent = "ACCEPT_IOC_CANCEL"
	EventEngineReject    OrderEvent = "ENGINE_REJECT"
	EventCancelRequest   OrderEvent = "CANCEL_REQUEST"
	EventPartialFill     OrderEvent = "PARTIAL_FILL"
	EventFullFill        OrderEvent = "FULL_FILL"
	EventCancelExecute   OrderEvent = "CANCEL_EXECUTE"
	EventExpire          OrderEvent = "EXPIRE"
	EventHaltCancel      OrderEvent = "HALT_CANCEL"
	EventSelfTradeCancel OrderEvent = "SELF_TRADE_CANCEL"
)

type RejectCode string

const (
	RejectT1             RejectCode = "REJECT_T1"
	RejectLimitUp        RejectCode = "REJECT_LIMIT_UP"
	RejectLimitDown      RejectCode = "REJECT_LIMIT_DOWN"
	RejectSuspended      RejectCode = "REJECT_SUSPENDED"
	RejectLot            RejectCode = "REJECT_LOT"
	RejectSymbolDisabled RejectCode = "REJECT_SYMBOL_DISABLED"
	RejectPriceBand      RejectCode = "REJECT_PRICE_BAND"
	RejectInsufficient   RejectCode = "REJECT_INSUFFICIENT"
	RejectInvalidState   RejectCode = "REJECT_INVALID_STATE"
	RejectInvalidOrder   RejectCode = "REJECT_INVALID_ORDER"
	RejectRiskLimit      RejectCode = "REJECT_RISK_LIMIT"
)

// RejectError carries a stable machine-readable reject code.
type RejectError struct {
	Code    RejectCode
	Message string
}

func (e *RejectError) Error() string {
	if e.Message == "" {
		return string(e.Code)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func reject(code RejectCode, message string) error {
	return &RejectError{Code: code, Message: message}
}

// RejectCodeOf extracts a RejectCode from an error chain.
func RejectCodeOf(err error) (RejectCode, bool) {
	var target *RejectError
	if errors.As(err, &target) {
		return target.Code, true
	}
	return "", false
}

// AI participant labels (S0 frozen): display as "AI {identity}·{style}".
var identityLabels = map[string]string{
	"retail":         "散户",
	"institution":    "机构",
	"fund":           "基金",
	"capital_player": "资本玩家",
	"market_maker":   "做市商",
}

var styleLabels = map[string]string{
	"conservative": "保守型",
	"steady":       "稳健型",
	"aggressive":   "激进型",
	"trend":        "趋势型",
	"contrarian":   "逆向型",
	"speculative":  "投机型",
}

// DisplayName renders the stable public label for an AI participant. index is
// 0 for no suffix, or a positive 1-based participant number rendered as #NN.
func DisplayName(identity, style string, index int) (string, error) {
	identityLabel, ok := identityLabels[identity]
	if !ok {
		return "", fmt.Errorf("unknown AI identity %q", identity)
	}
	styleLabel, ok := styleLabels[style]
	if !ok {
		return "", fmt.Errorf("unknown AI style %q", style)
	}
	name := fmt.Sprintf("AI %s·%s", identityLabel, styleLabel)
	if index > 0 {
		name = fmt.Sprintf("%s #%02d", name, index)
	}
	return name, nil
}
