package marketpg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"quantsage/market/internal/ai"
	"quantsage/market/internal/domain"
)

// TestAICalibrationMatrix is the reproducible S2e AI calibration experiment.
// It is skipped in the normal suite; run it via market/scripts/calibrate_ai.sh
// (or set MARKET_CALIBRATION=1 and MARKET_CALIBRATION_OUT=<path>).
//
// The matrix is a controlled local simulation, not a capacity benchmark: AI
// counts are explicit experiment parameters, never product defaults.
func TestAICalibrationMatrix(t *testing.T) {
	if os.Getenv("MARKET_CALIBRATION") != "1" {
		t.Skip("calibration experiment: set MARKET_CALIBRATION=1 (see market/scripts/calibrate_ai.sh)")
	}
	outPath := os.Getenv("MARKET_CALIBRATION_OUT")
	if outPath == "" {
		t.Fatal("MARKET_CALIBRATION_OUT is required")
	}
	days := calendarWeekdays("2026-12-01", 15)
	population := []AIPopulationTarget{
		{Identity: "retail", Style: "conservative", Count: 1},
		{Identity: "retail", Style: "steady", Count: 1},
		{Identity: "retail", Style: "trend", Count: 1},
		{Identity: "retail", Style: "speculative", Count: 1},
		{Identity: "institution", Style: "steady", Count: 1},
		{Identity: "institution", Style: "trend", Count: 1},
		{Identity: "fund", Style: "steady", Count: 1},
		{Identity: "fund", Style: "contrarian", Count: 1},
		{Identity: "capital_player", Style: "aggressive", Count: 1},
		{Identity: "market_maker", Style: "steady", Count: 1},
		{Identity: "market_maker", Style: "conservative", Count: 1},
	}
	scenarios := []calibrationScenario{
		{Name: "baseline_1x", Description: "S2b baseline profile (s2b-baseline) as-is", Config: baselineConfig},
		{Name: "tight_0p5x", Description: "capital/order/participation 0.5x, spread 1.25x, quote qty 0.75x", Config: tightConfig},
		{Name: "candidate_v1", Description: "proposed ai_constraints_v1 per-identity profile", Config: candidateV1Config},
		{Name: "loose_1p5x", Description: "capital 2x, participation 1.5x, spread 0.75x, quote qty 1.5x", Config: looseConfig},
	}
	filter := os.Getenv("MARKET_CALIBRATION_SCENARIOS")
	results := make([]calibrationResult, 0, len(scenarios))
	for _, sc := range scenarios {
		if filter != "" && !strings.Contains(","+filter+",", ","+sc.Name+",") {
			continue
		}
		results = append(results, runCalibrationScenario(t, sc, population, days, 4))
	}
	payload := map[string]any{
		"experiment":   "P6-Sm S2e AI calibration matrix",
		"generated_at": time.Now().UTC().Format(time.RFC3339),
		"disclaimer":   "本地受控模拟矩阵，仅用于参数校准；AI 数量为显式实验参数，不是默认数量；不构成 S3 容量定档。",
		"parameters": map[string]any{
			"trading_days": len(days), "cycles_per_day": 4, "total_ais": 11,
			"indicator_params_note": "calibration shortens indicator windows (fast=3/slow=5/rsi=5/boll=5/breakout=3/ma=5) so all styles can trigger within 15 days; frozen product DefaultConfig keeps default indicator windows",
			"symbols": []map[string]any{
				{"symbol": "600519", "prev_close_cents": 1000, "float_shares": 1_000_000},
				{"symbol": "000001", "prev_close_cents": 500, "float_shares": 2_000_000},
			},
			"population": population,
		},
		"scenarios": results,
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outPath, raw, 0o644); err != nil {
		t.Fatalf("write calibration output %s: %v", outPath, err)
	}
	t.Logf("calibration written to %s", outPath)
}

type calibrationScenario struct {
	Name        string
	Description string
	Config      func(identity, style string) ai.Config
}

func calendarWeekdays(start string, count int) []string {
	d, err := time.Parse("2006-01-02", start)
	if err != nil {
		panic(err)
	}
	out := make([]string, 0, count)
	for len(out) < count {
		if d.Weekday() != time.Saturday && d.Weekday() != time.Sunday {
			out = append(out, d.Format("2006-01-02"))
		}
		d = d.AddDate(0, 0, 1)
	}
	return out
}

