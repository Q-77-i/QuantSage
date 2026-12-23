package domain

import (
	"errors"
	"math/rand"
	"testing"
)

func TestLedgerPostValidationAndIdempotency(t *testing.T) {
	l := NewLedger()
	if err := l.GenesisFunding("tx-1", "idem-1", "alice", 100_000); err != nil {
		t.Fatalf("genesis: %v", err)
	}
	// Replaying the same transaction id/key is a no-op.
	if err := l.GenesisFunding("tx-1", "idem-1", "alice", 100_000); err != nil {
		t.Fatalf("idempotent replay: %v", err)
	}
	if got := l.Balance(CashAccountID("alice"), BucketAvailable); got != 100_000 {
		t.Fatalf("balance after replay = %d", got)
	}
	// Reusing the key with a different transaction is a conflict.
	if err := l.GenesisFunding("tx-2", "idem-1", "alice", 50_000); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("expected idempotency conflict, got %v", err)
	}
	// Unbalanced transaction is rejected.
	err := l.Post(Transaction{
		ID: "tx-bad", Type: TxAdjustment, IdempotencyKey: "idem-bad",
		Entries: []Entry{
			{LedgerAccountID: CashAccountID("alice"), Bucket: BucketAvailable, Delta: 10},
			{LedgerAccountID: CashIssuerAccountID, Bucket: BucketAvailable, Delta: -9},
		},
	})
	if !errors.Is(err, ErrUnbalanced) {
		t.Fatalf("expected unbalanced error, got %v", err)
	}
	// Overdrawing a participant is rejected atomically.
	err = l.Post(Transaction{
		ID: "tx-overdraw", Type: TxAdjustment, IdempotencyKey: "idem-overdraw",
		Entries: []Entry{
			{LedgerAccountID: CashAccountID("alice"), Bucket: BucketAvailable, Delta: -200_000},
			{LedgerAccountID: CashIssuerAccountID, Bucket: BucketAvailable, Delta: 200_000},
		},
	})
	if !errors.Is(err, ErrInsufficientBalance) {
		t.Fatalf("expected insufficient balance, got %v", err)
	}
	if got := l.Balance(CashAccountID("alice"), BucketAvailable); got != 100_000 {
		t.Fatalf("balance after failed post = %d", got)
	}
	if err := l.CheckBasicInvariants(); err != nil {
		t.Fatalf("invariants: %v", err)
	}
}

