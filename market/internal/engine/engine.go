package engine

import (
	"fmt"
	"math"
	"sort"

	"quantsage/market/internal/domain"
)

// engineOrder is the engine's matching-state order: the pure domain order plus
// its time-priority sequence (the submit command seq; unique per engine).
type engineOrder struct {
	domain.Order
	PrioritySeq int64
}

func (o *engineOrder) active() bool {
	return o.Status == domain.StatusOpen || o.Status == domain.StatusPartiallyFilled
}

type symbolState struct {
	Symbol         string `json:"symbol"`
	PrevCloseCents int64  `json:"prev_close_cents"`
	LimitUpCents   int64  `json:"limit_up_cents"`
	LimitDownCents int64  `json:"limit_down_cents"`
	Halted         bool   `json:"halted"`
	LastPriceCents int64  `json:"last_price_cents"`
	OpenCents      int64  `json:"open_cents"`
	HighCents      int64  `json:"high_cents"`
	LowCents       int64  `json:"low_cents"`
	Volume         int64  `json:"volume"`
	AmountCents    int64  `json:"amount_cents"`
	TradeCount     int64  `json:"trade_count"`
}

// Engine is a deterministic single-writer matching engine for a set of symbol
// books. All state transitions are driven by ProcessCommand; maps are only
// used for lookup, never for ordering decisions.
type Engine struct {
	tradeDate   domain.Date
	phase       Phase
	seq         int64
	symbols     map[string]*symbolState
	symbolOrder []string
	books       map[string]*orderBook
	orders      map[string]*engineOrder
	orderIDs    []string
	clientKeys  map[string]string
	journal     []JournalEntry
}

// NewEngine validates the day configuration and creates an empty engine.
func NewEngine(cfg Config) (*Engine, error) {
	if cfg.TradeDate == "" {
		return nil, fmt.Errorf("trade date is required")
	}
	initialPhase := cfg.InitialPhase
	if initialPhase == "" {
		initialPhase = PhasePreOpen
	}
	if !initialPhase.Valid() {
		return nil, fmt.Errorf("invalid initial phase %q", initialPhase)
	}
	seen := make(map[string]bool, len(cfg.Symbols))
	symbols := make([]*symbolState, 0, len(cfg.Symbols))
	for _, sc := range cfg.Symbols {
		if sc.Symbol == "" {
			return nil, fmt.Errorf("symbol is required")
		}
		if seen[sc.Symbol] {
			return nil, fmt.Errorf("duplicate symbol config %q", sc.Symbol)
		}
		seen[sc.Symbol] = true
		state := &symbolState{
			Symbol:         sc.Symbol,
			PrevCloseCents: sc.PrevCloseCents,
			LimitUpCents:   sc.LimitUpCents,
			LimitDownCents: sc.LimitDownCents,
			Halted:         sc.Halted,
		}
		if err := validateSymbolState(state); err != nil {
			return nil, err
		}
		symbols = append(symbols, state)
	}
	sort.Slice(symbols, func(i, j int) bool { return symbols[i].Symbol < symbols[j].Symbol })
	e := &Engine{
		tradeDate:   cfg.TradeDate,
		phase:       initialPhase,
		symbols:     make(map[string]*symbolState, len(symbols)),
		symbolOrder: make([]string, 0, len(symbols)),
		books:       make(map[string]*orderBook, len(symbols)),
		orders:      make(map[string]*engineOrder),
		clientKeys:  make(map[string]string),
	}
	for _, s := range symbols {
		e.symbols[s.Symbol] = s
		e.symbolOrder = append(e.symbolOrder, s.Symbol)
		e.books[s.Symbol] = newOrderBook(s.Symbol)
	}
	return e, nil
}

func validateSymbolState(s *symbolState) error {
	if s.Symbol == "" {
		return fmt.Errorf("symbol is required")
	}
	if s.PrevCloseCents <= 0 {
		return fmt.Errorf("symbol %s prev_close must be positive", s.Symbol)
	}
	if s.LimitDownCents <= 0 || s.LimitUpCents < s.LimitDownCents {
		return fmt.Errorf("symbol %s limit band [%d,%d] is invalid", s.Symbol, s.LimitDownCents, s.LimitUpCents)
	}
	if s.PrevCloseCents < s.LimitDownCents || s.PrevCloseCents > s.LimitUpCents {
		return fmt.Errorf("symbol %s prev_close %d outside band [%d,%d]",
			s.Symbol, s.PrevCloseCents, s.LimitDownCents, s.LimitUpCents)
	}
	if s.LastPriceCents != 0 && (s.LastPriceCents < s.LimitDownCents || s.LastPriceCents > s.LimitUpCents) {
		return fmt.Errorf("symbol %s last price %d outside band [%d,%d]",
			s.Symbol, s.LastPriceCents, s.LimitDownCents, s.LimitUpCents)
	}
	return nil
}

// TradeDate returns the engine's trading date.
func (e *Engine) TradeDate() domain.Date { return e.tradeDate }

// Phase returns the current session phase.
func (e *Engine) Phase() Phase { return e.phase }

// LastSeq returns the last processed command seq.
func (e *Engine) LastSeq() int64 { return e.seq }

// SymbolSpec returns the symbol's configured band and previous close.
func (e *Engine) SymbolSpec(symbol string) (SymbolConfig, bool) {
	s, ok := e.symbols[symbol]
	if !ok {
		return SymbolConfig{}, false
	}
	return SymbolConfig{
		Symbol:         s.Symbol,
		PrevCloseCents: s.PrevCloseCents,
		LimitUpCents:   s.LimitUpCents,
		LimitDownCents: s.LimitDownCents,
		Halted:         s.Halted,
	}, true
}

