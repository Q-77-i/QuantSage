package engine

import (
	"bytes"
	"fmt"
	"math/rand"
	"reflect"
	"testing"

	"quantsage/market/internal/domain"
)

type simOrderMeta struct {
	account      string
	symbol       string
	side         domain.Side
	typ          domain.OrderType
	tif          domain.TIF
	priceCents   int64
	reservePrice int64
	qty          int64
}

type simHarness struct {
	t            *testing.T
	ledger       *domain.Ledger
	engine       *Engine
	cfg          Config
	symbols      map[string]SymbolConfig
	sellableDate domain.Date

	orderCounter  int
	clientCounter int
	txCounter     int

	accounts       []string
	meta           map[string]*simOrderMeta
	orderHistory   []string
	settled        map[string]*domain.SettleResult
	feesPaid       map[string]int64
	releaseCount   map[string]int
	reservedOrders map[string]bool

	acceptedOrders    int
	submitAttempts    int
	cancelAttempts    int
	engineRejects     int
	intakeRejects     int
	invalidCmds       int
	selfTradeCancels  int
	haltCancels       int
	appliedTasks      int
	commandsSinceFull int
	fullEvery         int

	midSnapshot []byte
	midSeq      int64
	midHash     string
}

func newSimHarness(t *testing.T, cfg Config, accounts []string, fundingCents, initialShares int64) *simHarness {
	t.Helper()
	if cfg.InitialPhase != "" && cfg.InitialPhase != PhasePreOpen {
		t.Fatalf("harness expects default pre_open initial phase, got %s", cfg.InitialPhase)
	}
	cfg.InitialPhase = PhasePreOpen
	ledger := domain.NewLedger()
	symbols := make(map[string]SymbolConfig, len(cfg.Symbols))
	for _, sc := range cfg.Symbols {
		symbols[sc.Symbol] = sc
	}
	for _, account := range accounts {
		if err := ledger.GenesisFunding("gen-"+account, "gen:"+account, account, fundingCents); err != nil {
			t.Fatalf("genesis funding %s: %v", account, err)
		}
		for _, sc := range cfg.Symbols {
			txID := "alloc:" + account + ":" + sc.Symbol
			if err := ledger.InitialAllocation(txID, txID, account, sc.Symbol, "lot-init:"+account+":"+sc.Symbol,
				initialShares, cfg.TradeDate, cfg.TradeDate); err != nil {
				t.Fatalf("initial allocation %s/%s: %v", account, sc.Symbol, err)
			}
		}
	}
	eng, err := NewEngine(cfg)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	return &simHarness{
		t: t, ledger: ledger, engine: eng, cfg: cfg, symbols: symbols,
		sellableDate: "2026-12-25", accounts: accounts,
		meta:           make(map[string]*simOrderMeta),
		settled:        make(map[string]*domain.SettleResult),
		feesPaid:       make(map[string]int64),
		releaseCount:   make(map[string]int),
		reservedOrders: make(map[string]bool),
	}
}

func (h *simHarness) nextOrderID() string {
	h.orderCounter++
	return fmt.Sprintf("o%06d", h.orderCounter)
}

func (h *simHarness) nextClientID() string {
	h.clientCounter++
	return fmt.Sprintf("c%06d", h.clientCounter)
}

func (h *simHarness) nextTxID(prefix string) string {
	h.txCounter++
	return fmt.Sprintf("%s-%06d", prefix, h.txCounter)
}

func (h *simHarness) observeResult(res *CommandResult) {
	if res.Invalid != nil {
		h.invalidCmds++
	}
	for _, ev := range res.OrderEvents {
		switch ev.Event {
		case string(domain.EventSelfTradeCancel):
			h.selfTradeCancels++
		case string(domain.EventHaltCancel):
			h.haltCancels++
		}
	}
	// Count engine rejects once per rejected order.
	rejected := make(map[string]bool)
	for _, ev := range res.OrderEvents {
		if ev.Event == string(domain.EventEngineReject) && !rejected[ev.OrderID] {
			rejected[ev.OrderID] = true
			h.engineRejects++
		}
	}
}

