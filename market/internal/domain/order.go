package domain

import "fmt"

// Order is the pure matching-state representation of a client order. Money is
// integer cents and quantity is integer shares.
type Order struct {
	ID            string
	AccountID     string
	Symbol        string
	Side          Side
	Type          OrderType
	TIF           TIF
	PriceCents    int64 // limit price; 0 for market orders
	Qty           int64
	FilledQty     int64
	RemainingQty  int64
	Status        OrderStatus
	RejectCode    RejectCode
	TradeDate     Date
	EngineSeq     int64
	ClientOrderID string
}

// orderTransitions is the S0-frozen order state machine (SPEC §2.4).
var orderTransitions = map[struct {
	from  OrderStatus
	event OrderEvent
}]OrderStatus{
	{StatusQueued, EventAcceptOpen}:               StatusOpen,
	{StatusQueued, EventAcceptPartial}:            StatusPartiallyFilled,
	{StatusQueued, EventAcceptFull}:               StatusFilled,
	{StatusQueued, EventAcceptIOCCancel}:          StatusCancelled,
	{StatusQueued, EventEngineReject}:             StatusRejected,
	{StatusQueued, EventCancelRequest}:            StatusPendingCancel,
	{StatusOpen, EventPartialFill}:                StatusPartiallyFilled,
	{StatusOpen, EventFullFill}:                   StatusFilled,
	{StatusOpen, EventCancelRequest}:              StatusPendingCancel,
	{StatusOpen, EventExpire}:                     StatusExpired,
	{StatusOpen, EventHaltCancel}:                 StatusCancelled,
	{StatusOpen, EventAcceptIOCCancel}:            StatusCancelled,
	{StatusOpen, EventSelfTradeCancel}:            StatusCancelled,
	{StatusPartiallyFilled, EventPartialFill}:     StatusPartiallyFilled,
	{StatusPartiallyFilled, EventFullFill}:        StatusFilled,
	{StatusPartiallyFilled, EventCancelRequest}:   StatusPendingCancel,
	{StatusPartiallyFilled, EventExpire}:          StatusExpired,
	{StatusPartiallyFilled, EventHaltCancel}:      StatusCancelled,
	{StatusPartiallyFilled, EventAcceptIOCCancel}: StatusCancelled,
	{StatusPartiallyFilled, EventSelfTradeCancel}: StatusCancelled,
	{StatusPendingCancel, EventPartialFill}:       StatusPendingCancel,
	{StatusPendingCancel, EventFullFill}:          StatusFilled,
	{StatusPendingCancel, EventCancelExecute}:     StatusCancelled,
	{StatusPendingCancel, EventExpire}:            StatusExpired,
	{StatusPendingCancel, EventHaltCancel}:        StatusCancelled,
}

// Transition returns the target status and whether the transition is legal.
func Transition(from OrderStatus, event OrderEvent) (OrderStatus, bool) {
	to, ok := orderTransitions[struct {
		from  OrderStatus
		event OrderEvent
	}{from, event}]
	return to, ok
}

// ValidateOrderFields verifies the structural order invariants (not market
// state or funds). It is shared by intake and the engine.
func ValidateOrderFields(o *Order) error {
	if o == nil {
		return reject(RejectInvalidOrder, "nil order")
	}
	if o.ID == "" || o.AccountID == "" || o.Symbol == "" {
		return reject(RejectInvalidOrder, "id, account_id, symbol are required")
	}
	if !o.Side.Valid() {
		return reject(RejectInvalidOrder, fmt.Sprintf("invalid side %q", o.Side))
	}
	if !o.Type.Valid() {
		return reject(RejectInvalidOrder, fmt.Sprintf("invalid order type %q", o.Type))
	}
	if !o.TIF.Valid() {
		return reject(RejectInvalidOrder, fmt.Sprintf("invalid tif %q", o.TIF))
	}
	if o.Type == OrderTypeLimit && o.PriceCents <= 0 {
		return reject(RejectInvalidOrder, "limit order requires positive price")
	}
	if o.Type == OrderTypeMarket && (o.PriceCents != 0 || o.TIF != TIFIOC) {
		return reject(RejectInvalidOrder, "market order must have no price and TIF=ioc")
	}
	if o.Qty <= 0 {
		return reject(RejectInvalidOrder, "qty must be positive")
	}
	if o.FilledQty < 0 || o.FilledQty > o.Qty {
		return reject(RejectInvalidOrder, "filled_qty out of range")
	}
	if o.RemainingQty < 0 || o.FilledQty+o.RemainingQty > o.Qty {
		return reject(RejectInvalidOrder, "remaining_qty out of range")
	}
	if !o.Status.Valid() {
		return reject(RejectInvalidOrder, fmt.Sprintf("invalid status %q", o.Status))
	}
	if o.Status.IsTerminal() {
		if o.RemainingQty != 0 {
			return reject(RejectInvalidOrder, "terminal order must have remaining_qty=0")
		}
	} else if o.RemainingQty != o.Qty-o.FilledQty {
		return reject(RejectInvalidOrder, "non-terminal order remaining_qty must equal qty-filled_qty")
	}
	return nil
}

// ApplyFill increments filled quantity and moves the order through its legal
// state transition. qty must be positive and not exceed remaining_qty.
func ApplyFill(o *Order, qty int64, event OrderEvent) error {
	if qty <= 0 || qty > o.RemainingQty {
		return reject(RejectInvalidOrder, "fill qty exceeds remaining_qty")
	}
	next, ok := Transition(o.Status, event)
	if !ok {
		return reject(RejectInvalidState, fmt.Sprintf("illegal transition %s + %s", o.Status, event))
	}
	o.FilledQty += qty
	o.RemainingQty -= qty
	if o.RemainingQty == 0 {
		if next != StatusFilled {
			return reject(RejectInvalidState, "fully filled order must transition to FILLED")
		}
	} else if next == StatusFilled {
		return reject(RejectInvalidState, "partially filled order cannot become FILLED")
	}
	o.Status = next
	return nil
}