// SymbolState returns a copy of the symbol's runtime market-data state.
func (e *Engine) SymbolState(symbol string) (symbolState, bool) {
	s, ok := e.symbols[symbol]
	if !ok {
		return symbolState{}, false
	}
	return *s, true
}

// Order returns a copy of an order's matching state.
func (e *Engine) Order(orderID string) (domain.Order, bool) {
	o, ok := e.orders[orderID]
	if !ok {
		return domain.Order{}, false
	}
	return o.Order, true
}

// Journal returns a copy of the journal entries recorded since creation /
// snapshot restore.
func (e *Engine) Journal() []JournalEntry {
	out := make([]JournalEntry, len(e.journal))
	copy(out, e.journal)
	return out
}

func clientKey(accountID, clientOrderID string) string {
	return accountID + "\x00" + clientOrderID
}

// ProcessCommand applies one command, increments seq, and records the journal
// entry. Invalid user commands are reported via result.Invalid; a returned
// error indicates an internal invariant violation.
func (e *Engine) ProcessCommand(cmd Command) (CommandResult, error) {
	if cmd.Type == CommandNewDay {
		if err := e.validateNewDay(cmd); err != nil {
			return CommandResult{}, err
		}
	}
	e.seq++
	result := CommandResult{Seq: e.seq}
	var err error
	switch cmd.Type {
	case CommandSubmitOrder:
		err = e.handleSubmit(cmd.Order, &result)
	case CommandCancelOrder:
		err = e.handleCancel(cmd.OrderID, &result)
	case CommandSessionPhase:
		err = e.handleSessionPhase(cmd.Phase, &result)
	case CommandHaltSymbol:
		err = e.handleHalt(cmd.Symbol, &result)
	case CommandResumeSymbol:
		err = e.handleResume(cmd.Symbol, &result)
	case CommandExpireDay:
		err = e.handleExpireDay(&result)
	case CommandNewDay:
		err = e.handleNewDay(cmd, &result)
	default:
		result.Invalid = &InvalidCommand{
			Kind:   "UNKNOWN_COMMAND",
			Reason: fmt.Sprintf("unknown command type %q", cmd.Type),
		}
	}
	if err != nil {
		return CommandResult{}, err
	}
	e.journal = append(e.journal, JournalEntry{Seq: result.Seq, Command: cmd, Result: result})
	return result, nil
}

func (e *Engine) transitionOrderWith(
	o *engineOrder,
	event domain.OrderEvent,
	result *CommandResult,
	mutate func(*OrderEventRecord),
) error {
	from := o.Status
	to, ok := domain.Transition(from, event)
	if !ok {
		return fmt.Errorf("illegal order transition %s + %s for %s", from, event, o.ID)
	}
	o.Status = to
	o.EngineSeq = result.Seq
	if to.IsTerminal() {
		o.RemainingQty = 0
	}
	rec := OrderEventRecord{
		Seq: result.Seq, OrderID: o.ID, AccountID: o.AccountID, Symbol: o.Symbol,
		Event: string(event), FromStatus: from, ToStatus: to,
	}
	if mutate != nil {
		mutate(&rec)
	}
	result.OrderEvents = append(result.OrderEvents, rec)
	return nil
}

func (e *Engine) transitionOrder(o *engineOrder, event domain.OrderEvent, result *CommandResult, reason string) error {
	return e.transitionOrderWith(o, event, result, func(rec *OrderEventRecord) { rec.Reason = reason })
}

func appendReleaseTask(result *CommandResult, o *engineOrder, reason string) {
	result.Tasks = append(result.Tasks, SettlementTask{
		EventID:   fmt.Sprintf("evt-%d-%d", result.Seq, len(result.Tasks)+1),
		Seq:       result.Seq,
		Type:      TaskReleaseReservation,
		OrderID:   o.ID,
		AccountID: o.AccountID,
		Reason:    reason,
	})
}

func (e *Engine) terminateOrder(o *engineOrder, event domain.OrderEvent, result *CommandResult, reason string) error {
	if err := e.transitionOrder(o, event, result, reason); err != nil {
		return err
	}
	if !o.Status.IsTerminal() {
		return fmt.Errorf("event %s did not terminate order %s (status %s)", event, o.ID, o.Status)
	}
	appendReleaseTask(result, o, reason)
	return nil
}

func (e *Engine) fillOrder(o *engineOrder, qty, priceCents int64, tradeID string, result *CommandResult) error {
	if qty <= 0 || qty > o.RemainingQty {
		return fmt.Errorf("invalid fill qty %d for order %s remaining %d", qty, o.ID, o.RemainingQty)
	}
	full := qty == o.RemainingQty
	var event domain.OrderEvent
	switch o.Status {
	case domain.StatusQueued:
		if full {
			event = domain.EventAcceptFull
		} else {
			event = domain.EventAcceptPartial
		}
	case domain.StatusOpen, domain.StatusPartiallyFilled:
		if full {
			event = domain.EventFullFill
		} else {
			event = domain.EventPartialFill
		}
	default:
		return fmt.Errorf("order %s in status %s cannot fill", o.ID, o.Status)
	}
	from := o.Status
	if err := domain.ApplyFill(&o.Order, qty, event); err != nil {
		return err
	}
	o.EngineSeq = result.Seq
	result.OrderEvents = append(result.OrderEvents, OrderEventRecord{
		Seq: result.Seq, OrderID: o.ID, AccountID: o.AccountID, Symbol: o.Symbol,
		Event: string(event), FromStatus: from, ToStatus: o.Status,
		TradeID: tradeID, PriceCents: priceCents, Qty: qty,
	})
	return nil
}

