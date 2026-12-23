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

// TestOrderLevelFeeAcrossPartialFills verifies SPEC v5.3: the 500-cent minimum
// commission is charged once per order and allocated incrementally across
// partial fills, so a 1000-share buy filled by ten 100-share sellers never
// exhausts the frozen fee allowance.
func TestOrderLevelFeeAcrossPartialFills(t *testing.T) {
	l := NewLedger()
	const symbol = "600519"
	if err := l.GenesisFunding("tx-gen-buyer", "idem-gen-buyer", "buyer", 2_000_000); err != nil {
		t.Fatal(err)
	}
	sellers := make([]string, 10)
	for i := range sellers {
		sellers[i] = "s" + itoa(i)
		if err := l.InitialAllocation("alloc-"+sellers[i], "alloc-"+sellers[i], sellers[i], symbol, "lot-"+sellers[i],
			100, "2026-12-24", "2026-12-24"); err != nil {
			t.Fatal(err)
		}
	}
	buyRes, err := l.ReserveBuy("freeze-buy", "freeze-buy", "buy-1", "buyer", symbol, 1000, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if buyRes.CashReserved != 1_000_500 {
		t.Fatalf("buy reserve = %d want 1000500", buyRes.CashReserved)
	}
	totalFees := int64(0)
	for i, seller := range sellers {
		sellOrder := "sell-" + itoa(i)
		if _, err := l.ReserveSell("freeze-"+sellOrder, "freeze-"+sellOrder, sellOrder, seller, symbol, 100, 1000, "2026-12-24"); err != nil {
			t.Fatalf("reserve sell %d: %v", i, err)
		}
		res, err := l.SettleTrade("settle-"+itoa(i), "settle-"+itoa(i), TradeFill{
			TradeID: "trade-" + itoa(i), BuyOrderID: "buy-1", SellOrderID: sellOrder, Symbol: symbol,
			BuyerAccountID: "buyer", SellerAccountID: seller, PriceCents: 1000, Qty: 100,
			TradeDate: "2026-12-24", SellableDate: "2026-12-25",
		})
		if err != nil {
			t.Fatalf("settle fill %d: %v", i, err)
		}
		wantBuyerComm := int64(0)
		if i == 0 {
			wantBuyerComm = 500
		}
		if res.BuyerCommission != wantBuyerComm {
			t.Fatalf("fill %d buyer commission = %d want %d", i, res.BuyerCommission, wantBuyerComm)
		}
		if res.SellerCommission != 500 || res.StampTaxCents != 50 {
			t.Fatalf("fill %d seller fees = commission %d stamp %d", i, res.SellerCommission, res.StampTaxCents)
		}
		totalFees += res.FeeIncomeCents
		if err := l.ReleaseReservation("release-"+sellOrder, "release-"+sellOrder, sellOrder); err != nil {
			t.Fatal(err)
		}
	}
	buyAfter, _ := l.ReservationView("buy-1")
	if buyAfter.CashRemaining != 0 {
		t.Fatalf("buy reservation remaining = %d want 0", buyAfter.CashRemaining)
	}
	if err := l.ReleaseReservation("release-buy", "release-buy", "buy-1"); err != nil {
		t.Fatal(err)
	}
	if totalFees != 6_000 {
		t.Fatalf("total fee income = %d want 6000", totalFees)
	}
	if got := l.Balance(FeeIncomeAccountID, BucketAvailable); got != 6_000 {
		t.Fatalf("fee income balance = %d want 6000", got)
	}
	if err := l.CheckBasicInvariants(); err != nil {
		t.Fatalf("invariants: %v", err)
	}
}

// TestSellFeeReserveCoversNegativeProceeds verifies the sell fee fallback:
// when fees exceed gross proceeds, the deficit is drawn from the frozen fee
// cash reserve instead of overdrawing available cash.
func TestSellFeeReserveCoversNegativeProceeds(t *testing.T) {
	l := NewLedger()
	const symbol = "600519"
	if err := l.GenesisFunding("tx-gen-seller", "idem-gen-seller", "seller", 1_000); err != nil {
		t.Fatal(err)
	}
	if err := l.GenesisFunding("tx-gen-buyer", "idem-gen-buyer", "buyer", 100_000); err != nil {
		t.Fatal(err)
	}
	if err := l.InitialAllocation("alloc", "alloc", "seller", symbol, "lot-s", 200, "2026-12-24", "2026-12-24"); err != nil {
		t.Fatal(err)
	}
	sellRes, err := l.ReserveSell("freeze-sell", "freeze-sell", "sell-1", "seller", symbol, 200, 1, "2026-12-24")
	if err != nil {
		t.Fatal(err)
	}
	if sellRes.CashReserved != 400 {
		t.Fatalf("sell fee cash reserve = %d want 400", sellRes.CashReserved)
	}
	buyRes, err := l.ReserveBuy("freeze-buy", "freeze-buy", "buy-1", "buyer", symbol, 200, 1)
	if err != nil {
		t.Fatal(err)
	}
	if buyRes.CashReserved != 700 {
		t.Fatalf("buy reserve = %d want 700", buyRes.CashReserved)
	}
	first, err := l.SettleTrade("st-1", "st-1", TradeFill{
		TradeID: "t-1", BuyOrderID: "buy-1", SellOrderID: "sell-1", Symbol: symbol,
		BuyerAccountID: "buyer", SellerAccountID: "seller", PriceCents: 1, Qty: 100,
		TradeDate: "2026-12-24", SellableDate: "2026-12-25",
	})
	if err != nil {
		t.Fatalf("first settle: %v", err)
	}
	if first.BuyerCommission != 500 || first.SellerCommission != 500 || first.StampTaxCents != 0 ||
		first.BuyerCashDebit != 600 || first.SellerCashCredit != -400 || first.SellerFeeReserveUsedCents != 400 ||
		first.FeeIncomeCents != 1_000 {
		t.Fatalf("first fill result unexpected: %+v", first)
	}
	second, err := l.SettleTrade("st-2", "st-2", TradeFill{
		TradeID: "t-2", BuyOrderID: "buy-1", SellOrderID: "sell-1", Symbol: symbol,
		BuyerAccountID: "buyer", SellerAccountID: "seller", PriceCents: 1, Qty: 100,
		TradeDate: "2026-12-24", SellableDate: "2026-12-25",
	})
	if err != nil {
		t.Fatalf("second settle: %v", err)
	}
	if second.BuyerCommission != 0 || second.SellerCommission != 0 || second.StampTaxCents != 0 ||
		second.BuyerCashDebit != 100 || second.SellerCashCredit != 100 || second.FeeIncomeCents != 0 {
		t.Fatalf("second fill result unexpected: %+v", second)
	}
	if err := l.ReleaseReservation("release-buy", "release-buy", "buy-1"); err != nil {
		t.Fatal(err)
	}
	if err := l.ReleaseReservation("release-sell", "release-sell", "sell-1"); err != nil {
		t.Fatal(err)
	}
	if got := l.Balance(CashAccountID("seller"), BucketAvailable); got != 700 {
		t.Fatalf("seller available = %d want 700", got)
	}
	if got := l.Balance(CashAccountID("seller"), BucketFrozen); got != 0 {
		t.Fatalf("seller frozen = %d want 0", got)
	}
	if got := l.Balance(CashAccountID("buyer"), BucketAvailable); got != 99_300 {
		t.Fatalf("buyer available = %d want 99300", got)
	}
	if got := l.Balance(FeeIncomeAccountID, BucketAvailable); got != 1_000 {
		t.Fatalf("fee income = %d want 1000", got)
	}
	if err := l.CheckBasicInvariants(); err != nil {
		t.Fatalf("invariants: %v", err)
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