func (h *simHarness) applyResult(res *CommandResult) {
	tradeTasks := 0
	for _, task := range res.Tasks {
		switch task.Type {
		case TaskSettleTrade:
			if task.Trade == nil {
				h.t.Fatalf("seq %d SETTLE_TRADE task missing trade", res.Seq)
			}
			tr := task.Trade
			if _, dup := h.settled[tr.ID]; dup {
				h.t.Fatalf("trade %s settled twice", tr.ID)
			}
			if tr.TradeDate != h.cfg.TradeDate {
				h.t.Fatalf("trade %s date %s", tr.ID, tr.TradeDate)
			}
			fill := domain.TradeFill{
				TradeID: tr.ID, BuyOrderID: tr.BuyOrderID, SellOrderID: tr.SellOrderID,
				Symbol: tr.Symbol, BuyerAccountID: tr.BuyerAccountID, SellerAccountID: tr.SellerAccountID,
				PriceCents: tr.PriceCents, Qty: tr.Qty, TradeDate: tr.TradeDate, SellableDate: h.sellableDate,
			}
			result, err := h.ledger.SettleTrade("settle:"+tr.ID, "settle:"+tr.ID, fill)
			if err != nil {
				h.t.Fatalf("settle trade %s: %v", tr.ID, err)
			}
			gross := tr.PriceCents * tr.Qty
			buyerFees := result.BuyerCashDebit - gross
			sellerFees := gross - result.SellerCashCredit
			if buyerFees < 0 || sellerFees < 0 {
				h.t.Fatalf("negative fees on trade %s: buyer=%d seller=%d", tr.ID, buyerFees, sellerFees)
			}
			h.feesPaid[tr.BuyOrderID] += buyerFees
			h.feesPaid[tr.SellOrderID] += sellerFees
			h.settled[tr.ID] = result
			h.appliedTasks++
			tradeTasks++
		case TaskReleaseReservation:
			txID := "release:" + task.EventID
			if err := h.ledger.ReleaseReservation(txID, txID, task.OrderID); err != nil {
				h.t.Fatalf("release reservation %s (%s): %v", task.OrderID, task.EventID, err)
			}
			h.releaseCount[task.OrderID]++
			h.appliedTasks++
		case TaskUnlockT1:
			h.t.Fatalf("unexpected UNLOCK_T1 task in S1b engine")
		default:
			h.t.Fatalf("unknown task type %q", task.Type)
		}
	}
	if tradeTasks != len(res.Trades) {
		h.t.Fatalf("seq %d trades=%d but settle tasks=%d", res.Seq, len(res.Trades), tradeTasks)
	}
	for _, tr := range res.Trades {
		if _, ok := h.settled[tr.ID]; !ok {
			h.t.Fatalf("trade %s in result was not settled", tr.ID)
		}
	}
}

func (h *simHarness) submitOrder(account, symbol string, side domain.Side, typ domain.OrderType, tif domain.TIF, price, qty int64) (*CommandResult, bool) {
	spec, ok := h.symbols[symbol]
	if !ok {
		h.t.Fatalf("harness unknown symbol %s", symbol)
	}
	reservePrice := price
	if typ == domain.OrderTypeMarket {
		if side == domain.SideBuy {
			reservePrice = spec.LimitUpCents
		} else {
			reservePrice = spec.LimitDownCents
		}
	}
	id := h.nextOrderID()
	clientID := h.nextClientID()
	var err error
	if side == domain.SideBuy {
		_, err = h.ledger.ReserveBuy(h.nextTxID("freeze-buy"), "freeze:"+id, id, account, symbol, qty, reservePrice)
	} else {
		_, err = h.ledger.ReserveSell(h.nextTxID("freeze-sell"), "freeze:"+id, id, account, symbol, qty, reservePrice, h.cfg.TradeDate)
	}
	if err != nil {
		h.intakeRejects++
		return nil, false
	}
	h.reservedOrders[id] = true
	h.meta[id] = &simOrderMeta{
		account: account, symbol: symbol, side: side, typ: typ, tif: tif,
		priceCents: price, reservePrice: reservePrice, qty: qty,
	}
	h.orderHistory = append(h.orderHistory, id)
	cmd := submitCmd(id, clientID, account, symbol, side, typ, tif, price, qty)
	res, err := h.engine.ProcessCommand(cmd)
	if err != nil {
		h.t.Fatalf("submit %s: %v", id, err)
	}
	h.submitAttempts++
	h.applyResult(&res)
	h.observeResult(&res)
	rejected := false
	for _, ev := range res.OrderEvents {
		if ev.OrderID == id && ev.Event == string(domain.EventEngineReject) {
			rejected = true
			break
		}
	}
	if !rejected {
		h.acceptedOrders++
	}
	h.afterCommand(id)
	return &res, true
}

func (h *simHarness) cancelOrder(orderID string) (*CommandResult, bool) {
	if _, ok := h.meta[orderID]; !ok {
		return nil, false
	}
	cmd := cancelCmd(orderID)
	res, err := h.engine.ProcessCommand(cmd)
	if err != nil {
		h.t.Fatalf("cancel %s: %v", orderID, err)
	}
	h.cancelAttempts++
	h.applyResult(&res)
	h.observeResult(&res)
	h.afterCommand(orderID)
	return &res, true
}