func nextTradeID(seq int64, counter *int) string {
	*counter++
	return fmt.Sprintf("trade-%d-%d", seq, *counter)
}

func checkedAddInt64(a, b int64) (int64, error) {
	if b > 0 && a > math.MaxInt64-b {
		return 0, fmt.Errorf("int64 overflow")
	}
	if b < 0 && a < math.MinInt64-b {
		return 0, fmt.Errorf("int64 overflow")
	}
	return a + b, nil
}

func checkedMulInt64(a, b int64) (int64, error) {
	if a < 0 || b < 0 {
		return 0, fmt.Errorf("negative operand in multiplication")
	}
	if a != 0 && b > math.MaxInt64/a {
		return 0, fmt.Errorf("int64 overflow")
	}
	return a * b, nil
}

func (e *Engine) updateMarketData(symbol string, priceCents, qty int64) error {
	s, ok := e.symbols[symbol]
	if !ok {
		return fmt.Errorf("unknown symbol %s", symbol)
	}
	if priceCents < s.LimitDownCents || priceCents > s.LimitUpCents {
		return fmt.Errorf("trade price %d outside band [%d,%d] for %s",
			priceCents, s.LimitDownCents, s.LimitUpCents, symbol)
	}
	amount, err := checkedMulInt64(priceCents, qty)
	if err != nil {
		return err
	}
	nextAmount, err := checkedAddInt64(s.AmountCents, amount)
	if err != nil {
		return err
	}
	nextVolume, err := checkedAddInt64(s.Volume, qty)
	if err != nil {
		return err
	}
	s.LastPriceCents = priceCents
	if s.OpenCents == 0 {
		s.OpenCents = priceCents
	}
	if s.HighCents == 0 || priceCents > s.HighCents {
		s.HighCents = priceCents
	}
	if s.LowCents == 0 || priceCents < s.LowCents {
		s.LowCents = priceCents
	}
	s.Volume = nextVolume
	s.AmountCents = nextAmount
	s.TradeCount++
	return nil
}

func (e *Engine) recordTrade(
	result *CommandResult,
	tradeID, symbol string,
	priceCents, qty int64,
	buyOrder, sellOrder *engineOrder,
	aggressorSide string,
) error {
	if buyOrder.AccountID == sellOrder.AccountID {
		return fmt.Errorf("self-trade attempted between %s and %s", buyOrder.ID, sellOrder.ID)
	}
	if err := e.updateMarketData(symbol, priceCents, qty); err != nil {
		return err
	}
	trade := Trade{
		ID: tradeID, Seq: result.Seq, Symbol: symbol,
		PriceCents: priceCents, Qty: qty,
		BuyOrderID: buyOrder.ID, SellOrderID: sellOrder.ID,
		BuyerAccountID: buyOrder.AccountID, SellerAccountID: sellOrder.AccountID,
		AggressorSide: aggressorSide, TradeDate: e.tradeDate,
	}
	result.Trades = append(result.Trades, trade)
	tradeCopy := trade
	result.Tasks = append(result.Tasks, SettlementTask{
		EventID: fmt.Sprintf("evt-%d-%d", result.Seq, len(result.Tasks)+1),
		Seq:     result.Seq,
		Type:    TaskSettleTrade,
		Trade:   &tradeCopy,
	})
	return nil
}

func (e *Engine) removeFromBook(o *engineOrder) {
	if book := e.books[o.Symbol]; book != nil {
		book.remove(o.ID)
	}
}

func (e *Engine) activeOrders(symbol string) []*engineOrder {
	out := make([]*engineOrder, 0)
	for _, id := range e.orderIDs {
		o := e.orders[id]
		if o == nil || !o.active() {
			continue
		}
		if symbol != "" && o.Symbol != symbol {
			continue
		}
		out = append(out, o)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].PrioritySeq < out[j].PrioritySeq })
	return out
}

func (e *Engine) validateBusinessOrder(o *engineOrder) (domain.RejectCode, string) {
	if err := domain.ValidateOrderQty(o.Side, o.Qty); err != nil {
		code, ok := domain.RejectCodeOf(err)
		if !ok {
			code = domain.RejectInvalidOrder
		}
		return code, err.Error()
	}
	sym, ok := e.symbols[o.Symbol]
	if !ok {
		return domain.RejectSymbolDisabled, fmt.Sprintf("unknown or disabled symbol %s", o.Symbol)
	}
	if sym.Halted {
		return domain.RejectSuspended, fmt.Sprintf("symbol %s is halted", o.Symbol)
	}
	if !phaseAcceptsOrders(e.phase) {
		return domain.RejectInvalidState, fmt.Sprintf("phase %s does not accept orders", e.phase)
	}
	if isAuctionPhase(e.phase) && o.Type == domain.OrderTypeMarket {
		return domain.RejectInvalidOrder, "market order is not accepted in call auction"
	}
	if o.Type == domain.OrderTypeLimit {
		band := domain.LimitBand{UpCents: sym.LimitUpCents, DownCents: sym.LimitDownCents}
		if !domain.PriceWithinBand(o.PriceCents, band) {
			return domain.RejectPriceBand, fmt.Sprintf("price %d outside band [%d,%d]",
				o.PriceCents, band.DownCents, band.UpCents)
		}
	}
	return "", ""
}

