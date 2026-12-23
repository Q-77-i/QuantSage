package domain

import (
	"math"
	"path/filepath"
	"testing"

	"quantsage/market/internal/golden"
)

// goldenFixturePath resolves backend/tests/fixtures/p6_market_golden.json from
// market/internal/domain (three directory levels up to the repository root).
func goldenFixturePath() string {
	return filepath.Join("..", "..", "..", "backend", "tests", "fixtures", "p6_market_golden.json")
}

func asMap(t *testing.T, value any) map[string]any {
	t.Helper()
	m, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("expected map, got %T (%v)", value, value)
	}
	return m
}

func asFloat(t *testing.T, value any) float64 {
	t.Helper()
	f, ok := value.(float64)
	if !ok {
		t.Fatalf("expected number, got %T (%v)", value, value)
	}
	return f
}

func asInt(t *testing.T, value any) int64 {
	t.Helper()
	f := asFloat(t, value)
	if f != math.Trunc(f) {
		t.Fatalf("expected integer, got %v", f)
	}
	return int64(f)
}

func asString(t *testing.T, value any) string {
	t.Helper()
	s, ok := value.(string)
	if !ok {
		t.Fatalf("expected string, got %T (%v)", value, value)
	}
	return s
}

func TestGoldenVectors(t *testing.T) {
	fixture, err := golden.Load(goldenFixturePath())
	if err != nil {
		t.Fatalf("load golden: %v", err)
	}
	t_groups := map[string]int{}
	for i := range fixture.Cases {
		c := &fixture.Cases[i]
		t_groups[c.Group]++
		switch c.Group {
		case "fee":
			checkFeeCase(t, c)
		case "limits":
			checkLimitCase(t, c)
		case "order_guard":
			checkOrderGuardCase(t, c)
		case "state_machine":
			checkStateMachineCase(t, c)
		case "returns":
			checkReturnCase(t, c)
		case "ledger":
			checkLedgerCase(t, c)
		case "ai":
			checkAICase(t, c)
		case "matching":
			checkMatchingCase(t, c)
		default:
			t.Fatalf("unexpected golden group %q", c.Group)
		}
	}
	for _, group := range []string{"fee", "limits", "order_guard", "state_machine", "returns", "ledger", "ai", "matching"} {
		if t_groups[group] == 0 {
			t.Fatalf("golden group %q missing", group)
		}
	}
	checkFrozenRules(t, fixture.FrozenRules)
}

func checkFeeCase(t *testing.T, c *golden.Case) {
	t.Helper()
	side := Side(asString(t, c.Inputs["side"]))
	qty := asInt(t, c.Inputs["qty"])
	price := asInt(t, c.Inputs["price_cents"])
	fees, err := ComputeFees(side, qty, price)
	if err != nil {
		t.Fatalf("%s: ComputeFees: %v", c.ID, err)
	}
	exp := c.Expected
	if fees.GrossCents != asInt(t, exp["gross_cents"]) {
		t.Fatalf("%s: gross=%d want %v", c.ID, fees.GrossCents, exp["gross_cents"])
	}
	if fees.CommissionCents != asInt(t, exp["commission_cents"]) {
		t.Fatalf("%s: commission=%d want %v", c.ID, fees.CommissionCents, exp["commission_cents"])
	}
	if fees.StampTaxCents != asInt(t, exp["stamp_tax_cents"]) {
		t.Fatalf("%s: stamp=%d want %v", c.ID, fees.StampTaxCents, exp["stamp_tax_cents"])
	}
	if side == SideBuy {
		if fees.BuyReserveCents() != asInt(t, exp["reserve_cents"]) {
			t.Fatalf("%s: reserve=%d want %v", c.ID, fees.BuyReserveCents(), exp["reserve_cents"])
		}
	} else if fees.NetProceedsCents() != asInt(t, exp["net_proceeds_cents"]) {
		t.Fatalf("%s: net=%d want %v", c.ID, fees.NetProceedsCents(), exp["net_proceeds_cents"])
	}
}