func (h *simHarness) command(cmd Command) *CommandResult {
	res, err := h.engine.ProcessCommand(cmd)
	if err != nil {
		h.t.Fatalf("command %s: %v", cmd.Type, err)
	}
	h.applyResult(&res)
	h.observeResult(&res)
	h.afterCommand()
	return &res
}

func (h *simHarness) afterCommand(orderIDs ...string) {
	if h.fullEvery > 0 {
		h.commandsSinceFull++
		if h.commandsSinceFull >= h.fullEvery {
			h.commandsSinceFull = 0
			h.reconcile()
		}
	}
	h.checkLight(orderIDs...)
}

func (h *simHarness) checkLight(orderIDs ...string) {
	t := h.t
	for _, id := range orderIDs {
		if id == "" {
			continue
		}
		o, ok := h.engine.Order(id)
		if !ok {
			continue
		}
		if err := domain.ValidateOrderFields(&o); err != nil {
			t.Fatalf("order %s fields invalid: %v", id, err)
		}
		meta := h.meta[id]
		if meta == nil {
			continue
		}
		res, ok := h.ledger.ReservationView(id)
		if !ok {
			t.Fatalf("order %s has no ledger reservation", id)
		}
		if o.Status.IsTerminal() {
			if res.Status != domain.ReservationReleased || res.CashRemaining != 0 || res.SecurityRemaining != 0 {
				t.Fatalf("terminal order %s reservation not released: %+v", id, res)
			}
			if h.releaseCount[id] != 1 {
				t.Fatalf("terminal order %s release count = %d want 1", id, h.releaseCount[id])
			}
			continue
		}
		if o.Status != domain.StatusOpen && o.Status != domain.StatusPartiallyFilled {
			t.Fatalf("order %s persisted in status %s", id, o.Status)
		}
		if res.Status != domain.ReservationHeld || h.releaseCount[id] != 0 {
			t.Fatalf("active order %s reservation status=%s releases=%d", id, res.Status, h.releaseCount[id])
		}
		switch meta.side {
		case domain.SideSell:
			if res.SecurityRemaining != o.RemainingQty {
				t.Fatalf("sell order %s security remaining %d != order remaining %d",
					id, res.SecurityRemaining, o.RemainingQty)
			}
		case domain.SideBuy:
			initialReserve, err := domain.BuyReserveCents(meta.qty, meta.reservePrice)
			if err != nil {
				t.Fatalf("BuyReserveCents: %v", err)
			}
			feeCeiling := initialReserve - meta.qty*meta.reservePrice
			minFrozen := o.RemainingQty*meta.reservePrice + (feeCeiling - h.feesPaid[id])
			if res.CashRemaining < minFrozen {
				t.Fatalf("I5 violation buy %s: cash remaining %d < max remaining obligation %d",
					id, res.CashRemaining, minFrozen)
			}
		}
	}
	for _, account := range h.accountsList() {
		cashAcc := domain.CashAccountID(account)
		if h.ledger.Balance(cashAcc, domain.BucketAvailable) < 0 || h.ledger.Balance(cashAcc, domain.BucketFrozen) < 0 {
			t.Fatalf("negative cash balance for %s", account)
		}
		for _, sc := range h.cfg.Symbols {
			secAcc := domain.SecurityAccountID(account, sc.Symbol)
			for _, bucket := range []domain.Bucket{domain.BucketAvailable, domain.BucketFrozen, domain.BucketLocked} {
				if h.ledger.Balance(secAcc, bucket) < 0 {
					t.Fatalf("negative security balance for %s/%s/%s", account, sc.Symbol, bucket)
				}
			}
		}
	}
}

func (h *simHarness) accountsList() []string {
	return h.accounts
}

