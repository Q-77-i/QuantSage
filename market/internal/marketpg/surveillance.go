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
	CancelRateWarn      float64
	CancelRateMinOrders int
	SelfTradeWarn       int
	MaxOrderValueWarn   int64
}

func DefaultSurveillanceThresholds() SurveillanceThresholds {
	return SurveillanceThresholds{
		CancelRateWarn: 0.8, CancelRateMinOrders: 5, SelfTradeWarn: 1,
	}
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

// Run computes basic per-account behavior metrics for one trading day, upserts
// surveillance_daily, and appends surveillance_alerts for threshold breaches.
func (s *Surveillance) Run(ctx context.Context, marketID, tradeDate string, thresholds *SurveillanceThresholds) (SurveillanceReport, error) {
	if _, err := UUIDString(marketID); err != nil {
		return SurveillanceReport{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	th := DefaultSurveillanceThresholds()
	if thresholds != nil {
		th = *thresholds
	}
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return SurveillanceReport{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var marketTradeDate string
	if err := tx.QueryRow(ctx, `SELECT trade_date::text FROM market.markets WHERE id=$1`,
		uuidParam(marketID)).Scan(&marketTradeDate); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SurveillanceReport{}, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return SurveillanceReport{}, err
	}
	if tradeDate == "" {
		tradeDate = marketTradeDate
	}
	rows, err := tx.Query(ctx, `
		SELECT id::text FROM market.accounts WHERE market_id=$1 ORDER BY id`, uuidParam(marketID))
	if err != nil {
		return SurveillanceReport{}, err
	}
	var accounts []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return SurveillanceReport{}, err
		}
		accounts = append(accounts, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return SurveillanceReport{}, err
	}
	report := SurveillanceReport{MarketID: marketID, TradeDate: tradeDate}
	for _, accountID := range accounts {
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
		// Position ratio: max single-symbol market value / equity.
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
			SELECT COALESCE(p.total_qty * COALESCE(sd.close, ms.last_price, sd.prev_close, 0), 0)::bigint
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
			var mv int64
			if err := posRows.Scan(&mv); err != nil {
				posRows.Close()
				return SurveillanceReport{}, err
			}
			totalMV += mv
			if mv > maxMV {
				maxMV = mv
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
		if row.OrderCount >= th.CancelRateMinOrders && row.CancelRate >= th.CancelRateWarn {
			row.Alerts = append(row.Alerts, "CANCEL_RATE")
		}
		if th.SelfTradeWarn > 0 && row.SelfTradeAttempts >= th.SelfTradeWarn {
			row.Alerts = append(row.Alerts, "SELF_TRADE_ATTEMPT")
		}
		if th.MaxOrderValueWarn > 0 && row.MaxOrderValue >= th.MaxOrderValueWarn {
			row.Alerts = append(row.Alerts, "MAX_ORDER_VALUE")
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
				"max_order_value": row.MaxOrderValue,
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO market.surveillance_alerts (market_id, account_id, symbol, alert_type, severity, detail, action_taken)
				VALUES ($1, $2, NULL, $3, 'warning', $4, 'warn')`,
				uuidParam(marketID), uuidParam(accountID), alert, mustJSON(detail)); err != nil {
				return SurveillanceReport{}, err
			}
			report.AlertCount++
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO market.surveillance_daily (account_id, market_id, trade_date, order_count, cancel_count,
				cancel_rate, trade_count, volume, max_order_value, max_position_ratio,
				max_symbol_participation, self_trade_attempt_count, alerts)
			VALUES ($1, $2, $3, $4, $5, $6::text::numeric, $7, $8, $9, $10::text::numeric, $11::text::numeric, $12, $13)
			ON CONFLICT (account_id, market_id, trade_date) DO UPDATE
			SET order_count=EXCLUDED.order_count, cancel_count=EXCLUDED.cancel_count,
			    cancel_rate=EXCLUDED.cancel_rate, trade_count=EXCLUDED.trade_count,
			    volume=EXCLUDED.volume, max_order_value=EXCLUDED.max_order_value,
			    max_position_ratio=EXCLUDED.max_position_ratio,
			    max_symbol_participation=EXCLUDED.max_symbol_participation,
			    self_trade_attempt_count=EXCLUDED.self_trade_attempt_count,
			    alerts=EXCLUDED.alerts`,
			uuidParam(accountID), uuidParam(marketID), pgDateParam(tradeDate), row.OrderCount,
			row.CancelCount, numeric4(row.CancelRate), row.TradeCount, row.Volume, row.MaxOrderValue,
			numeric4(row.MaxPositionRatio), numeric4(row.MaxSymbolParticipation), row.SelfTradeAttempts,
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
