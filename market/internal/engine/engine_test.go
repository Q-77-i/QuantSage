package engine

import (
	"fmt"
	"reflect"
	"testing"

	"quantsage/market/internal/domain"
)

const testTradeDate = domain.Date("2026-12-24")

func testSymbolConfig() SymbolConfig {
	return SymbolConfig{Symbol: "600519", PrevCloseCents: 1000, LimitUpCents: 1100, LimitDownCents: 900}
}

func newEngineForTest(t *testing.T, phase Phase, symbols ...SymbolConfig) *Engine {
	t.Helper()
	if len(symbols) == 0 {
		symbols = []SymbolConfig{testSymbolConfig()}
	}
	e, err := NewEngine(Config{TradeDate: testTradeDate, InitialPhase: phase, Symbols: symbols})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	return e
}

func submitCmd(id, clientID, account, symbol string, side domain.Side, typ domain.OrderType, tif domain.TIF, price, qty int64) Command {
	return Command{
		Type: CommandSubmitOrder,
		Order: SubmitOrder{
			OrderID: id, ClientOrderID: clientID, AccountID: account, Symbol: symbol,
			Side: side, Type: typ, TIF: tif, PriceCents: price, Qty: qty,
		},
	}
}

func limitDay(id, account string, side domain.Side, price, qty int64) Command {
	return submitCmd(id, "", account, "600519", side, domain.OrderTypeLimit, domain.TIFDay, price, qty)
}

func limitIOC(id, account string, side domain.Side, price, qty int64) Command {
	return submitCmd(id, "", account, "600519", side, domain.OrderTypeLimit, domain.TIFIOC, price, qty)
}

func marketOrderCmd(id, account string, side domain.Side, qty int64) Command {
	return submitCmd(id, "", account, "600519", side, domain.OrderTypeMarket, domain.TIFIOC, 0, qty)
}

func phaseCmd(p Phase) Command        { return Command{Type: CommandSessionPhase, Phase: p} }
func cancelCmd(id string) Command     { return Command{Type: CommandCancelOrder, OrderID: id} }
func haltCmd(symbol string) Command   { return Command{Type: CommandHaltSymbol, Symbol: symbol} }
func resumeCmd(symbol string) Command { return Command{Type: CommandResumeSymbol, Symbol: symbol} }
func expireDeyCmd() Command           { return Command{Type: CommandExpireDay} }

func mustCmd(t *testing.T, e *Engine, cmd Command) CommandResult {
	t.Helper()
	res, err := e.ProcessCommand(cmd)
	if err != nil {
		t.Fatalf("ProcessCommand(%s): %v", cmd.Type, err)
	}
	if err := e.CheckInvariants(); err != nil {
		t.Fatalf("invariants after seq %d (%s): %v", res.Seq, cmd.Type, err)
	}
	return res
}

func mustOrder(t *testing.T, e *Engine, id string) domain.Order {
	t.Helper()
	o, ok := e.Order(id)
	if !ok {
		t.Fatalf("order %s not found", id)
	}
	return o
}

func eventNames(events []OrderEventRecord) []string {
	out := make([]string, len(events))
	for i, ev := range events {
		out[i] = ev.Event
	}
	return out
}

func eventsFor(events []OrderEventRecord, orderID string) []OrderEventRecord {
	out := make([]OrderEventRecord, 0)
	for _, ev := range events {
		if ev.OrderID == orderID {
			out = append(out, ev)
		}
	}
	return out
}

func namesFor(events []OrderEventRecord, orderID string) []string {
	return eventNames(eventsFor(events, orderID))
}

func taskTypes(tasks []SettlementTask) []SettlementTaskType {
	out := make([]SettlementTaskType, len(tasks))
	for i, task := range tasks {
		out[i] = task.Type
	}
	return out
}

func countTasks(tasks []SettlementTask, typ SettlementTaskType) int {
	n := 0
	for _, task := range tasks {
		if task.Type == typ {
			n++
		}
	}
	return n
}

func releaseTasksFor(tasks []SettlementTask, orderID string) []SettlementTask {
	out := make([]SettlementTask, 0)
	for _, task := range tasks {
		if task.Type == TaskReleaseReservation && task.OrderID == orderID {
			out = append(out, task)
		}
	}
	return out
}

func TestNewEngineValidation(t *testing.T) {
	good := SymbolConfig{Symbol: "600519", PrevCloseCents: 1000, LimitUpCents: 1100, LimitDownCents: 900}
	cases := []struct {
		name string
		cfg  Config
	}{
		{"missing trade date", Config{Symbols: []SymbolConfig{good}}},
		{"invalid phase", Config{TradeDate: testTradeDate, InitialPhase: Phase("bogus"), Symbols: []SymbolConfig{good}}},
		{"duplicate symbol", Config{TradeDate: testTradeDate, Symbols: []SymbolConfig{good, good}}},
		{"missing symbol", Config{TradeDate: testTradeDate, Symbols: []SymbolConfig{{PrevCloseCents: 1000, LimitUpCents: 1100, LimitDownCents: 900}}}},
		{"non-positive prev close", Config{TradeDate: testTradeDate, Symbols: []SymbolConfig{{Symbol: "600519", LimitUpCents: 1100, LimitDownCents: 1}}}},
		{"inverted band", Config{TradeDate: testTradeDate, Symbols: []SymbolConfig{{Symbol: "600519", PrevCloseCents: 1000, LimitUpCents: 900, LimitDownCents: 1100}}}},
		{"prev close outside band", Config{TradeDate: testTradeDate, Symbols: []SymbolConfig{{Symbol: "600519", PrevCloseCents: 1000, LimitUpCents: 1200, LimitDownCents: 1050}}}},
		{"non-positive limit down", Config{TradeDate: testTradeDate, Symbols: []SymbolConfig{{Symbol: "600519", PrevCloseCents: 1000, LimitUpCents: 1100, LimitDownCents: 0}}}},
	}
	for _, tc := range cases {
		if _, err := NewEngine(tc.cfg); err == nil {
			t.Fatalf("%s: expected NewEngine error", tc.name)
		}
	}
	e, err := NewEngine(Config{TradeDate: testTradeDate, Symbols: []SymbolConfig{good}})
	if err != nil {
		t.Fatalf("valid config: %v", err)
	}
	if e.Phase() != PhasePreOpen {
		t.Fatalf("default phase = %s", e.Phase())
	}
	spec, ok := e.SymbolSpec("600519")
	if !ok || spec != good {
		t.Fatalf("spec = %+v ok=%v", spec, ok)
	}
	if _, ok := e.SymbolSpec("000001"); ok {
		t.Fatal("unknown symbol spec should not exist")
	}
}

