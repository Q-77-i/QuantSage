package marketpg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type SurveillanceThresholds struct {
	CancelRateWarn            float64
	CancelRateMinOrders       int
	SelfTradeWarn             int
	MaxOrderValueWarn         int64
	PositionLimitWarnBps      int
	ParticipationLimitWarnBps int
	OrderCountWarn            int
	PauseOnBreach             bool
}

func DefaultSurveillanceThresholds() SurveillanceThresholds {
	return SurveillanceThresholds{
		CancelRateWarn: 0.8, CancelRateMinOrders: 5, SelfTradeWarn: 1,
	}
}

type surveillanceRulesPayload struct {
	CancelRateWarnBps         *int   `json:"cancel_rate_warn_bps"`
	CancelRateMinOrders       *int   `json:"cancel_rate_min_orders"`
	SelfTradeWarn             *int   `json:"self_trade_warn"`
	MaxOrderValueWarnCents    *int64 `json:"max_order_value_warn_cents"`
	PositionLimitWarnBps      *int   `json:"position_limit_warn_bps"`
	ParticipationLimitWarnBps *int   `json:"participation_limit_warn_bps"`
	OrderCountWarn            *int   `json:"order_count_warn"`
	PauseOnBreach             *bool  `json:"pause_on_breach"`
}

func thresholdsFromRules(rulesRaw []byte) SurveillanceThresholds {
	th := DefaultSurveillanceThresholds()
	if len(rulesRaw) == 0 {
		return th
	}
	var payload struct {
		Surveillance *surveillanceRulesPayload `json:"surveillance"`
	}
	if err := json.Unmarshal(rulesRaw, &payload); err != nil || payload.Surveillance == nil {
		return th
	}
	p := payload.Surveillance
	if p.CancelRateWarnBps != nil {
		th.CancelRateWarn = float64(*p.CancelRateWarnBps) / 10000
	}
	if p.CancelRateMinOrders != nil {
		th.CancelRateMinOrders = *p.CancelRateMinOrders
	}
	if p.SelfTradeWarn != nil {
		th.SelfTradeWarn = *p.SelfTradeWarn
	}
	if p.MaxOrderValueWarnCents != nil {
		th.MaxOrderValueWarn = *p.MaxOrderValueWarnCents
	}
	if p.PositionLimitWarnBps != nil {
		th.PositionLimitWarnBps = *p.PositionLimitWarnBps
	}
	if p.ParticipationLimitWarnBps != nil {
		th.ParticipationLimitWarnBps = *p.ParticipationLimitWarnBps
	}
	if p.OrderCountWarn != nil {
		th.OrderCountWarn = *p.OrderCountWarn
	}
	if p.PauseOnBreach != nil {
		th.PauseOnBreach = *p.PauseOnBreach
	}
	return th
}

type SurveillanceRow struct {
	AccountID              string   `json:"account_id"`
	OrderCount             int      `json:"order_count"`
	CancelCount            int      `json:"cancel_count"`
	CancelRate             float64  `json:"cancel_rate"`
	TradeCount             int      `json:"trade_count"`
	Volume                 int64    `json:"volume"`
	MaxOrderValue          int64    `json:"max_order_value"`
	MaxPositionRatio       float64  `json:"max_position_ratio"`
	MaxSymbolPositionRatio float64  `json:"max_symbol_position_ratio"`
	MaxSymbolParticipation float64  `json:"max_symbol_participation"`
	SelfTradeAttempts      int      `json:"self_trade_attempt_count"`
	Alerts                 []string `json:"alerts"`
}

type SurveillanceReport struct {
	MarketID   string            `json:"market_id"`
	TradeDate  string            `json:"trade_date"`
	Rows       []SurveillanceRow `json:"rows"`
	AlertCount int               `json:"alert_count"`
}

type Surveillance struct {
	Pool *pgxpool.Pool
}

