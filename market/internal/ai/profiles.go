package ai

import (
	"fmt"

	"quantsage/market/internal/domain"
)

// BaselineVersion is the provisional parameter profile version. S2e replaces
// these numbers with the calibrated ai_constraints_v1 profile.
const BaselineVersion = "s2b-baseline"

// DefaultConfig returns the provisional baseline config for an identity/style.
// AI population counts are never preset: only per-AI parameters live here.
func DefaultConfig(identity, style string) (Config, error) {
	if !ValidIdentity(identity) {
		return Config{}, fmt.Errorf("unknown AI identity %q", identity)
	}
	if !ValidStyle(style) {
		return Config{}, fmt.Errorf("unknown AI style %q", style)
	}
	cfg := Config{Version: BaselineVersion}
	switch Identity(identity) {
	case IdentityRetail:
		cfg.InitialCapitalCents = 10_000_000
		cfg.MaxOrderValueCents = 1_000_000
		cfg.MaxOrderQty = 1000
		cfg.MaxPositionRatioBps = 50
		cfg.MaxParticipationBps = 200
		cfg.MaxCancelRateBps = 6000
		cfg.DecisionIntervalMS = 1000
	case IdentityInstitution:
		cfg.InitialCapitalCents = 200_000_000
		cfg.MaxOrderValueCents = 10_000_000
		cfg.MaxOrderQty = 5000
		cfg.MaxPositionRatioBps = 300
		cfg.MaxParticipationBps = 1000
		cfg.MaxCancelRateBps = 5000
		cfg.DecisionIntervalMS = 1000
	case IdentityFund:
		cfg.InitialCapitalCents = 1_000_000_000
		cfg.MaxOrderValueCents = 20_000_000
		cfg.MaxOrderQty = 10000
		cfg.MaxPositionRatioBps = 500
		cfg.MaxParticipationBps = 700
		cfg.MaxCancelRateBps = 4000
		cfg.DecisionIntervalMS = 2000
	case IdentityCapitalPlayer:
		cfg.InitialCapitalCents = 300_000_000
		cfg.MaxOrderValueCents = 30_000_000
		cfg.MaxOrderQty = 20000
		cfg.MaxPositionRatioBps = 1000
		cfg.MaxParticipationBps = 1500
		cfg.MaxCancelRateBps = 7000
		cfg.DecisionIntervalMS = 500
	case IdentityMarketMaker:
		cfg.InitialCapitalCents = 500_000_000
		cfg.MaxOrderValueCents = 20_000_000
		cfg.MaxOrderQty = 10000
		cfg.MaxPositionRatioBps = 1000
		cfg.MaxParticipationBps = 1500
		cfg.MaxCancelRateBps = 8000
		cfg.DecisionIntervalMS = 500
		styleSpreadBps := map[Style]int{
			StyleConservative: 75, StyleSteady: 60, StyleAggressive: 40,
			StyleTrend: 50, StyleContrarian: 60, StyleSpeculative: 35,
		}
		cfg.Maker = &MakerConfig{
			SpreadBps: styleSpreadBps[Style(style)], MaxSpreadBps: 200,
			QuoteQty: 1000, InventoryTargetRatioBps: 100,
			InventoryMaxRatioBps: 500, InventorySkewBps: 50,
		}
	}
	return cfg, nil
}

// InitialInventoryShares resolves the initial maker inventory for a symbol:
// explicit initial_inventory override first, otherwise target ratio * float
// shares rounded down to whole lots.
func InitialInventoryShares(cfg Config, symbol string, floatShares int64) int64 {
	if qty := cfg.InitialInventory[symbol]; qty > 0 {
		return qty
	}
	if cfg.Maker == nil || floatShares <= 0 || cfg.Maker.InventoryTargetRatioBps <= 0 {
		return 0
	}
	qty := floatShares * int64(cfg.Maker.InventoryTargetRatioBps) / 10000
	qty = qty / domain.LotSize * domain.LotSize
	return qty
}