func scaleInt(v int64, scale float64) int64 {
	return int64(math.Round(float64(v) * scale))
}

func scaleIntToLot(v int64, scale float64) int64 {
	n := scaleInt(v, scale)
	if n < domain.LotSize {
		return domain.LotSize
	}
	return n / domain.LotSize * domain.LotSize
}

func applyCalibrationIndicatorParams(cfg *ai.Config) {
	cfg.Params = map[string]float64{
		"fast": 3, "slow": 5, "rsi_period": 5, "rsi_buy": 40, "rsi_sell": 60,
		"boll_period": 5, "breakout": 3, "volume_mult": 1.0, "ma": 5,
		"deviation_bps": 100, "vol_max": 0.05,
	}
}

// calibrationBaselineBase is the frozen S2b baseline (s2b-baseline) snapshot.
// It stays in the calibration harness so the matrix remains reproducible after
// DefaultConfig moves to ai_constraints_v1.
func calibrationBaselineBase(identity, style string) ai.Config {
	cfg := ai.Config{Version: "s2b-baseline"}
	switch ai.Identity(identity) {
	case ai.IdentityRetail:
		cfg.InitialCapitalCents = 10_000_000
		cfg.MaxOrderValueCents = 1_000_000
		cfg.MaxOrderQty = 1000
		cfg.MaxPositionRatioBps = 50
		cfg.MaxParticipationBps = 200
		cfg.MaxCancelRateBps = 6000
		cfg.DecisionIntervalMS = 1000
	case ai.IdentityInstitution:
		cfg.InitialCapitalCents = 200_000_000
		cfg.MaxOrderValueCents = 10_000_000
		cfg.MaxOrderQty = 5000
		cfg.MaxPositionRatioBps = 300
		cfg.MaxParticipationBps = 1000
		cfg.MaxCancelRateBps = 5000
		cfg.DecisionIntervalMS = 1000
	case ai.IdentityFund:
		cfg.InitialCapitalCents = 1_000_000_000
		cfg.MaxOrderValueCents = 20_000_000
		cfg.MaxOrderQty = 10000
		cfg.MaxPositionRatioBps = 500
		cfg.MaxParticipationBps = 700
		cfg.MaxCancelRateBps = 4000
		cfg.DecisionIntervalMS = 2000
	case ai.IdentityCapitalPlayer:
		cfg.InitialCapitalCents = 300_000_000
		cfg.MaxOrderValueCents = 30_000_000
		cfg.MaxOrderQty = 20000
		cfg.MaxPositionRatioBps = 1000
		cfg.MaxParticipationBps = 1500
		cfg.MaxCancelRateBps = 7000
		cfg.DecisionIntervalMS = 500
	case ai.IdentityMarketMaker:
		cfg.InitialCapitalCents = 500_000_000
		cfg.MaxOrderValueCents = 20_000_000
		cfg.MaxOrderQty = 10000
		cfg.MaxPositionRatioBps = 1000
		cfg.MaxParticipationBps = 1500
		cfg.MaxCancelRateBps = 8000
		cfg.DecisionIntervalMS = 500
		styleSpreadBps := map[ai.Style]int{
			ai.StyleConservative: 75, ai.StyleSteady: 60, ai.StyleAggressive: 40,
			ai.StyleTrend: 50, ai.StyleContrarian: 60, ai.StyleSpeculative: 35,
		}
		cfg.Maker = &ai.MakerConfig{
			SpreadBps: styleSpreadBps[ai.Style(style)], MaxSpreadBps: 200,
			QuoteQty: 1000, InventoryTargetRatioBps: 100,
			InventoryMaxRatioBps: 500, InventorySkewBps: 50,
		}
	}
	return cfg
}