// reconcile performs the full I1–I14 in-memory reconciliation: ledger
// double-entry and balance projection, order/reservation coverage, every
// trade settled exactly once, terminal release coverage, fill totals, and
// global cash/share conservation. Any discrepancy fails the test.
func (h *simHarness) reconcile() {
	t := h.t
	if err := h.engine.CheckInvariants(); err != nil {
		t.Fatalf("engine invariants: %v", err)
	}
	if err := h.ledger.CheckBasicInvariants(); err != nil {
		t.Fatalf("ledger invariants: %v", err)
	}
	if err := h.ledger.VerifyDoubleEntry(); err != nil {
		t.Fatalf("ledger double entry: %v", err)
	}

	// Aggregate engine fills and verify every trade settled exactly once.
	fills := make(map[string]int64)
	tradeCount := 0
	for _, entry := range h.engine.Journal() {
		for _, tr := range entry.Result.Trades {
			tradeCount++
			fills[tr.BuyOrderID] += tr.Qty
			fills[tr.SellOrderID] += tr.Qty
			if _, ok := h.settled[tr.ID]; !ok {
				t.Fatalf("trade %s missing settlement", tr.ID)
			}
			if tr.Qty <= 0 || tr.Qty%domain.LotSize != 0 {
				t.Fatalf("trade %s invalid qty %d", tr.ID, tr.Qty)
			}
			if tr.BuyerAccountID == tr.SellerAccountID {
				t.Fatalf("trade %s is a self-trade", tr.ID)
			}
			if tr.TradeDate != h.cfg.TradeDate {
				t.Fatalf("trade %s wrong trade date %s", tr.ID, tr.TradeDate)
			}
			spec := h.symbols[tr.Symbol]
			if tr.PriceCents < spec.LimitDownCents || tr.PriceCents > spec.LimitUpCents {
				t.Fatalf("trade %s price %d outside band [%d,%d]",
					tr.ID, tr.PriceCents, spec.LimitDownCents, spec.LimitUpCents)
			}
		}
	}
	if len(h.settled) != tradeCount {
		t.Fatalf("settled trades %d != engine trades %d", len(h.settled), tradeCount)
	}

	// Ledger transaction bookkeeping.
	freezeTxs := 0
	settleTxs := 0
	feeIncomeTotal := int64(0)
	seenSettleRefs := make(map[string]bool)
	for _, tx := range h.ledger.Transactions() {
		switch tx.Type {
		case domain.TxFreezeBuy, domain.TxFreezeSell:
			freezeTxs++
		case domain.TxSettleTrade:
			settleTxs++
			if seenSettleRefs[tx.RefID] {
				t.Fatalf("duplicate settle transaction for trade %s", tx.RefID)
			}
			seenSettleRefs[tx.RefID] = true
			if _, ok := h.settled[tx.RefID]; !ok {
				t.Fatalf("settle transaction references unknown trade %s", tx.RefID)
			}
		}
	}
	if freezeTxs != len(h.reservedOrders) {
		t.Fatalf("freeze tx count %d != reserved orders %d", freezeTxs, len(h.reservedOrders))
	}
	if settleTxs != tradeCount {
		t.Fatalf("settle tx count %d != trades %d", settleTxs, tradeCount)
	}
	for tradeID, res := range h.settled {
		if !seenSettleRefs[tradeID] {
			t.Fatalf("trade %s has no ledger settle transaction", tradeID)
		}
		feeIncomeTotal += res.FeeIncomeCents
	}
	if got := h.ledger.Balance(domain.FeeIncomeAccountID, domain.BucketAvailable); got != feeIncomeTotal {
		t.Fatalf("fee income balance %d != settled fee total %d", got, feeIncomeTotal)
	}

	// Order/reservation/fill invariants for every order ever stored.
	for _, id := range h.engine.orderIDs {
		o := h.engine.orders[id]
		if o.FilledQty != fills[id] {
			t.Fatalf("order %s filled_qty %d != sum fills %d", id, o.FilledQty, fills[id])
		}
		if o.Status.IsTerminal() {
			if o.RemainingQty != 0 {
				t.Fatalf("terminal order %s remaining %d", id, o.RemainingQty)
			}
			res, ok := h.ledger.ReservationView(id)
			if !ok || res.Status != domain.ReservationReleased || res.CashRemaining != 0 || res.SecurityRemaining != 0 {
				t.Fatalf("terminal order %s reservation not fully released: %+v", id, res)
			}
			if h.releaseCount[id] != 1 {
				t.Fatalf("terminal order %s release tasks = %d want 1", id, h.releaseCount[id])
			}
			continue
		}
		if o.Status != domain.StatusOpen && o.Status != domain.StatusPartiallyFilled {
			t.Fatalf("order %s in non-resting status %s", id, o.Status)
		}
		if o.RemainingQty != o.Qty-o.FilledQty {
			t.Fatalf("order %s remaining mismatch: %+v", id, o)
		}
		if h.releaseCount[id] != 0 {
			t.Fatalf("active order %s has release task count %d", id, h.releaseCount[id])
		}
		meta := h.meta[id]
		if meta == nil {
			t.Fatalf("engine order %s has no harness metadata", id)
		}
		res, ok := h.ledger.ReservationView(id)
		if !ok || res.Status != domain.ReservationHeld {
			t.Fatalf("active order %s reservation missing or not held: %+v", id, res)
		}
		if meta.side == domain.SideSell && res.SecurityRemaining != o.RemainingQty {
			t.Fatalf("sell order %s reservation shares %d != remaining %d", id, res.SecurityRemaining, o.RemainingQty)
		}
		if meta.side == domain.SideBuy {
			initialReserve, err := domain.BuyReserveCents(meta.qty, meta.reservePrice)
			if err != nil {
				t.Fatalf("BuyReserveCents: %v", err)
			}
			feeCeiling := initialReserve - meta.qty*meta.reservePrice
			minFrozen := o.RemainingQty*meta.reservePrice + (feeCeiling - h.feesPaid[id])
			if res.CashRemaining < minFrozen {
				t.Fatalf("I5 buy %s: remaining %d < max obligation %d", id, res.CashRemaining, minFrozen)
			}
		}
	}

	// I12 conservation checks: participant cash + issuers/fee income = 0 and
	// participant securities + securities issuer = 0 per symbol.
	participantCash := int64(0)
	for _, account := range h.accounts {
		participantCash += h.ledger.Balance(domain.CashAccountID(account), domain.BucketAvailable) +
			h.ledger.Balance(domain.CashAccountID(account), domain.BucketFrozen)
	}
	if total := participantCash + h.ledger.Balance(domain.CashIssuerAccountID, domain.BucketAvailable) +
		h.ledger.Balance(domain.FeeIncomeAccountID, domain.BucketAvailable); total != 0 {
		t.Fatalf("cash conservation violated: %d", total)
	}
	for _, sc := range h.cfg.Symbols {
		participantShares := int64(0)
		for _, account := range h.accounts {
			sec := domain.SecurityAccountID(account, sc.Symbol)
			participantShares += h.ledger.Balance(sec, domain.BucketAvailable) +
				h.ledger.Balance(sec, domain.BucketFrozen) + h.ledger.Balance(sec, domain.BucketLocked)
		}
		if total := participantShares + h.ledger.Balance(domain.SecuritiesIssuerAccountID(sc.Symbol), domain.BucketAvailable); total != 0 {
			t.Fatalf("share conservation violated for %s: %d", sc.Symbol, total)
		}
	}
}