func TestContinuousPriceTimePriority(t *testing.T) {
	e := newEngineForTest(t, PhaseContinuous)

	resA := mustCmd(t, e, limitDay("sA", "sellerA", domain.SideSell, 1005, 100))
	if names := namesFor(resA.OrderEvents, "sA"); !reflect.DeepEqual(names, []string{"ACCEPT_OPEN"}) {
		t.Fatalf("sA events = %v", names)
	}
	if len(resA.Trades) != 0 || len(resA.Tasks) != 0 {
		t.Fatalf("resting order should not trade or release: %+v", resA)
	}
	mustCmd(t, e, limitDay("sB", "sellerB", domain.SideSell, 1005, 100))
	mustCmd(t, e, limitDay("sC", "sellerC", domain.SideSell, 1006, 100))

	buy := mustCmd(t, e, limitDay("b1", "buyer", domain.SideBuy, 1006, 400))
	if len(buy.Trades) != 3 {
		t.Fatalf("trades = %d want 3", len(buy.Trades))
	}
	wantPrices := []int64{1005, 1005, 1006}
	wantSellers := []string{"sellerA", "sellerB", "sellerC"}
	for i, tr := range buy.Trades {
		if tr.PriceCents != wantPrices[i] || tr.Qty != 100 || tr.SellerAccountID != wantSellers[i] ||
			tr.BuyerAccountID != "buyer" || tr.AggressorSide != AggressorBuy || tr.Symbol != "600519" ||
			tr.TradeDate != testTradeDate {
			t.Fatalf("trade %d unexpected: %+v", i, tr)
		}
		if tr.ID != fmt.Sprintf("trade-%d-%d", buy.Seq, i+1) {
			t.Fatalf("trade %d id = %s", i, tr.ID)
		}
	}
	if names := namesFor(buy.OrderEvents, "b1"); !reflect.DeepEqual(names,
		[]string{"ACCEPT_PARTIAL", "PARTIAL_FILL", "PARTIAL_FILL"}) {
		t.Fatalf("b1 events = %v", names)
	}
	b1 := mustOrder(t, e, "b1")
	if b1.Status != domain.StatusPartiallyFilled || b1.FilledQty != 300 || b1.RemainingQty != 100 || b1.EngineSeq != buy.Seq {
		t.Fatalf("b1 = %+v", b1)
	}
	for _, id := range []string{"sA", "sB", "sC"} {
		o := mustOrder(t, e, id)
		if o.Status != domain.StatusFilled || o.FilledQty != 100 || o.RemainingQty != 0 {
			t.Fatalf("%s = %+v", id, o)
		}
		if got := releaseTasksFor(buy.Tasks, id); len(got) != 1 || got[0].Reason != "FILLED" {
			t.Fatalf("%s release tasks = %+v", id, got)
		}
	}
	if got := countTasks(buy.Tasks, TaskSettleTrade); got != 3 {
		t.Fatalf("settle tasks = %d want 3", got)
	}
	if got := len(releaseTasksFor(buy.Tasks, "b1")); got != 0 {
		t.Fatalf("active b1 must not have release task")
	}

	// A sell at 1006 crosses the resting b1 bid (price 1006, qty 100 left).
	sell := mustCmd(t, e, limitDay("sD", "sellerD", domain.SideSell, 1006, 200))
	if len(sell.Trades) != 1 || sell.Trades[0].PriceCents != 1006 || sell.Trades[0].Qty != 100 ||
		sell.Trades[0].AggressorSide != AggressorSell || sell.Trades[0].BuyOrderID != "b1" {
		t.Fatalf("sell trades unexpected: %+v", sell.Trades)
	}
	if names := namesFor(sell.OrderEvents, "b1"); !reflect.DeepEqual(names, []string{"FULL_FILL"}) {
		t.Fatalf("b1 final events = %v", names)
	}
	if names := namesFor(sell.OrderEvents, "sD"); !reflect.DeepEqual(names, []string{"ACCEPT_PARTIAL"}) {
		t.Fatalf("sD events = %v", names)
	}
	b1 = mustOrder(t, e, "b1")
	if b1.Status != domain.StatusFilled || b1.FilledQty != 400 || b1.RemainingQty != 0 {
		t.Fatalf("b1 final = %+v", b1)
	}
	sD := mustOrder(t, e, "sD")
	if sD.Status != domain.StatusPartiallyFilled || sD.FilledQty != 100 || sD.RemainingQty != 100 {
		t.Fatalf("sD = %+v", sD)
	}

	// Bid time priority: bX (200) arrives before bY (100) at the same price.
	mustCmd(t, e, limitDay("bX", "buyerX", domain.SideBuy, 1000, 200))
	mustCmd(t, e, limitDay("bY", "buyerY", domain.SideBuy, 1000, 100))
	agg := mustCmd(t, e, limitDay("sAgg", "sellerAgg", domain.SideSell, 1000, 300))
	if len(agg.Trades) != 2 {
		t.Fatalf("bid priority trades = %d want 2", len(agg.Trades))
	}
	if agg.Trades[0].BuyOrderID != "bX" || agg.Trades[0].Qty != 200 || agg.Trades[0].PriceCents != 1000 ||
		agg.Trades[1].BuyOrderID != "bY" || agg.Trades[1].Qty != 100 || agg.Trades[1].PriceCents != 1000 {
		t.Fatalf("bid priority trades = %+v", agg.Trades)
	}
	if o := mustOrder(t, e, "bX"); o.Status != domain.StatusFilled {
		t.Fatalf("bX = %+v", o)
	}
	if o := mustOrder(t, e, "bY"); o.Status != domain.StatusFilled {
		t.Fatalf("bY = %+v", o)
	}
	if names := namesFor(agg.OrderEvents, "sAgg"); !reflect.DeepEqual(names, []string{"ACCEPT_PARTIAL", "FULL_FILL"}) {
		t.Fatalf("sAgg events = %v", names)
	}
}