func (e *Engine) rejectSubmittedOrder(o *engineOrder, code domain.RejectCode, reason string, result *CommandResult) error {
	if err := e.transitionOrderWith(o, domain.EventEngineReject, result, func(rec *OrderEventRecord) {
		rec.RejectCode = code
		rec.Reason = reason
	}); err != nil {
		return err
	}
	o.RejectCode = code
	appendReleaseTask(result, o, "ENGINE_REJECT")
	e.orders[o.ID] = o
	e.orderIDs = append(e.orderIDs, o.ID)
	if o.ClientOrderID != "" {
		e.clientKeys[clientKey(o.AccountID, o.ClientOrderID)] = o.ID
	}
	return nil
}

func (e *Engine) handleSubmit(sub SubmitOrder, result *CommandResult) error {
	if sub.OrderID == "" || sub.AccountID == "" || sub.Symbol == "" {
		result.Invalid = &InvalidCommand{
			Kind:   "MALFORMED_ORDER",
			Reason: "order_id, account_id and symbol are required",
		}
		return nil
	}
	if _, exists := e.orders[sub.OrderID]; exists {
		result.Invalid = &InvalidCommand{
			Kind:   "DUPLICATE_ORDER",
			Reason: fmt.Sprintf("order %s already exists", sub.OrderID),
		}
		return nil
	}
	if sub.ClientOrderID != "" {
		key := clientKey(sub.AccountID, sub.ClientOrderID)
		if _, exists := e.clientKeys[key]; exists {
			result.Invalid = &InvalidCommand{
				Kind:   "DUPLICATE_CLIENT_ORDER",
				Reason: fmt.Sprintf("client_order_id %s already used for account %s", sub.ClientOrderID, sub.AccountID),
			}
			return nil
		}
	}
	o := &engineOrder{
		Order: domain.Order{
			ID: sub.OrderID, AccountID: sub.AccountID, Symbol: sub.Symbol,
			Side: sub.Side, Type: sub.Type, TIF: sub.TIF,
			PriceCents: sub.PriceCents, Qty: sub.Qty, RemainingQty: sub.Qty,
			Status: domain.StatusQueued, TradeDate: e.tradeDate, EngineSeq: result.Seq,
			ClientOrderID: sub.ClientOrderID,
		},
		PrioritySeq: result.Seq,
	}
	if err := domain.ValidateOrderFields(&o.Order); err != nil {
		result.Invalid = &InvalidCommand{Kind: "MALFORMED_ORDER", Reason: err.Error()}
		return nil
	}
	if code, reason := e.validateBusinessOrder(o); code != "" {
		return e.rejectSubmittedOrder(o, code, reason, result)
	}
	// Business-valid order: register it, then route by phase.
	e.orders[o.ID] = o
	e.orderIDs = append(e.orderIDs, o.ID)
	if o.ClientOrderID != "" {
		e.clientKeys[clientKey(o.AccountID, o.ClientOrderID)] = o.ID
	}
	if isAuctionPhase(e.phase) {
		for _, passive := range e.crossingSameAccountOrders(o) {
			e.removeFromBook(passive)
			if err := e.terminateOrder(passive, domain.EventSelfTradeCancel, result, "SELF_TRADE_CANCEL"); err != nil {
				return err
			}
		}
		if err := e.transitionOrder(o, domain.EventAcceptOpen, result, ""); err != nil {
			return err
		}
		e.addToBook(o)
		return nil
	}
	tradeCounter := 0
	return e.matchContinuous(o, result, &tradeCounter)
}

func (e *Engine) addToBook(o *engineOrder) {
	e.books[o.Symbol].insert(o)
}

func (e *Engine) crossingSameAccountOrders(newOrder *engineOrder) []*engineOrder {
	book := e.books[newOrder.Symbol]
	if book == nil {
		return nil
	}
	var sb *sideBook
	if newOrder.Side == domain.SideBuy {
		sb = &book.asks
	} else {
		sb = &book.bids
	}
	out := make([]*engineOrder, 0)
	if newOrder.Side == domain.SideBuy {
		for _, price := range sb.prices {
			if price > newOrder.PriceCents {
				break
			}
			level := sb.levels[price]
			for n := level.head; n != nil; n = n.next {
				if n.order.AccountID == newOrder.AccountID {
					out = append(out, n.order)
				}
			}
		}
	} else {
		for i := len(sb.prices) - 1; i >= 0; i-- {
			price := sb.prices[i]
			if price < newOrder.PriceCents {
				break
			}
			level := sb.levels[price]
			for n := level.head; n != nil; n = n.next {
				if n.order.AccountID == newOrder.AccountID {
					out = append(out, n.order)
				}
			}
		}
	}
	return out
}

