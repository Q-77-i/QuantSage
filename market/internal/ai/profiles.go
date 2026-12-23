package ai

import (
	"fmt"

	"quantsage/market/internal/domain"
)

// BaselineVersion is the provisional parameter profile version. S2e replaces
// these numbers with the calibrated ai_constraints_v1 profile.
const ConstraintsVersion = "ai_constraints_v1"

// DefaultConfig returns the frozen ai_constraints_v1 profile calibrated in S2e
// (see docs/private/Pn-n/P6-Sm/P6-S2-AI校准.md and market/scripts/calibrate_ai.sh).
// AI population counts are never preset: only per-AI parameters live here.
func DefaultConfig(identity, style string) (Config, error) {
	if !ValidIdentity(identity) {
		return Config{}, fmt.Errorf("unknown AI identity %q", identity)
	}
	if !ValidStyle(style) {
		return Config{}, fmt.Errorf("unknown AI style %q", style)
	}
	cfg := Config{Version: ConstraintsVersion}
	switch Identity(identity) {
	case IdentityRetail:
		cfg.InitialCapitalCents = 5_000_000
		cfg.MaxOrderValueCents = 500_000
		cfg.MaxOrderQty = 500
		cfg.MaxPositionRatioBps = 100
		cfg.MaxParticipationBps = 200
		cfg.MaxCancelRateBps = 4000
		cfg.DecisionIntervalMS = 2000
	case IdentityInstitution:
		cfg.InitialCapitalCents = 150_000_000
		cfg.MaxOrderValueCents = 8_000_000
		cfg.MaxOrderQty = 3000
		cfg.MaxPositionRatioBps = 300
		cfg.MaxParticipationBps = 800
		cfg.MaxCancelRateBps = 4500
		cfg.DecisionIntervalMS = 1500
	case IdentityFund:
		cfg.InitialCapitalCents = 300_000_000
		cfg.MaxOrderValueCents = 15_000_000
		cfg.MaxOrderQty = 7000
		cfg.MaxPositionRatioBps = 400
		cfg.MaxParticipationBps = 600
		cfg.MaxCancelRateBps = 3500
		cfg.DecisionIntervalMS = 2000
	case IdentityCapitalPlayer:
		cfg.InitialCapitalCents = 200_000_000
		cfg.MaxOrderValueCents = 20_000_000
		cfg.MaxOrderQty = 10000
		cfg.MaxPositionRatioBps = 600
		cfg.MaxParticipationBps = 1000
		cfg.MaxCancelRateBps = 6000
		cfg.DecisionIntervalMS = 1000
	case IdentityMarketMaker:
		cfg.InitialCapitalCents = 300_000_000
		cfg.MaxOrderValueCents = 15_000_000
		cfg.MaxOrderQty = 8000
		cfg.MaxPositionRatioBps = 800
		cfg.MaxParticipationBps = 3000
		cfg.MaxCancelRateBps = 7000
		cfg.DecisionIntervalMS = 500
		styleSpreadBps := map[Style]int{
			StyleConservative: 65, StyleSteady: 50, StyleAggressive: 35,
			StyleTrend: 45, StyleContrarian: 50, StyleSpeculative: 30,
		}
		cfg.Maker = &MakerConfig{
			SpreadBps: styleSpreadBps[Style(style)], MaxSpreadBps: 180,
			QuoteQty: 1200, InventoryTargetRatioBps: 100,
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