func checkLimitCase(t *testing.T, c *golden.Case) {
	t.Helper()
	symbol := asString(t, c.Inputs["symbol"])
	prevClose := asInt(t, c.Inputs["prev_close_cents"])
	isST, _ := c.Inputs["is_st"].(bool)
	listed, _ := c.Expected["listed"].(bool)
	if !listed {
		if _, ok := LimitPctBps(symbol, isST); ok {
			t.Fatalf("%s: unknown board should not have limit pct", c.ID)
		}
		if err := ValidateSymbol(symbol, isST, prevClose); err == nil {
			t.Fatalf("%s: unknown board must be disabled", c.ID)
		} else if code, ok := RejectCodeOf(err); !ok || code != RejectSymbolDisabled {
			t.Fatalf("%s: reject code = %v, want %s", c.ID, err, RejectSymbolDisabled)
		}
		return
	}
	pct, ok := LimitPct(symbol, isST)
	if !ok {
		t.Fatalf("%s: expected known board for %s", c.ID, symbol)
	}
	wantPct := asFloat(t, c.Expected["limit_pct"])
	if math.Abs(pct-wantPct) > 1e-12 {
		t.Fatalf("%s: limit_pct=%v want %v", c.ID, pct, wantPct)
	}
	band, err := LimitBandFor(symbol, isST, prevClose)
	if err != nil {
		t.Fatalf("%s: LimitBandFor: %v", c.ID, err)
	}
	if band.UpCents != asInt(t, c.Expected["limit_up_cents"]) ||
		band.DownCents != asInt(t, c.Expected["limit_down_cents"]) {
		t.Fatalf("%s: band=%+v want up=%v down=%v", c.ID, band,
			c.Expected["limit_up_cents"], c.Expected["limit_down_cents"])
	}
}

func rejectCodeOrEmpty(err error) string {
	if err == nil {
		return ""
	}
	if code, ok := RejectCodeOf(err); ok {
		return string(code)
	}
	return "NON_REJECT_ERROR:" + err.Error()
}

func checkOrderGuardCase(t *testing.T, c *golden.Case) {
	t.Helper()
	action := asString(t, c.Inputs["action"])
	exp := c.Expected
	switch action {
	case "validate_order":
		err := ValidateOrderQty(Side(asString(t, c.Inputs["side"])), asInt(t, c.Inputs["qty"]))
		if accepted := err == nil; accepted != exp["accepted"].(bool) {
			t.Fatalf("%s: accepted=%v want %v (err=%v)", c.ID, accepted, exp["accepted"], err)
		}
		wantCode, _ := exp["reject_code"].(string)
		if got := rejectCodeOrEmpty(err); got != wantCode {
			t.Fatalf("%s: reject_code=%q want %q", c.ID, got, wantCode)
		}
	case "validate_sell":
		err := ValidateSellable(Date(asString(t, c.Inputs["sellable_date"])), Date(asString(t, c.Inputs["sell_date"])))
		if accepted := err == nil; accepted != exp["accepted"].(bool) {
			t.Fatalf("%s: accepted=%v want %v (err=%v)", c.ID, accepted, exp["accepted"], err)
		}
		wantCode, _ := exp["reject_code"].(string)
		if got := rejectCodeOrEmpty(err); got != wantCode {
			t.Fatalf("%s: reject_code=%q want %q", c.ID, got, wantCode)
		}
	case "market_order_reserve":
		qty := asInt(t, c.Inputs["qty"])
		capPrice := asInt(t, c.Inputs["limit_up_cents"])
		fees, err := ComputeFees(SideBuy, qty, capPrice)
		if err != nil {
			t.Fatalf("%s: ComputeFees: %v", c.ID, err)
		}
		if fees.GrossCents != asInt(t, exp["gross_cents"]) ||
			fees.CommissionCents != asInt(t, exp["commission_cents"]) ||
			fees.StampTaxCents != asInt(t, exp["stamp_tax_cents"]) ||
			fees.BuyReserveCents() != asInt(t, exp["reserve_cents"]) {
			t.Fatalf("%s: reserve fees=%+v want %v", c.ID, fees, exp)
		}
	case "validate_symbol":
		err := ValidateSymbol(asString(t, c.Inputs["symbol"]), false, 1000)
		if tradable := err == nil; tradable != exp["tradable"].(bool) {
			t.Fatalf("%s: tradable=%v want %v", c.ID, tradable, exp["tradable"])
		}
		wantCode, _ := exp["reject_code"].(string)
		if got := rejectCodeOrEmpty(err); got != wantCode {
			t.Fatalf("%s: reject_code=%q want %q", c.ID, got, wantCode)
		}
	default:
		t.Fatalf("%s: unsupported order_guard action %q", c.ID, action)
	}
}

