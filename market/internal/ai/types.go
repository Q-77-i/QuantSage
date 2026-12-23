// Package ai implements the deterministic, zero-LLM rule engine for P6-Sm AI
// participants: six trading styles, five market identities, indicators, seeded
// randomness, market-maker quoting and the pure Plan function.
//
// The package never touches a database or the network; callers build a
// MarketView (public market data + the AI's own account state) and submit the
// returned intents through the standard order intake path.
package ai

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"strconv"

	"quantsage/market/internal/domain"
)

type Identity string

const (
	IdentityRetail        Identity = "retail"
	IdentityInstitution   Identity = "institution"
	IdentityFund          Identity = "fund"
	IdentityCapitalPlayer Identity = "capital_player"
	IdentityMarketMaker   Identity = "market_maker"
)

type Style string

const (
	StyleConservative Style = "conservative"
	StyleSteady       Style = "steady"
	StyleAggressive   Style = "aggressive"
	StyleTrend        Style = "trend"
	StyleContrarian   Style = "contrarian"
	StyleSpeculative  Style = "speculative"
)

var allIdentities = []Identity{
	IdentityRetail, IdentityInstitution, IdentityFund, IdentityCapitalPlayer, IdentityMarketMaker,
}

var allStyles = []Style{
	StyleConservative, StyleSteady, StyleAggressive, StyleTrend, StyleContrarian, StyleSpeculative,
}

func ValidIdentity(s string) bool {
	for _, id := range allIdentities {
		if string(id) == s {
			return true
		}
	}
	return false
}

func ValidStyle(s string) bool {
	for _, st := range allStyles {
		if string(st) == s {
			return true
		}
	}
	return false
}

// Config is the per-AI parameter block persisted in ai_participants.config.
// Version identifies which calibrated profile the numbers came from; S2e will
// freeze the calibrated profile version.
type Config struct {
	Version             string             `json:"version,omitempty"`
	InitialCapitalCents int64              `json:"initial_capital_cents"`
	MaxOrderValueCents  int64              `json:"max_order_value_cents"`
	MaxOrderQty         int64              `json:"max_order_qty"`
	MaxPositionRatioBps int                `json:"max_position_ratio_bps,omitempty"`
	MaxParticipationBps int                `json:"max_participation_bps,omitempty"`
	MaxCancelRateBps    int                `json:"max_cancel_rate_bps,omitempty"`
	DecisionIntervalMS  int64              `json:"decision_interval_ms,omitempty"`
	Params              map[string]float64 `json:"params,omitempty"`
	Maker               *MakerConfig       `json:"maker,omitempty"`
	InitialInventory    map[string]int64   `json:"initial_inventory,omitempty"`
}

// MakerConfig configures market-maker quoting and inventory controls.
type MakerConfig struct {
	SpreadBps               int   `json:"spread_bps"`
	MaxSpreadBps            int   `json:"max_spread_bps,omitempty"`
	QuoteQty                int64 `json:"quote_qty"`
	InventoryTargetRatioBps int   `json:"inventory_target_ratio_bps,omitempty"`
	InventoryMaxRatioBps    int   `json:"inventory_max_ratio_bps"`
	InventorySkewBps        int   `json:"inventory_skew_bps,omitempty"`
	RequoteToleranceCents   int64 `json:"requote_tolerance_cents,omitempty"`
}

