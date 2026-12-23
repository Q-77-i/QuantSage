package ai

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"go/parser"
	"go/token"
	"math"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"quantsage/market/internal/domain"
)

func baseSymbol() SymbolView {
	return SymbolView{
		Symbol: "600519", Status: "active", PrevCloseCents: 1000,
		LimitUpCents: 1500, LimitDownCents: 700,
		FloatShares: 1_000_000, IssuedShares: 1_000_000,
	}
}

func barsFromCloses(closes []float64, volume int64) []DailyBar {
	bars := make([]DailyBar, len(closes))
	for i, c := range closes {
		bars[i] = DailyBar{
			TradeDate: "2026-12-" + strconv.Itoa(10+i), OpenCents: int64(c), HighCents: int64(c),
			LowCents: int64(c), CloseCents: int64(c), Volume: volume, AmountCents: int64(c) * volume,
		}
	}
	return bars
}

func viewWith(sym SymbolView, positions []PositionView, orders []OpenOrderView) MarketView {
	return MarketView{
		MarketID: "m", TradeDate: "2026-12-24", Phase: "continuous", Status: "trading",
		Symbols: []SymbolView{sym}, CashAvailableCents: 500_000_000, EquityCents: 500_000_000,
		Positions: positions, OpenOrders: orders,
	}
}

func forceTrade(cfg *Config) {
	if cfg.Params == nil {
		cfg.Params = map[string]float64{}
	}
	cfg.Params["trade_probability"] = 1.0
	cfg.Params["market_probability"] = 0.0
}

func TestNoLLMOrNetworkOrDBImports(t *testing.T) {
	allowed := map[string]bool{
		"crypto/sha256": true, "encoding/binary": true, "fmt": true, "math": true,
		"sort": true, "strconv": true, "quantsage/market/internal/domain": true,
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), e.Name(), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", e.Name(), err)
		}
		for _, imp := range f.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			if !allowed[path] {
				t.Fatalf("%s imports disallowed package %q (AI package must stay pure / zero-LLM / no DB or network)", e.Name(), path)
			}
		}
	}
}

func TestSeedKnownVector(t *testing.T) {
	got := Seed("market-1", "ai-2", "2026-12-24", 7)
	wantHash := sha256.Sum256([]byte("market-1|ai-2|2026-12-24|7"))
	want := binary.BigEndian.Uint64(wantHash[:8])
	if got != want {
		t.Fatalf("Seed = %d want %d", got, want)
	}
	if Seed("market-1", "ai-2", "2026-12-24", 8) == got {
		t.Fatal("decision_seq must change the seed")
	}
	if Seed("market-1", "ai-2", "2026-12-25", 7) == got {
		t.Fatal("trade_date must change the seed")
	}
	if BaseSeed("m", "a") <= 0 {
		t.Fatal("BaseSeed must be positive")
	}
}

func TestFrozenConstraintsV1Sample(t *testing.T) {
	configs := map[string]Config{}
	for _, id := range allIdentities {
		for _, st := range allStyles {
			cfg, err := DefaultConfig(string(id), string(st))
			if err != nil {
				t.Fatalf("DefaultConfig(%s,%s): %v", id, st, err)
			}
			if cfg.Version != ConstraintsVersion || ConstraintsVersion != "ai_constraints_v1" {
				t.Fatalf("profile version = %q want ai_constraints_v1", cfg.Version)
			}
			configs[string(id)+"/"+string(st)] = cfg
		}
	}
	payload := struct {
		Version string            `json:"version"`
		Configs map[string]Config `json:"configs"`
	}{Version: ConstraintsVersion, Configs: configs}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	path := "testdata/ai_constraints_v1.json"
	if os.Getenv("UPDATE_AI_SAMPLE") == "1" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read frozen sample %s: %v (run UPDATE_AI_SAMPLE=1 go test ./internal/ai -run TestFrozenConstraintsV1Sample)", path, err)
	}
	if string(got) != string(raw) {
		t.Fatalf("DefaultConfig drifted from frozen %s sample; update requires SPEC + calibration rerun", path)
	}
}