func randomSymbolConfigs() []SymbolConfig {
	return []SymbolConfig{
		{Symbol: "600519", PrevCloseCents: 1000, LimitUpCents: 1100, LimitDownCents: 900},
		{Symbol: "300750", PrevCloseCents: 2000, LimitUpCents: 2400, LimitDownCents: 1600},
	}
}

func newRandomHarness(t *testing.T, numAccounts int, fullEvery int) *simHarness {
	t.Helper()
	accounts := make([]string, numAccounts)
	for i := range accounts {
		accounts[i] = fmt.Sprintf("p%02d", i)
	}
	cfg := Config{TradeDate: testTradeDate, InitialPhase: PhasePreOpen, Symbols: randomSymbolConfigs()}
	h := newSimHarness(t, cfg, accounts, 100_000_000, 1_000_000)
	h.accounts = accounts
	h.fullEvery = fullEvery
	return h
}

// randomActiveOrderID picks a resting order from the books without scanning
// all historical orders.
func randomActiveOrderID(e *Engine, rng *rand.Rand) string {
	if len(e.symbolOrder) == 0 {
		return ""
	}
	sym := e.symbolOrder[rng.Intn(len(e.symbolOrder))]
	book := e.books[sym]
	sides := []*sideBook{&book.bids, &book.asks}
	start := rng.Intn(2)
	for k := 0; k < 2; k++ {
		sb := sides[(start+k)%2]
		if len(sb.prices) == 0 {
			continue
		}
		price := sb.prices[rng.Intn(len(sb.prices))]
		level := sb.levels[price]
		if level != nil && level.head != nil {
			return level.head.order.ID
		}
	}
	return ""
}

type randomStats struct {
	acceptedOrders   int
	submitAttempts   int
	cancelAttempts   int
	engineRejects    int
	intakeRejects    int
	invalidCmds      int
	selfTradeCancels int
	haltCancels      int
	trades           int
	journalLen       int
	finalHash        string
	finalSnapshot    []byte
	midSnapshot      []byte
	midSeq           int64
	midHash          string
}

