// Package engine implements the deterministic single-writer matching engine
// for one P6-Sm market shard set: continuous price-time order books, opening
// and closing call auctions, cancel_passive self-trade prevention, market/IOC
// orders, phase handling, and a replayable command journal with canonical
// snapshots. It never touches the ledger; it emits settlement tasks for the
// settler to apply idempotently.
package engine

import "quantsage/market/internal/domain"

type Phase string

const (
	PhasePreOpen        Phase = "pre_open"
	PhaseOpeningAuction Phase = "opening_auction"
	PhaseContinuous     Phase = "continuous"
	PhaseLunchBreak     Phase = "lunch_break"
	PhaseClosingAuction Phase = "closing_auction"
	PhaseClosed         Phase = "closed"
)

func (p Phase) Valid() bool {
	switch p {
	case PhasePreOpen, PhaseOpeningAuction, PhaseContinuous, PhaseLunchBreak, PhaseClosingAuction, PhaseClosed:
		return true
	default:
		return false
	}
}

func phaseAcceptsOrders(p Phase) bool {
	switch p {
	case PhaseOpeningAuction, PhaseContinuous, PhaseClosingAuction:
		return true
	default:
		return false
	}
}

func isAuctionPhase(p Phase) bool {
	return p == PhaseOpeningAuction || p == PhaseClosingAuction
}

type CommandType string

const (
	CommandSubmitOrder  CommandType = "SUBMIT_ORDER"
	CommandCancelOrder  CommandType = "CANCEL_ORDER"
	CommandSessionPhase CommandType = "SESSION_PHASE"
	CommandHaltSymbol   CommandType = "HALT_SYMBOL"
	CommandResumeSymbol CommandType = "RESUME_SYMBOL"
	CommandExpireDay    CommandType = "EXPIRE_DAY"
	CommandNewDay       CommandType = "NEW_DAY"
)

// SubmitOrder is the intake-validated order payload of a SUBMIT_ORDER command.
type SubmitOrder struct {
	OrderID       string           `json:"order_id"`
	ClientOrderID string           `json:"client_order_id,omitempty"`
	AccountID     string           `json:"account_id"`
	Symbol        string           `json:"symbol"`
	Side          domain.Side      `json:"side"`
	Type          domain.OrderType `json:"order_type"`
	TIF           domain.TIF       `json:"tif"`
	PriceCents    int64            `json:"price_cents,omitempty"`
	Qty           int64            `json:"qty"`
}

// Command is one deterministic engine input.
type Command struct {
	Type      CommandType    `json:"type"`
	Phase     Phase          `json:"phase,omitempty"`
	Symbol    string         `json:"symbol,omitempty"`
	OrderID   string         `json:"order_id,omitempty"`
	Order     SubmitOrder    `json:"order"`
	TradeDate domain.Date    `json:"trade_date,omitempty"`
	Symbols   []SymbolConfig `json:"symbols,omitempty"`
}

// EventCancelRejected is emitted when a cancel arrives after the order became
// terminal; it does not change the order's status.
const EventCancelRejected = "CANCEL_REJECTED"

// OrderEventRecord is one order state-machine transition or informational
// order event produced by a command.
type OrderEventRecord struct {
	Seq        int64              `json:"seq"`
	OrderID    string             `json:"order_id"`
	AccountID  string             `json:"account_id"`
	Symbol     string             `json:"symbol"`
	Event      string             `json:"event"`
	FromStatus domain.OrderStatus `json:"from_status"`
	ToStatus   domain.OrderStatus `json:"to_status"`
	TradeID    string             `json:"trade_id,omitempty"`
	PriceCents int64              `json:"price_cents,omitempty"`
	Qty        int64              `json:"qty,omitempty"`
	RejectCode domain.RejectCode  `json:"reject_code,omitempty"`
	Reason     string             `json:"reason,omitempty"`
}

const (
	AggressorBuy     = "buy"
	AggressorSell    = "sell"
	AggressorAuction = "auction"
)

// Trade is one matched trade at a single price. Fees and cash amounts are
// derived by the settlement task.
type Trade struct {
	ID              string      `json:"id"`
	Seq             int64       `json:"seq"`
	Symbol          string      `json:"symbol"`
	PriceCents      int64       `json:"price_cents"`
	Qty             int64       `json:"qty"`
	BuyOrderID      string      `json:"buy_order_id"`
	SellOrderID     string      `json:"sell_order_id"`
	BuyerAccountID  string      `json:"buyer_account_id"`
	SellerAccountID string      `json:"seller_account_id"`
	AggressorSide   string      `json:"aggressor_side"`
	TradeDate       domain.Date `json:"trade_date"`
}

type SettlementTaskType string

const (
	TaskSettleTrade        SettlementTaskType = "SETTLE_TRADE"
	TaskReleaseReservation SettlementTaskType = "RELEASE_RESERVATION"
	TaskUnlockT1           SettlementTaskType = "UNLOCK_T1"
)

// SettlementTask is the deterministic instruction emitted by the engine for
// the in-process / persisted settler. EventID is unique within a market.
type SettlementTask struct {
	EventID   string             `json:"event_id"`
	Seq       int64              `json:"seq"`
	Type      SettlementTaskType `json:"type"`
	Trade     *Trade             `json:"trade,omitempty"`
	OrderID   string             `json:"order_id,omitempty"`
	AccountID string             `json:"account_id,omitempty"`
	Reason    string             `json:"reason,omitempty"`
}

// InvalidCommand records a rejected engine command (duplicate / malformed /
// unknown). It never mutates book or order state.
type InvalidCommand struct {
	Kind   string `json:"kind"`
	Reason string `json:"reason"`
}

// CommandResult is the deterministic output of processing one command.
type CommandResult struct {
	Seq         int64              `json:"seq"`
	OrderEvents []OrderEventRecord `json:"order_events,omitempty"`
	Trades      []Trade            `json:"trades,omitempty"`
	Tasks       []SettlementTask   `json:"tasks,omitempty"`
	Invalid     *InvalidCommand    `json:"invalid_command,omitempty"`
}

// JournalEntry is the append-only input/output record for one engine seq.
type JournalEntry struct {
	Seq     int64         `json:"seq"`
	Command Command       `json:"command"`
	Result  CommandResult `json:"result"`
}

// SymbolConfig is the per-day immutable symbol specification frozen at intake
// / market open (SPEC §3.3 fail closed: positive prev close and known band).
type SymbolConfig struct {
	Symbol         string `json:"symbol"`
	PrevCloseCents int64  `json:"prev_close_cents"`
	LimitUpCents   int64  `json:"limit_up_cents"`
	LimitDownCents int64  `json:"limit_down_cents"`
	Halted         bool   `json:"halted,omitempty"`
}

// Config is the deterministic initial configuration of an engine instance.
type Config struct {
	TradeDate    domain.Date    `json:"trade_date"`
	InitialPhase Phase          `json:"initial_phase,omitempty"`
	Symbols      []SymbolConfig `json:"symbols"`
}