func TestMarketOrdersAndIOC(t *testing.T) {
	e := newEngineForTest(t, PhaseContinuous)
	mustCmd(t, e, limitDay("s1", "seller1", domain.SideSell, 1050, 100))
	mustCmd(t, e, limitDay("s2", "seller2", domain.SideSell, 1090, 100))

	buy := mustCmd(t, e, marketOrderCmd("mb", "buyer", domain.SideBuy, 300))
	if len(buy.Trades) != 2 || buy.Trades[0].PriceCents != 1050 || buy.Trades[1].PriceCents != 1090 ||
		buy.Trades[0].Qty != 100 || buy.Trades[1].Qty != 100 {
		t.Fatalf("market buy trades = %+v", buy.Trades)
	}
	if names := namesFor(buy.OrderEvents, "mb"); !reflect.DeepEqual(names,
		[]string{"ACCEPT_PARTIAL", "PARTIAL_FILL", "ACCEPT_IOC_CANCEL"}) {
		t.Fatalf("market buy events = %v", names)
	}
	mb := mustOrder(t, e, "mb")
	if mb.Status != domain.StatusCancelled || mb.FilledQty != 200 || mb.RemainingQty != 0 || mb.Type != domain.OrderTypeMarket {
		t.Fatalf("mb = %+v", mb)
	}
	if rel := releaseTasksFor(buy.Tasks, "mb"); len(rel) != 1 || rel[0].Reason != "ACCEPT_IOC_CANCEL" {
		t.Fatalf("mb release = %+v", rel)
	}

	// Market sell matches the best resting bid at the passive bid price.
	mustCmd(t, e, limitDay("bX", "buyerX", domain.SideBuy, 1000, 100))
	sell := mustCmd(t, e, marketOrderCmd("ms", "sellerX", domain.SideSell, 100))
	if len(sell.Trades) != 1 || sell.Trades[0].PriceCents != 1000 || sell.Trades[0].Qty != 100 ||
		sell.Trades[0].AggressorSide != AggressorSell {
		t.Fatalf("market sell trades = %+v", sell.Trades)
	}
	if o := mustOrder(t, e, "ms"); o.Status != domain.StatusFilled || o.FilledQty != 100 {
		t.Fatalf("ms = %+v", o)
	}
	if o := mustOrder(t, e, "bX"); o.Status != domain.StatusFilled {
		t.Fatalf("bX = %+v", o)
	}

	// IOC limit partial fill then cancel remainder.
	mustCmd(t, e, limitDay("s3", "seller3", domain.SideSell, 1000, 100))
	ioc := mustCmd(t, e, limitIOC("ioc1", "buyer2", domain.SideBuy, 1000, 300))
	if len(ioc.Trades) != 1 || ioc.Trades[0].PriceCents != 1000 || ioc.Trades[0].Qty != 100 {
		t.Fatalf("ioc trades = %+v", ioc.Trades)
	}
	if names := namesFor(ioc.OrderEvents, "ioc1"); !reflect.DeepEqual(names, []string{"ACCEPT_PARTIAL", "ACCEPT_IOC_CANCEL"}) {
		t.Fatalf("ioc events = %v", names)
	}
	if o := mustOrder(t, e, "ioc1"); o.Status != domain.StatusCancelled || o.FilledQty != 100 || o.RemainingQty != 0 {
		t.Fatalf("ioc1 = %+v", o)
	}

	// IOC with no crossing liquidity is cancelled immediately.
	empty := mustCmd(t, e, limitIOC("ioc2", "buyer3", domain.SideBuy, 910, 100))
	if len(empty.Trades) != 0 {
		t.Fatalf("ioc2 trades = %+v", empty.Trades)
	}
	if names := namesFor(empty.OrderEvents, "ioc2"); !reflect.DeepEqual(names, []string{"ACCEPT_IOC_CANCEL"}) {
		t.Fatalf("ioc2 events = %v", names)
	}
	if o := mustOrder(t, e, "ioc2"); o.Status != domain.StatusCancelled || o.FilledQty != 0 || o.RemainingQty != 0 {
		t.Fatalf("ioc2 = %+v", o)
	}

	// Market orders are rejected in call auctions.
	auction := newEngineForTest(t, PhaseOpeningAuction)
	rej := mustCmd(t, auction, marketOrderCmd("mkt-auction", "buyer", domain.SideBuy, 100))
	if len(rej.OrderEvents) != 1 || rej.OrderEvents[0].Event != string(domain.EventEngineReject) ||
		rej.OrderEvents[0].RejectCode != domain.RejectInvalidOrder ||
		rej.OrderEvents[0].FromStatus != domain.StatusQueued ||
		rej.OrderEvents[0].ToStatus != domain.StatusRejected {
		t.Fatalf("auction market reject events = %+v", rej.OrderEvents)
	}
	if len(rej.Tasks) != 1 || rej.Tasks[0].Type != TaskReleaseReservation || rej.Tasks[0].OrderID != "mkt-auction" {
		t.Fatalf("auction market reject tasks = %+v", rej.Tasks)
	}
	if o := mustOrder(t, auction, "mkt-auction"); o.Status != domain.StatusRejected || o.RejectCode != domain.RejectInvalidOrder {
		t.Fatalf("auction market order = %+v", o)
	}

	// Market orders must be IOC; a malformed command is rejected without an order.
	bad := mustCmd(t, e, submitCmd("bad-mkt", "", "buyer", "600519", domain.SideBuy,
		domain.OrderTypeMarket, domain.TIFDay, 0, 100))
	if bad.Invalid == nil || bad.Invalid.Kind != "MALFORMED_ORDER" || len(bad.OrderEvents) != 0 || len(bad.Tasks) != 0 {
		t.Fatalf("malformed market result = %+v", bad)
	}
	if _, ok := e.Order("bad-mkt"); ok {
		t.Fatal("malformed command must not store an order")
	}
}

