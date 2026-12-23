package engine

import (
	"testing"

	"quantsage/market/internal/domain"
)

func newDayCmd(tradeDate domain.Date, symbols ...SymbolConfig) Command {
	if len(symbols) == 0 {
		symbols = []SymbolConfig{{Symbol: "600519", PrevCloseCents: 1050, LimitUpCents: 1155, LimitDownCents: 945}}
	}
	return Command{Type: CommandNewDay, TradeDate: tradeDate, Symbols: symbols}
}

func TestNewDayRollsOverAfterClosed(t *testing.T) {
	e := newEngineForTest(t, PhaseContinuous)
	mustCmd(t, e, limitDay("o1", "acct-a", domain.SideBuy, 1000, 100))
	if o := mustOrder(t, e, "o1"); o.Status != domain.StatusOpen {
		t.Fatalf("o1 status = %s", o.Status)
	}
	mustCmd(t, e, phaseCmd(PhaseClosed))
	if o := mustOrder(t, e, "o1"); o.Status != domain.StatusExpired {
		t.Fatalf("o1 after close = %s", o.Status)
	}
	nextDate := domain.Date("2026-12-25")
	res := mustCmd(t, e, newDayCmd(nextDate, SymbolConfig{
		Symbol: "600519", PrevCloseCents: 1050, LimitUpCents: 1155, LimitDownCents: 945,
	}))
	if e.TradeDate() != nextDate {
		t.Fatalf("trade date = %s want %s", e.TradeDate(), nextDate)
	}
	if e.Phase() != PhasePreOpen {
		t.Fatalf("phase = %s want pre_open", e.Phase())
	}
	if res.Seq != e.LastSeq() {
		t.Fatalf("result seq = %d last = %d", res.Seq, e.LastSeq())
	}
	if _, ok := e.Order("o1"); ok {
		t.Fatal("previous-day order should not remain in engine memory")
	}
	spec, ok := e.SymbolSpec("600519")
	if !ok || spec.PrevCloseCents != 1050 || spec.LimitUpCents != 1155 || spec.LimitDownCents != 945 {
		t.Fatalf("symbol spec after new day = %+v ok=%v", spec, ok)
	}
	// pre_open rejects new orders at the engine level.
	res = mustCmd(t, e, limitDay("o2", "acct-a", domain.SideBuy, 1000, 100))
	if len(res.OrderEvents) != 1 || res.OrderEvents[0].Event != string(domain.EventEngineReject) {
		t.Fatalf("pre_open submit events = %+v", res.OrderEvents)
	}
	if o, ok := e.Order("o2"); !ok || o.Status != domain.StatusRejected {
		t.Fatalf("pre_open order = %+v ok=%v", o, ok)
	}
	// The new day trades within its own band.
	mustCmd(t, e, phaseCmd(PhaseOpeningAuction))
	mustCmd(t, e, phaseCmd(PhaseContinuous))
	mustCmd(t, e, limitDay("o3", "acct-a", domain.SideBuy, 1050, 100))
	if o := mustOrder(t, e, "o3"); o.TradeDate != nextDate || o.Status != domain.StatusOpen {
		t.Fatalf("o3 = %+v", o)
	}
	// Snapshot round-trips identically and journal replay reproduces state.
	snap, err := e.Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	restored, err := RestoreSnapshot(snap)
	if err != nil {
		t.Fatalf("RestoreSnapshot: %v", err)
	}
	hashBefore, _ := e.StateHash()
	hashAfter, _ := restored.StateHash()
	if hashBefore != hashAfter {
		t.Fatalf("state hash mismatch: %s vs %s", hashBefore, hashAfter)
	}
	if restored.TradeDate() != nextDate {
		t.Fatalf("restored trade date = %s", restored.TradeDate())
	}
	replayed, err := NewEngine(Config{TradeDate: testTradeDate, InitialPhase: PhaseContinuous, Symbols: []SymbolConfig{testSymbolConfig()}})
	if err != nil {
		t.Fatalf("NewEngine replay: %v", err)
	}
	if err := ReplayEntries(replayed, e.Journal()); err != nil {
		t.Fatalf("ReplayEntries: %v", err)
	}
	if h, _ := replayed.StateHash(); h != hashBefore {
		t.Fatalf("replayed hash mismatch: %s vs %s", h, hashBefore)
	}
}

func TestNewDayRequiresClosedPhase(t *testing.T) {
	e := newEngineForTest(t, PhaseContinuous)
	before, _ := e.StateHash()
	if _, err := e.ProcessCommand(newDayCmd("2026-12-25")); err == nil {
		t.Fatal("NEW_DAY in continuous phase must fail")
	}
	after, _ := e.StateHash()
	if before != after {
		t.Fatal("failed NEW_DAY must not mutate engine state")
	}
}

func TestNewDayRejectsSymbolMismatch(t *testing.T) {
	e := newEngineForTest(t, PhaseClosed)
	if _, err := e.ProcessCommand(newDayCmd("2026-12-25", SymbolConfig{
		Symbol: "000001", PrevCloseCents: 1000, LimitUpCents: 1100, LimitDownCents: 900,
	})); err == nil {
		t.Fatal("NEW_DAY with changed symbol set must fail")
	}
	if e.TradeDate() != testTradeDate {
		t.Fatalf("trade date mutated to %s", e.TradeDate())
	}
}

func TestNewDayCarriesHaltedFlag(t *testing.T) {
	e := newEngineForTest(t, PhaseClosed)
	mustCmd(t, e, newDayCmd("2026-12-25", SymbolConfig{
		Symbol: "600519", PrevCloseCents: 1050, LimitUpCents: 1155, LimitDownCents: 945, Halted: true,
	}))
	mustCmd(t, e, phaseCmd(PhaseContinuous))
	res := mustCmd(t, e, limitDay("halted-buy", "acct-a", domain.SideBuy, 1050, 100))
	if len(res.OrderEvents) != 1 || res.OrderEvents[0].RejectCode != domain.RejectSuspended {
		t.Fatalf("halted symbol submit = %+v", res.OrderEvents)
	}
}
