package marketpg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"quantsage/market/internal/ai"
	"quantsage/market/internal/domain"
)

// RiskLimits is the pre-trade hard-limit configuration for one participant.
// A zero value means the corresponding limit is not enabled.
type RiskLimits struct {
	MaxOrderValueCents  int64 `json:"max_order_value_cents,omitempty"`
	MaxOrderQty         int64 `json:"max_order_qty,omitempty"`
	MaxPositionRatioBps int   `json:"max_position_ratio_bps,omitempty"`
	MaxParticipationBps int   `json:"max_participation_bps,omitempty"`
	MaxCancelRateBps    int   `json:"max_cancel_rate_bps,omitempty"`
}

type riskLimitsRules struct {
	Default    *RiskLimits           `json:"default,omitempty"`
	ByRiskTier map[string]RiskLimits `json:"by_risk_tier,omitempty"`
}

func mergeRiskLimits(base RiskLimits, override RiskLimits) RiskLimits {
	if override.MaxOrderValueCents > 0 {
		base.MaxOrderValueCents = override.MaxOrderValueCents
	}
	if override.MaxOrderQty > 0 {
		base.MaxOrderQty = override.MaxOrderQty
	}
	if override.MaxPositionRatioBps > 0 {
		base.MaxPositionRatioBps = override.MaxPositionRatioBps
	}
	if override.MaxParticipationBps > 0 {
		base.MaxParticipationBps = override.MaxParticipationBps
	}
	if override.MaxCancelRateBps > 0 {
		base.MaxCancelRateBps = override.MaxCancelRateBps
	}
	return base
}

// tightenRiskLimits applies override fields only when stricter than base.
func tightenRiskLimits(base RiskLimits, override RiskLimits) RiskLimits {
	pick := func(b, o int64) int64 {
		if o <= 0 {
			return b
		}
		if b == 0 || o < b {
			return o
		}
		return b
	}
	base.MaxOrderValueCents = pick(base.MaxOrderValueCents, override.MaxOrderValueCents)
	base.MaxOrderQty = pick(base.MaxOrderQty, override.MaxOrderQty)
	base.MaxPositionRatioBps = int(pick(int64(base.MaxPositionRatioBps), int64(override.MaxPositionRatioBps)))
	base.MaxParticipationBps = int(pick(int64(base.MaxParticipationBps), int64(override.MaxParticipationBps)))
	base.MaxCancelRateBps = int(pick(int64(base.MaxCancelRateBps), int64(override.MaxCancelRateBps)))
	return base
}

func parseRiskLimitsRules(rulesRaw []byte) riskLimitsRules {
	if len(rulesRaw) == 0 {
		return riskLimitsRules{}
	}
	var payload struct {
		RiskLimits *riskLimitsRules `json:"risk_limits"`
	}
	if err := json.Unmarshal(rulesRaw, &payload); err != nil || payload.RiskLimits == nil {
		return riskLimitsRules{}
	}
	return *payload.RiskLimits
}

func (r riskLimitsRules) effectiveFor(riskTier string) RiskLimits {
	base := RiskLimits{}
	if r.Default != nil {
		base = mergeRiskLimits(base, *r.Default)
	}
	if tier, ok := r.ByRiskTier[riskTier]; ok {
		base = mergeRiskLimits(base, tier)
	}
	return base
}

// resolveRiskLimits computes the effective pre-trade limits for an account:
// market rules default -> by_risk_tier override -> AI config (stricter only).
func resolveRiskLimits(rulesRaw []byte, ownerType, riskTier string, aiConfigRaw []byte) RiskLimits {
	limits := parseRiskLimitsRules(rulesRaw).effectiveFor(riskTier)
	if ownerType == "ai" && len(aiConfigRaw) > 0 {
		var cfg ai.Config
		if err := json.Unmarshal(aiConfigRaw, &cfg); err == nil {
			limits = tightenRiskLimits(limits, RiskLimits{
				MaxOrderValueCents:  cfg.MaxOrderValueCents,
				MaxOrderQty:         cfg.MaxOrderQty,
				MaxPositionRatioBps: cfg.MaxPositionRatioBps,
				MaxParticipationBps: cfg.MaxParticipationBps,
				MaxCancelRateBps:    cfg.MaxCancelRateBps,
			})
		}
	}
	return limits
}

type riskLimitViolation struct {
	Rule   string
	Reason string
	Detail map[string]any
}