// ValidateConfig validates identity + config. Style is validated separately via
// ValidStyle by callers that have it.
func ValidateConfig(identity string, cfg Config) error {
	if !ValidIdentity(identity) {
		return fmt.Errorf("unknown AI identity %q", identity)
	}
	if cfg.InitialCapitalCents <= 0 {
		return fmt.Errorf("initial_capital_cents must be positive")
	}
	if cfg.MaxOrderValueCents <= 0 {
		return fmt.Errorf("max_order_value_cents must be positive")
	}
	if cfg.MaxOrderQty <= 0 {
		return fmt.Errorf("max_order_qty must be positive")
	}
	if cfg.MaxPositionRatioBps < 0 || cfg.MaxPositionRatioBps > 10000 {
		return fmt.Errorf("max_position_ratio_bps must be within 0..10000")
	}
	if cfg.MaxParticipationBps < 0 || cfg.MaxParticipationBps > 10000 {
		return fmt.Errorf("max_participation_bps must be within 0..10000")
	}
	if cfg.MaxCancelRateBps < 0 || cfg.MaxCancelRateBps > 10000 {
		return fmt.Errorf("max_cancel_rate_bps must be within 0..10000")
	}
	if cfg.DecisionIntervalMS < 0 {
		return fmt.Errorf("decision_interval_ms must be non-negative")
	}
	for k, v := range cfg.Params {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return fmt.Errorf("invalid parameter %q", k)
		}
	}
	if identity == string(IdentityMarketMaker) {
		if cfg.Maker == nil {
			return fmt.Errorf("market_maker requires maker config")
		}
		m := cfg.Maker
		if m.SpreadBps <= 0 {
			return fmt.Errorf("maker.spread_bps must be positive")
		}
		if m.MaxSpreadBps < 0 || (m.MaxSpreadBps > 0 && m.MaxSpreadBps < m.SpreadBps) {
			return fmt.Errorf("maker.max_spread_bps must be >= spread_bps")
		}
		if m.QuoteQty <= 0 || m.QuoteQty%domain.LotSize != 0 {
			return fmt.Errorf("maker.quote_qty must be a positive multiple of %d", domain.LotSize)
		}
		if m.InventoryMaxRatioBps <= 0 || m.InventoryMaxRatioBps > 10000 {
			return fmt.Errorf("maker.inventory_max_ratio_bps must be within 1..10000")
		}
		if m.InventoryTargetRatioBps < 0 || m.InventoryTargetRatioBps > m.InventoryMaxRatioBps {
			return fmt.Errorf("maker.inventory_target_ratio_bps must be within 0..inventory_max_ratio_bps")
		}
		if m.InventorySkewBps < 0 || m.InventorySkewBps > 10000 {
			return fmt.Errorf("maker.inventory_skew_bps must be within 0..10000")
		}
		if m.RequoteToleranceCents < 0 {
			return fmt.Errorf("maker.requote_tolerance_cents must be non-negative")
		}
		for sym, qty := range cfg.InitialInventory {
			if sym == "" {
				return fmt.Errorf("initial_inventory symbol is required")
			}
			if qty <= 0 {
				return fmt.Errorf("initial_inventory[%s] must be positive", sym)
			}
			if qty%domain.LotSize != 0 {
				return fmt.Errorf("initial_inventory[%s] must be a multiple of %d", sym, domain.LotSize)
			}
		}
	} else if len(cfg.InitialInventory) > 0 {
		return fmt.Errorf("initial_inventory is only allowed for market_maker")
	}
	return nil
}

// DailyBar is one simulated daily bar (public market data).
type DailyBar struct {
	TradeDate   string `json:"trade_date"`
	OpenCents   int64  `json:"open_cents"`
	HighCents   int64  `json:"high_cents"`
	LowCents    int64  `json:"low_cents"`
	CloseCents  int64  `json:"close_cents"`
	Volume      int64  `json:"volume"`
	AmountCents int64  `json:"amount_cents"`
}