func TestCancelFlows(t *testing.T) {
	e := newEngineForTest(t, PhaseContinuous)
	mustCmd(t, e, limitDay("s1", "seller", domain.SideSell, 1050, 100))
	res := mustCmd(t, e, cancelCmd("s1"))
	if names := namesFor(res.OrderEvents, "s1"); !reflect.DeepEqual(names, []string{"CANCEL_REQUEST", "CANCEL_EXECUTE"}) {
		t.Fatalf("cancel events = %v", names)
	}
	if res.OrderEvents[0].FromStatus != domain.StatusOpen || res.OrderEvents[0].ToStatus != domain.StatusPendingCancel ||
		res.OrderEvents[1].FromStatus != domain.StatusPendingCancel || res.OrderEvents[1].ToStatus != domain.StatusCancelled {
		t.Fatalf("cancel transitions = %+v", res.OrderEvents)
	}
	if len(releaseTasksFor(res.Tasks, "s1")) != 1 {
		t.Fatalf("cancel release tasks = %+v", res.Tasks)
	}
	if o := mustOrder(t, e, "s1"); o.Status != domain.StatusCancelled || o.FilledQty != 0 || o.RemainingQty != 0 {
		t.Fatalf("s1 = %+v", o)
	}
	// Cancel of a terminal order is informational only.
	again := mustCmd(t, e, cancelCmd("s1"))
	if len(again.OrderEvents) != 1 || again.OrderEvents[0].Event != EventCancelRejected ||
		again.OrderEvents[0].FromStatus != domain.StatusCancelled || again.OrderEvents[0].ToStatus != domain.StatusCancelled ||
		len(again.Tasks) != 0 || len(again.Trades) != 0 {
		t.Fatalf("repeat cancel = %+v", again)
	}

	// Partial-fill then cancel preserves filled_qty.
	mustCmd(t, e, limitDay("s2", "seller2", domain.SideSell, 1050, 200))
	fill := mustCmd(t, e, limitDay("b1", "buyer", domain.SideBuy, 1050, 100))
	if len(fill.Trades) != 1 || fill.Trades[0].Qty != 100 {
		t.Fatalf("fill = %+v", fill)
	}
	if o := mustOrder(t, e, "s2"); o.Status != domain.StatusPartiallyFilled || o.FilledQty != 100 || o.RemainingQty != 100 {
		t.Fatalf("s2 after partial = %+v", o)
	}
	pc := mustCmd(t, e, cancelCmd("s2"))
	if names := namesFor(pc.OrderEvents, "s2"); !reflect.DeepEqual(names, []string{"CANCEL_REQUEST", "CANCEL_EXECUTE"}) {
		t.Fatalf("partial cancel events = %v", names)
	}
	if o := mustOrder(t, e, "s2"); o.Status != domain.StatusCancelled || o.FilledQty != 100 || o.RemainingQty != 0 {
		t.Fatalf("s2 after cancel = %+v", o)
	}
	// Cancel of a filled order is rejected as an event, not a state change.
	fillCancel := mustCmd(t, e, cancelCmd("b1"))
	if len(fillCancel.OrderEvents) != 1 || fillCancel.OrderEvents[0].Event != EventCancelRejected ||
		fillCancel.OrderEvents[0].FromStatus != domain.StatusFilled || fillCancel.OrderEvents[0].ToStatus != domain.StatusFilled ||
		len(fillCancel.Tasks) != 0 {
		t.Fatalf("filled cancel = %+v", fillCancel)
	}
	// Unknown / malformed cancels are invalid commands.
	unknown := mustCmd(t, e, cancelCmd("nope"))
	if unknown.Invalid == nil || unknown.Invalid.Kind != "UNKNOWN_ORDER" {
		t.Fatalf("unknown cancel = %+v", unknown)
	}
	empty := mustCmd(t, e, cancelCmd(""))
	if empty.Invalid == nil || empty.Invalid.Kind != "MALFORMED_CANCEL" {
		t.Fatalf("empty cancel = %+v", empty)
	}
}

func TestSelfTradeContinuousCancelPassive(t *testing.T) {
	e := newEngineForTest(t, PhaseContinuous)
	mustCmd(t, e, limitDay("a-sell", "A", domain.SideSell, 1000, 100))
	mustCmd(t, e, limitDay("b-sell", "B", domain.SideSell, 1000, 100))
	res := mustCmd(t, e, limitDay("a-buy", "A", domain.SideBuy, 1000, 200))
	if len(res.Trades) != 1 || res.Trades[0].BuyerAccountID != "A" || res.Trades[0].SellerAccountID != "B" ||
		res.Trades[0].PriceCents != 1000 || res.Trades[0].Qty != 100 {
		t.Fatalf("self-trade trade = %+v", res.Trades)
	}
	if names := namesFor(res.OrderEvents, "a-sell"); !reflect.DeepEqual(names, []string{"SELF_TRADE_CANCEL"}) {
		t.Fatalf("passive events = %v", names)
	}
	if ev := eventsFor(res.OrderEvents, "a-sell")[0]; ev.FromStatus != domain.StatusOpen ||
		ev.ToStatus != domain.StatusCancelled || ev.Reason != "SELF_TRADE_CANCEL" {
		t.Fatalf("passive cancel event = %+v", ev)
	}
	if names := namesFor(res.OrderEvents, "a-buy"); !reflect.DeepEqual(names, []string{"ACCEPT_PARTIAL"}) {
		t.Fatalf("aggressive events = %v", names)
	}
	if names := namesFor(res.OrderEvents, "b-sell"); !reflect.DeepEqual(names, []string{"FULL_FILL"}) {
		t.Fatalf("counterparty events = %v", names)
	}
	if o := mustOrder(t, e, "a-sell"); o.Status != domain.StatusCancelled || o.FilledQty != 0 || o.RemainingQty != 0 {
		t.Fatalf("a-sell = %+v", o)
	}
	if o := mustOrder(t, e, "b-sell"); o.Status != domain.StatusFilled {
		t.Fatalf("b-sell = %+v", o)
	}
	if o := mustOrder(t, e, "a-buy"); o.Status != domain.StatusPartiallyFilled || o.FilledQty != 100 || o.RemainingQty != 100 {
		t.Fatalf("a-buy = %+v", o)
	}
	// Task ordering: passive self-trade release, then trade settlement, then counterparty release.
	want := []SettlementTaskType{TaskReleaseReservation, TaskSettleTrade, TaskReleaseReservation}
	if got := taskTypes(res.Tasks); !reflect.DeepEqual(got, want) {
		t.Fatalf("tasks = %v want %v", got, want)
	}
	if rel := releaseTasksFor(res.Tasks, "a-sell"); len(rel) != 1 || rel[0].Reason != "SELF_TRADE_CANCEL" {
		t.Fatalf("a-sell release = %+v", rel)
	}

	// If a stranger's order has better time priority, it trades first and the
	// same-account resting order is untouched.
	e2 := newEngineForTest(t, PhaseContinuous)
	mustCmd(t, e2, limitDay("b-sell", "B", domain.SideSell, 1000, 100))
	mustCmd(t, e2, limitDay("a-sell", "A", domain.SideSell, 1000, 100))
	res2 := mustCmd(t, e2, limitDay("a-buy", "A", domain.SideBuy, 1000, 100))
	if len(res2.Trades) != 1 || res2.Trades[0].SellerAccountID != "B" || res2.Trades[0].Qty != 100 {
		t.Fatalf("priority trade = %+v", res2.Trades)
	}
	if o := mustOrder(t, e2, "a-sell"); o.Status != domain.StatusOpen || o.RemainingQty != 100 {
		t.Fatalf("a-sell should stay resting: %+v", o)
	}
	if len(eventsFor(res2.OrderEvents, "a-sell")) != 0 {
		t.Fatalf("a-sell must not be cancelled: %+v", res2.OrderEvents)
	}
}