// insertRiskRejectAlertTx appends the surveillance record for an intake
// hard-limit rejection (action_taken='reject').
func insertRiskRejectAlertTx(ctx context.Context, tx pgx.Tx, marketID, accountID, symbol, orderID string, v *riskLimitViolation) error {
	detail := map[string]any{}
	for k, val := range v.Detail {
		detail[k] = val
	}
	detail["order_id"] = orderID
	_, err := tx.Exec(ctx, `
		INSERT INTO market.surveillance_alerts (market_id, account_id, symbol, alert_type, severity, detail, action_taken)
		VALUES ($1, $2, $3, 'RISK_LIMIT_REJECT', 'warning', $4, 'reject')`,
		uuidParam(marketID), uuidParam(accountID), symbol, mustJSON(detail))
	return err
}

// checkRiskLimitsTx evaluates the pre-trade hard limits for a structurally
// valid order. It only performs read-only queries; callers reject before any
// ledger / reservation mutation.
func checkRiskLimitsTx(ctx context.Context, tx pgx.Tx, req SubmitOrderRequest, tradeDate string, reservePrice, floatShares int64, limits RiskLimits) (*riskLimitViolation, error) {
	if limits.MaxOrderValueCents > 0 {
		value, ok := safeMul(reservePrice, req.Qty)
		if !ok || value > limits.MaxOrderValueCents {
			return &riskLimitViolation{
				Rule:   "max_order_value",
				Reason: fmt.Sprintf("order value %d exceeds risk limit %d", value, limits.MaxOrderValueCents),
				Detail: map[string]any{
					"rule": "max_order_value", "value_cents": value, "limit_cents": limits.MaxOrderValueCents,
					"price_cents": reservePrice, "qty": req.Qty,
				},
			}, nil
		}
	}
	if limits.MaxOrderQty > 0 && req.Qty > limits.MaxOrderQty {
		return &riskLimitViolation{
			Rule:   "max_order_qty",
			Reason: fmt.Sprintf("order qty %d exceeds risk limit %d", req.Qty, limits.MaxOrderQty),
			Detail: map[string]any{
				"rule": "max_order_qty", "qty": req.Qty, "limit_qty": limits.MaxOrderQty,
			},
		}, nil
	}
	if limits.MaxPositionRatioBps > 0 && req.Side == domain.SideBuy && floatShares > 0 {
		var current int64
		err := tx.QueryRow(ctx, `
			SELECT COALESCE(total_qty, 0)::bigint FROM market.positions
			WHERE account_id=$1 AND symbol=$2`, uuidParam(req.AccountID), req.Symbol).Scan(&current)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		after := current + req.Qty
		if after*10000 > floatShares*int64(limits.MaxPositionRatioBps) {
			return &riskLimitViolation{
				Rule:   "max_position_ratio",
				Reason: fmt.Sprintf("position after order %d shares exceeds %.2f%% of float", after, float64(limits.MaxPositionRatioBps)/100),
				Detail: map[string]any{
					"rule": "max_position_ratio", "position_qty": current, "order_qty": req.Qty,
					"position_after": after, "float_shares": floatShares, "limit_bps": limits.MaxPositionRatioBps,
				},
			}, nil
		}
	}
	if limits.MaxParticipationBps > 0 {
		var marketVol, accountVol int64
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE(SUM(qty), 0)::bigint,
			       COALESCE(SUM(CASE WHEN buy_account_id=$2 OR sell_account_id=$2 THEN qty ELSE 0 END), 0)::bigint
			FROM market.trades
			WHERE market_id=$1 AND symbol=$3 AND trade_date=$4`,
			uuidParam(req.MarketID), uuidParam(req.AccountID), req.Symbol, pgDateParam(tradeDate)).Scan(&marketVol, &accountVol); err != nil {
			return nil, err
		}
		if marketVol > 0 && accountVol*10000 > marketVol*int64(limits.MaxParticipationBps) {
			return &riskLimitViolation{
				Rule:   "max_participation",
				Reason: fmt.Sprintf("day participation %d/%d exceeds risk limit %d bps", accountVol, marketVol, limits.MaxParticipationBps),
				Detail: map[string]any{
					"rule": "max_participation", "account_volume": accountVol, "symbol_volume": marketVol,
					"participation_bps": float64(accountVol) * 10000 / float64(marketVol),
					"limit_bps":         limits.MaxParticipationBps,
				},
			}, nil
		}
	}
	return nil, nil
}