// SymbolView is the public market snapshot for one symbol.
type SymbolView struct {
	Symbol         string     `json:"symbol"`
	Status         string     `json:"status"`
	IsST           bool       `json:"is_st"`
	FloatShares    int64      `json:"float_shares"`
	IssuedShares   int64      `json:"issued_shares"`
	PrevCloseCents int64      `json:"prev_close_cents"`
	LimitUpCents   int64      `json:"limit_up_cents"`
	LimitDownCents int64      `json:"limit_down_cents"`
	LastPriceCents int64      `json:"last_price_cents"`
	OpenCents      int64      `json:"open_cents"`
	HighCents      int64      `json:"high_cents"`
	LowCents       int64      `json:"low_cents"`
	CloseCents     int64      `json:"close_cents"`
	Volume         int64      `json:"volume"`
	AmountCents    int64      `json:"amount_cents"`
	TradeCount     int64      `json:"trade_count"`
	BestBidCents   int64      `json:"best_bid_cents"`
	BestBidQty     int64      `json:"best_bid_qty"`
	BestAskCents   int64      `json:"best_ask_cents"`
	BestAskQty     int64      `json:"best_ask_qty"`
	Bars           []DailyBar `json:"bars"`
}

type PositionView struct {
	Symbol       string `json:"symbol"`
	TotalQty     int64  `json:"total_qty"`
	AvailableQty int64  `json:"available_qty"`
	FrozenQty    int64  `json:"frozen_qty"`
	LockedQty    int64  `json:"locked_qty"`
	AvgCostCents int64  `json:"avg_cost_cents"`
}

type OpenOrderView struct {
	OrderID       string           `json:"order_id"`
	ClientOrderID string           `json:"client_order_id"`
	Symbol        string           `json:"symbol"`
	Side          domain.Side      `json:"side"`
	OrderType     domain.OrderType `json:"order_type"`
	TIF           domain.TIF       `json:"tif"`
	PriceCents    int64            `json:"price_cents"`
	Qty           int64            `json:"qty"`
	FilledQty     int64            `json:"filled_qty"`
	RemainingQty  int64            `json:"remaining_qty"`
	Status        string           `json:"status"`
}

// MarketView is everything an AI may see: public market data plus its own
// account state. It intentionally contains no other participants' data.
type MarketView struct {
	MarketID           string          `json:"market_id"`
	TradeDate          string          `json:"trade_date"`
	Phase              string          `json:"phase"`
	Status             string          `json:"status"`
	Symbols            []SymbolView    `json:"symbols"`
	CashAvailableCents int64           `json:"cash_available_cents"`
	CashFrozenCents    int64           `json:"cash_frozen_cents"`
	EquityCents        int64           `json:"equity_cents"`
	Positions          []PositionView  `json:"positions"`
	OpenOrders         []OpenOrderView `json:"open_orders"`
}

type ActionKind string

const (
	ActionPlace  ActionKind = "place"
	ActionCancel ActionKind = "cancel"
)

// Intent is a deterministic order intent emitted by Plan. The runner maps it
// to the standard submit / cancel path.
type Intent struct {
	Kind       ActionKind       `json:"kind"`
	Symbol     string           `json:"symbol,omitempty"`
	Side       domain.Side      `json:"side,omitempty"`
	OrderType  domain.OrderType `json:"order_type,omitempty"`
	TIF        domain.TIF       `json:"tif,omitempty"`
	PriceCents int64            `json:"price_cents,omitempty"`
	Qty        int64            `json:"qty,omitempty"`
	OrderID    string           `json:"order_id,omitempty"`
	Reason     string           `json:"reason,omitempty"`
}

// Seed derives the deterministic per-decision seed from
// (market_id, ai_id, trade_date, decision_seq) per SPEC §3.7 / §5.9.
func Seed(marketID, aiID, tradeDate string, decisionSeq int64) uint64 {
	h := sha256.Sum256([]byte(marketID + "|" + aiID + "|" + tradeDate + "|" + strconv.FormatInt(decisionSeq, 10)))
	return binary.BigEndian.Uint64(h[:8])
}

// BaseSeed is the deterministic per-AI base seed stored in ai_participants.seed.
func BaseSeed(marketID, aiID string) int64 {
	h := sha256.Sum256([]byte("base|" + marketID + "|" + aiID))
	v := binary.BigEndian.Uint64(h[:8])
	if v > math.MaxInt64 {
		v &= math.MaxInt64
	}
	return int64(v)
}