func TestOpeningAuctionFlow(t *testing.T) {
	e := newEngineForTest(t, PhasePreOpen)
	pre := mustCmd(t, e, limitDay("pre", "u1", domain.SideBuy, 1000, 100))
	if len(pre.OrderEvents) != 1 || pre.OrderEvents[0].Event != string(domain.EventEngineReject) ||
		pre.OrderEvents[0].RejectCode != domain.RejectInvalidState {
		t.Fatalf("pre_open reject = %+v", pre.OrderEvents)
	}
	mustCmd(t, e, phaseCmd(PhaseOpeningAuction))

	mustCmd(t, e, limitDay("B1", "u1", domain.SideBuy, 1050, 100))
	mustCmd(t, e, limitDay("B2", "u2", domain.SideBuy, 1020, 200))
	b4 := mustCmd(t, e, limitIOC("B4", "u5", domain.SideBuy, 990, 100))
	if names := namesFor(b4.OrderEvents, "B4"); !reflect.DeepEqual(names, []string{"ACCEPT_OPEN"}) {
		t.Fatalf("B4 events = %v", names)
	}
	mustCmd(t, e, limitDay("S1", "u3", domain.SideSell, 1000, 200))
	mustCmd(t, e, limitDay("S2", "u4", domain.SideSell, 1030, 100))

	// No matching occurs before the opening auction ends.
	if len(e.journal) != 7 {
		t.Fatalf("journal len = %d", len(e.journal))
	}
	phaseRes := mustCmd(t, e, phaseCmd(PhaseContinuous))
	if len(phaseRes.Trades) != 2 {
		t.Fatalf("auction trades = %d want 2: %+v", len(phaseRes.Trades), phaseRes.Trades)
	}
	wantQty := []int64{100, 100}
	wantBuy := []string{"B1", "B2"}
	wantSell := []string{"S1", "S1"}
	for i, tr := range phaseRes.Trades {
		if tr.PriceCents != 1000 || tr.Qty != wantQty[i] || tr.BuyOrderID != wantBuy[i] ||
			tr.SellOrderID != wantSell[i] || tr.AggressorSide != AggressorAuction {
			t.Fatalf("auction trade %d = %+v", i, tr)
		}
	}
	if names := namesFor(phaseRes.OrderEvents, "B1"); !reflect.DeepEqual(names, []string{"FULL_FILL"}) {
		t.Fatalf("B1 events = %v", names)
	}
	if names := namesFor(phaseRes.OrderEvents, "B2"); !reflect.DeepEqual(names, []string{"PARTIAL_FILL"}) {
		t.Fatalf("B2 events = %v", names)
	}
	if names := namesFor(phaseRes.OrderEvents, "S1"); !reflect.DeepEqual(names, []string{"PARTIAL_FILL", "FULL_FILL"}) {
		t.Fatalf("S1 events = %v", names)
	}
	if names := namesFor(phaseRes.OrderEvents, "B4"); !reflect.DeepEqual(names, []string{"ACCEPT_IOC_CANCEL"}) {
		t.Fatalf("B4 events = %v", names)
	}
	if len(phaseRes.OrderEvents) != 5 {
		t.Fatalf("auction events = %+v", phaseRes.OrderEvents)
	}
	if o := mustOrder(t, e, "B1"); o.Status != domain.StatusFilled || o.FilledQty != 100 {
		t.Fatalf("B1 = %+v", o)
	}
	if o := mustOrder(t, e, "B2"); o.Status != domain.StatusPartiallyFilled || o.FilledQty != 100 || o.RemainingQty != 100 {
		t.Fatalf("B2 = %+v", o)
	}
	if o := mustOrder(t, e, "B4"); o.Status != domain.StatusCancelled || o.FilledQty != 0 || o.RemainingQty != 0 {
		t.Fatalf("B4 = %+v", o)
	}
	if o := mustOrder(t, e, "S1"); o.Status != domain.StatusFilled || o.FilledQty != 200 {
		t.Fatalf("S1 = %+v", o)
	}
	if o := mustOrder(t, e, "S2"); o.Status != domain.StatusOpen || o.RemainingQty != 100 {
		t.Fatalf("S2 = %+v", o)
	}
	// Survivors enter continuous: B2 bid 1020 and S2 ask 1030.
	if len(releaseTasksFor(phaseRes.Tasks, "B4")) != 1 || len(releaseTasksFor(phaseRes.Tasks, "B2")) != 0 ||
		len(releaseTasksFor(phaseRes.Tasks, "S2")) != 0 || countTasks(phaseRes.Tasks, TaskSettleTrade) != 2 {
		t.Fatalf("auction tasks = %+v", phaseRes.Tasks)
	}
	state, _ := e.SymbolState("600519")
	if state.LastPriceCents != 1000 || state.OpenCents != 1000 || state.HighCents != 1000 ||
		state.LowCents != 1000 || state.Volume != 200 || state.AmountCents != 200_000 || state.TradeCount != 2 {
		t.Fatalf("symbol state = %+v", state)
	}

	// A continuous sell at 1020 hits the surviving B2 bid.
	cont := mustCmd(t, e, limitDay("S3", "u6", domain.SideSell, 1020, 100))
	if len(cont.Trades) != 1 || cont.Trades[0].PriceCents != 1020 || cont.Trades[0].Qty != 100 ||
		cont.Trades[0].BuyOrderID != "B2" || cont.Trades[0].AggressorSide != AggressorSell {
		t.Fatalf("continuous trade = %+v", cont.Trades)
	}
	if o := mustOrder(t, e, "B2"); o.Status != domain.StatusFilled || o.FilledQty != 200 {
		t.Fatalf("B2 after continuous = %+v", o)
	}
	if o := mustOrder(t, e, "S3"); o.Status != domain.StatusFilled || o.FilledQty != 100 {
		t.Fatalf("S3 = %+v", o)
	}
}