func TestValidateConfigAndDefaults(t *testing.T) {
	for _, id := range allIdentities {
		for _, st := range allStyles {
			cfg, err := DefaultConfig(string(id), string(st))
			if err != nil {
				t.Fatalf("DefaultConfig(%s,%s): %v", id, st, err)
			}
			if err := ValidateConfig(string(id), cfg); err != nil {
				t.Fatalf("ValidateConfig(%s,%s): %v", id, st, err)
			}
		}
	}
	if _, err := DefaultConfig("nope", "steady"); err == nil {
		t.Fatal("unknown identity must fail")
	}
	if _, err := DefaultConfig("retail", "nope"); err == nil {
		t.Fatal("unknown style must fail")
	}
	cfg, _ := DefaultConfig("retail", "steady")
	cfg.MaxOrderValueCents = 0
	if err := ValidateConfig("retail", cfg); err == nil {
		t.Fatal("zero max_order_value must fail")
	}
	mm, _ := DefaultConfig("market_maker", "steady")
	mm.Maker = nil
	if err := ValidateConfig("market_maker", mm); err == nil {
		t.Fatal("market_maker without maker config must fail")
	}
	retailInv := Config{InitialCapitalCents: 1, MaxOrderValueCents: 1, MaxOrderQty: 100, InitialInventory: map[string]int64{"600519": 100}}
	if err := ValidateConfig("retail", retailInv); err == nil {
		t.Fatal("non-maker initial_inventory must fail")
	}
}