func runRandomDay(t *testing.T, h *simHarness, rng *rand.Rand, targetAccepted, targetCancels, maxIterations int, captureMid bool) randomStats {
	t.Helper()
	accounts := h.accounts
	symbols := h.cfg.Symbols
	h.command(phaseCmd(PhaseOpeningAuction))

	randomPrice := func(spec SymbolConfig, allowOutOfBand bool) int64 {
		if allowOutOfBand && rng.Intn(100) < 2 {
			if rng.Intn(2) == 0 {
				return spec.LimitUpCents + 100
			}
			return spec.LimitDownCents - 100
		}
		base := spec.PrevCloseCents
		offset := int64(rng.Intn(81) - 40)
		price := base + offset
		if price < spec.LimitDownCents {
			price = spec.LimitDownCents
		}
		if price > spec.LimitUpCents {
			price = spec.LimitUpCents
		}
		return price
	}
	randomQty := func() int64 { return int64(100 * (1 + rng.Intn(5))) }
	randomSubmit := func(allowMarket bool, allowOutOfBand bool) {
		spec := symbols[rng.Intn(len(symbols))]
		account := accounts[rng.Intn(len(accounts))]
		side := domain.SideBuy
		if rng.Intn(2) == 0 {
			side = domain.SideSell
		}
		if allowMarket && rng.Intn(100) < 8 {
			h.submitOrder(account, spec.Symbol, side, domain.OrderTypeMarket, domain.TIFIOC, 0, randomQty())
			return
		}
		tif := domain.TIFDay
		if rng.Intn(100) < 15 {
			tif = domain.TIFIOC
		}
		price := randomPrice(spec, allowOutOfBand)
		h.submitOrder(account, spec.Symbol, side, domain.OrderTypeLimit, tif, price, randomQty())
	}

	// Opening auction: limit orders only, with occasional IOC limit orders.
	for i := 0; i < 120; i++ {
		randomSubmit(false, false)
	}
	h.command(phaseCmd(PhaseContinuous))

	halted600519 := false
	haltStepsLeft := 0
	lunchDone := false
	iterations := 0
	for iterations < maxIterations && (h.acceptedOrders < targetAccepted || h.cancelAttempts < targetCancels) {
		iterations++
		// Schedule one intraday halt and one lunch break deterministically.
		if !halted600519 && iterations == 1500 {
			h.command(haltCmd("600519"))
			halted600519 = true
			haltStepsLeft = 30
		}
		if halted600519 && haltStepsLeft > 0 {
			haltStepsLeft--
			if haltStepsLeft == 0 {
				h.command(resumeCmd("600519"))
			}
		}
		if !lunchDone && iterations == 4000 {
			h.command(phaseCmd(PhaseLunchBreak))
			lunchDone = true
		}
		if lunchDone && iterations == 4050 {
			h.command(phaseCmd(PhaseContinuous))
		}
		roll := rng.Intn(100)
		switch {
		case roll < 74:
			randomSubmit(true, true)
		case roll < 96:
			if rng.Intn(10) == 0 && len(h.orderHistory) > 0 {
				// Occasionally cancel an already-terminal/old order to exercise
				// CANCEL_REJECTED deterministically.
				id := h.orderHistory[rng.Intn(len(h.orderHistory))]
				h.cancelOrder(id)
			} else if id := randomActiveOrderID(h.engine, rng); id != "" {
				h.cancelOrder(id)
			}
		default:
			// Occasionally send an invalid / terminal-cancel command.
			switch rng.Intn(3) {
			case 0:
				h.command(cancelCmd("missing-order"))
			case 1:
				if len(h.orderHistory) > 0 {
					id := h.orderHistory[rng.Intn(len(h.orderHistory))]
					h.command(submitCmd(id, "dup-client", "p00", "600519", domain.SideBuy,
						domain.OrderTypeLimit, domain.TIFDay, 1000, 100))
				}
			default:
				if len(h.orderHistory) > 0 {
					id := h.orderHistory[rng.Intn(len(h.orderHistory))]
					h.command(cancelCmd(id))
				}
			}
		}
		if captureMid && h.midSnapshot == nil && iterations == 3000 {
			snap, err := h.engine.Snapshot()
			if err != nil {
				t.Fatalf("mid snapshot: %v", err)
			}
			h.midSnapshot = snap
			h.midSeq = h.engine.LastSeq()
			hash, err := h.engine.StateHash()
			if err != nil {
				t.Fatalf("mid hash: %v", err)
			}
			h.midHash = hash
		}
	}

	// Closing auction: limit orders on both symbols, then closed.
	h.command(phaseCmd(PhaseClosingAuction))
	for i := 0; i < 120; i++ {
		randomSubmit(false, false)
	}
	h.command(phaseCmd(PhaseClosed))

	// Final checks and reconciliation.
	h.reconcile()
	if h.engine.Phase() != PhaseClosed {
		t.Fatalf("final phase = %s", h.engine.Phase())
	}
	for _, id := range h.engine.orderIDs {
		o := h.engine.orders[id]
		if !o.Status.IsTerminal() || o.RemainingQty != 0 {
			t.Fatalf("final order %s not terminal/zero remaining: %+v", id, o)
		}
		res, ok := h.ledger.ReservationView(id)
		if !ok || res.Status != domain.ReservationReleased || res.CashRemaining != 0 || res.SecurityRemaining != 0 {
			t.Fatalf("final reservation %s not released: %+v", id, res)
		}
	}
	if len(h.engine.books) != 0 {
		for sym, book := range h.engine.books {
			if !book.empty() {
				t.Fatalf("final book %s not empty", sym)
			}
		}
	}

	stats := randomStats{
		acceptedOrders: h.acceptedOrders, submitAttempts: h.submitAttempts,
		cancelAttempts: h.cancelAttempts, engineRejects: h.engineRejects,
		intakeRejects: h.intakeRejects, invalidCmds: h.invalidCmds,
		selfTradeCancels: h.selfTradeCancels, haltCancels: h.haltCancels,
		trades: len(h.settled), journalLen: len(h.engine.journal),
		midSnapshot: h.midSnapshot, midSeq: h.midSeq, midHash: h.midHash,
	}
	finalSnap, err := h.engine.Snapshot()
	if err != nil {
		t.Fatalf("final snapshot: %v", err)
	}
	finalSnapAgain, err := h.engine.Snapshot()
	if err != nil || !bytes.Equal(finalSnap, finalSnapAgain) {
		t.Fatalf("final snapshot not deterministic (err=%v)", err)
	}
	hash, err := h.engine.StateHash()
	if err != nil {
		t.Fatalf("final hash: %v", err)
	}
	stats.finalSnapshot = finalSnap
	stats.finalHash = hash
	return stats
}

