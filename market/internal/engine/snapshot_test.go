package engine

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"quantsage/market/internal/domain"
)

func snapshotTestConfig() Config {
	return Config{
		TradeDate:    testTradeDate,
		InitialPhase: PhasePreOpen,
		Symbols: []SymbolConfig{
			{Symbol: "600519", PrevCloseCents: 1000, LimitUpCents: 1100, LimitDownCents: 900},
			{Symbol: "300750", PrevCloseCents: 2000, LimitUpCents: 2400, LimitDownCents: 1600},
		},
	}
}

func cmdOn(symbol, id, clientID, account string, side domain.Side, typ domain.OrderType, tif domain.TIF, price, qty int64) Command {
	return submitCmd(id, clientID, account, symbol, side, typ, tif, price, qty)
}

func TestSnapshotReplayAndDeterminism(t *testing.T) {
	cfg := snapshotTestConfig()
	e, err := NewEngine(cfg)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	run := func(c Command) CommandResult { return mustCmd(t, e, c) }

	run(phaseCmd(PhaseOpeningAuction))
	// Opening auction orders on two symbols, including a same-account cross.
	run(cmdOn("600519", "o1", "c1", "a1", domain.SideBuy, domain.OrderTypeLimit, domain.TIFDay, 1050, 100))
	run(cmdOn("600519", "o2", "c2", "a2", domain.SideSell, domain.OrderTypeLimit, domain.TIFDay, 1000, 100))
	run(cmdOn("600519", "o3", "c3", "a1", domain.SideSell, domain.OrderTypeLimit, domain.TIFDay, 1020, 100))
	run(cmdOn("600519", "o4", "c4", "a3", domain.SideBuy, domain.OrderTypeLimit, domain.TIFDay, 1030, 100))
	run(cmdOn("300750", "o5", "c5", "a1", domain.SideBuy, domain.OrderTypeLimit, domain.TIFDay, 2200, 100))
	run(cmdOn("300750", "o6", "c6", "a2", domain.SideSell, domain.OrderTypeLimit, domain.TIFDay, 2100, 100))
	run(cmdOn("600519", "o7", "c7", "a3", domain.SideBuy, domain.OrderTypeLimit, domain.TIFIOC, 990, 100))
	run(phaseCmd(PhaseContinuous))

	// Continuous: self-trade cancel, partial fills, cancel flows, halt/resume.
	run(cmdOn("600519", "o8", "c8", "a1", domain.SideBuy, domain.OrderTypeLimit, domain.TIFIOC, 1050, 100))
	run(cmdOn("600519", "o9", "c9", "a2", domain.SideBuy, domain.OrderTypeLimit, domain.TIFDay, 990, 100))
	run(cmdOn("600519", "o10", "c10", "a3", domain.SideSell, domain.OrderTypeMarket, domain.TIFIOC, 0, 100))
	run(cmdOn("600519", "o11", "c11", "a1", domain.SideSell, domain.OrderTypeLimit, domain.TIFDay, 1050, 100))
	run(cancelCmd("o11"))
	run(cancelCmd("o11"))
	run(haltCmd("300750"))
	run(resumeCmd("300750"))
	run(Command{Type: CommandType("BOGUS")})
	run(cmdOn("000001", "rej-sym", "c21", "a1", domain.SideBuy, domain.OrderTypeLimit, domain.TIFDay, 1000, 100))
	run(phaseCmd(PhaseLunchBreak))
	run(phaseCmd(PhaseContinuous))
	// More continuous activity before the mid snapshot.
	run(cmdOn("600519", "o12", "c12", "a2", domain.SideSell, domain.OrderTypeLimit, domain.TIFDay, 1000, 400))
	run(cmdOn("600519", "o13", "c13", "a1", domain.SideBuy, domain.OrderTypeLimit, domain.TIFDay, 1000, 200))
	run(cmdOn("300750", "o14", "c14", "a2", domain.SideSell, domain.OrderTypeLimit, domain.TIFDay, 2050, 200))
	run(cmdOn("300750", "o15", "c15", "a3", domain.SideBuy, domain.OrderTypeLimit, domain.TIFIOC, 2100, 100))

	midSeq := e.LastSeq()
	midSnap, err := e.Snapshot()
	if err != nil {
		t.Fatalf("mid snapshot: %v", err)
	}
	midHash, err := e.StateHash()
	if err != nil {
		t.Fatalf("mid hash: %v", err)
	}

	// Closing auction plus more continuous activity after the snapshot.
	run(cmdOn("300750", "o16", "c16", "a1", domain.SideBuy, domain.OrderTypeLimit, domain.TIFDay, 2000, 100))
	run(phaseCmd(PhaseClosingAuction))
	run(cmdOn("600519", "o17", "c17", "a3", domain.SideSell, domain.OrderTypeLimit, domain.TIFDay, 1020, 500))
	run(cmdOn("300750", "o18", "c18", "a2", domain.SideSell, domain.OrderTypeLimit, domain.TIFDay, 2000, 300))
	run(cmdOn("300750", "o19", "c19", "a1", domain.SideBuy, domain.OrderTypeLimit, domain.TIFIOC, 1900, 100))
	run(phaseCmd(PhaseClosed))
	run(cmdOn("600519", "late", "c20", "a1", domain.SideBuy, domain.OrderTypeLimit, domain.TIFDay, 1000, 100))

	finalSnap, err := e.Snapshot()
	if err != nil {
		t.Fatalf("final snapshot: %v", err)
	}
	finalShapAgain, err := e.Snapshot()
	if err != nil || !bytes.Equal(finalSnap, finalShapAgain) {
		t.Fatalf("snapshot must be byte-deterministic (err=%v)", err)
	}
	finalHash, err := e.StateHash()
	if err != nil {
		t.Fatalf("final hash: %v", err)
	}

	// Snapshot restore round-trips exactly.
	restored, err := RestoreSnapshot(finalSnap)
	if err != nil {
		t.Fatalf("RestoreSnapshot: %v", err)
	}
	if err := restored.CheckInvariants(); err != nil {
		t.Fatalf("restored invariants: %v", err)
	}
	restoredSnap, err := restored.Snapshot()
	if err != nil || !bytes.Equal(restoredSnap, finalSnap) {
		t.Fatalf("restored snapshot bytes differ (err=%v)", err)
	}
	if h, err := restored.StateHash(); err != nil || h != finalHash {
		t.Fatalf("restored hash = %s want %s (err=%v)", h, finalHash, err)
	}

	// Full replay from the journal reproduces outputs and state.
	journal := e.Journal()
	if len(journal) != int(e.LastSeq()) {
		t.Fatalf("journal len %d != seq %d", len(journal), e.LastSeq())
	}
	replayed, err := Replay(cfg, journal)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	replayedSnap, err := replayed.Snapshot()
	if err != nil || !bytes.Equal(replayedSnap, finalSnap) {
		t.Fatalf("replayed snapshot differs (err=%v)", err)
	}
	if h, _ := replayed.StateHash(); h != finalHash {
		t.Fatalf("replayed hash = %s want %s", h, finalHash)
	}
	// Replay output determinism is explicitly checked entry by entry as well.
	if !reflect.DeepEqual(replayed.Journal(), journal) {
		t.Fatal("replayed journal outputs differ")
	}

	// Mid snapshot + journal tail replay reproduces the same final state.
	midRestored, err := RestoreSnapshot(midSnap)
	if err != nil {
		t.Fatalf("RestoreSnapshot(mid): %v", err)
	}
	if h, _ := midRestored.StateHash(); h != midHash {
		t.Fatalf("mid restored hash = %s want %s", h, midHash)
	}
	if midRestored.LastSeq() != midSeq {
		t.Fatalf("mid restored seq = %d want %d", midRestored.LastSeq(), midSeq)
	}
	if err := ReplayEntries(midRestored, journal[midSeq:]); err != nil {
		t.Fatalf("tail replay: %v", err)
	}
	tailSnap, err := midRestored.Snapshot()
	if err != nil || !bytes.Equal(tailSnap, finalSnap) {
		t.Fatalf("tail replay snapshot differs (err=%v)", err)
	}
	if h, _ := midRestored.StateHash(); h != finalHash {
		t.Fatalf("tail replay hash = %s want %s", h, finalHash)
	}

	// Seq continuity and snapshot validation guards.
	if _, err := RestoreSnapshot([]byte("{not json")); err == nil {
		t.Fatal("expected malformed snapshot error")
	}
	var raw map[string]any
	if err := json.Unmarshal(finalSnap, &raw); err != nil {
		t.Fatal(err)
	}
	raw["schema_version"] = 999
	badVersion, _ := json.Marshal(raw)
	if _, err := RestoreSnapshot(badVersion); err == nil {
		t.Fatal("expected unsupported snapshot version error")
	}
	// Journal seq must be contiguous.
	holes := append([]JournalEntry(nil), journal...)
	holes = append(holes[:len(holes)-1], holes[len(holes)-1])
	badTail := JournalEntry{Seq: journal[len(journal)-1].Seq + 5, Command: journal[len(journal)-1].Command, Result: journal[len(journal)-1].Result}
	if err := ReplayEntries(newEngineForTest(t, PhasePreOpen), append(holes[:len(holes)-1], badTail)); err == nil {
		t.Fatal("expected journal seq gap error")
	}
}