func TestOpeningAuctionNoVolume(t *testing.T) {
	e := newEngineForTest(t, PhaseOpeningAuction)
	mustCmd(t, e, limitDay("b", "u1", domain.SideBuy, 990, 100))
	mustCmd(t, e, limitDay("s", "u2", domain.SideSell, 1000, 100))
	res := mustCmd(t, e, phaseCmd(PhaseContinuous))
	if len(res.Trades) != 0 || len(res.Tasks) != 0 {
		t.Fatalf("no-volume auction produced trades/tasks: %+v", res)
	}
	if o := mustOrder(t, e, "b"); o.Status != domain.StatusOpen || o.RemainingQty != 100 {
		t.Fatalf("b = %+v", o)
	}
	if o := mustOrder(t, e, "s"); o.Status != domain.StatusOpen || o.RemainingQty != 100 {
		t.Fatalf("s = %+v", o)
	}
	state, _ := e.SymbolState("600519")
	if state.LastPriceCents != 0 || state.OpenCents != 0 || state.TradeCount != 0 {
		t.Fatalf("no-volume symbol state = %+v", state)
	}
}

func TestClosingAuctionAndExpiry(t *testing.T) {
	e := newEngineForTest(t, PhaseContinuous)
	mustCmd(t, e, limitDay("s0", "seller0", domain.SideSell, 1010, 100))
	mustCmd(t, e, limitDay("b0", "buyer0", domain.SideBuy, 1010, 100))
	// Resting continuous orders that participate in the closing auction.
	mustCmd(t, e, limitDay("bRest", "buyerRest", domain.SideBuy, 1000, 100))
	mustCmd(t, e, phaseCmd(PhaseClosingAuction))
	mustCmd(t, e, limitDay("sNew", "sellerNew", domain.SideSell, 1000, 100))
	mustCmd(t, e, limitDay("sHigh", "sellerHigh", domain.SideSell, 1080, 100))
	ioc := mustCmd(t, e, limitIOC("bIOC", "buyerIOC", domain.SideBuy, 950, 100))
	if names := namesFor(ioc.OrderEvents, "bIOC"); !reflect.DeepEqual(names, []string{"ACCEPT_OPEN"}) {
		t.Fatalf("bIOC submit events = %v", names)
	}
	res := mustCmd(t, e, phaseCmd(PhaseClosed))
	if len(res.Trades) != 1 || res.Trades[0].PriceCents != 1000 || res.Trades[0].Qty != 100 ||
		res.Trades[0].BuyOrderID != "bRest" || res.Trades[0].SellOrderID != "sNew" ||
		res.Trades[0].AggressorSide != AggressorAuction {
		t.Fatalf("closing trades = %+v", res.Trades)
	}
	if names := namesFor(res.OrderEvents, "bRest"); !reflect.DeepEqual(names, []string{"FULL_FILL"}) {
		t.Fatalf("bRest events = %v", names)
	}
	if names := namesFor(res.OrderEvents, "sNew"); !reflect.DeepEqual(names, []string{"FULL_FILL"}) {
		t.Fatalf("sNew events = %v", names)
	}
	if names := namesFor(res.OrderEvents, "sHigh"); !reflect.DeepEqual(names, []string{"EXPIRE"}) {
		t.Fatalf("sHigh events = %v", names)
	}
	if names := namesFor(res.OrderEvents, "bIOC"); !reflect.DeepEqual(names, []string{"ACCEPT_IOC_CANCEL"}) {
		t.Fatalf("bIOC events = %v", names)
	}
	if o := mustOrder(t, e, "sHigh"); o.Status != domain.StatusExpired || o.RemainingQty != 0 {
		t.Fatalf("sHigh = %+v", o)
	}
	if o := mustOrder(t, e, "bIOC"); o.Status != domain.StatusCancelled || o.RemainingQty != 0 {
		t.Fatalf("bIOC = %+v", o)
	}
	if o := mustOrder(t, e, "bRest"); o.Status != domain.StatusFilled {
		t.Fatalf("bRest = %+v", o)
	}
	if o := mustOrder(t, e, "sNew"); o.Status != domain.StatusFilled {
		t.Fatalf("sNew = %+v", o)
	}
	if len(e.books["600519"].nodes) != 0 {
		t.Fatalf("book must be empty after close")
	}
	state, _ := e.SymbolState("600519")
	if state.LastPriceCents != 1000 || state.OpenCents != 1010 || state.HighCents != 1010 ||
		state.LowCents != 1000 || state.Volume != 200 || state.AmountCents != 201_000 || state.TradeCount != 2 {
		t.Fatalf("symbol state = %+v", state)
	}
	if e.Phase() != PhaseClosed {
		t.Fatalf("phase = %s", e.Phase())
	}

	// New orders after close are rejected by the engine with a release task.
	after := mustCmd(t, e, limitDay("late", "u9", domain.SideBuy, 1000, 100))
	if len(after.OrderEvents) != 1 || after.OrderEvents[0].Event != string(domain.EventEngineReject) ||
		after.OrderEvents[0].RejectCode != domain.RejectInvalidState || len(after.Tasks) != 1 ||
		after.Tasks[0].Type != TaskReleaseReservation {
		t.Fatalf("after-close reject = %+v", after)
	}
	reopen := mustCmd(t, e, phaseCmd(PhaseContinuous))
	if reopen.Invalid == nil || reopen.Invalid.Kind != "INVALID_PHASE_TRANSITION" || e.Phase() != PhaseClosed {
		t.Fatalf("closed must be terminal: %+v", reopen)
	}
}