// TestLedgerIntegrationPartialFillsAndOrderLevelFees exercises engine + ledger
// in-process: reserve -> match -> idempotent-style settlement -> release, and
// verifies order-level cumulative fees across ten partial fills plus T+1 lots.
func TestLedgerIntegrationPartialFillsAndOrderLevelFees(t *testing.T) {
	cfg := Config{TradeDate: testTradeDate, InitialPhase: PhasePreOpen, Symbols: []SymbolConfig{testSymbolConfig()}}
	accounts := []string{"buyer"}
	for i := 0; i < 10; i++ {
		accounts = append(accounts, fmt.Sprintf("s%d", i))
	}
	h := newSimHarness(t, cfg, accounts, 100_000_000, 100)
	h.accounts = accounts
	h.fullEvery = 1
	h.command(phaseCmd(PhaseContinuous))

	// Buyer posts a 1000-share bid at 1000; reservation = 1,000,500.
	res, ok := h.submitOrder("buyer", "600519", domain.SideBuy, domain.OrderTypeLimit, domain.TIFDay, 1000, 1000)
	if !ok || len(res.Trades) != 0 {
		t.Fatalf("buyer submit = %+v ok=%v", res, ok)
	}
	for i := 0; i < 10; i++ {
		seller := fmt.Sprintf("s%d", i)
		r, ok := h.submitOrder(seller, "600519", domain.SideSell, domain.OrderTypeLimit, domain.TIFDay, 1000, 100)
		if !ok {
			t.Fatalf("seller %d submit skipped", i)
		}
		if len(r.Trades) != 1 || r.Trades[0].Qty != 100 || r.Trades[0].PriceCents != 1000 ||
			r.Trades[0].BuyerAccountID != "buyer" || r.Trades[0].SellerAccountID != seller {
			t.Fatalf("seller %d trades = %+v", i, r.Trades)
		}
	}
	// Buyer's reservation is exactly consumed: 1,000,000 gross + 500 commission.
	buyRes, _ := h.ledger.ReservationView("o000001")
	if buyRes.Status != domain.ReservationReleased || buyRes.CashRemaining != 0 {
		t.Fatalf("buyer reservation = %+v", buyRes)
	}
	if got := h.ledger.Balance(domain.CashAccountID("buyer"), domain.BucketAvailable); got != 98_999_500 {
		t.Fatalf("buyer available = %d want 98,999,500", got)
	}
	if got := h.ledger.Balance(domain.SecurityAccountID("buyer", "600519"), domain.BucketLocked); got != 1000 {
		t.Fatalf("buyer locked shares = %d want 1000", got)
	}
	if got := h.ledger.Balance(domain.FeeIncomeAccountID, domain.BucketAvailable); got != 6_000 {
		t.Fatalf("fee income = %d want 6000", got)
	}
	// Same-day sell beyond the initial sellable lot is rejected at intake:
	// the 1000 bought shares are T+1 locked and only 100 initial shares are
	// sellable today.
	if _, ok := h.submitOrder("buyer", "600519", domain.SideSell, domain.OrderTypeLimit, domain.TIFDay, 1000, 200); ok {
		t.Fatal("same-day sell of locked shares should be rejected at intake")
	}
	if h.intakeRejects != 1 {
		t.Fatalf("intake rejects = %d want 1", h.intakeRejects)
	}
	// Next-day unlock releases all buyer lots.
	unlocked, err := h.ledger.UnlockT1("unlock-buyer", "unlock-buyer", "buyer", "600519", h.sellableDate)
	if err != nil || unlocked != 1000 {
		t.Fatalf("unlock = %d err=%v", unlocked, err)
	}
	h.reconcile()
}