func scaledConfig(scaleCapital, scaleOrder, scaleQty, scalePos, scalePart, scaleCancel, scaleSpread, scaleQuote float64) func(string, string) ai.Config {
	return func(identity, style string) ai.Config {
		cfg := calibrationBaselineBase(identity, style)
		applyCalibrationIndicatorParams(&cfg)
		cfg.InitialCapitalCents = scaleInt(cfg.InitialCapitalCents, scaleCapital)
		cfg.MaxOrderValueCents = scaleInt(cfg.MaxOrderValueCents, scaleOrder)
		cfg.MaxOrderQty = scaleIntToLot(cfg.MaxOrderQty, scaleQty)
		cfg.MaxPositionRatioBps = int(math.Round(float64(cfg.MaxPositionRatioBps) * scalePos))
		cfg.MaxParticipationBps = int(math.Round(float64(cfg.MaxParticipationBps) * scalePart))
		cfg.MaxCancelRateBps = int(math.Round(float64(cfg.MaxCancelRateBps) * scaleCancel))
		if cfg.Maker != nil {
			m := *cfg.Maker
			m.SpreadBps = int(math.Round(float64(m.SpreadBps) * scaleSpread))
			m.MaxSpreadBps = int(math.Round(float64(m.MaxSpreadBps) * scaleSpread))
			if m.MaxSpreadBps < m.SpreadBps {
				m.MaxSpreadBps = m.SpreadBps
			}
			m.QuoteQty = scaleIntToLot(m.QuoteQty, scaleQuote)
			cfg.Maker = &m
		}
		return cfg
	}
}

var baselineConfig = scaledConfig(1, 1, 1, 1, 1, 1, 1, 1)

var tightConfig = scaledConfig(0.5, 0.5, 0.5, 0.75, 0.5, 0.75, 1.25, 0.75)

var looseConfig = scaledConfig(2.0, 1.5, 1.5, 1.5, 1.5, 1.25, 0.75, 1.5)

// candidateV1Config uses the frozen ai.DefaultConfig profile with the
// calibration-only shortened indicator windows.
func candidateV1Config(identity, style string) ai.Config {
	cfg, err := ai.DefaultConfig(identity, style)
	if err != nil {
		panic(err)
	}
	applyCalibrationIndicatorParams(&cfg)
	return cfg
}

type calibrationResult struct {
	Name          string         `json:"name"`
	Description   string         `json:"description"`
	MarketID      string         `json:"market_id"`
	PriceImpact   map[string]any `json:"price_impact"`
	SpreadDepth   map[string]any `json:"spread_depth"`
	Concentration map[string]any `json:"concentration"`
	Activity      map[string]any `json:"activity"`
	Alerts        map[string]any `json:"alerts"`
	LatencyMs     map[string]any `json:"latency_ms"`
	Reconciled    bool           `json:"reconciled"`
}