func checkStateMachineCase(t *testing.T, c *golden.Case) {
	t.Helper()
	from := OrderStatus(asString(t, c.Inputs["from"]))
	event := OrderEvent(asString(t, c.Inputs["event"]))
	to, ok := Transition(from, event)
	wantValid, _ := c.Expected["valid"].(bool)
	if ok != wantValid {
		t.Fatalf("%s: valid=%v want %v", c.ID, ok, wantValid)
	}
	if !wantValid {
		if c.Expected["to"] != nil {
			t.Fatalf("%s: invalid transition must expect null target", c.ID)
		}
		return
	}
	if string(to) != asString(t, c.Expected["to"]) {
		t.Fatalf("%s: to=%s want %v", c.ID, to, c.Expected["to"])
	}
}

func checkReturnCase(t *testing.T, c *golden.Case) {
	t.Helper()
	kind := asString(t, c.Inputs["kind"])
	exp := c.Expected
	if kind == "absolute" {
		got, err := AbsoluteReturnCents(asInt(t, c.Inputs["initial_capital_cents"]), asInt(t, c.Inputs["equity_cents"]))
		if err != nil {
			t.Fatalf("%s: AbsoluteReturnCents: %v", c.ID, err)
		}
		if got != asString(t, exp["absolute_return"]) {
			t.Fatalf("%s: absolute=%s want %v", c.ID, got, exp["absolute_return"])
		}
		if asInt(t, c.Inputs["equity_cents"])-asInt(t, c.Inputs["initial_capital_cents"]) != asInt(t, exp["pnl_cents"]) {
			t.Fatalf("%s: pnl mismatch", c.ID)
		}
		return
	}
	active := int(asInt(t, c.Inputs["active_days"]))
	season := int(asInt(t, c.Inputs["season_days"]))
	if got, want := SampleSufficient(active, season), exp["sample_sufficient"].(bool); got != want {
		t.Fatalf("%s: sample_sufficient=%v want %v", c.ID, got, want)
	}
	got, err := NormalizedReturn(active, season, asString(t, c.Inputs["cumulative_return"]))
	if err != nil {
		t.Fatalf("%s: NormalizedReturn: %v", c.ID, err)
	}
	if exp["normalized_return"] == nil {
		if got != nil {
			t.Fatalf("%s: normalized=%v want null", c.ID, *got)
		}
		return
	}
	if got == nil || *got != asString(t, exp["normalized_return"]) {
		t.Fatalf("%s: normalized=%v want %v", c.ID, got, exp["normalized_return"])
	}
}