func NewSurveillance(pool *pgxpool.Pool) *Surveillance { return &Surveillance{Pool: pool} }

func numeric4(v float64) string {
	return strconv.FormatFloat(math.Round(v*10000)/10000, 'f', 4, 64)
}

// Run computes per-account behavior metrics for one trading day, upserts
// surveillance_daily, and appends surveillance_alerts for threshold breaches.
// When thresholds is nil the market's rules.surveillance configuration is used
// (with defaults for omitted fields); per-account RiskLimits / AI config can
// tighten cancel-rate / participation / position warning thresholds.
func (s *Surveillance) Run(ctx context.Context, marketID, tradeDate string, thresholds *SurveillanceThresholds) (SurveillanceReport, error) {
	if _, err := UUIDString(marketID); err != nil {
		return SurveillanceReport{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return SurveillanceReport{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var marketTradeDate string
	var rulesRaw []byte
	if err := tx.QueryRow(ctx, `SELECT trade_date::text, rules FROM market.markets WHERE id=$1`,
		uuidParam(marketID)).Scan(&marketTradeDate, &rulesRaw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SurveillanceReport{}, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return SurveillanceReport{}, err
	}
	if tradeDate == "" {
		tradeDate = marketTradeDate
	}
	baseTh := thresholdsFromRules(rulesRaw)
	if thresholds != nil {
		baseTh = *thresholds
	}
	type accountInfo struct {
		id, ownerType, riskTier, status string
		config                          []byte
	}
	rows, err := tx.Query(ctx, `
		SELECT a.id::text, a.owner_type, a.risk_tier, a.status, COALESCE(ap.config, '{}'::jsonb)
		FROM market.accounts a
		LEFT JOIN market.ai_participants ap ON ap.account_id=a.id
		WHERE a.market_id=$1 ORDER BY a.id`, uuidParam(marketID))
	if err != nil {
		return SurveillanceReport{}, err
	}
	var accounts []accountInfo
	for rows.Next() {
		var a accountInfo
		if err := rows.Scan(&a.id, &a.ownerType, &a.riskTier, &a.status, &a.config); err != nil {
			rows.Close()
			return SurveillanceReport{}, err
		}
		accounts = append(accounts, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return SurveillanceReport{}, err
	}
	report := SurveillanceReport{MarketID: marketID, TradeDate: tradeDate}
	for _, acct := range accounts {
		accountID := acct.id
		eff := baseTh
		limits := resolveRiskLimits(rulesRaw, acct.ownerType, acct.riskTier, acct.config)
		if limits.MaxCancelRateBps > 0 {
			rate := float64(limits.MaxCancelRateBps) / 10000
			if eff.CancelRateWarn <= 0 || rate < eff.CancelRateWarn {
				eff.CancelRateWarn = rate
			}
		}
		if limits.MaxParticipationBps > 0 && (eff.ParticipationLimitWarnBps == 0 || limits.MaxParticipationBps < eff.ParticipationLimitWarnBps) {
			eff.ParticipationLimitWarnBps = limits.MaxParticipationBps
		}
		if limits.MaxPositionRatioBps > 0 && (eff.PositionLimitWarnBps == 0 || limits.MaxPositionRatioBps < eff.PositionLimitWarnBps) {
			eff.PositionLimitWarnBps = limits.MaxPositionRatioBps
		}
		var row SurveillanceRow
		row.AccountID = accountID
		if err := tx.QueryRow(ctx, `
			SELECT COUNT(*),
			       COALESCE(MAX(COALESCE(price, 0) * qty), 0)::bigint
			FROM market.orders
			WHERE market_id=$1 AND account_id=$2 AND trade_date=$3`,
			uuidParam(marketID), uuidParam(accountID), pgDateParam(tradeDate)).Scan(&row.OrderCount, &row.MaxOrderValue); err != nil {
			return SurveillanceReport{}, err
		}
		if err := tx.QueryRow(ctx, `
			SELECT COUNT(*) FROM market.order_events oe
			JOIN market.orders o ON o.id = oe.order_id
			WHERE o.market_id=$1 AND o.account_id=$2 AND o.trade_date=$3
			  AND oe.event_type='CANCEL_REQUEST'`,
			uuidParam(marketID), uuidParam(accountID), pgDateParam(tradeDate)).Scan(&row.CancelCount); err != nil {
			return SurveillanceReport{}, err
		}
		if row.OrderCount > 0 {
			row.CancelRate = float64(row.CancelCount) / float64(row.OrderCount)
		}
		if err := tx.QueryRow(ctx, `
			SELECT COUNT(*), COALESCE(SUM(qty), 0)::bigint
			FROM market.trades
			WHERE market_id=$1 AND trade_date=$3
			  AND (buy_account_id=$2 OR sell_account_id=$2)`,
			uuidParam(marketID), uuidParam(accountID), pgDateParam(tradeDate)).Scan(&row.TradeCount, &row.Volume); err != nil {
			return SurveillanceReport{}, err
		}
		if err := tx.QueryRow(ctx, `
			SELECT COUNT(*) FROM market.order_events oe
			JOIN market.orders o ON o.id = oe.order_id
			WHERE o.market_id=$1 AND o.account_id=$2 AND o.trade_date=$3
			  AND oe.event_type='SELF_TRADE_CANCEL'`,
			uuidParam(marketID), uuidParam(accountID), pgDateParam(tradeDate)).Scan(&row.SelfTradeAttempts); err != nil {
			return SurveillanceReport{}, err
		}
		// Max symbol participation: account volume / market volume per symbol.
		partRows, err := tx.Query(ctx, `
			SELECT t.symbol,
			       COALESCE(SUM(CASE WHEN t.buy_account_id=$2 OR t.sell_account_id=$2 THEN t.qty ELSE 0 END), 0)::bigint,
			       COALESCE(SUM(t.qty), 0)::bigint
			FROM market.trades t
			WHERE t.market_id=$1 AND t.trade_date=$3
			GROUP BY t.symbol`,
			uuidParam(marketID), uuidParam(accountID), pgDateParam(tradeDate))
		if err != nil {
			return SurveillanceReport{}, err
		}
		for partRows.Next() {
			var symbol string
			var accountVol, totalVol int64
			if err := partRows.Scan(&symbol, &accountVol, &totalVol); err != nil {
				partRows.Close()
				return SurveillanceReport{}, err
			}
			if totalVol > 0 {
				ratio := float64(accountVol) / float64(totalVol)
				if ratio > row.MaxSymbolParticipation {
					row.MaxSymbolParticipation = ratio
				}
			}
		}
		partRows.Close()
		if err := partRows.Err(); err != nil {
			return SurveillanceReport{}, err
		}
		// Position ratios: max single-symbol market value / equity and
		// max single-symbol shares / float shares.
		var cashAvail, cashFrozen int64
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE(SUM(CASE WHEN b.bucket='available' THEN b.amount ELSE 0 END), 0)::bigint,
			       COALESCE(SUM(CASE WHEN b.bucket='frozen' THEN b.amount ELSE 0 END), 0)::bigint
			FROM market.ledger_accounts la
			JOIN market.balances b ON b.ledger_account_id = la.id
			WHERE la.market_id=$1 AND la.account_id=$2 AND la.asset_type='CNY'`,
			uuidParam(marketID), uuidParam(accountID)).Scan(&cashAvail, &cashFrozen); err != nil {
			return SurveillanceReport{}, err
		}
		posRows, err := tx.Query(ctx, `
			SELECT COALESCE(p.total_qty * COALESCE(sd.close, ms.last_price, sd.prev_close, ms.prev_close, 0), 0)::bigint,
			       p.total_qty, COALESCE(ms.float_shares, 0)::bigint
			FROM market.positions p
			LEFT JOIN market.symbol_days sd
			  ON sd.market_id=p.market_id AND sd.symbol=p.symbol AND sd.trade_date=$3
			LEFT JOIN market.market_symbols ms
			  ON ms.market_id=p.market_id AND ms.symbol=p.symbol
			WHERE p.market_id=$1 AND p.account_id=$2`,
			uuidParam(marketID), uuidParam(accountID), pgDateParam(tradeDate))
		if err != nil {
			return SurveillanceReport{}, err
		}
		var totalMV, maxMV int64
		for posRows.Next() {
			var mv, qty, floatShares int64
			if err := posRows.Scan(&mv, &qty, &floatShares); err != nil {
				posRows.Close()
				return SurveillanceReport{}, err
			}
			totalMV += mv
			if mv > maxMV {
				maxMV = mv
			}
			if floatShares > 0 && qty > 0 {
				ratio := float64(qty) / float64(floatShares)
				if ratio > row.MaxSymbolPositionRatio {
					row.MaxSymbolPositionRatio = ratio
				}
			}
		}
		posRows.Close()
		if err := posRows.Err(); err != nil {
			return SurveillanceReport{}, err
		}
		equity := cashAvail + cashFrozen + totalMV
		if equity > 0 {
			row.MaxPositionRatio = float64(maxMV) / float64(equity)
		}
		if row.OrderCount >= eff.CancelRateMinOrders && eff.CancelRateWarn > 0 && row.CancelRate >= eff.CancelRateWarn {
			row.Alerts = append(row.Alerts, "CANCEL_RATE")
		}
		if eff.SelfTradeWarn > 0 && row.SelfTradeAttempts >= eff.SelfTradeWarn {
			row.Alerts = append(row.Alerts, "SELF_TRADE_ATTEMPT")
		}
		if eff.MaxOrderValueWarn > 0 && row.MaxOrderValue >= eff.MaxOrderValueWarn {
			row.Alerts = append(row.Alerts, "MAX_ORDER_VALUE")
		}
		if eff.PositionLimitWarnBps > 0 && row.MaxSymbolPositionRatio > float64(eff.PositionLimitWarnBps)/10000 {
			row.Alerts = append(row.Alerts, "POSITION_LIMIT")
		}
		if eff.ParticipationLimitWarnBps > 0 && row.MaxSymbolParticipation > float64(eff.ParticipationLimitWarnBps)/10000 {
			row.Alerts = append(row.Alerts, "PARTICIPATION_LIMIT")
		}
		if eff.OrderCountWarn > 0 && row.OrderCount >= eff.OrderCountWarn {
			row.Alerts = append(row.Alerts, "ORDER_RATE")
		}
		actionTaken := "warn"
		if eff.PauseOnBreach && len(row.Alerts) > 0 && acct.status != "retired" {
			if _, _, err := pauseAccountTx(ctx, tx, marketID, accountID, 0, "", "surveillance", true); err != nil {
				if !errors.Is(err, ErrMarketState) {
					return SurveillanceReport{}, err
				}
			} else {
				actionTaken = "pause"
			}
		}
		alertsJSON := make([]map[string]any, 0, len(row.Alerts))
		existingAlerts := make(map[string]bool)
		var existingRaw []byte
		err = tx.QueryRow(ctx, `
			SELECT alerts FROM market.surveillance_daily
			WHERE account_id=$1 AND market_id=$2 AND trade_date=$3`,
			uuidParam(accountID), uuidParam(marketID), pgDateParam(tradeDate)).Scan(&existingRaw)
		if err == nil && len(existingRaw) > 0 {
			var prior []struct {
				AlertType string `json:"alert_type"`
			}
			if json.Unmarshal(existingRaw, &prior) == nil {
				for _, item := range prior {
					existingAlerts[item.AlertType] = true
				}
			}
		} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return SurveillanceReport{}, err
		}
		for _, alert := range row.Alerts {
			alertsJSON = append(alertsJSON, map[string]any{"alert_type": alert, "severity": "warning"})
			if existingAlerts[alert] {
				continue
			}
			detail := map[string]any{
				"order_count": row.OrderCount, "cancel_count": row.CancelCount,
				"cancel_rate": numeric4(row.CancelRate), "self_trade_attempt_count": row.SelfTradeAttempts,
				"max_order_value": row.MaxOrderValue, "max_position_ratio": numeric4(row.MaxPositionRatio),
				"max_symbol_position_ratio": numeric4(row.MaxSymbolPositionRatio),
				"max_symbol_participation":  numeric4(row.MaxSymbolParticipation),
				"cancel_rate_warn":          numeric4(eff.CancelRateWarn),
				"position_limit_warn_bps":   eff.PositionLimitWarnBps,
				"participation_limit_bps":   eff.ParticipationLimitWarnBps,
				"order_count_warn":          eff.OrderCountWarn,
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO market.surveillance_alerts (market_id, account_id, symbol, alert_type, severity, detail, action_taken)
				VALUES ($1, $2, NULL, $3, 'warning', $4, $5)`,
				uuidParam(marketID), uuidParam(accountID), alert, mustJSON(detail), actionTaken); err != nil {
				return SurveillanceReport{}, err
			}
			report.AlertCount++
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO market.surveillance_daily (account_id, market_id, trade_date, order_count, cancel_count,
				cancel_rate, trade_count, volume, max_order_value, max_position_ratio,
				max_symbol_position_ratio, max_symbol_participation, self_trade_attempt_count, alerts)
			VALUES ($1, $2, $3, $4, $5, $6::text::numeric, $7, $8, $9, $10::text::numeric, $11::text::numeric, $12::text::numeric, $13, $14)
			ON CONFLICT (account_id, market_id, trade_date) DO UPDATE
			SET order_count=EXCLUDED.order_count, cancel_count=EXCLUDED.cancel_count,
			    cancel_rate=EXCLUDED.cancel_rate, trade_count=EXCLUDED.trade_count,
			    volume=EXCLUDED.volume, max_order_value=EXCLUDED.max_order_value,
			    max_position_ratio=EXCLUDED.max_position_ratio,
			    max_symbol_position_ratio=EXCLUDED.max_symbol_position_ratio,
			    max_symbol_participation=EXCLUDED.max_symbol_participation,
			    self_trade_attempt_count=EXCLUDED.self_trade_attempt_count,
			    alerts=EXCLUDED.alerts`,
			uuidParam(accountID), uuidParam(marketID), pgDateParam(tradeDate), row.OrderCount,
			row.CancelCount, numeric4(row.CancelRate), row.TradeCount, row.Volume, row.MaxOrderValue,
			numeric4(row.MaxPositionRatio), numeric4(row.MaxSymbolPositionRatio),
			numeric4(row.MaxSymbolParticipation), row.SelfTradeAttempts,
			mustJSON(alertsJSON)); err != nil {
			return SurveillanceReport{}, err
		}
		report.Rows = append(report.Rows, row)
	}
	if err := tx.Commit(ctx); err != nil {
		return SurveillanceReport{}, err
	}
	return report, nil
}

// RunForMarket is a convenience for periodic role invocation (market rules
// thresholds, current trade date).
func (s *Surveillance) RunForMarket(ctx context.Context, marketID string) (SurveillanceReport, error) {
	return s.Run(ctx, marketID, "", nil)
}

// MarketsForSurveillance lists non-closed markets eligible for periodic checks.
func MarketsForSurveillance(ctx context.Context, pool *pgxpool.Pool) ([]string, error) {
	rows, err := pool.Query(ctx, `
		SELECT id::text FROM market.markets
		WHERE status IN ('preopen','trading')
		ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