func TestT1UnlockBeforeSell(t *testing.T) {
	l := NewLedger()
	if err := l.GenesisFunding("tx-gb", "idem-gb", "buyer", 100_000_000); err != nil {
		t.Fatal(err)
	}
	if err := l.GenesisFunding("tx-gs", "idem-gs", "seller", 100_000_000); err != nil {
		t.Fatal(err)
	}
	if err := l.InitialAllocation("tx-alloc", "idem-alloc", "seller", "600519", "lot-s", 100, "2026-12-24", "2026-12-24"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.ReserveSell("tx-fs", "idem-fs", "s1", "seller", "600519", 100, 1000, "2026-12-24"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.ReserveBuy("tx-fb", "idem-fb", "b1", "buyer", "600519", 100, 1100); err != nil {
		t.Fatal(err)
	}
	if _, err := l.SettleTrade("tx-fill", "idem-fill", TradeFill{
		TradeID: "t1", BuyOrderID: "b1", SellOrderID: "s1", Symbol: "600519",
		BuyerAccountID: "buyer", SellerAccountID: "seller", PriceCents: 1000, Qty: 100,
		TradeDate: "2026-12-24", SellableDate: "2026-12-25",
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.ReleaseReservation("tx-rb", "idem-rb", "b1"); err != nil {
		t.Fatal(err)
	}
	if err := l.ReleaseReservation("tx-rs", "idem-rs", "s1"); err != nil {
		t.Fatal(err)
	}
	// Same-day sell must be rejected: the lot is locked and sellable next day.
	if _, err := l.ReserveSell("tx-sell-same-day", "idem-ss", "s2", "buyer", "600519", 100, 1000, "2026-12-24"); err == nil {
		t.Fatal("expected same-day sell rejection")
	} else if code, ok := RejectCodeOf(err); !ok || code != RejectInsufficient {
		t.Fatalf("unexpected same-day sell error: %v", err)
	}
	// Unlock on the next trading day, then selling succeeds.
	unlocked, err := l.UnlockT1("tx-unlock", "idem-unlock", "buyer", "600519", "2026-12-25")
	if err != nil || unlocked != 100 {
		t.Fatalf("unlock=%d err=%v", unlocked, err)
	}
	if _, err := l.ReserveSell("tx-sell-next-day", "idem-sn", "s2", "buyer", "600519", 100, 1000, "2026-12-25"); err != nil {
		t.Fatalf("next-day sell should reserve: %v", err)
	}
	if err := l.CheckBasicInvariants(); err != nil {
		t.Fatalf("invariants: %v", err)
	}
}

func TestFIFOAndLotCostBasis(t *testing.T) {
	l := NewLedger()
	for _, owner := range []string{"buyer", "seller"} {
		if err := l.GenesisFunding("tx-gen-"+owner, "idem-gen-"+owner, owner, 100_000_000); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.InitialAllocation("tx-alloc-1", "idem-alloc-1", "seller", "600519", "lot-1", 100,
		"2026-12-24", "2026-12-24"); err != nil {
		t.Fatal(err)
	}
	if err := l.InitialAllocation("tx-alloc-2", "idem-alloc-2", "seller", "600519", "lot-2", 100,
		"2026-12-24", "2026-12-24"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.ReserveSell("tx-fs", "idem-fs", "sell", "seller", "600519", 150, 900, "2026-12-24"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.ReserveBuy("tx-fb", "idem-fb", "buy", "buyer", "600519", 150, 1200); err != nil {
		t.Fatal(err)
	}
	res, err := l.SettleTrade("tx-fill", "idem-fill", TradeFill{
		TradeID: "trade-fifo", BuyOrderID: "buy", SellOrderID: "sell", Symbol: "600519",
		BuyerAccountID: "buyer", SellerAccountID: "seller", PriceCents: 1000, Qty: 150,
		TradeDate: "2026-12-24", SellableDate: "2026-12-25",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.BuyerCashDebit != 150_500 || res.SellerCashCredit != 149_425 || res.FeeIncomeCents != 1_075 {
		t.Fatalf("unexpected fees/amounts: %+v", res)
	}
	lot1, _ := l.LotView("lot-1")
	lot2, _ := l.LotView("lot-2")
	if lot1.RemainingQty != 0 || lot1.FrozenQty != 0 {
		t.Fatalf("lot1 should be fully consumed: %+v", lot1)
	}
	if lot2.RemainingQty != 50 || lot2.FrozenQty != 0 {
		t.Fatalf("lot2 should retain 50 shares with 0 frozen: %+v", lot2)
	}
	if err := l.ReleaseReservation("tx-rs", "idem-rs", "sell"); err != nil {
		t.Fatal(err)
	}
	lot2, _ = l.LotView("lot-2")
	if lot2.FrozenQty != 0 || lot2.RemainingQty != 50 {
		t.Fatalf("lot2 after release: %+v", lot2)
	}
	// Realized P&L on cost-basis-0 initial lots equals seller net proceeds.
	if res.RealizedPnLCents != 149_425 {
		t.Fatalf("realized pnl=%d want 149425", res.RealizedPnLCents)
	}
	if err := l.CheckBasicInvariants(); err != nil {
		t.Fatalf("invariants: %v", err)
	}
}

func TestAdjustmentRollbackOnOverdraw(t *testing.T) {
	l := NewLedger()
	if err := l.GenesisFunding("tx-gen", "idem-gen", "alice", 10_000); err != nil {
		t.Fatal(err)
	}
	before := l.Transactions()
	if _, err := l.ApplyAdjustment("tx-adj", "idem-adj", "req-1", "admin",
		CashAccountID("alice"), CashIssuerAccountID, AssetCNY, BucketAvailable, BucketAvailable, -20_000); err == nil {
		t.Fatal("expected overdraw adjustment to fail")
	}
	if len(l.Transactions()) != len(before) || l.Balance(CashAccountID("alice"), BucketAvailable) != 10_000 {
		t.Fatal("failed adjustment must not mutate ledger")
	}
}

func TestOrderValidationAndFillTransitions(t *testing.T) {
	o := &Order{
		ID: "o1", AccountID: "alice", Symbol: "600519", Side: SideBuy, Type: OrderTypeLimit,
		TIF: TIFDay, PriceCents: 1000, Qty: 300, RemainingQty: 300, Status: StatusQueued,
	}
	if err := ValidateOrderFields(o); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if err := ApplyFill(o, 100, EventAcceptPartial); err != nil {
		t.Fatalf("apply partial: %v", err)
	}
	if o.Status != StatusPartiallyFilled || o.FilledQty != 100 || o.RemainingQty != 200 {
		t.Fatalf("after partial: %+v", o)
	}
	if err := ApplyFill(o, 200, EventFullFill); err != nil {
		t.Fatalf("apply full: %v", err)
	}
	if o.Status != StatusFilled || o.RemainingQty != 0 {
		t.Fatalf("after full: %+v", o)
	}
	if err := ApplyFill(o, 100, EventPartialFill); err == nil {
		t.Fatal("expected fill beyond remaining to fail")
	}
	// Terminal order with non-zero remaining is structurally invalid.
	bad := *o
	bad.Status = StatusCancelled
	bad.RemainingQty = 100
	if err := ValidateOrderFields(&bad); err == nil {
		t.Fatal("expected terminal remaining invariant to fail")
	}
}

// TestRandomLedgerOperationsKeepInvariants runs a deterministic mix of
// genesis, allocation, T+1 unlock, reserve, partial/full settle and release
// operations and checks the ledger invariants and global conservation after
// every step.
func TestRandomLedgerOperationsKeepInvariants(t *testing.T) {
	rng := rand.New(rand.NewSource(20261224))
	l := NewLedger()
	symbol := "600519"
	accounts := []string{"p0", "p1", "p2", "p3"}
	for _, a := range accounts {
		if err := l.GenesisFunding("gen-"+a, "gen-"+a, a, 100_000_000); err != nil {
			t.Fatal(err)
		}
		if err := l.InitialAllocation("alloc-"+a, "alloc-"+a, a, symbol, "lot-init-"+a, 1_000,
			"2026-12-24", "2026-12-24"); err != nil {
			t.Fatal(err)
		}
	}
	type openOrder struct {
		id      string
		account string
		side    Side
		qty     int64
	}
	open := make([]openOrder, 0)
	seq := 0
	nextID := func(prefix string) string {
		seq++
		return prefix + "-" + string(rune('0'+seq%10)) + "-" + itoa(seq)
	}
	release := func(orderID string) {
		if err := l.ReleaseReservation(nextID("rel"), "rel-"+orderID, orderID); err != nil {
			t.Fatalf("release %s: %v", orderID, err)
		}
	}
	for step := 0; step < 1000; step++ {
		switch rng.Intn(6) {
		case 0, 1:
			account := accounts[rng.Intn(len(accounts))]
			qty := int64(100 + 100*rng.Intn(2))
			id := nextID("buy")
			if _, err := l.ReserveBuy("fb-"+id, "fb-"+id, id, account, symbol, qty, 1500); err != nil {
				t.Fatalf("step %d reserve buy: %v", step, err)
			}
			open = append(open, openOrder{id: id, account: account, side: SideBuy, qty: qty})
		case 2:
			account := accounts[rng.Intn(len(accounts))]
			id := nextID("sell")
			if _, err := l.ReserveSell("fs-"+id, "fs-"+id, id, account, symbol, 100, 500, "2026-12-24"); err != nil {
				// No unlocked shares yet or already reserved; skip this branch.
				continue
			}
			open = append(open, openOrder{id: id, account: account, side: SideSell, qty: 100})
		case 3:
			var bi, si = -1, -1
			for i, o := range open {
				if o.side == SideBuy && bi == -1 {
					bi = i
				}
				if o.side == SideSell && si == -1 {
					si = i
				}
			}
			if bi < 0 || si < 0 {
				continue
			}
			b, s := open[bi], open[si]
			if b.account == s.account {
				// Deterministic skip; self-trade is rejected in the engine.
				continue
			}
			qty := int64(100)
			if b.qty < qty || s.qty < qty {
				continue
			}
			tradeID := nextID("trade")
			if _, err := l.SettleTrade("st-"+tradeID, "st-"+tradeID, TradeFill{
				TradeID: tradeID, BuyOrderID: b.id, SellOrderID: s.id, Symbol: symbol,
				BuyerAccountID: b.account, SellerAccountID: s.account, PriceCents: 1000, Qty: qty,
				TradeDate: "2026-12-24", SellableDate: "2026-12-25",
			}); err != nil {
				t.Fatalf("step %d settle: %v", step, err)
			}
			open[bi].qty -= qty
			open[si].qty -= qty
			if open[bi].qty == 0 {
				release(b.id)
				open = append(open[:bi], open[bi+1:]...)
				if si > bi {
					si--
				}
			}
			if open[si].qty == 0 {
				release(s.id)
				open = append(open[:si], open[si+1:]...)
			}
		case 4:
			if len(open) > 0 {
				i := rng.Intn(len(open))
				release(open[i].id)
				open = append(open[:i], open[i+1:]...)
			}
		case 5:
			for _, a := range accounts {
				if _, err := l.UnlockT1("unlock-"+nextID(a), "unlock-"+itoa(step)+"-"+a, a, symbol, "2026-12-25"); err != nil {
					t.Fatalf("step %d unlock: %v", step, err)
				}
			}
		}
		if err := l.CheckBasicInvariants(); err != nil {
			t.Fatalf("step %d invariants: %v", step, err)
		}
	}
	// Cleanup all open orders, then verify conserved balances and lots.
	for _, o := range open {
		release(o.id)
	}
	if err := l.CheckBasicInvariants(); err != nil {
		t.Fatalf("final invariants: %v", err)
	}
	for _, a := range accounts {
		if l.Balance(CashAccountID(a), BucketAvailable) < 0 || l.Balance(CashAccountID(a), BucketFrozen) < 0 {
			t.Fatalf("negative cash for %s", a)
		}
	}
	if err := l.VerifyDoubleEntry(); err != nil {
		t.Fatalf("double entry: %v", err)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}