func TestRandomEveryStepInvariants(t *testing.T) {
	h := newRandomHarness(t, 8, 1)
	rng := rand.New(rand.NewSource(20261225))
	stats := runRandomDay(t, h, rng, 700, 150, 2500, false)
	t.Logf("every-step random stats: accepted=%d submits=%d cancels=%d rejected=%d intakeRejected=%d invalid=%d selfTradeCancels=%d haltCancels=%d trades=%d journal=%d",
		stats.acceptedOrders, stats.submitAttempts, stats.cancelAttempts, stats.engineRejects,
		stats.intakeRejects, stats.invalidCmds, stats.selfTradeCancels, stats.haltCancels,
		stats.trades, stats.journalLen)
	if stats.acceptedOrders < 700 || stats.trades == 0 {
		t.Fatalf("insufficient random coverage: %+v", stats)
	}
}

func TestRandom10kReconciliationAndReplay(t *testing.T) {
	h := newRandomHarness(t, 30, 500)
	rng := rand.New(rand.NewSource(20261224))
	stats := runRandomDay(t, h, rng, 10_000, 2_000, 25_000, true)
	t.Logf("10k random stats: accepted=%d submits=%d cancels=%d rejected=%d intakeRejected=%d invalid=%d selfTradeCancels=%d haltCancels=%d trades=%d journal=%d midSeq=%d",
		stats.acceptedOrders, stats.submitAttempts, stats.cancelAttempts, stats.engineRejects,
		stats.intakeRejects, stats.invalidCmds, stats.selfTradeCancels, stats.haltCancels,
		stats.trades, stats.journalLen, stats.midSeq)
	if stats.acceptedOrders < 10_000 {
		t.Fatalf("accepted orders = %d want >= 10000", stats.acceptedOrders)
	}
	if stats.cancelAttempts < 2_000 {
		t.Fatalf("cancel commands = %d want >= 2000", stats.cancelAttempts)
	}
	if stats.trades == 0 {
		t.Fatal("expected trades in random flow")
	}
	if h.engine.LastSeq() != int64(stats.journalLen) {
		t.Fatalf("journal len %d != last seq %d", stats.journalLen, h.engine.LastSeq())
	}
	journal := h.engine.Journal()
	if len(journal) != int(h.engine.LastSeq()) {
		t.Fatalf("journal entries %d != seq %d", len(journal), h.engine.LastSeq())
	}

	// Full replay from scratch reproduces all outputs and the exact final state.
	replayed, err := Replay(h.cfg, journal)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	replayedSnap, err := replayed.Snapshot()
	if err != nil {
		t.Fatalf("replayed snapshot: %v", err)
	}
	if !bytes.Equal(replayedSnap, stats.finalSnapshot) {
		t.Fatal("replayed snapshot differs from original")
	}
	if hsh, _ := replayed.StateHash(); hsh != stats.finalHash {
		t.Fatalf("replayed hash %s != %s", hsh, stats.finalHash)
	}
	if !reflect.DeepEqual(replayed.Journal(), journal) {
		t.Fatal("replayed journal outputs differ")
	}

	// Mid snapshot + journal tail replay reproduces the same final state.
	if stats.midSnapshot == nil || stats.midSeq <= 0 || stats.midSeq >= h.engine.LastSeq() {
		t.Fatalf("mid snapshot not captured: seq=%d", stats.midSeq)
	}
	mid, err := RestoreSnapshot(stats.midSnapshot)
	if err != nil {
		t.Fatalf("RestoreSnapshot(mid): %v", err)
	}
	if hsh, _ := mid.StateHash(); hsh != stats.midHash {
		t.Fatalf("mid restored hash %s != %s", hsh, stats.midHash)
	}
	if err := ReplayEntries(mid, journal[stats.midSeq:]); err != nil {
		t.Fatalf("tail replay: %v", err)
	}
	tailSnap, err := mid.Snapshot()
	if err != nil {
		t.Fatalf("tail snapshot: %v", err)
	}
	if !bytes.Equal(tailSnap, stats.finalSnapshot) {
		t.Fatal("tail-replayed snapshot differs from original")
	}
	if hsh, _ := mid.StateHash(); hsh != stats.finalHash {
		t.Fatalf("tail-replayed hash %s != %s", hsh, stats.finalHash)
	}
}