// setupPartialScenario builds the golden partial-fill scenario:
// buyer/seller each funded with 100,000,000 cents; seller holds 200 shares;
// seller freezes 100 @105000; buyer freezes 100 @105500; 40 shares fill at
// 105000. The caller releases both orders (or cancels) and unlocks T+1.
func setupPartialScenario(t *testing.T) *Ledger {
	t.Helper()
	l := NewLedger()
	must := func(err error, what string) {
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	must(l.GenesisFunding("tx-gen-buyer", "idem-gen-buyer", "buyer", 100_000_000), "genesis buyer")
	must(l.GenesisFunding("tx-gen-seller", "idem-gen-seller", "seller", 100_000_000), "genesis seller")
	must(l.InitialAllocation("tx-alloc", "idem-alloc", "seller", "600519", "lot-seller", 200,
		"2026-12-24", "2026-12-24"), "initial allocation")
	sellRes, err := l.ReserveSell("tx-freeze-sell", "idem-freeze-sell", "sell-1", "seller", "600519",
		100, 105000, "2026-12-24")
	must(err, "reserve sell")
	if sellRes.SecurityReserved != 100 {
		t.Fatalf("sell reserved = %d", sellRes.SecurityReserved)
	}
	buyRes, err := l.ReserveBuy("tx-freeze-buy", "idem-freeze-buy", "buy-1", "buyer", "600519", 100, 105500)
	must(err, "reserve buy")
	if buyRes.CashReserved != 10_552_638 {
		t.Fatalf("buy reserved = %d want 10552638", buyRes.CashReserved)
	}
	result, err := l.SettleTrade("tx-fill", "idem-fill", TradeFill{
		TradeID: "trade-1", BuyOrderID: "buy-1", SellOrderID: "sell-1", Symbol: "600519",
		BuyerAccountID: "buyer", SellerAccountID: "seller", PriceCents: 105000, Qty: 40,
		TradeDate: "2026-12-24", SellableDate: "2026-12-25",
	})
	must(err, "settle trade")
	if result.BuyerCashDebit != 4_201_050 || result.SellerCashCredit != 4_196_850 || result.FeeIncomeCents != 4_200 {
		t.Fatalf("settle result unexpected: %+v", result)
	}
	return l
}

func balanceOfAsset(t *testing.T, l *Ledger, accountID string) (Asset, bool) {
	t.Helper()
	for _, acc := range l.Accounts() {
		if acc.ID == accountID {
			return acc.Asset, true
		}
	}
	return "", false
}

func checkLedgerCase(t *testing.T, c *golden.Case) {
	t.Helper()
	switch c.ID {
	case "ledger.genesis_funding_human":
		l := NewLedger()
		if err := l.GenesisFunding("tx-gen", "idem-gen", "user", 100_000_000); err != nil {
			t.Fatalf("%s: %v", c.ID, err)
		}
		if got := l.Balance(CashAccountID("user"), BucketAvailable); got != 100_000_000 {
			t.Fatalf("user available=%d", got)
		}
		if got := l.Balance(CashIssuerAccountID, BucketAvailable); got != -100_000_000 {
			t.Fatalf("issuer=%d", got)
		}
		tx, ok := l.LastTransaction()
		if !ok || len(tx.Entries) != 2 {
			t.Fatalf("%s: last tx unexpected %+v", c.ID, tx)
		}
		entries := c.Expected["entries"].([]any)
		if len(entries) != 2 {
			t.Fatalf("%s: fixture entries unexpected", c.ID)
		}
		if tx.Entries[0].LedgerAccountID != CashIssuerAccountID || tx.Entries[0].Delta != -100_000_000 ||
			tx.Entries[1].LedgerAccountID != CashAccountID("user") || tx.Entries[1].Delta != 100_000_000 {
			t.Fatalf("%s: entries=%+v", c.ID, tx.Entries)
		}
		if err := l.CheckBasicInvariants(); err != nil {
			t.Fatalf("%s: invariants: %v", c.ID, err)
		}
	case "ledger.buy_freeze_100_at_150000":
		l := NewLedger()
		if err := l.GenesisFunding("tx-gen", "idem-gen", "user", 100_000_000); err != nil {
			t.Fatalf("%s: %v", c.ID, err)
		}
		res, err := l.ReserveBuy("tx-freeze", "idem-freeze", "order-1", "user", "600519", 100, 150000)
		if err != nil {
			t.Fatalf("%s: %v", c.ID, err)
		}
		if res.CashReserved != 15_003_750 || res.CashRemaining != 15_003_750 {
			t.Fatalf("%s: reservation=%+v", c.ID, res)
		}
		if l.Balance(CashAccountID("user"), BucketAvailable) != 84_996_250 ||
			l.Balance(CashAccountID("user"), BucketFrozen) != 15_003_750 {
			t.Fatalf("%s: balances available=%d frozen=%d", c.ID,
				l.Balance(CashAccountID("user"), BucketAvailable), l.Balance(CashAccountID("user"), BucketFrozen))
		}
		tx, _ := l.LastTransaction()
		if len(tx.Entries) != 2 || tx.Entries[0].Delta != -15_003_750 || tx.Entries[1].Delta != 15_003_750 {
			t.Fatalf("%s: freeze entries=%+v", c.ID, tx.Entries)
		}
		if err := l.CheckBasicInvariants(); err != nil {
			t.Fatalf("%s: invariants: %v", c.ID, err)
		}
	case "ledger.partial_fill_40_then_cancel":
		l := setupPartialScenario(t)
		buyRes, _ := l.ReservationView("buy-1")
		sellRes, _ := l.ReservationView("sell-1")
		if buyRes.CashRemaining != 6_351_588 || sellRes.SecurityRemaining != 60 {
			t.Fatalf("%s: post-fill reservation buy=%+v sell=%+v", c.ID, buyRes, sellRes)
		}
		if err := l.ReleaseReservation("tx-rel-buy", "idem-rel-buy", "buy-1"); err != nil {
			t.Fatalf("%s: release buy: %v", c.ID, err)
		}
		if err := l.ReleaseReservation("tx-rel-sell", "idem-rel-sell", "sell-1"); err != nil {
			t.Fatalf("%s: release sell: %v", c.ID, err)
		}
		balanceRows := c.Expected["balance_rows"].([]any)
		for _, raw := range balanceRows {
			row := asMap(t, raw)
			account := asString(t, row["account"])
			asset := asString(t, row["asset"])
			bucket := Bucket(asString(t, row["bucket"]))
			amount := asInt(t, row["amount"])
			var accountID string
			switch account {
			case "buyer":
				if asset == "CNY" {
					accountID = CashAccountID("buyer")
				} else {
					accountID = SecurityAccountID("buyer", "600519")
				}
			case "seller":
				if asset == "CNY" {
					accountID = CashAccountID("seller")
				} else {
					accountID = SecurityAccountID("seller", "600519")
				}
			case "fee_income":
				accountID = FeeIncomeAccountID
			case "cash_issuer":
				accountID = CashIssuerAccountID
			case "securities_issuer":
				accountID = SecuritiesIssuerAccountID("600519")
			default:
				t.Fatalf("%s: unknown fixture account %q", c.ID, account)
			}
			gotAsset, ok := balanceOfAsset(t, l, accountID)
			if !ok {
				t.Fatalf("%s: ledger missing account %s", c.ID, accountID)
			}
			if string(gotAsset) != asset {
				t.Fatalf("%s: asset for %s = %s want %s", c.ID, accountID, gotAsset, asset)
			}
			if got := l.Balance(accountID, bucket); got != amount {
				t.Fatalf("%s: balance %s/%s/%s = %d want %d", c.ID, account, asset, bucket, got, amount)
			}
		}
		if err := l.CheckBasicInvariants(); err != nil {
			t.Fatalf("%s: invariants: %v", c.ID, err)
		}
	case "ledger.t1_unlock_40":
		l := setupPartialScenario(t)
		if err := l.ReleaseReservation("tx-rel-buy", "idem-rel-buy", "buy-1"); err != nil {
			t.Fatalf("%s: release buy: %v", c.ID, err)
		}
		if err := l.ReleaseReservation("tx-rel-sell", "idem-rel-sell", "sell-1"); err != nil {
			t.Fatalf("%s: release sell: %v", c.ID, err)
		}
		unlocked, err := l.UnlockT1("tx-unlock", "idem-unlock", "buyer", "600519", "2026-12-25")
		if err != nil {
			t.Fatalf("%s: unlock: %v", c.ID, err)
		}
		if unlocked != 40 {
			t.Fatalf("%s: unlocked=%d want 40", c.ID, unlocked)
		}
		if l.Balance(SecurityAccountID("buyer", "600519"), BucketLocked) != asInt(t, c.Expected["locked_shares"]) ||
			l.Balance(SecurityAccountID("buyer", "600519"), BucketAvailable) != asInt(t, c.Expected["available_shares"]) {
			t.Fatalf("%s: locked=%d available=%d want %v", c.ID,
				l.Balance(SecurityAccountID("buyer", "600519"), BucketLocked),
				l.Balance(SecurityAccountID("buyer", "600519"), BucketAvailable), c.Expected)
		}
		if err := l.CheckBasicInvariants(); err != nil {
			t.Fatalf("%s: invariants: %v", c.ID, err)
		}
	case "ledger.adjustment_applied_plus_1000":
		l := setupPartialScenario(t)
		for _, orderID := range []string{"buy-1", "sell-1"} {
			txID := "tx-rel-" + orderID
			if err := l.ReleaseReservation(txID, "idem-rel-"+orderID, orderID); err != nil {
				t.Fatalf("%s: release %s: %v", c.ID, orderID, err)
			}
		}
		result, err := l.ApplyAdjustment("tx-adj", "idem-adj", "req-1", "admin-1",
			CashAccountID("buyer"), CashIssuerAccountID, AssetCNY, BucketAvailable, BucketAvailable, 1000)
		if err != nil {
			t.Fatalf("%s: adjustment: %v", c.ID, err)
		}
		if result.TargetBefore[BucketAvailable] != 95_798_950 ||
			result.TargetAfter[BucketAvailable] != 95_799_950 ||
			result.ContraBefore[BucketAvailable] != -200_000_000 ||
			result.ContraAfter[BucketAvailable] != -200_001_000 {
			t.Fatalf("%s: adjustment result=%+v", c.ID, result)
		}
		if asInt(t, asMap(t, c.Expected["before_balance"])["available_cents"]) != result.TargetBefore[BucketAvailable] ||
			asInt(t, asMap(t, c.Expected["after_balance"])["available_cents"]) != result.TargetAfter[BucketAvailable] {
			t.Fatalf("%s: adjustment snapshots mismatch", c.ID)
		}
		if err := l.CheckBasicInvariants(); err != nil {
			t.Fatalf("%s: invariants: %v", c.ID, err)
		}
	default:
		t.Fatalf("unhandled ledger golden case %s", c.ID)
	}
}

func checkAICase(t *testing.T, c *golden.Case) {
	t.Helper()
	switch {
	case len(c.ID) >= 3 && c.ID[:3] == "ai.":
		identity := asString(t, c.Inputs["identity"])
		style := asString(t, c.Inputs["style"])
		index := 0
		if c.Inputs["index"] != nil {
			index = int(asInt(t, c.Inputs["index"]))
		}
		name, err := DisplayName(identity, style, index)
		if err != nil {
			t.Fatalf("%s: DisplayName: %v", c.ID, err)
		}
		if name != asString(t, c.Expected["display_name"]) {
			t.Fatalf("%s: name=%q want %v", c.ID, name, c.Expected["display_name"])
		}
		if got := asString(t, c.Expected["owner_type"]); got != "ai" {
			t.Fatalf("%s: owner_type=%q", c.ID, got)
		}
	case c.ID == "policy.unified_ai_constraints":
		exp := c.Expected
		mustTrue := []string{
			"same_admission_and_risk_as_human", "self_trade_forbidden", "per_order_cap",
			"cumulative_position_cap", "symbol_participation_cap", "cancel_rate_monitored",
			"spoofing_wash_forbidden",
		}
		for _, key := range mustTrue {
			if v, ok := exp[key].(bool); !ok || !v {
				t.Fatalf("%s: expected %s=true in frozen fixture", c.ID, key)
			}
		}
		if exp["system_privilege"] != false || exp["llm_calls"] != float64(0) {
			t.Fatalf("%s: expected no privilege / zero LLM calls", c.ID)
		}
		if LLMAllowedForAI {
			t.Fatal("LLMAllowedForAI must be false")
		}
	default:
		t.Fatalf("unhandled ai golden case %s", c.ID)
	}
}

func checkMatchingCase(t *testing.T, c *golden.Case) {
	t.Helper()
	if c.ID != "policy.self_trade_prevention" {
		t.Fatalf("unhandled matching golden case %s", c.ID)
	}
	if got := asString(t, c.Expected["policy"]); got != SelfTradePolicy {
		t.Fatalf("%s: policy=%q want %q", c.ID, got, SelfTradePolicy)
	}
	if passive, _ := c.Expected["passive_remainder_cancelled"].(bool); !passive {
		t.Fatalf("%s: passive remainder must be cancelled", c.ID)
	}
}

func checkFrozenRules(t *testing.T, rules map[string]any) {
	t.Helper()
	norm := asMap(t, rules["normalized_return"])
	if asInt(t, norm["min_active_days"]) != MinActiveDays {
		t.Fatal("min_active_days mismatch")
	}
	if asInt(t, norm["min_active_ratio_numerator"]) != MinActiveRatioNumerator ||
		asInt(t, norm["min_active_ratio_denominator"]) != MinActiveRatioDenominator {
		t.Fatal("min active ratio mismatch")
	}
	lb := asMap(t, rules["leaderboard"])
	if asString(t, lb["default_metric"]) != DefaultLeaderboardMetric {
		t.Fatal("default leaderboard metric mismatch")
	}
	if asString(t, rules["strategy_decision_time"]) != DecisionTimePreOpen {
		t.Fatal("decision time mismatch")
	}
	season := asMap(t, rules["season"])
	if asInt(t, season["weeks"]) != SeasonWeeksDefault {
		t.Fatal("season weeks mismatch")
	}
	if asString(t, rules["self_trade_policy"]) != SelfTradePolicy {
		t.Fatal("self trade policy mismatch")
	}
	if asBool, _ := rules["llm_allowed_for_ai"].(bool); asBool != LLMAllowedForAI {
		t.Fatal("llm_allowed_for_ai must be false")
	}
}