func TestAuctionSelfTradePrevention(t *testing.T) {
	e := newEngineForTest(t, PhaseOpeningAuction)
	mustCmd(t, e, limitDay("a-buy", "A", domain.SideBuy, 1010, 100))
	res := mustCmd(t, e, limitDay("a-sell", "A", domain.SideSell, 1000, 100))
	if names := namesFor(res.OrderEvents, "a-buy"); !reflect.DeepEqual(names, []string{"SELF_TRADE_CANCEL"}) {
		t.Fatalf("a-buy events = %v", names)
	}
	if names := namesFor(res.OrderEvents, "a-sell"); !reflect.DeepEqual(names, []string{"ACCEPT_OPEN"}) {
		t.Fatalf("a-sell events = %v", names)
	}
	if o := mustOrder(t, e, "a-buy"); o.Status != domain.StatusCancelled || o.RemainingQty != 0 {
		t.Fatalf("a-buy = %+v", o)
	}
	if len(releaseTasksFor(res.Tasks, "a-buy")) != 1 {
		t.Fatalf("a-buy release = %+v", res.Tasks)
	}
	mustCmd(t, e, limitDay("b-buy", "B", domain.SideBuy, 1000, 100))
	phaseRes := mustCmd(t, e, phaseCmd(PhaseContinuous))
	if len(phaseRes.Trades) != 1 || phaseRes.Trades[0].BuyerAccountID != "B" ||
		phaseRes.Trades[0].SellerAccountID != "A" || phaseRes.Trades[0].PriceCents != 1000 ||
		phaseRes.Trades[0].Qty != 100 {
		t.Fatalf("auction trade = %+v", phaseRes.Trades)
	}

	// Closing auction: a new order crossing a same-account resting order
	// cancels the resting order before the auction runs.
	e2 := newEngineForTest(t, PhaseContinuous)
	mustCmd(t, e2, limitDay("a-rest", "A", domain.SideBuy, 1000, 100))
	mustCmd(t, e2, phaseCmd(PhaseClosingAuction))
	cancelRes := mustCmd(t, e2, limitDay("a-new-sell", "A", domain.SideSell, 990, 100))
	if names := namesFor(cancelRes.OrderEvents, "a-rest"); !reflect.DeepEqual(names, []string{"SELF_TRADE_CANCEL"}) {
		t.Fatalf("a-rest events = %v", names)
	}
	if names := namesFor(cancelRes.OrderEvents, "a-new-sell"); !reflect.DeepEqual(names, []string{"ACCEPT_OPEN"}) {
		t.Fatalf("a-new-sell events = %v", names)
	}
	closeRes := mustCmd(t, e2, phaseCmd(PhaseClosed))
	if len(closeRes.Trades) != 0 {
		t.Fatalf("self-crossing closing auction must not trade: %+v", closeRes.Trades)
	}
	if o := mustOrder(t, e2, "a-new-sell"); o.Status != domain.StatusExpired {
		t.Fatalf("a-new-sell = %+v", o)
	}
}

func TestHaltResumeAndExpireDay(t *testing.T) {
	e := newEngineForTest(t, PhaseContinuous)
	mustCmd(t, e, limitDay("s", "seller", domain.SideSell, 1000, 200))
	mustCmd(t, e, limitDay("b", "buyer", domain.SideBuy, 1000, 100))
	if o := mustOrder(t, e, "s"); o.Status != domain.StatusPartiallyFilled || o.FilledQty != 100 || o.RemainingQty != 100 {
		t.Fatalf("s = %+v", o)
	}
	halt := mustCmd(t, e, haltCmd("600519"))
	if names := namesFor(halt.OrderEvents, "s"); !reflect.DeepEqual(names, []string{"HALT_CANCEL"}) {
		t.Fatalf("halt events = %v", names)
	}
	if o := mustOrder(t, e, "s"); o.Status != domain.StatusCancelled || o.FilledQty != 100 || o.RemainingQty != 0 {
		t.Fatalf("s after halt = %+v", o)
	}
	if len(releaseTasksFor(halt.Tasks, "s")) != 1 {
		t.Fatalf("halt release = %+v", halt.Tasks)
	}
	rej := mustCmd(t, e, limitDay("while-halted", "buyer2", domain.SideBuy, 1000, 100))
	if len(rej.OrderEvents) != 1 || rej.OrderEvents[0].RejectCode != domain.RejectSuspended {
		t.Fatalf("halted reject = %+v", rej.OrderEvents)
	}
	mustCmd(t, e, resumeCmd("600519"))
	mustCmd(t, e, limitDay("b2", "buyer2", domain.SideBuy, 990, 100))
	expire := mustCmd(t, e, expireDeyCmd())
	if names := namesFor(expire.OrderEvents, "b2"); !reflect.DeepEqual(names, []string{"EXPIRE"}) {
		t.Fatalf("expire events = %v", names)
	}
	if ev := eventsFor(expire.OrderEvents, "b2")[0]; ev.FromStatus != domain.StatusOpen ||
		ev.ToStatus != domain.StatusExpired || ev.Reason != "EXPIRE_DAY" {
		t.Fatalf("expire event = %+v", ev)
	}
	if len(releaseTasksFor(expire.Tasks, "b2")) != 1 {
		t.Fatalf("expire release = %+v", expire.Tasks)
	}
	if bad := mustCmd(t, e, haltCmd("000001")); bad.Invalid == nil || bad.Invalid.Kind != "UNKNOWN_SYMBOL" {
		t.Fatalf("unknown halt = %+v", bad)
	}
	if bad := mustCmd(t, e, resumeCmd("000001")); bad.Invalid == nil || bad.Invalid.Kind != "UNKNOWN_SYMBOL" {
		t.Fatalf("unknown resume = %+v", bad)
	}
}