func runCalibrationScenario(t *testing.T, sc calibrationScenario, population []AIPopulationTarget, days []string, cyclesPerDay int) calibrationResult {
	t.Helper()
	// Deterministic UUIDs make AI seeds (market_id + ai_id) and client order IDs
	// reproducible across runs; restored when the scenario ends.
	seq := 0
	prevUUID := newRandomUUID
	newRandomUUID = func() string {
		seq++
		return DeterministicUUID("calibration:"+sc.Name, strconv.Itoa(seq))
	}
	defer func() { newRandomUUID = prevUUID }()
	ctx := context.Background()
	pool := newTestDB(t)
	svc := NewService(pool)
	symbols := []SeasonSymbolRequest{
		{Symbol: "600519", ShardID: 0, PrevCloseCents: 1000, IssuedShares: 1_000_000, FloatShares: 1_000_000},
		{Symbol: "000001", ShardID: 0, PrevCloseCents: 500, IssuedShares: 2_000_000, FloatShares: 2_000_000},
	}
	mkt, err := svc.CreateSeason(ctx, CreateSeasonRequest{
		Name: "AI calibration " + sc.Name, SeasonNo: 1, StartDate: days[0], EndDate: days[len(days)-1],
		TradingDays: days, Symbols: symbols,
	})
	if err != nil {
		t.Fatalf("%s CreateSeason: %v", sc.Name, err)
	}
	targets := make([]AIPopulationTarget, 0, len(population))
	for _, p := range population {
		cfg := sc.Config(p.Identity, p.Style)
		cp := cfg
		targets = append(targets, AIPopulationTarget{Identity: p.Identity, Style: p.Style, Count: p.Count, Config: &cp})
	}
	if _, err := svc.PutAIPopulation(ctx, mkt.ID, 0, targets, "calibration "+sc.Name, 1, "calibrate"); err != nil {
		t.Fatalf("%s PutAIPopulation: %v", sc.Name, err)
	}
	if _, err := svc.OpenMarket(ctx, mkt.ID, "continuous", 1, "open"); err != nil {
		t.Fatalf("%s OpenMarket: %v", sc.Name, err)
	}
	host := startHost(t, svc, mkt.ID, "leader-cal-"+sc.Name, 5)
	settler := NewSettler(pool)
	drainPipeline(t, ctx, host, settler)
	// Two deterministic reference human accounts provide a price path and
	// liquidity-taking flow so the simulated market has bars and fills. They
	// are experiment fixtures, not product defaults.
	buyerU := insertTestUser(t, ctx, svc, "cal-buyer-"+sc.Name+"@example.com")
	sellerU := insertTestUser(t, ctx, svc, "cal-seller-"+sc.Name+"@example.com")
	buyerAcct, _, err := svc.JoinSeason(ctx, mkt.ID, buyerU, "join-cal-buyer")
	if err != nil {
		t.Fatalf("%s join buyer: %v", sc.Name, err)
	}
	sellerAcct, _, err := svc.JoinSeason(ctx, mkt.ID, sellerU, "join-cal-seller")
	if err != nil {
		t.Fatalf("%s join seller: %v", sc.Name, err)
	}
	for _, init := range []struct {
		sym string
		qty int64
	}{{"600519", 45_000}, {"000001", 90_000}} {
		if _, err := svc.IssueInitialShares(ctx, IssueInitialSharesRequest{
			MarketID: mkt.ID, AccountID: sellerAcct.AccountID, Symbol: init.sym, Qty: init.qty,
			BuyDate: days[0], SellableDate: days[0],
		}); err != nil {
			t.Fatalf("%s initial shares %s: %v", sc.Name, init.sym, err)
		}
	}
	runner := NewAIRunner(pool)
	surv := NewSurveillance(pool)
	drain := func(c context.Context, _ string) error {
		for {
			n, err := host.ProcessAll(c, 0)
			if err != nil {
				return err
			}
			s, err := settler.ProcessAll(c)
			if err != nil {
				return err
			}
			if n == 0 && s == 0 {
				return nil
			}
		}
	}
	type spreadAcc struct {
		days, quoted int
		spreadSum    float64
		depthSum     float64
	}
	bySymbol := map[string]*spreadAcc{}
	for _, s := range symbols {
		bySymbol[s.Symbol] = &spreadAcc{}
	}
	var aiMs, drainMs, closeMs totalMs
	reconciled := true
	for dayIdx, day := range days {
		if dayIdx > 0 {
			if _, err := svc.AdvanceTradingDay(ctx, mkt.ID, 1, "next-day-"+day); err != nil {
				t.Fatalf("%s AdvanceTradingDay %s: %v", sc.Name, day, err)
			}
			if _, err := svc.SetMarketPhase(ctx, mkt.ID, "continuous", 1, "phase-"+day); err != nil {
				t.Fatalf("%s SetMarketPhase %s: %v", sc.Name, day, err)
			}
			start := time.Now()
			if err := drain(ctx, mkt.ID); err != nil {
				t.Fatalf("%s drain phase %s: %v", sc.Name, day, err)
			}
			drainMs.add(time.Since(start))
		}
		// Deterministic price path (bps vs initial prev close) and size per symbol.
		waveBps := int(math.Round(400 * math.Sin(2*math.Pi*float64(dayIdx)/8)))
		flowSizes := map[string]struct{ price, take int64 }{
			"600519": {500, 100},
			"000001": {1000, 200},
		}
		limitsNow := map[string]*SymbolView{}
		symsNow, err := svc.ListSymbols(ctx, mkt.ID)
		if err != nil {
			t.Fatalf("%s ListSymbols: %v", sc.Name, err)
		}
		for i := range symsNow {
			limitsNow[symsNow[i].Symbol] = &symsNow[i]
		}
		for cycle := 0; cycle < cyclesPerDay; cycle++ {
			// Reference flow: seller/buyer cross at the day's target price to
			// set an OHLC bar, then take liquidity on both sides so resting
			// quotes/orders (maker and directional AIs) can fill.
			for _, sym := range symbols {
				target := sym.PrevCloseCents * int64(10000+waveBps) / 10000
				if lim := limitsNow[sym.Symbol]; lim != nil {
					if lim.LimitUp != nil && target > *lim.LimitUp {
						target = *lim.LimitUp
					}
					if lim.LimitDown != nil && target < *lim.LimitDown {
						target = *lim.LimitDown
					}
				}
				if target <= 0 {
					target = sym.PrevCloseCents
				}
				sz := flowSizes[sym.Symbol]
				baseID := fmt.Sprintf("cal:%s:%d:%s", strings.ReplaceAll(day, "-", ""), cycle, sym.Symbol)
				orders := []SubmitOrderRequest{
					{MarketID: mkt.ID, AccountID: sellerAcct.AccountID, ClientOrderID: baseID + ":s0",
						Symbol: sym.Symbol, Side: domain.SideSell, OrderType: domain.OrderTypeLimit,
						TIF: domain.TIFDay, PriceCents: target, Qty: sz.price},
					{MarketID: mkt.ID, AccountID: buyerAcct.AccountID, ClientOrderID: baseID + ":b0",
						Symbol: sym.Symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
						TIF: domain.TIFIOC, PriceCents: target, Qty: sz.price},
				}
				if lim := limitsNow[sym.Symbol]; lim != nil && lim.LimitUp != nil && lim.LimitDown != nil {
					orders = append(orders,
						SubmitOrderRequest{MarketID: mkt.ID, AccountID: buyerAcct.AccountID, ClientOrderID: baseID + ":b1",
							Symbol: sym.Symbol, Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
							TIF: domain.TIFIOC, PriceCents: *lim.LimitUp, Qty: sz.take},
						SubmitOrderRequest{MarketID: mkt.ID, AccountID: sellerAcct.AccountID, ClientOrderID: baseID + ":s1",
							Symbol: sym.Symbol, Side: domain.SideSell, OrderType: domain.OrderTypeLimit,
							TIF: domain.TIFIOC, PriceCents: *lim.LimitDown, Qty: sz.take},
					)
				}
				for _, o := range orders {
					if _, err := svc.SubmitOrder(ctx, o); err != nil {
						t.Fatalf("%s flow order %s: %v", sc.Name, o.ClientOrderID, err)
					}
				}
			}
			start := time.Now()
			if err := drain(ctx, mkt.ID); err != nil {
				t.Fatalf("%s drain flow %s/%d: %v", sc.Name, day, cycle, err)
			}
			drainMs.add(time.Since(start))
			start = time.Now()
			if _, err := runner.RunMarket(ctx, mkt.ID); err != nil {
				t.Fatalf("%s RunMarket %s/%d: %v", sc.Name, day, cycle, err)
			}
			aiMs.add(time.Since(start))
			start = time.Now()
			if err := drain(ctx, mkt.ID); err != nil {
				t.Fatalf("%s drain %s/%d: %v", sc.Name, day, cycle, err)
			}
			drainMs.add(time.Since(start))
		}
		// Snapshot the order book after the day's last cycle.
		for _, sym := range symbols {
			acc := bySymbol[sym.Symbol]
			acc.days++
			ob, err := svc.Orderbook(ctx, mkt.ID, sym.Symbol, 5)
			if err != nil {
				t.Fatalf("%s orderbook: %v", sc.Name, err)
			}
			if len(ob.Bids) > 0 && len(ob.Asks) > 0 && ob.Bids[0].Price > 0 && ob.Asks[0].Price > 0 {
				mid := float64(ob.Bids[0].Price+ob.Asks[0].Price) / 2
				acc.quoted++
				acc.spreadSum += float64(ob.Asks[0].Price-ob.Bids[0].Price) / mid * 10000
				var depth int64
				for _, l := range ob.Bids {
					depth += l.Qty
				}
				for _, l := range ob.Asks {
					depth += l.Qty
				}
				acc.depthSum += float64(depth)
			}
		}
		if _, err := surv.RunForMarket(ctx, mkt.ID); err != nil {
			t.Fatalf("%s surveillance: %v", sc.Name, err)
		}
		start := time.Now()
		closed, err := svc.CloseMarketDay(ctx, mkt.ID, 1, "close-"+day, drain)
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) {
				t.Fatalf("%s CloseMarketDay %s: %v table=%s column=%s constraint=%s detail=%s", sc.Name, day, err, pgErr.TableName, pgErr.ColumnName, pgErr.ConstraintName, pgErr.Detail)
			}
			t.Fatalf("%s CloseMarketDay %s: %v", sc.Name, day, err)
		}
		closeMs.add(time.Since(start))
		if closed.Reconciliation == nil || !closed.Reconciliation.Passed {
			reconciled = false
		}
	}
	assertReconciles(t, ctx, svc, mkt.ID)

	res := calibrationResult{
		Name: sc.Name, Description: sc.Description, MarketID: mkt.ID, Reconciled: reconciled,
		PriceImpact: map[string]any{}, SpreadDepth: map[string]any{},
		Concentration: map[string]any{}, Activity: map[string]any{}, Alerts: map[string]any{},
		LatencyMs: map[string]any{
			"ai_cycles_total": aiMs.total, "ai_cycles_avg": aiMs.avg(),
			"engine_drain_total": drainMs.total, "engine_drain_avg": drainMs.avg(),
			"close_day_total": closeMs.total, "close_day_avg": closeMs.avg(),
		},
	}
	// Price impact per symbol.
	allDeviationMax := 0.0
	for _, sym := range symbols {
		rows, err := pool.Query(ctx, `
			SELECT trade_date::text, COALESCE(open,0), COALESCE(high,0), COALESCE(low,0), COALESCE(close,0),
			       COALESCE(volume,0), COALESCE(amount,0), COALESCE(trade_count,0)
			FROM market.symbol_days
			WHERE market_id=$1 AND symbol=$2 AND open IS NOT NULL
			ORDER BY trade_date`, uuidParam(mkt.ID), sym.Symbol)
		if err != nil {
			t.Fatalf("%s price rows: %v", sc.Name, err)
		}
		type bar struct{ open, high, low, close, volume, amount, count int64 }
		var bars []bar
		for rows.Next() {
			var d string
			var b bar
			if err := rows.Scan(&d, &b.open, &b.high, &b.low, &b.close, &b.volume, &b.amount, &b.count); err != nil {
				rows.Close()
				t.Fatalf("%s scan price: %v", sc.Name, err)
			}
			bars = append(bars, b)
		}
		rows.Close()
		prev := sym.PrevCloseCents
		var returns []float64
		var rangeSum float64
		maxDev := 0.0
		maxRange := 0.0
		for _, b := range bars {
			if prev > 0 && b.close > 0 {
				ret := math.Log(float64(b.close) / float64(prev))
				returns = append(returns, ret)
				dev := math.Abs(float64(b.close-prev)) / float64(prev)
				if dev > maxDev {
					maxDev = dev
				}
				prev = b.close
			}
			if b.high > 0 && b.low > 0 && b.close > 0 {
				rng := float64(b.high-b.low) / float64(b.close)
				rangeSum += rng
				if rng > maxRange {
					maxRange = rng
				}
			}
		}
		meanRet, vol := 0.0, 0.0
		for _, r := range returns {
			meanRet += r
		}
		if len(returns) > 0 {
			meanRet /= float64(len(returns))
			for _, r := range returns {
				vol += (r - meanRet) * (r - meanRet)
			}
			vol = math.Sqrt(vol / float64(len(returns)))
		}
		avgRange := 0.0
		if len(bars) > 0 {
			avgRange = rangeSum / float64(len(bars))
		}
		if maxDev > allDeviationMax {
			allDeviationMax = maxDev
		}
		var volume, amount, trades int64
		for _, b := range bars {
			volume += b.volume
			amount += b.amount
			trades += b.count
		}
		lastCloseValue := sym.PrevCloseCents
		if len(bars) > 0 {
			lastCloseValue = bars[len(bars)-1].close
		}
		res.PriceImpact[sym.Symbol] = map[string]any{
			"traded_days": len(bars), "last_close_cents": lastCloseValue,
			"max_deviation_bps": round2(maxDev * 10000), "daily_return_vol_bps": round2(vol * 10000),
			"avg_intraday_range_bps": round2(avgRange * 10000), "max_intraday_range_bps": round2(maxRange * 10000),
			"volume": volume, "amount_cents": amount, "trade_count": trades,
		}
		acc := bySymbol[sym.Symbol]
		entry := map[string]any{"days": acc.days, "quoted_days": acc.quoted, "avg_top5_depth_shares": nil}
		if acc.quoted > 0 {
			entry["avg_spread_bps"] = round2(acc.spreadSum / float64(acc.quoted))
			entry["avg_top5_depth_shares"] = round2(acc.depthSum / float64(acc.quoted))
		}
		res.SpreadDepth[sym.Symbol] = entry
	}
	// AI concentration by capital and traded volume.
	type aiShare struct {
		name, identity, style string
		capital               int64
		tradeQty              int64
	}
	rows, err := pool.Query(ctx, `
		SELECT ap.name, ap.identity, ap.style, a.initial_capital,
		       COALESCE((SELECT SUM(f.qty) FROM market.order_fills f WHERE f.account_id=a.id), 0)::bigint
		FROM market.accounts a
		JOIN market.ai_participants ap ON ap.account_id=a.id
		WHERE a.market_id=$1 ORDER BY ap.name`, uuidParam(mkt.ID))
	if err != nil {
		t.Fatalf("%s concentration: %v", sc.Name, err)
	}
	var shares []aiShare
	var totalCap, totalQty int64
	for rows.Next() {
		var s aiShare
		if err := rows.Scan(&s.name, &s.identity, &s.style, &s.capital, &s.tradeQty); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		shares = append(shares, s)
		totalCap += s.capital
		totalQty += s.tradeQty
	}
	rows.Close()
	shareStats := func(pick func(aiShare) int64, total int64) map[string]any {
		if total <= 0 || len(shares) == 0 {
			return map[string]any{"total": total, "top1_share": nil, "top5_share": nil, "hhi": nil}
		}
		vals := make([]int64, 0, len(shares))
		for _, s := range shares {
			vals = append(vals, pick(s))
		}
		sort.Slice(vals, func(i, j int) bool { return vals[i] > vals[j] })
		var top1, top5, hhi float64
		for i, v := range vals {
			share := float64(v) / float64(total)
			if i == 0 {
				top1 = share
			}
			if i < 5 {
				top5 += share
			}
			hhi += share * share
		}
		return map[string]any{"total": total, "top1_share": round4(top1), "top5_share": round4(top5), "hhi": round4(hhi)}
	}
	res.Concentration = map[string]any{
		"capital":                  shareStats(func(s aiShare) int64 { return s.capital }, totalCap),
		"trade_qty":                shareStats(func(s aiShare) int64 { return s.tradeQty }, totalQty),
		"max_deviation_bps_market": round2(allDeviationMax * 10000),
		"participants":             len(shares),
	}
	// Activity: orders/fills, cancel rate, alerts.
	var orders, rejected, aiOrders, strategyOrders, fills int
	var buyQty, sellQty int64
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*),
		       COUNT(*) FILTER (WHERE status='REJECTED'),
		       COUNT(*) FILTER (WHERE origin='ai'),
		       COUNT(*) FILTER (WHERE origin='strategy'),
		       COUNT(*) FILTER (WHERE status='FILLED')
		FROM market.orders WHERE market_id=$1`, uuidParam(mkt.ID)).Scan(&orders, &rejected, &aiOrders, &strategyOrders, &fills); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(f.qty) FILTER (WHERE f.side='buy'),0)::bigint,
		       COALESCE(SUM(f.qty) FILTER (WHERE f.side='sell'),0)::bigint
		FROM market.order_fills f JOIN market.trades t ON t.id=f.trade_id
		WHERE t.market_id=$1`, uuidParam(mkt.ID)).Scan(&buyQty, &sellQty); err != nil {
		t.Fatal(err)
	}
	var avgCancelRate, maxCancelRate float64
	var surveilOrders, surveilCancels int64
	if err := pool.QueryRow(ctx, `
		SELECT COALESCE(AVG(cancel_rate),0)::float8, COALESCE(MAX(cancel_rate),0)::float8,
		       COALESCE(SUM(order_count),0)::bigint, COALESCE(SUM(cancel_count),0)::bigint
		FROM market.surveillance_daily WHERE market_id=$1`, uuidParam(mkt.ID)).Scan(&avgCancelRate, &maxCancelRate, &surveilOrders, &surveilCancels); err != nil {
		t.Fatal(err)
	}
	res.Activity = map[string]any{
		"orders": orders, "ai_orders": aiOrders, "strategy_orders": strategyOrders,
		"rejected_orders": rejected, "filled_orders": fills,
		"trade_buy_qty": buyQty, "trade_sell_qty": sellQty,
		"surveillance_order_count": surveilOrders, "surveillance_cancel_count": surveilCancels,
		"avg_cancel_rate": round4(avgCancelRate), "max_cancel_rate": round4(maxCancelRate),
		"reference_flow": "2 deterministic human accounts (price path + liquidity-taking IOC)",
	}
	alertRows, err := pool.Query(ctx, `
		SELECT alert_type, COUNT(*) FROM market.surveillance_alerts
		WHERE market_id=$1 GROUP BY alert_type ORDER BY alert_type`, uuidParam(mkt.ID))
	if err != nil {
		t.Fatal(err)
	}
	alertsByType := map[string]int{}
	totalAlerts := 0
	for alertRows.Next() {
		var typ string
		var n int
		if err := alertRows.Scan(&typ, &n); err != nil {
			alertRows.Close()
			t.Fatal(err)
		}
		alertsByType[typ] = n
		totalAlerts += n
	}
	alertRows.Close()
	res.Alerts = map[string]any{"total": totalAlerts, "by_type": alertsByType}
	rejRows, err := pool.Query(ctx, `
		SELECT reject_code, COUNT(*) FROM market.orders
		WHERE market_id=$1 AND status='REJECTED' GROUP BY reject_code ORDER BY reject_code`, uuidParam(mkt.ID))
	if err != nil {
		t.Fatal(err)
	}
	rejByCode := map[string]int{}
	for rejRows.Next() {
		var code string
		var n int
		if err := rejRows.Scan(&code, &n); err != nil {
			rejRows.Close()
			t.Fatal(err)
		}
		rejByCode[code] = n
	}
	rejRows.Close()
	res.Activity["reject_codes"] = rejByCode
	// Per-account activity breakdown (AI names and the two reference humans).
	acctRows, err := pool.Query(ctx, `
		SELECT COALESCE(ap.name, a.display_name), COALESCE(ap.identity, ''), COALESCE(ap.style, ''),
		       a.owner_type,
		       (SELECT COUNT(*) FROM market.orders o WHERE o.market_id=a.market_id AND o.account_id=a.id),
		       (SELECT COUNT(*) FROM market.orders o WHERE o.market_id=a.market_id AND o.account_id=a.id AND o.status='REJECTED'),
		       COALESCE((SELECT SUM(f.qty) FROM market.order_fills f WHERE f.account_id=a.id), 0)::bigint,
		       (SELECT COUNT(*) FROM market.surveillance_alerts sa WHERE sa.market_id=a.market_id AND sa.account_id=a.id)
		FROM market.accounts a
		LEFT JOIN market.ai_participants ap ON ap.account_id=a.id
		WHERE a.market_id=$1 AND a.owner_type IN ('user','ai')
		ORDER BY a.owner_type, 1`, uuidParam(mkt.ID))
	if err != nil {
		t.Fatal(err)
	}
	accountsOut := []map[string]any{}
	for acctRows.Next() {
		var name, identity, style, ownerType string
		var ordCnt, rejCnt, alertCnt int
		var tradeQty int64
		if err := acctRows.Scan(&name, &identity, &style, &ownerType, &ordCnt, &rejCnt, &tradeQty, &alertCnt); err != nil {
			acctRows.Close()
			t.Fatal(err)
		}
		accountsOut = append(accountsOut, map[string]any{
			"name": name, "identity": identity, "style": style, "owner_type": ownerType,
			"orders": ordCnt, "rejected_orders": rejCnt, "trade_qty": tradeQty, "alerts": alertCnt,
		})
	}
	acctRows.Close()
	res.Activity["accounts"] = accountsOut
	return res
}

type totalMs struct {
	total float64
	n     int
}

func (m *totalMs) add(d time.Duration) {
	m.total += float64(d.Milliseconds())
	m.n++
}
func (m *totalMs) avg() float64 {
	if m.n == 0 {
		return 0
	}
	return round2(m.total / float64(m.n))
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }
func round4(v float64) float64 { return math.Round(v*10000) / 10000 }
