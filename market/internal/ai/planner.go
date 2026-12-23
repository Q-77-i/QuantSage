package ai

import (
	"fmt"
	"math"
	"sort"

	"quantsage/market/internal/domain"
)

// rng is a small deterministic splitmix64 generator (independent of Go's
// math/rand implementation details).
type rng struct{ state uint64 }

func newRNG(seed uint64) *rng {
	if seed == 0 {
		seed = 0x9e3779b97f4a7c15
	}
	return &rng{state: seed}
}

func (r *rng) next() uint64 {
	r.state += 0x9e3779b97f4a7c15
	z := r.state
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

func (r *rng) float64() float64 {
	return float64(r.next()>>11) / float64(uint64(1)<<53)
}

func param(cfg Config, key string, def float64) float64 {
	if cfg.Params != nil {
		if v, ok := cfg.Params[key]; ok {
			return v
		}
	}
	return def
}

func styleDefaultProbability(style Style) float64 {
	switch style {
	case StyleConservative:
		return 0.35
	case StyleSteady:
		return 0.45
	case StyleAggressive:
		return 0.60
	case StyleTrend:
		return 0.50
	case StyleContrarian:
		return 0.50
	case StyleSpeculative:
		return 0.70
	default:
		return 0.40
	}
}

// Plan turns a market view into deterministic order intents. The same
// (identity, style, cfg, seed, view) always produces the same intents, and
// the result is independent of the input symbol / open-order slice ordering.
func Plan(identity, style string, cfg Config, seed uint64, view MarketView) ([]Intent, error) {
	if err := ValidateConfig(identity, cfg); err != nil {
		return nil, err
	}
	if !ValidStyle(style) {
		return nil, fmt.Errorf("unknown AI style %q", style)
	}
	symbols := append([]SymbolView(nil), view.Symbols...)
	sort.SliceStable(symbols, func(i, j int) bool { return symbols[i].Symbol < symbols[j].Symbol })
	positions := make(map[string]PositionView, len(view.Positions))
	for _, p := range view.Positions {
		positions[p.Symbol] = p
	}
	ordersBySymbol := make(map[string][]OpenOrderView)
	for _, o := range view.OpenOrders {
		ordersBySymbol[o.Symbol] = append(ordersBySymbol[o.Symbol], o)
	}
	for sym := range ordersBySymbol {
		list := ordersBySymbol[sym]
		sort.SliceStable(list, func(i, j int) bool { return list[i].OrderID < list[j].OrderID })
		ordersBySymbol[sym] = list
	}
	if Identity(identity) == IdentityMarketMaker {
		return planMaker(cfg, view, symbols, positions, ordersBySymbol), nil
	}
	return planDirectional(Style(style), cfg, newRNG(seed), view, symbols, positions, ordersBySymbol), nil
}

func planDirectional(style Style, cfg Config, r *rng, view MarketView, symbols []SymbolView, positions map[string]PositionView, ordersBySymbol map[string][]OpenOrderView) []Intent {
	out := []Intent{}
	for _, s := range symbols {
		if s.Status != "active" || s.LimitUpCents <= 0 || s.LimitDownCents <= 0 || s.PrevCloseCents <= 0 {
			continue
		}
		if len(ordersBySymbol[s.Symbol]) > 0 {
			continue
		}
		pos := positions[s.Symbol]
		side, reason := styleSignal(style, cfg, s, pos)
		if side == "" {
			continue
		}
		prob := param(cfg, "trade_probability", styleDefaultProbability(style))
		if r.float64() > prob {
			continue
		}
		orderType := domain.OrderTypeLimit
		tif := domain.TIFDay
		price := styleLimitPrice(style, s, side)
		if style == StyleAggressive && r.float64() < param(cfg, "market_probability", 0.5) {
			orderType = domain.OrderTypeMarket
			tif = domain.TIFIOC
			price = 0
		}
		reservePrice := price
		if orderType == domain.OrderTypeMarket {
			if side == domain.SideBuy {
				reservePrice = s.LimitUpCents
			} else {
				reservePrice = s.LimitDownCents
			}
		}
		if reservePrice <= 0 {
			continue
		}
		var qty int64
		if side == domain.SideBuy {
			if pos.TotalQty > 0 {
				continue
			}
			qty = buyQty(cfg, view.CashAvailableCents, reservePrice, s, pos)
		} else {
			if pos.AvailableQty <= 0 {
				continue
			}
			qty = sellQty(cfg, pos.AvailableQty, reservePrice)
		}
		if qty < domain.LotSize {
			continue
		}
		if orderType == domain.OrderTypeLimit {
			price = clampPrice(price, s)
			if price <= 0 {
				continue
			}
		}
		out = append(out, Intent{
			Kind: ActionPlace, Symbol: s.Symbol, Side: side, OrderType: orderType, TIF: tif,
			PriceCents: price, Qty: qty, Reason: reason,
		})
	}
	return out
}

func buyQty(cfg Config, cashAvailable, priceCents int64, s SymbolView, pos PositionView) int64 {
	if priceCents <= 0 || cashAvailable <= 0 {
		return 0
	}
	budget := cashAvailable * 99 / 100
	if budget > cfg.MaxOrderValueCents {
		budget = cfg.MaxOrderValueCents
	}
	qty := budget / priceCents
	qty = qty / domain.LotSize * domain.LotSize
	maxQty := cfg.MaxOrderQty / domain.LotSize * domain.LotSize
	if qty > maxQty {
		qty = maxQty
	}
	if cfg.MaxPositionRatioBps > 0 && s.FloatShares > 0 {
		allowed := s.FloatShares*int64(cfg.MaxPositionRatioBps)/10000 - pos.TotalQty
		allowed = allowed / domain.LotSize * domain.LotSize
		if allowed < qty {
			qty = allowed
		}
	}
	if qty < domain.LotSize {
		return 0
	}
	return qty
}

func sellQty(cfg Config, available, priceCents int64) int64 {
	if priceCents <= 0 || available <= 0 {
		return 0
	}
	maxQty := cfg.MaxOrderQty / domain.LotSize * domain.LotSize
	qty := available / domain.LotSize * domain.LotSize
	if qty > maxQty {
		qty = maxQty
	}
	byValue := cfg.MaxOrderValueCents / priceCents / domain.LotSize * domain.LotSize
	if qty > byValue {
		qty = byValue
	}
	if qty < domain.LotSize {
		return 0
	}
	return qty
}

func clampPrice(p int64, s SymbolView) int64 {
	if p < s.LimitDownCents {
		p = s.LimitDownCents
	}
	if p > s.LimitUpCents {
		p = s.LimitUpCents
	}
	if p <= 0 {
		return 0
	}
	return p
}

func priceSeries(s SymbolView) []float64 {
	out := make([]float64, 0, len(s.Bars)+1)
	for _, b := range s.Bars {
		if b.CloseCents > 0 {
			out = append(out, float64(b.CloseCents))
		}
	}
	if s.LastPriceCents > 0 {
		last := float64(s.LastPriceCents)
		if len(out) == 0 || out[len(out)-1] != last {
			out = append(out, last)
		}
	}
	if len(out) == 0 && s.PrevCloseCents > 0 {
		out = append(out, float64(s.PrevCloseCents))
	}
	return out
}

func lastPriceValue(s SymbolView) float64 {
	if s.LastPriceCents > 0 {
		return float64(s.LastPriceCents)
	}
	if s.CloseCents > 0 {
		return float64(s.CloseCents)
	}
	for i := len(s.Bars) - 1; i >= 0; i-- {
		if s.Bars[i].CloseCents > 0 {
			return float64(s.Bars[i].CloseCents)
		}
	}
	return float64(s.PrevCloseCents)
}

func volumeRatio(s SymbolView) float64 {
	cur := s.Volume
	if cur <= 0 && len(s.Bars) > 0 {
		cur = s.Bars[len(s.Bars)-1].Volume
	}
	var sum int64
	n := 0
	for _, b := range s.Bars {
		if b.Volume > 0 {
			sum += b.Volume
			n++
		}
	}
	if n == 0 || sum <= 0 || cur <= 0 {
		return 1
	}
	return float64(cur) / (float64(sum) / float64(n))
}

func styleSignal(style Style, cfg Config, s SymbolView, pos PositionView) (domain.Side, string) {
	closes := priceSeries(s)
	price := lastPriceValue(s)
	switch style {
	case StyleConservative:
		slowN := int(param(cfg, "slow", 20))
		fastN := int(param(cfg, "fast", 5))
		if len(closes) < slowN+1 || slowN <= 0 || fastN <= 0 {
			return "", ""
		}
		fast, _ := sma(closes, fastN)
		slow, _ := sma(closes, slowN)
		trend := param(cfg, "trend_bps", 30)
		volMax := param(cfg, "vol_max", 0.03)
		vol := volatility(closes, 10)
		if fast > slow*(1+trend/10000) && vol <= volMax {
			if pos.TotalQty == 0 {
				return domain.SideBuy, "conservative:trend_up_low_vol"
			}
			return "", ""
		}
		if fast < slow*(1-trend/10000) && pos.TotalQty > 0 {
			return domain.SideSell, "conservative:trend_down"
		}
	case StyleSteady:
		period := int(param(cfg, "rsi_period", 14))
		r := rsi(closes, period)
		lower, _, upper, ok := bollinger(closes, int(param(cfg, "boll_period", 20)), 2)
		buy := r < param(cfg, "rsi_buy", 35) || (ok && price > 0 && price < lower)
		sell := r > param(cfg, "rsi_sell", 65) || (ok && price > 0 && price > upper)
		if buy && pos.TotalQty == 0 {
			return domain.SideBuy, "steady:mean_reversion_buy"
		}
		if sell && pos.TotalQty > 0 {
			return domain.SideSell, "steady:mean_reversion_sell"
		}
	case StyleAggressive:
		breakout := int(param(cfg, "breakout", 10))
		if len(closes) < breakout+1 || breakout <= 0 {
			return "", ""
		}
		prior := closes[:len(closes)-1]
		priorHigh, _ := highest(prior, breakout)
		priorLow, _ := lowest(prior, breakout)
		volMult := param(cfg, "volume_mult", 1.5)
		vr := volumeRatio(s)
		if price > priorHigh && vr >= volMult {
			if pos.TotalQty == 0 {
				return domain.SideBuy, "aggressive:breakout_buy"
			}
			return "", ""
		}
		if pos.TotalQty > 0 {
			slow, ok := sma(closes, int(param(cfg, "slow", 10)))
			if price < priorLow || (ok && price < slow) {
				return domain.SideSell, "aggressive:breakdown_sell"
			}
		}
	case StyleTrend:
		fastN := int(param(cfg, "fast", 5))
		slowN := int(param(cfg, "slow", 20))
		if len(closes) < slowN+1 || fastN <= 0 || slowN <= 0 {
			return "", ""
		}
		fast, _ := sma(closes, fastN)
		slow, _ := sma(closes, slowN)
		if fast > slow && price >= slow {
			if pos.TotalQty == 0 {
				return domain.SideBuy, "trend:up_trend"
			}
			return "", ""
		}
		if fast < slow && pos.TotalQty > 0 {
			return domain.SideSell, "trend:down_trend"
		}
	case StyleContrarian:
		period := int(param(cfg, "ma", 20))
		if period <= 0 {
			period = 20
		}
		if len(closes) < period+1 {
			return "", ""
		}
		ma, _ := sma(closes, period)
		dev := param(cfg, "deviation_bps", 200)
		r := rsi(closes, int(param(cfg, "rsi_period", 14)))
		if ma > 0 && price > 0 {
			if r < param(cfg, "rsi_buy", 30) || price < ma*(1-dev/10000) {
				if pos.TotalQty == 0 {
					return domain.SideBuy, "contrarian:oversold"
				}
				return "", ""
			}
			if pos.TotalQty > 0 && (r > param(cfg, "rsi_sell", 70) || price > ma*(1+dev/10000)) {
				return domain.SideSell, "contrarian:overbought"
			}
		}
	case StyleSpeculative:
		if s.PrevCloseCents <= 0 || price <= 0 {
			return "", ""
		}
		mom := (price - float64(s.PrevCloseCents)) / float64(s.PrevCloseCents) * 10000
		momBps := param(cfg, "momentum_bps", 100)
		volMult := param(cfg, "volume_mult", 1.3)
		vr := volumeRatio(s)
		if mom > momBps && vr >= volMult {
			if pos.TotalQty == 0 {
				return domain.SideBuy, "speculative:momentum_buy"
			}
			return "", ""
		}
		if pos.TotalQty > 0 && (mom < -momBps || (mom < 0 && vr >= volMult)) {
			return domain.SideSell, "speculative:momentum_sell"
		}
	}
	return "", ""
}

func styleLimitPrice(style Style, s SymbolView, side domain.Side) int64 {
	base := int64(math.Round(lastPriceValue(s)))
	if base <= 0 {
		base = s.PrevCloseCents
	}
	var p int64
	switch style {
	case StyleConservative:
		if side == domain.SideBuy {
			p = s.BestBidCents
			if p <= 0 {
				p = base - 1
			}
		} else {
			p = s.BestAskCents
			if p <= 0 {
				p = base + 1
			}
		}
	case StyleAggressive:
		if side == domain.SideBuy {
			p = base + 1
			if s.BestAskCents > p {
				p = s.BestAskCents
			}
		} else {
			p = base - 1
			if s.BestBidCents > 0 && s.BestBidCents < p {
				p = s.BestBidCents
			}
		}
	case StyleSpeculative:
		if side == domain.SideBuy {
			p = base + 1
		} else {
			p = base - 1
		}
	default:
		p = base
	}
	return clampPrice(p, s)
}

func planMaker(cfg Config, view MarketView, symbols []SymbolView, positions map[string]PositionView, ordersBySymbol map[string][]OpenOrderView) []Intent {
	out := []Intent{}
	m := cfg.Maker
	tol := m.RequoteToleranceCents
	for _, s := range symbols {
		if s.Status != "active" || s.LimitUpCents <= 0 || s.LimitDownCents <= 0 || s.PrevCloseCents <= 0 || s.FloatShares <= 0 {
			continue
		}
		pos := positions[s.Symbol]
		mid := float64(0)
		if s.BestBidCents > 0 && s.BestAskCents > 0 && s.BestBidCents <= s.BestAskCents {
			mid = float64(s.BestBidCents+s.BestAskCents) / 2
		} else if p := lastPriceValue(s); p > 0 {
			mid = p
		} else {
			mid = float64(s.PrevCloseCents)
		}
		halfSpread := int64(math.Ceil(mid * float64(m.SpreadBps) / 10000))
		if halfSpread < 1 {
			halfSpread = 1
		}
		if m.MaxSpreadBps > 0 {
			maxHalf := int64(math.Ceil(mid * float64(m.MaxSpreadBps) / 10000))
			if maxHalf < 1 {
				maxHalf = 1
			}
			if halfSpread > maxHalf {
				halfSpread = maxHalf
			}
		}
		maxInv := s.FloatShares * int64(m.InventoryMaxRatioBps) / 10000
		if maxInv <= 0 {
			continue
		}
		target := s.FloatShares * int64(m.InventoryTargetRatioBps) / 10000
		ratio := float64(pos.TotalQty-target) / float64(maxInv)
		if ratio > 1 {
			ratio = 1
		}
		if ratio < -1 {
			ratio = -1
		}
		skew := int64(math.Round(mid * float64(m.InventorySkewBps) / 10000 * ratio))
		bidPrice := int64(math.Round(mid - float64(halfSpread) - float64(skew)))
		askPrice := int64(math.Round(mid + float64(halfSpread) - float64(skew)))
		bidPrice = clampPrice(bidPrice, s)
		askPrice = clampPrice(askPrice, s)
		if bidPrice >= askPrice {
			if askPrice < s.LimitUpCents {
				askPrice = bidPrice + 1
			} else if bidPrice > s.LimitDownCents {
				bidPrice = askPrice - 1
			} else {
				continue
			}
		}
		existing := ordersBySymbol[s.Symbol]
		for _, side := range []domain.Side{domain.SideBuy, domain.SideSell} {
			desiredPrice := bidPrice
			if side == domain.SideSell {
				desiredPrice = askPrice
			}
			var matching, blocked bool
			var stale []OpenOrderView
			for _, o := range existing {
				if o.Side != side {
					continue
				}
				if o.Status == string(domain.StatusPendingCancel) {
					blocked = true
					continue
				}
				diff := o.PriceCents - desiredPrice
				if diff < 0 {
					diff = -diff
				}
				if diff <= tol {
					matching = true
				} else {
					stale = append(stale, o)
				}
			}
			if blocked {
				continue
			}
			if len(stale) > 0 {
				for _, o := range stale {
					out = append(out, Intent{
						Kind: ActionCancel, Symbol: s.Symbol, OrderID: o.OrderID,
						Reason: "maker:requote_cancel",
					})
				}
				continue
			}
			if matching {
				continue
			}
			allow := true
			if side == domain.SideBuy {
				allow = pos.TotalQty < maxInv
			} else {
				allow = pos.AvailableQty >= domain.LotSize
			}
			if !allow {
				continue
			}
			qty := m.QuoteQty
			maxQty := cfg.MaxOrderQty / domain.LotSize * domain.LotSize
			if qty > maxQty {
				qty = maxQty
			}
			if desiredPrice > 0 {
				byValue := cfg.MaxOrderValueCents / desiredPrice / domain.LotSize * domain.LotSize
				if qty > byValue {
					qty = byValue
				}
			}
			if side == domain.SideBuy && desiredPrice > 0 {
				byCash := (view.CashAvailableCents * 99 / 100) / desiredPrice / domain.LotSize * domain.LotSize
				if qty > byCash {
					qty = byCash
				}
			}
			if side == domain.SideSell && qty > pos.AvailableQty {
				qty = pos.AvailableQty / domain.LotSize * domain.LotSize
			}
			if qty < domain.LotSize {
				continue
			}
			reason := "maker:quote_bid"
			if side == domain.SideSell {
				reason = "maker:quote_ask"
			}
			out = append(out, Intent{
				Kind: ActionPlace, Symbol: s.Symbol, Side: side,
				OrderType: domain.OrderTypeLimit, TIF: domain.TIFDay,
				PriceCents: desiredPrice, Qty: qty, Reason: reason,
			})
		}
	}
	return out
}