func TestRejectsAndInvalidCommands(t *testing.T) {
	e := newEngineForTest(t, PhasePreOpen)
	pre := mustCmd(t, e, limitDay("pre", "u1", domain.SideBuy, 1000, 100))
	if len(pre.OrderEvents) != 1 || pre.OrderEvents[0].Event != string(domain.EventEngineReject) ||
		pre.OrderEvents[0].RejectCode != domain.RejectInvalidState {
		t.Fatalf("pre_open order = %+v", pre.OrderEvents)
	}
	if o := mustOrder(t, e, "pre"); o.Status != domain.StatusRejected || o.RemainingQty != 0 || o.FilledQty != 0 ||
		o.RejectCode != domain.RejectInvalidState {
		t.Fatalf("pre order = %+v", o)
	}
	mustCmd(t, e, phaseCmd(PhaseOpeningAuction))

	lot := mustCmd(t, e, limitDay("lot", "u1", domain.SideBuy, 1000, 150))
	if lot.OrderEvents[0].RejectCode != domain.RejectLot {
		t.Fatalf("lot reject = %+v", lot.OrderEvents)
	}
	high := mustCmd(t, e, limitDay("high", "u1", domain.SideBuy, 1200, 100))
	if high.OrderEvents[0].RejectCode != domain.RejectPriceBand {
		t.Fatalf("high reject = %+v", high.OrderEvents)
	}
	low := mustCmd(t, e, limitDay("low", "u1", domain.SideBuy, 800, 100))
	if low.OrderEvents[0].RejectCode != domain.RejectPriceBand {
		t.Fatalf("low reject = %+v", low.OrderEvents)
	}
	unknownSym := mustCmd(t, e, submitCmd("sym", "", "u1", "000001", domain.SideBuy,
		domain.OrderTypeLimit, domain.TIFDay, 1000, 100))
	if unknownSym.OrderEvents[0].RejectCode != domain.RejectSymbolDisabled {
		t.Fatalf("symbol reject = %+v", unknownSym.OrderEvents)
	}
	mkt := mustCmd(t, e, marketOrderCmd("mkt", "u1", domain.SideBuy, 100))
	if mkt.OrderEvents[0].RejectCode != domain.RejectInvalidOrder {
		t.Fatalf("market reject = %+v", mkt.OrderEvents)
	}

	// Structurally invalid commands are invalid commands (no stored order).
	for _, cmd := range []Command{
		submitCmd("bad1", "", "u1", "600519", domain.SideBuy, domain.OrderTypeMarket, domain.TIFDay, 0, 100),
		submitCmd("bad2", "", "u1", "600519", domain.SideBuy, domain.OrderTypeLimit, domain.TIFDay, 0, 100),
		submitCmd("", "", "u1", "600519", domain.SideBuy, domain.OrderTypeLimit, domain.TIFDay, 1000, 100),
	} {
		res := mustCmd(t, e, cmd)
		if res.Invalid == nil || res.Invalid.Kind != "MALFORMED_ORDER" || len(res.OrderEvents) != 0 ||
			len(res.Trades) != 0 || len(res.Tasks) != 0 {
			t.Fatalf("malformed %+v -> %+v", cmd.Order, res)
		}
	}

	// Valid order, then duplicate order id and duplicate client order id.
	dup := submitCmd("dup", "cid-1", "u1", "600519", domain.SideBuy, domain.OrderTypeLimit, domain.TIFDay, 1000, 100)
	ok := mustCmd(t, e, dup)
	if ok.Invalid != nil || len(ok.OrderEvents) != 1 || ok.OrderEvents[0].Event != "ACCEPT_OPEN" {
		t.Fatalf("valid order = %+v", ok)
	}
	dupID := mustCmd(t, e, submitCmd("dup", "cid-2", "u2", "600519", domain.SideBuy, domain.OrderTypeLimit, domain.TIFDay, 1000, 100))
	if dupID.Invalid == nil || dupID.Invalid.Kind != "DUPLICATE_ORDER" || len(dupID.OrderEvents) != 0 {
		t.Fatalf("duplicate order id = %+v", dupID)
	}
	dupClient := mustCmd(t, e, submitCmd("dup2", "cid-1", "u1", "600519", domain.SideBuy, domain.OrderTypeLimit, domain.TIFDay, 1000, 100))
	if dupClient.Invalid == nil || dupClient.Invalid.Kind != "DUPLICATE_CLIENT_ORDER" {
		t.Fatalf("duplicate client order = %+v", dupClient)
	}
	// The same client_order_id is allowed for a different account.
	otherAccount := mustCmd(t, e, submitCmd("dup3", "cid-1", "u2", "600519", domain.SideBuy, domain.OrderTypeLimit, domain.TIFDay, 1000, 100))
	if otherAccount.Invalid != nil {
		t.Fatalf("same client id different account = %+v", otherAccount)
	}
	if bad := mustCmd(t, e, Command{Type: CommandType("BOGUS")}); bad.Invalid == nil || bad.Invalid.Kind != "UNKNOWN_COMMAND" {
		t.Fatalf("unknown command = %+v", bad)
	}
	if bad := mustCmd(t, e, cancelCmd("missing")); bad.Invalid == nil || bad.Invalid.Kind != "UNKNOWN_ORDER" {
		t.Fatalf("unknown cancel = %+v", bad)
	}
	// Journal seq is contiguous across valid, rejected and invalid commands.
	journal := e.Journal()
	if len(journal) != int(e.LastSeq()) {
		t.Fatalf("journal len %d != last seq %d", len(journal), e.LastSeq())
	}
	for i, entry := range journal {
		if entry.Seq != int64(i+1) {
			t.Fatalf("journal[%d].Seq = %d", i, entry.Seq)
		}
	}
}