func (e *Engine) matchContinuous(o *engineOrder, result *CommandResult, tradeCounter *int) error {
	book := e.books[o.Symbol]
	sym := e.symbols[o.Symbol]
	limitPrice := o.PriceCents
	if o.Type == domain.OrderTypeMarket {
		if o.Side == domain.SideBuy {
			limitPrice = sym.LimitUpCents
		} else {
			limitPrice = sym.LimitDownCents
		}
	}
	for o.RemainingQty > 0 {
		var opp *sideBook
		if o.Side == domain.SideBuy {
			opp = &book.asks
		} else {
			opp = &book.bids
		}
		bestPrice, ok := opp.bestPrice()
		if !ok {
			break
		}
		if o.Side == domain.SideBuy && bestPrice > limitPrice {
			break
		}
		if o.Side == domain.SideSell && bestPrice < limitPrice {
			break
		}
		level := opp.levels[bestPrice]
		if level == nil || level.head == nil || level.head.order == nil {
			return fmt.Errorf("book level %d for %s is empty", bestPrice, o.Symbol)
		}
		passive := level.head.order
		if !passive.active() || passive.RemainingQty <= 0 || passive.PriceCents != bestPrice {
			return fmt.Errorf("invalid passive order %s in book", passive.ID)
		}
		if passive.AccountID == o.AccountID {
			// cancel_passive: cancel the resting passive order's remainder,
			// release its remaining reservation, and continue matching.
			e.removeFromBook(passive)
			if err := e.terminateOrder(passive, domain.EventSelfTradeCancel, result, "SELF_TRADE_CANCEL"); err != nil {
				return err
			}
			continue
		}
		qty := o.RemainingQty
		if passive.RemainingQty < qty {
			qty = passive.RemainingQty
		}
		price := passive.PriceCents
		tradeID := nextTradeID(result.Seq, tradeCounter)
		var buyOrd, sellOrd *engineOrder
		if o.Side == domain.SideBuy {
			buyOrd, sellOrd = o, passive
		} else {
			buyOrd, sellOrd = passive, o
		}
		if err := e.fillOrder(o, qty, price, tradeID, result); err != nil {
			return err
		}
		if err := e.fillOrder(passive, qty, price, tradeID, result); err != nil {
			return err
		}
		if passive.Status.IsTerminal() {
			e.removeFromBook(passive)
		}
		if err := e.recordTrade(result, tradeID, o.Symbol, price, qty, buyOrd, sellOrd, string(o.Side)); err != nil {
			return err
		}
		if passive.Status.IsTerminal() {
			appendReleaseTask(result, passive, string(passive.Status))
		}
		if o.Status.IsTerminal() {
			appendReleaseTask(result, o, string(o.Status))
		}
	}
	if o.RemainingQty == 0 {
		return nil
	}
	if o.Type == domain.OrderTypeMarket || o.TIF == domain.TIFIOC {
		if err := e.terminateOrder(o, domain.EventAcceptIOCCancel, result, "ACCEPT_IOC_CANCEL"); err != nil {
			return err
		}
		return nil
	}
	if o.Status == domain.StatusQueued {
		if err := e.transitionOrder(o, domain.EventAcceptOpen, result, ""); err != nil {
			return err
		}
	}
	e.addToBook(o)
	return nil
}

func (e *Engine) handleCancel(orderID string, result *CommandResult) error {
	if orderID == "" {
		result.Invalid = &InvalidCommand{Kind: "MALFORMED_CANCEL", Reason: "order_id is required"}
		return nil
	}
	o, ok := e.orders[orderID]
	if !ok {
		result.Invalid = &InvalidCommand{Kind: "UNKNOWN_ORDER", Reason: fmt.Sprintf("order %s not found", orderID)}
		return nil
	}
	if o.Status.IsTerminal() {
		from := o.Status
		result.OrderEvents = append(result.OrderEvents, OrderEventRecord{
			Seq: result.Seq, OrderID: o.ID, AccountID: o.AccountID, Symbol: o.Symbol,
			Event: EventCancelRejected, FromStatus: from, ToStatus: from,
			Reason: "order is already terminal",
		})
		return nil
	}
	e.removeFromBook(o)
	switch o.Status {
	case domain.StatusQueued, domain.StatusOpen, domain.StatusPartiallyFilled:
		if err := e.transitionOrder(o, domain.EventCancelRequest, result, "CANCEL_REQUEST"); err != nil {
			return err
		}
		if err := e.transitionOrder(o, domain.EventCancelExecute, result, "CANCEL_EXECUTE"); err != nil {
			return err
		}
		appendReleaseTask(result, o, "CANCEL_EXECUTE")
	case domain.StatusPendingCancel:
		if err := e.transitionOrder(o, domain.EventCancelExecute, result, "CANCEL_EXECUTE"); err != nil {
			return err
		}
		appendReleaseTask(result, o, "CANCEL_EXECUTE")
	default:
		return fmt.Errorf("unexpected status %s on cancel command for %s", o.Status, o.ID)
	}
	return nil
}

func (e *Engine) handleSessionPhase(target Phase, result *CommandResult) error {
	if !target.Valid() {
		result.Invalid = &InvalidCommand{Kind: "INVALID_PHASE", Reason: fmt.Sprintf("invalid phase %q", target)}
		return nil
	}
	if target == e.phase {
		return nil
	}
	if e.phase == PhaseClosed {
		result.Invalid = &InvalidCommand{
			Kind:   "INVALID_PHASE_TRANSITION",
			Reason: "closed is terminal for the trading day",
		}
		return nil
	}
	if e.phase == PhaseClosingAuction && target != PhaseClosed {
		result.Invalid = &InvalidCommand{
			Kind:   "INVALID_PHASE_TRANSITION",
			Reason: fmt.Sprintf("closing_auction can only transition to closed, got %s", target),
		}
		return nil
	}
	if e.phase == PhaseOpeningAuction {
		tradeCounter := 0
		if err := e.uncrossAuction(PhaseOpeningAuction, result, &tradeCounter); err != nil {
			return err
		}
		if target == PhaseClosed {
			if err := e.expireAuctionRemainders(result); err != nil {
				return err
			}
		} else {
			if err := e.cancelAuctionIOCRemainders(result); err != nil {
				return err
			}
		}
		e.phase = target
		return nil
	}
	if target == PhaseClosed {
		if e.phase == PhaseClosingAuction {
			tradeCounter := 0
			if err := e.uncrossAuction(PhaseClosingAuction, result, &tradeCounter); err != nil {
				return err
			}
			if err := e.expireAuctionRemainders(result); err != nil {
				return err
			}
		} else {
			if err := e.expireAllActive(result, "EXPIRE"); err != nil {
				return err
			}
		}
		e.phase = target
		return nil
	}
	e.phase = target
	return nil
}