func TestTrendSignalBuysUptrend(t *testing.T) {
	cfg, _ := DefaultConfig("institution", "trend")
	forceTrade(&cfg)
	sym := baseSymbol()
	closes := make([]float64, 0, 26)
	for i := 0; i < 26; i++ {
		closes = append(closes, 900+float64(i)*5)
	}
	sym.Bars = barsFromCloses(closes, 1_000_000)
	sym.LastPriceCents = int64(closes[len(closes)-1])
	intents, err := Plan("institution", "trend", cfg, Seed("m", "a", "2026-12-24", 1), viewWith(sym, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(intents) != 1 || intents[0].Kind != ActionPlace || intents[0].Side != domain.SideBuy || intents[0].Qty < domain.LotSize {
		t.Fatalf("trend uptrend intents = %+v", intents)
	}
}

func TestContrarianAndSteadySignals(t *testing.T) {
	cfg, _ := DefaultConfig("retail", "contrarian")
	forceTrade(&cfg)
	sym := baseSymbol()
	closes := make([]float64, 0, 26)
	for i := 0; i < 26; i++ {
		closes = append(closes, 1300-float64(i)*8)
	}
	sym.Bars = barsFromCloses(closes, 1_000_000)
	sym.LastPriceCents = int64(closes[len(closes)-1])
	intents, err := Plan("retail", "contrarian", cfg, 11, viewWith(sym, nil, nil))
	if err != nil || len(intents) != 1 || intents[0].Side != domain.SideBuy {
		t.Fatalf("contrarian oversold intents = %+v err=%v", intents, err)
	}
	// Holding a position on a sharply rising series -> sell.
	cfg2, _ := DefaultConfig("retail", "steady")
	forceTrade(&cfg2)
	cfg2.MaxOrderValueCents = 5_000_000
	cfg2.MaxOrderQty = 1000
	sym2 := baseSymbol()
	rising := make([]float64, 0, 26)
	for i := 0; i < 26; i++ {
		rising = append(rising, 900+float64(i)*10)
	}
	sym2.Bars = barsFromCloses(rising, 1_000_000)
	sym2.LastPriceCents = int64(rising[len(rising)-1])
	pos := []PositionView{{Symbol: "600519", TotalQty: 1000, AvailableQty: 1000}}
	intents, err = Plan("retail", "steady", cfg2, 13, viewWith(sym2, pos, nil))
	if err != nil || len(intents) != 1 || intents[0].Side != domain.SideSell || intents[0].Qty != 1000 {
		t.Fatalf("steady overbought sell intents = %+v err=%v", intents, err)
	}
}

func TestAggressiveBreakoutAndConservativeFilter(t *testing.T) {
	cfg, _ := DefaultConfig("capital_player", "aggressive")
	forceTrade(&cfg)
	sym := baseSymbol()
	closes := make([]float64, 12)
	for i := range closes {
		closes[i] = 1000
	}
	sym.Bars = barsFromCloses(closes, 1_000_000)
	sym.PrevCloseCents = 1000
	sym.LastPriceCents = 1100
	sym.LimitUpCents = 1200
	sym.LimitDownCents = 800
	sym.Volume = 5_000_000
	intents, err := Plan("capital_player", "aggressive", cfg, 17, viewWith(sym, nil, nil))
	if err != nil || len(intents) != 1 || intents[0].Side != domain.SideBuy {
		t.Fatalf("aggressive breakout intents = %+v err=%v", intents, err)
	}

	// Conservative: low-volatility smooth uptrend passes, high-volatility fails.
	cfgC, _ := DefaultConfig("retail", "conservative")
	forceTrade(&cfgC)
	symC := baseSymbol()
	lowVol := make([]float64, 26)
	for i := range lowVol {
		lowVol[i] = 1000 * math.Pow(1.002, float64(i))
	}
	symC.Bars = barsFromCloses(lowVol, 1_000_000)
	symC.LastPriceCents = int64(lowVol[len(lowVol)-1])
	symC.LimitUpCents = 2000
	intents, err = Plan("retail", "conservative", cfgC, 19, viewWith(symC, nil, nil))
	if err != nil || len(intents) != 1 || intents[0].Side != domain.SideBuy {
		t.Fatalf("conservative low-vol intents = %+v err=%v", intents, err)
	}
	highVol := []float64{1000, 1100, 950, 1150, 980, 1180, 990, 1200, 1000, 1220, 1010, 1240, 1020, 1250, 1030, 1260, 1040, 1270, 1050, 1280, 1060, 1290}
	symH := baseSymbol()
	symH.Bars = barsFromCloses(highVol, 1_000_000)
	symH.LastPriceCents = int64(highVol[len(highVol)-1])
	symH.LimitUpCents = 2000
	intents, err = Plan("retail", "conservative", cfgC, 19, viewWith(symH, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(intents) != 0 {
		t.Fatalf("conservative high-vol should filter: %+v", intents)
	}
}

func TestSpeculativeMomentum(t *testing.T) {
	cfg, _ := DefaultConfig("retail", "speculative")
	forceTrade(&cfg)
	sym := baseSymbol()
	sym.LastPriceCents = 1050
	sym.Volume = 3_000_000
	sym.Bars = barsFromCloses([]float64{1000, 1000, 1000}, 1_000_000)
	intents, err := Plan("retail", "speculative", cfg, 23, viewWith(sym, nil, nil))
	if err != nil || len(intents) != 1 || intents[0].Side != domain.SideBuy {
		t.Fatalf("speculative momentum intents = %+v err=%v", intents, err)
	}
	sym2 := baseSymbol()
	sym2.LastPriceCents = 950
	sym2.Volume = 3_000_000
	sym2.Bars = barsFromCloses([]float64{1000, 1000, 1000}, 1_000_000)
	pos := []PositionView{{Symbol: "600519", TotalQty: 500, AvailableQty: 500}}
	intents, err = Plan("retail", "speculative", cfg, 23, viewWith(sym2, pos, nil))
	if err != nil || len(intents) != 1 || intents[0].Side != domain.SideSell || intents[0].Qty != 500 {
		t.Fatalf("speculative sell intents = %+v err=%v", intents, err)
	}
}

func TestAllStyleIdentityCombinationsValid(t *testing.T) {
	views := []MarketView{}
	// up trend
	symUp := baseSymbol()
	closesUp := make([]float64, 0, 26)
	for i := 0; i < 26; i++ {
		closesUp = append(closesUp, 900+float64(i)*6)
	}
	symUp.Bars = barsFromCloses(closesUp, 1_000_000)
	symUp.LastPriceCents = int64(closesUp[len(closesUp)-1])
	symUp.Volume = 2_000_000
	views = append(views, viewWith(symUp, nil, nil))
	// down trend with a holding
	symDown := baseSymbol()
	closesDown := make([]float64, 0, 26)
	for i := 0; i < 26; i++ {
		closesDown = append(closesDown, 1300-float64(i)*8)
	}
	symDown.Bars = barsFromCloses(closesDown, 1_000_000)
	symDown.LastPriceCents = int64(closesDown[len(closesDown)-1])
	symDown.Volume = 2_000_000
	views = append(views, viewWith(symDown, []PositionView{{Symbol: "600519", TotalQty: 1000, AvailableQty: 1000}}, nil))
	total := 0
	for _, id := range allIdentities {
		for _, st := range allStyles {
			cfg, err := DefaultConfig(string(id), string(st))
			if err != nil {
				t.Fatal(err)
			}
			forceTrade(&cfg)
			for vi, v := range views {
				intents, err := Plan(string(id), string(st), cfg, Seed("m", "a", "2026-12-24", int64(vi+1)), v)
				if err != nil {
					t.Fatalf("Plan(%s,%s): %v", id, st, err)
				}
				total += len(intents)
				sides := map[string]map[domain.Side]bool{}
				for _, in := range intents {
					if in.Kind == ActionCancel {
						if in.OrderID == "" {
							t.Fatalf("cancel without order id: %+v", in)
						}
						continue
					}
					if in.Kind != ActionPlace {
						t.Fatalf("unexpected kind %+v", in)
					}
					if in.Qty <= 0 || in.Qty%domain.LotSize != 0 || in.Qty > cfg.MaxOrderQty {
						t.Fatalf("%s/%s invalid qty %+v cfg max %d", id, st, in, cfg.MaxOrderQty)
					}
					if in.OrderType == domain.OrderTypeMarket {
						if in.TIF != domain.TIFIOC || in.PriceCents != 0 {
							t.Fatalf("market order must be IOC with price 0: %+v", in)
						}
					} else if in.OrderType == domain.OrderTypeLimit {
						if in.PriceCents < v.Symbols[0].LimitDownCents || in.PriceCents > v.Symbols[0].LimitUpCents || in.PriceCents <= 0 {
							t.Fatalf("limit price outside band: %+v", in)
						}
						if in.PriceCents*in.Qty > cfg.MaxOrderValueCents {
							t.Fatalf("order value exceeds cap: %+v cap=%d", in, cfg.MaxOrderValueCents)
						}
					} else {
						t.Fatalf("invalid order type: %+v", in)
					}
					if sides[in.Symbol] == nil {
						sides[in.Symbol] = map[domain.Side]bool{}
					}
					sides[in.Symbol][in.Side] = true
					if Identity(id) != IdentityMarketMaker {
						for sym, bs := range sides {
							if bs[domain.SideBuy] && bs[domain.SideSell] {
								t.Fatalf("%s/%s produced both sides on %s", id, st, sym)
							}
						}
					}
				}
			}
		}
	}
	if total == 0 {
		t.Fatal("expected at least some intents across all combinations")
	}
}

func TestMarketMakerQuotesSkewLimitsAndRequote(t *testing.T) {
	cfg, _ := DefaultConfig("market_maker", "steady")
	cfg.Maker.SpreadBps = 100
	cfg.Maker.QuoteQty = 1000
	cfg.Maker.InventoryTargetRatioBps = 0
	cfg.Maker.InventoryMaxRatioBps = 1000 // 10% of 1,000,000 = 100,000 shares
	cfg.Maker.InventorySkewBps = 100
	cfg.Maker.RequoteToleranceCents = 0
	sym := baseSymbol()
	sym.LastPriceCents = 1000
	sym.BestBidCents, sym.BestBidQty = 999, 2000
	sym.BestAskCents, sym.BestAskQty = 1001, 2000
	pos := []PositionView{{Symbol: "600519", TotalQty: 10_000, AvailableQty: 10_000}}

	plan := func(positions []PositionView, orders []OpenOrderView) []Intent {
		intents, err := Plan("market_maker", "steady", cfg, Seed("m", "mm", "2026-12-24", 1), viewWith(sym, positions, orders))
		if err != nil {
			t.Fatalf("Plan maker: %v", err)
		}
		return intents
	}
	intents := plan(pos, nil)
	if len(intents) != 2 {
		t.Fatalf("maker intents = %+v want bid+ask", intents)
	}
	var bid, ask *Intent
	for i := range intents {
		if intents[i].Side == domain.SideBuy {
			bid = &intents[i]
		} else {
			ask = &intents[i]
		}
	}
	if bid == nil || ask == nil {
		t.Fatalf("maker missing side: %+v", intents)
	}
	if bid.PriceCents >= ask.PriceCents {
		t.Fatalf("maker crossed quotes: bid=%d ask=%d", bid.PriceCents, ask.PriceCents)
	}
	if bid.PriceCents < sym.LimitDownCents || ask.PriceCents > sym.LimitUpCents {
		t.Fatalf("maker quotes outside band: %+v", intents)
	}
	if bid.Qty != 1000 || ask.Qty != 1000 || bid.PriceCents*bid.Qty > cfg.MaxOrderValueCents {
		t.Fatalf("maker quote sizing invalid: %+v", intents)
	}
	// Larger inventory skews both quotes lower.
	pos2 := []PositionView{{Symbol: "600519", TotalQty: 50_000, AvailableQty: 50_000}}
	intents2 := plan(pos2, nil)
	var bid2, ask2 *Intent
	for i := range intents2 {
		if intents2[i].Side == domain.SideBuy {
			bid2 = &intents2[i]
		} else {
			ask2 = &intents2[i]
		}
	}
	if bid2 == nil || ask2 == nil || ask2.PriceCents >= ask.PriceCents || bid2.PriceCents >= bid.PriceCents {
		t.Fatalf("inventory skew should lower quotes: base=%+v high=%+v", intents, intents2)
	}
	// At max inventory the maker stops bidding.
	posMax := []PositionView{{Symbol: "600519", TotalQty: 100_000, AvailableQty: 100_000}}
	for _, in := range plan(posMax, nil) {
		if in.Kind == ActionPlace && in.Side == domain.SideBuy {
			t.Fatalf("maker at max inventory must not bid: %+v", in)
		}
	}
	// With no inventory the maker cannot ask.
	empty := plan(nil, nil)
	for _, in := range empty {
		if in.Kind == ActionPlace && in.Side == domain.SideSell {
			t.Fatalf("maker without inventory must not ask: %+v", in)
		}
	}
	if len(empty) == 0 || empty[0].Side != domain.SideBuy {
		t.Fatalf("maker without inventory should still bid: %+v", empty)
	}
	// Existing quote at a stale price -> cancel and no replacement this cycle.
	stale := []OpenOrderView{{OrderID: "old-1", Symbol: "600519", Side: domain.SideBuy, OrderType: domain.OrderTypeLimit, TIF: domain.TIFDay, PriceCents: 1000, Qty: 1000, RemainingQty: 1000, Status: string(domain.StatusOpen)}}
	cancelIntents := plan(pos, stale)
	cancelCount, buyPlaces := 0, 0
	for _, in := range cancelIntents {
		if in.Kind == ActionCancel && in.OrderID == "old-1" {
			cancelCount++
		}
		if in.Kind == ActionPlace && in.Side == domain.SideBuy {
			buyPlaces++
		}
	}
	if cancelCount != 1 || buyPlaces != 0 {
		t.Fatalf("stale quote handling = %+v", cancelIntents)
	}
	// Matching existing bid and ask -> no new intents.
	matching := []OpenOrderView{
		{OrderID: "bid-ok", Symbol: "600519", Side: domain.SideBuy, PriceCents: bid.PriceCents, Qty: 1000, RemainingQty: 1000, Status: string(domain.StatusOpen)},
		{OrderID: "ask-ok", Symbol: "600519", Side: domain.SideSell, PriceCents: ask.PriceCents, Qty: 1000, RemainingQty: 1000, Status: string(domain.StatusOpen)},
	}
	if got := plan(pos, matching); len(got) != 0 {
		t.Fatalf("matching existing quotes should be no-op: %+v", got)
	}
}

func TestPlanDeterministicAndInputOrderIndependent(t *testing.T) {
	cfg, _ := DefaultConfig("institution", "trend")
	cfg.Params = map[string]float64{"trade_probability": 0.5}
	sym := baseSymbol()
	closes := make([]float64, 0, 26)
	for i := 0; i < 26; i++ {
		closes = append(closes, 900+float64(i)*6)
	}
	sym.Bars = barsFromCloses(closes, 1_000_000)
	sym.LastPriceCents = int64(closes[len(closes)-1])
	sym2 := baseSymbol()
	sym2.Symbol = "000001"
	sym2.PrevCloseCents = 2000
	sym2.LimitUpCents = 3000
	sym2.LimitDownCents = 1000
	sym2.LastPriceCents = 1950
	view := viewWith(sym, nil, nil)
	view.Symbols = append(view.Symbols, sym2)
	view.CashAvailableCents = 1_000_000_000
	a, err := Plan("institution", "trend", cfg, 99, view)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Plan("institution", "trend", cfg, 99, view)
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("same input must be deterministic: %+v vs %+v", a, b)
	}
	shuffled := view
	shuffled.Symbols = []SymbolView{sym2, sym}
	c, _ := Plan("institution", "trend", cfg, 99, shuffled)
	if !reflect.DeepEqual(a, c) {
		t.Fatalf("plan must not depend on symbol slice order: %+v vs %+v", a, c)
	}
	// Across many seeds a probabilistic strategy should produce different plans.
	seen := map[string]bool{}
	for seed := uint64(1); seed <= 40; seed++ {
		out, _ := Plan("institution", "trend", cfg, seed, view)
		seen[reflect.ValueOf(out).String()+"|"+intentKey(out)] = true
	}
	if len(seen) < 2 {
		t.Fatalf("expected seed-dependent variation, got %d distinct plans", len(seen))
	}
}

func intentKey(in []Intent) string {
	s := ""
	for _, x := range in {
		s += string(x.Kind) + x.Symbol + string(x.Side) + strconv.FormatInt(x.PriceCents, 10) + "," + strconv.FormatInt(x.Qty, 10) + ";"
	}
	return s
}

func TestNonMakerSkipsWithOpenOrderAndPositionCap(t *testing.T) {
	cfg, _ := DefaultConfig("retail", "trend")
	forceTrade(&cfg)
	cfg.MaxPositionRatioBps = 10 // 0.1% * 1,000,000 = 1000 shares
	sym := baseSymbol()
	closes := make([]float64, 0, 26)
	for i := 0; i < 26; i++ {
		closes = append(closes, 900+float64(i)*5)
	}
	sym.Bars = barsFromCloses(closes, 1_000_000)
	sym.LastPriceCents = int64(closes[len(closes)-1])
	open := []OpenOrderView{{OrderID: "own-open", Symbol: "600519", Side: domain.SideBuy, PriceCents: 1000, Qty: 1000, RemainingQty: 1000, Status: string(domain.StatusOpen)}}
	if got, err := Plan("retail", "trend", cfg, 5, viewWith(sym, nil, open)); err != nil || len(got) != 0 {
		t.Fatalf("open order should block new intent: %+v err=%v", got, err)
	}
	pos := []PositionView{{Symbol: "600519", TotalQty: 1000, AvailableQty: 1000}}
	if got, err := Plan("retail", "trend", cfg, 5, viewWith(sym, pos, nil)); err != nil || len(got) != 0 {
		t.Fatalf("position cap blocks buy: %+v err=%v", got, err)
	}
}