func (e *Engine) cancelAuctionIOCRemainders(result *CommandResult) error {
	for _, o := range e.activeOrders("") {
		if o.TIF != domain.TIFIOC && o.Type != domain.OrderTypeMarket {
			continue
		}
		e.removeFromBook(o)
		if err := e.terminateOrder(o, domain.EventAcceptIOCCancel, result, "ACCEPT_IOC_CANCEL"); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) expireAuctionRemainders(result *CommandResult) error {
	for _, o := range e.activeOrders("") {
		e.removeFromBook(o)
		if o.TIF == domain.TIFIOC || o.Type == domain.OrderTypeMarket {
			if err := e.terminateOrder(o, domain.EventAcceptIOCCancel, result, "ACCEPT_IOC_CANCEL"); err != nil {
				return err
			}
			continue
		}
		if err := e.terminateOrder(o, domain.EventExpire, result, "EXPIRE"); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) expireAllActive(result *CommandResult, reason string) error {
	for _, o := range e.activeOrders("") {
		e.removeFromBook(o)
		if err := e.terminateOrder(o, domain.EventExpire, result, reason); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) handleHalt(symbol string, result *CommandResult) error {
	sym, ok := e.symbols[symbol]
	if !ok {
		result.Invalid = &InvalidCommand{Kind: "UNKNOWN_SYMBOL", Reason: fmt.Sprintf("symbol %q is not configured", symbol)}
		return nil
	}
	sym.Halted = true
	for _, o := range e.activeOrders(symbol) {
		e.removeFromBook(o)
		if err := e.terminateOrder(o, domain.EventHaltCancel, result, "HALT_CANCEL"); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) handleResume(symbol string, result *CommandResult) error {
	sym, ok := e.symbols[symbol]
	if !ok {
		result.Invalid = &InvalidCommand{Kind: "UNKNOWN_SYMBOL", Reason: fmt.Sprintf("symbol %q is not configured", symbol)}
		return nil
	}
	sym.Halted = false
	return nil
}

func (e *Engine) handleExpireDay(result *CommandResult) error {
	return e.expireAllActive(result, "EXPIRE_DAY")
}

// validateNewDay checks a NEW_DAY command without mutating engine state.
func (e *Engine) validateNewDay(cmd Command) error {
	if e.phase != PhaseClosed {
		return fmt.Errorf("NEW_DAY requires closed phase, got %s", e.phase)
	}
	if active := e.activeOrders(""); len(active) > 0 {
		return fmt.Errorf("NEW_DAY requires no active orders, found %d", len(active))
	}
	if cmd.TradeDate == "" {
		return fmt.Errorf("NEW_DAY trade_date is required")
	}
	if string(cmd.TradeDate) <= string(e.tradeDate) {
		return fmt.Errorf("NEW_DAY trade_date %s must be after %s", cmd.TradeDate, e.tradeDate)
	}
	if len(cmd.Symbols) != len(e.symbolOrder) {
		return fmt.Errorf("NEW_DAY symbol set mismatch: got %d want %d", len(cmd.Symbols), len(e.symbolOrder))
	}
	seen := make(map[string]bool, len(cmd.Symbols))
	for _, sc := range cmd.Symbols {
		if seen[sc.Symbol] {
			return fmt.Errorf("NEW_DAY duplicate symbol %q", sc.Symbol)
		}
		seen[sc.Symbol] = true
		if _, ok := e.symbols[sc.Symbol]; !ok {
			return fmt.Errorf("NEW_DAY unknown symbol %q", sc.Symbol)
		}
		state := &symbolState{
			Symbol: sc.Symbol, PrevCloseCents: sc.PrevCloseCents,
			LimitUpCents: sc.LimitUpCents, LimitDownCents: sc.LimitDownCents, Halted: sc.Halted,
		}
		if err := validateSymbolState(state); err != nil {
			return fmt.Errorf("NEW_DAY symbol %s: %w", sc.Symbol, err)
		}
	}
	return nil
}

// handleNewDay starts a new trading day after the previous day closed. Previous
// day orders are all terminal (their history lives in PG), so engine memory is
// reset to the fresh day configuration and the command sequence continues.
func (e *Engine) handleNewDay(cmd Command, _ *CommandResult) error {
	e.tradeDate = cmd.TradeDate
	e.phase = PhasePreOpen
	symbols := make(map[string]*symbolState, len(cmd.Symbols))
	for _, sc := range cmd.Symbols {
		symbols[sc.Symbol] = &symbolState{
			Symbol: sc.Symbol, PrevCloseCents: sc.PrevCloseCents,
			LimitUpCents: sc.LimitUpCents, LimitDownCents: sc.LimitDownCents, Halted: sc.Halted,
		}
	}
	books := make(map[string]*orderBook, len(e.symbolOrder))
	for _, symbol := range e.symbolOrder {
		books[symbol] = newOrderBook(symbol)
	}
	e.symbols = symbols
	e.books = books
	e.orders = make(map[string]*engineOrder)
	e.orderIDs = nil
	e.clientKeys = make(map[string]string)
	return nil
}

// uncrossAuction runs the opening or closing call auction for every symbol in
// deterministic symbol order. Existing book orders (including continuous
// resting orders during closing auction) participate; remaining orders stay
// in the book for the caller to carry forward or expire.
func (e *Engine) uncrossAuction(kind Phase, result *CommandResult, tradeCounter *int) error {
	for _, symbol := range e.symbolOrder {
		book := e.books[symbol]
		orders := book.allOrders()
		if len(orders) == 0 {
			continue
		}
		sym := e.symbols[symbol]
		reference := sym.PrevCloseCents
		if kind == PhaseClosingAuction && sym.LastPriceCents > 0 {
			reference = sym.LastPriceCents
		}
		auctionOrders := make([]AuctionOrder, 0, len(orders))
		for _, o := range orders {
			if !o.active() || o.RemainingQty <= 0 {
				continue
			}
			auctionOrders = append(auctionOrders, AuctionOrder{
				OrderID: o.ID, AccountID: o.AccountID, Side: o.Side,
				PriceCents: o.PriceCents, Qty: o.RemainingQty, PrioritySeq: o.PrioritySeq,
			})
		}
		clearingPrice, _, ok := ComputeAuctionPrice(auctionOrders, reference)
		if !ok {
			continue
		}
		buys := make([]*engineOrder, 0)
		sells := make([]*engineOrder, 0)
		for _, o := range orders {
			if !o.active() || o.RemainingQty <= 0 {
				continue
			}
			if o.Side == domain.SideBuy && o.PriceCents >= clearingPrice {
				buys = append(buys, o)
			} else if o.Side == domain.SideSell && o.PriceCents <= clearingPrice {
				sells = append(sells, o)
			}
		}
		sort.Slice(buys, func(i, j int) bool {
			if buys[i].PriceCents != buys[j].PriceCents {
				return buys[i].PriceCents > buys[j].PriceCents
			}
			return buys[i].PrioritySeq < buys[j].PrioritySeq
		})
		sort.Slice(sells, func(i, j int) bool {
			if sells[i].PriceCents != sells[j].PriceCents {
				return sells[i].PriceCents < sells[j].PriceCents
			}
			return sells[i].PrioritySeq < sells[j].PrioritySeq
		})
		bi, si := 0, 0
		for bi < len(buys) && si < len(sells) {
			buyOrd, sellOrd := buys[bi], sells[si]
			if buyOrd.RemainingQty <= 0 {
				bi++
				continue
			}
			if sellOrd.RemainingQty <= 0 {
				si++
				continue
			}
			if buyOrd.AccountID == sellOrd.AccountID {
				// Defensive fallback: auction submission pre-cancels crossing
				// same-account orders, so this should be unreachable. Cancel
				// the passive (earlier-arriving) order and continue.
				passive := buyOrd
				if sellOrd.PrioritySeq < buyOrd.PrioritySeq {
					passive = sellOrd
				}
				e.removeFromBook(passive)
				if err := e.terminateOrder(passive, domain.EventSelfTradeCancel, result, "SELF_TRADE_CANCEL"); err != nil {
					return err
				}
				continue
			}
			qty := buyOrd.RemainingQty
			if sellOrd.RemainingQty < qty {
				qty = sellOrd.RemainingQty
			}
			tradeID := nextTradeID(result.Seq, tradeCounter)
			if err := e.fillOrder(buyOrd, qty, clearingPrice, tradeID, result); err != nil {
				return err
			}
			if err := e.fillOrder(sellOrd, qty, clearingPrice, tradeID, result); err != nil {
				return err
			}
			if buyOrd.Status.IsTerminal() {
				e.removeFromBook(buyOrd)
			}
			if sellOrd.Status.IsTerminal() {
				e.removeFromBook(sellOrd)
			}
			if err := e.recordTrade(result, tradeID, symbol, clearingPrice, qty, buyOrd, sellOrd, AggressorAuction); err != nil {
				return err
			}
			if buyOrd.Status.IsTerminal() {
				appendReleaseTask(result, buyOrd, string(buyOrd.Status))
			}
			if sellOrd.Status.IsTerminal() {
				appendReleaseTask(result, sellOrd, string(sellOrd.Status))
			}
		}
	}
	return nil
}

// CheckInvariants verifies the engine's in-memory invariants between
// commands: order field invariants, book membership/priority ordering, symbol
// states, and deterministic phase/order relationships.
func (e *Engine) CheckInvariants() error {
	if !e.phase.Valid() {
		return fmt.Errorf("invalid phase %q", e.phase)
	}
	if e.tradeDate == "" {
		return fmt.Errorf("missing trade date")
	}
	if len(e.symbolOrder) != len(e.symbols) {
		return fmt.Errorf("symbol order/map mismatch")
	}
	for i, symbol := range e.symbolOrder {
		if i > 0 && e.symbolOrder[i-1] >= symbol {
			return fmt.Errorf("symbol order is not strictly sorted")
		}
		s := e.symbols[symbol]
		if s == nil || s.Symbol != symbol {
			return fmt.Errorf("symbol state missing for %s", symbol)
		}
		if err := validateSymbolState(s); err != nil {
			return err
		}
		if s.Halted && !e.books[symbol].empty() {
			return fmt.Errorf("halted symbol %s still has resting orders", symbol)
		}
		if e.books[symbol] == nil {
			return fmt.Errorf("missing book for %s", symbol)
		}
	}
	if len(e.orders) != len(e.orderIDs) {
		return fmt.Errorf("orders map/slice mismatch")
	}
	activeBySymbol := make(map[string]int)
	seenPriority := make(map[int64]bool, len(e.orderIDs))
	expectedClientKeys := 0
	for i, id := range e.orderIDs {
		o := e.orders[id]
		if o == nil || o.ID != id {
			return fmt.Errorf("order index mismatch at %q", id)
		}
		if err := domain.ValidateOrderFields(&o.Order); err != nil {
			return fmt.Errorf("order %s invalid: %w", id, err)
		}
		if o.PrioritySeq <= 0 || seenPriority[o.PrioritySeq] {
			return fmt.Errorf("order %s has invalid or duplicate priority_seq %d", id, o.PrioritySeq)
		}
		seenPriority[o.PrioritySeq] = true
		if i > 0 && e.orders[e.orderIDs[i-1]].PrioritySeq >= o.PrioritySeq {
			return fmt.Errorf("order ids are not ordered by priority_seq")
		}
		if o.TradeDate != e.tradeDate {
			return fmt.Errorf("order %s trade date %s != engine trade date %s", o.ID, o.TradeDate, e.tradeDate)
		}
		sym, ok := e.symbols[o.Symbol]
		if !ok {
			// An order rejected at intake/engine validation may reference an
			// unknown or disabled symbol; it is terminal and never in a book.
			if !o.Status.IsTerminal() {
				return fmt.Errorf("order %s references unknown symbol %s", o.ID, o.Symbol)
			}
		}
		if o.Status == domain.StatusOpen || o.Status == domain.StatusPartiallyFilled {
			if !ok {
				return fmt.Errorf("active order %s references unknown symbol %s", o.ID, o.Symbol)
			}
			if o.RemainingQty <= 0 {
				return fmt.Errorf("active order %s has non-positive remaining", o.ID)
			}
			if o.Type != domain.OrderTypeLimit {
				return fmt.Errorf("active order %s is not a limit order", o.ID)
			}
			if sym.Halted {
				return fmt.Errorf("active order %s on halted symbol %s", o.ID, sym.Symbol)
			}
			book := e.books[o.Symbol]
			node, exists := book.nodes[o.ID]
			if !exists || node.order != o || node.level == nil || node.level.price != o.PriceCents {
				return fmt.Errorf("active order %s missing from book", o.ID)
			}
			activeBySymbol[o.Symbol]++
		} else if !o.Status.IsTerminal() {
			return fmt.Errorf("order %s persisted in non-terminal status %s between commands", o.ID, o.Status)
		}
		if o.ClientOrderID != "" {
			expectedClientKeys++
			key := clientKey(o.AccountID, o.ClientOrderID)
			if e.clientKeys[key] != o.ID {
				return fmt.Errorf("client order key missing for %s", o.ID)
			}
		}
		if o.Side == domain.SideBuy && o.Type == domain.OrderTypeMarket && o.TIF != domain.TIFIOC {
			return fmt.Errorf("market order %s must be IOC", o.ID)
		}
		if o.RejectCode != "" && o.Status != domain.StatusRejected {
			return fmt.Errorf("order %s has reject code on non-rejected status %s", o.ID, o.Status)
		}
	}
	if len(e.clientKeys) != expectedClientKeys {
		return fmt.Errorf("client key index size %d != %d", len(e.clientKeys), expectedClientKeys)
	}
	for _, symbol := range e.symbolOrder {
		book := e.books[symbol]
		if len(book.nodes) != activeBySymbol[symbol] {
			return fmt.Errorf("book %s node count %d != active orders %d", symbol, len(book.nodes), activeBySymbol[symbol])
		}
		seenNodes := 0
		for _, sb := range []*sideBook{&book.bids, &book.asks} {
			for i, price := range sb.prices {
				if i > 0 && sb.prices[i-1] >= price {
					return fmt.Errorf("book %s prices not sorted", symbol)
				}
				level := sb.levels[price]
				if level == nil || level.price != price || level.head == nil {
					return fmt.Errorf("book %s level %d inconsistent", symbol, price)
				}
				var prevPriority int64
				lastCount := 0
				for n := level.head; n != nil; n = n.next {
					lastCount++
					if n.prev == nil && n != level.head {
						return fmt.Errorf("book %s level %d head link broken", symbol, price)
					}
					if n.prev != nil && n.prev.next != n {
						return fmt.Errorf("book %s level %d link broken", symbol, price)
					}
					if n.order == nil || n.level != level {
						return fmt.Errorf("book %s level %d node invalid", symbol, price)
					}
					o := n.order
					expectedSide := domain.SideSell
					if sb.isBid {
						expectedSide = domain.SideBuy
					}
					if o.Symbol != symbol || o.Side != expectedSide || o.PriceCents != price || !o.active() {
						return fmt.Errorf("book %s has misplaced order %s", symbol, o.ID)
					}
					if o.PrioritySeq <= prevPriority {
						return fmt.Errorf("book %s price %d time priority not ascending at %s", symbol, price, o.ID)
					}
					prevPriority = o.PrioritySeq
					if book.nodes[o.ID] != n {
						return fmt.Errorf("book %s node index mismatch for %s", symbol, o.ID)
					}
					seenNodes++
				}
				if lastCount == 0 || level.tail == nil {
					return fmt.Errorf("book %s level %d has no nodes", symbol, price)
				}
			}
		}
		if seenNodes != activeBySymbol[symbol] {
			return fmt.Errorf("book %s node walk %d != active orders %d", symbol, seenNodes, activeBySymbol[symbol])
		}
	}
	if e.phase == PhaseClosed && len(activeBySymbol) > 0 {
		return fmt.Errorf("closed phase still has active orders")
	}
	if len(e.journal) > 0 {
		for i := 1; i < len(e.journal); i++ {
			if e.journal[i].Seq != e.journal[i-1].Seq+1 {
				return fmt.Errorf("journal seq gap at %d", e.journal[i].Seq)
			}
		}
		if e.journal[len(e.journal)-1].Seq != e.seq {
			return fmt.Errorf("journal last seq %d != engine seq %d", e.journal[len(e.journal)-1].Seq, e.seq)
		}
		for _, entry := range e.journal {
			if entry.Result.Seq != entry.Seq {
				return fmt.Errorf("journal result seq mismatch at %d", entry.Seq)
			}
		}
	}
	return nil
}
