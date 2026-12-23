package marketpg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"quantsage/market/internal/ai"
	"quantsage/market/internal/domain"
)

// AIPublicView builds the information-isolated view an AI participant may see:
// public market data plus its own cash / positions / open orders. It never
// reads other accounts, other participants' orders, other AI configs / seeds,
// or future trading days.
func (s *Service) AIPublicView(ctx context.Context, marketID, aiAccountID string) (ai.MarketView, error) {
	if _, err := UUIDString(marketID); err != nil {
		return ai.MarketView{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if _, err := UUIDString(aiAccountID); err != nil {
		return ai.MarketView{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return ai.MarketView{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var view ai.MarketView
	view.MarketID = marketID
	if err := tx.QueryRow(ctx, `
		SELECT status, phase, trade_date::text FROM market.markets WHERE id=$1`,
		uuidParam(marketID)).Scan(&view.Status, &view.Phase, &view.TradeDate); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ai.MarketView{}, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return ai.MarketView{}, err
	}
	var ownerType string
	if err := tx.QueryRow(ctx, `
		SELECT owner_type FROM market.accounts WHERE id=$1 AND market_id=$2`,
		uuidParam(aiAccountID), uuidParam(marketID)).Scan(&ownerType); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ai.MarketView{}, fmt.Errorf("%w: account %s", ErrNotFound, aiAccountID)
		}
		return ai.MarketView{}, err
	}
	if ownerType != "ai" {
		return ai.MarketView{}, fmt.Errorf("%w: account %s is not an AI participant", ErrInvalidRequest, aiAccountID)
	}

	// Public symbol view for the current trade date only.
	symRows, err := tx.Query(ctx, `
		SELECT ms.symbol, ms.status, ms.is_st,
		       COALESCE(ms.float_shares, 0)::bigint, COALESCE(ms.issued_shares, 0)::bigint,
		       COALESCE(ms.prev_close, 0)::bigint, COALESCE(ms.last_price, 0)::bigint,
		       COALESCE(sd.limit_up, 0)::bigint, COALESCE(sd.limit_down, 0)::bigint,
		       COALESCE(sd.open, 0)::bigint, COALESCE(sd.high, 0)::bigint,
		       COALESCE(sd.low, 0)::bigint, COALESCE(sd.close, 0)::bigint,
		       COALESCE(sd.volume, 0)::bigint, COALESCE(sd.amount, 0)::bigint,
		       COALESCE(sd.trade_count, 0)::bigint
		FROM market.market_symbols ms
		LEFT JOIN market.symbol_days sd
		  ON sd.market_id=ms.market_id AND sd.symbol=ms.symbol AND sd.trade_date=$2
		WHERE ms.market_id=$1 ORDER BY ms.symbol`, uuidParam(marketID), pgDateParam(view.TradeDate))
	if err != nil {
		return ai.MarketView{}, err
	}
	symbolIndex := map[string]int{}
	for symRows.Next() {
		var sv ai.SymbolView
		if err := symRows.Scan(&sv.Symbol, &sv.Status, &sv.IsST, &sv.FloatShares, &sv.IssuedShares,
			&sv.PrevCloseCents, &sv.LastPriceCents, &sv.LimitUpCents, &sv.LimitDownCents,
			&sv.OpenCents, &sv.HighCents, &sv.LowCents, &sv.CloseCents,
			&sv.Volume, &sv.AmountCents, &sv.TradeCount); err != nil {
			symRows.Close()
			return ai.MarketView{}, err
		}
		symbolIndex[sv.Symbol] = len(view.Symbols)
		view.Symbols = append(view.Symbols, sv)
	}
	symRows.Close()
	if err := symRows.Err(); err != nil {
		return ai.MarketView{}, err
	}
	// Aggregate public order book best levels (no account / order identity).
	bookRows, err := tx.Query(ctx, `
		SELECT symbol, side, price, SUM(remaining_qty)::bigint
		FROM market.orders
		WHERE market_id=$1 AND trade_date=$2
		  AND status IN ('OPEN','PARTIALLY_FILLED','PENDING_CANCEL')
		  AND price IS NOT NULL AND remaining_qty > 0
		GROUP BY symbol, side, price`, uuidParam(marketID), pgDateParam(view.TradeDate))
	if err != nil {
		return ai.MarketView{}, err
	}
	for bookRows.Next() {
		var symbol, side string
		var price, qty int64
		if err := bookRows.Scan(&symbol, &side, &price, &qty); err != nil {
			bookRows.Close()
			return ai.MarketView{}, err
		}
		idx, ok := symbolIndex[symbol]
		if !ok {
			continue
		}
		sym := &view.Symbols[idx]
		if side == "buy" {
			if price > sym.BestBidCents {
				sym.BestBidCents, sym.BestBidQty = price, qty
			}
		} else if side == "sell" {
			if sym.BestAskCents == 0 || price < sym.BestAskCents {
				sym.BestAskCents, sym.BestAskQty = price, qty
			}
		}
	}
	bookRows.Close()
	if err := bookRows.Err(); err != nil {
		return ai.MarketView{}, err
	}
	// Public daily bars through the current trade date only.
	barRows, err := tx.Query(ctx, `
		SELECT symbol, trade_date::text, COALESCE(open, 0)::bigint, COALESCE(high, 0)::bigint,
		       COALESCE(low, 0)::bigint, COALESCE(close, 0)::bigint, volume, amount
		FROM market.symbol_days
		WHERE market_id=$1 AND trade_date <= $2 AND open IS NOT NULL
		ORDER BY symbol, trade_date`, uuidParam(marketID), pgDateParam(view.TradeDate))
	if err != nil {
		return ai.MarketView{}, err
	}
	for barRows.Next() {
		var symbol string
		var b ai.DailyBar
		if err := barRows.Scan(&symbol, &b.TradeDate, &b.OpenCents, &b.HighCents, &b.LowCents,
			&b.CloseCents, &b.Volume, &b.AmountCents); err != nil {
			barRows.Close()
			return ai.MarketView{}, err
		}
		if idx, ok := symbolIndex[symbol]; ok {
			view.Symbols[idx].Bars = append(view.Symbols[idx].Bars, b)
		}
	}
	barRows.Close()
	if err := barRows.Err(); err != nil {
		return ai.MarketView{}, err
	}
	// Own cash.
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(SUM(CASE WHEN b.bucket='available' THEN b.amount ELSE 0 END), 0)::bigint,
		       COALESCE(SUM(CASE WHEN b.bucket='frozen' THEN b.amount ELSE 0 END), 0)::bigint
		FROM market.ledger_accounts la
		JOIN market.balances b ON b.ledger_account_id=la.id
		WHERE la.market_id=$1 AND la.account_id=$2 AND la.asset_type='CNY'`,
		uuidParam(marketID), uuidParam(aiAccountID)).Scan(&view.CashAvailableCents, &view.CashFrozenCents); err != nil {
		return ai.MarketView{}, err
	}
	posRows, err := tx.Query(ctx, `
		SELECT symbol, total_qty, available_qty, frozen_qty, locked_qty, COALESCE(avg_cost, 0)::bigint
		FROM market.positions
		WHERE market_id=$1 AND account_id=$2 AND total_qty > 0
		ORDER BY symbol`, uuidParam(marketID), uuidParam(aiAccountID))
	if err != nil {
		return ai.MarketView{}, err
	}
	for posRows.Next() {
		var p ai.PositionView
		if err := posRows.Scan(&p.Symbol, &p.TotalQty, &p.AvailableQty, &p.FrozenQty, &p.LockedQty, &p.AvgCostCents); err != nil {
			posRows.Close()
			return ai.MarketView{}, err
		}
		view.Positions = append(view.Positions, p)
	}
	posRows.Close()
	if err := posRows.Err(); err != nil {
		return ai.MarketView{}, err
	}
	// Own non-terminal orders for the current trade date only.
	ordRows, err := tx.Query(ctx, `
		SELECT id::text, client_order_id, symbol, side, order_type, tif,
		       COALESCE(price, 0)::bigint, qty, filled_qty, remaining_qty, status
		FROM market.orders
		WHERE market_id=$1 AND account_id=$2 AND trade_date=$3
		  AND status IN ('QUEUED','OPEN','PARTIALLY_FILLED','PENDING_CANCEL')
		ORDER BY created_at, id`, uuidParam(marketID), uuidParam(aiAccountID), pgDateParam(view.TradeDate))
	if err != nil {
		return ai.MarketView{}, err
	}
	for ordRows.Next() {
		var o ai.OpenOrderView
		var side, orderType, tif string
		if err := ordRows.Scan(&o.OrderID, &o.ClientOrderID, &o.Symbol, &side, &orderType, &tif,
			&o.PriceCents, &o.Qty, &o.FilledQty, &o.RemainingQty, &o.Status); err != nil {
			ordRows.Close()
			return ai.MarketView{}, err
		}
		o.Side, o.OrderType, o.TIF = domain.Side(side), domain.OrderType(orderType), domain.TIF(tif)
		view.OpenOrders = append(view.OpenOrders, o)
	}
	ordRows.Close()
	if err := ordRows.Err(); err != nil {
		return ai.MarketView{}, err
	}
	// Equity = cash + market value at current public mark.
	equity := view.CashAvailableCents + view.CashFrozenCents
	for _, p := range view.Positions {
		mark := int64(0)
		if idx, ok := symbolIndex[p.Symbol]; ok {
			sym := view.Symbols[idx]
			switch {
			case sym.CloseCents > 0:
				mark = sym.CloseCents
			case sym.LastPriceCents > 0:
				mark = sym.LastPriceCents
			default:
				mark = sym.PrevCloseCents
			}
		}
		equity += p.TotalQty * mark
	}
	view.EquityCents = equity
	return view, nil
}

// AIRunResult summarizes one AIRunner.RunMarket cycle.
type AIRunResult struct {
	MarketID  string `json:"market_id"`
	TradeDate string `json:"trade_date,omitempty"`
	Phase     string `json:"phase,omitempty"`
	Skipped   bool   `json:"skipped,omitempty"`
	AIs       int    `json:"ais"`
	Decisions int    `json:"decisions"`
	Placed    int    `json:"placed"`
	Rejected  int    `json:"rejected"`
	Cancelled int    `json:"cancelled"`
	Errors    int    `json:"errors,omitempty"`
	LastError string `json:"last_error,omitempty"`
}

// AIRunner runs deterministic AI rule cycles against the standard order path.
type AIRunner struct {
	Pool *pgxpool.Pool
	Svc  *Service
}

func NewAIRunner(pool *pgxpool.Pool) *AIRunner {
	return &AIRunner{Pool: pool, Svc: NewService(pool)}
}

func shortAIID(aiID string) string {
	s := strings.ReplaceAll(aiID, "-", "")
	if len(s) > 8 {
		return s[:8]
	}
	return s
}

// RunMarket executes at most one decision cycle for every active AI in a
// market currently in continuous trading. Other statuses / phases are skipped
// without consuming a decision sequence.
func (r *AIRunner) RunMarket(ctx context.Context, marketID string) (AIRunResult, error) {
	if _, err := UUIDString(marketID); err != nil {
		return AIRunResult{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	res := AIRunResult{MarketID: marketID}
	var status, phase, tradeDate string
	if err := r.Pool.QueryRow(ctx, `
		SELECT status, phase, trade_date::text FROM market.markets WHERE id=$1`,
		uuidParam(marketID)).Scan(&status, &phase, &tradeDate); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return res, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return res, err
	}
	res.TradeDate, res.Phase = tradeDate, phase
	if (status != "preopen" && status != "trading") || phase != "continuous" {
		res.Skipped = true
		return res, nil
	}
	rows, err := r.Pool.Query(ctx, `
		SELECT ap.id::text, ap.account_id::text, ap.style, ap.identity, ap.config
		FROM market.ai_participants ap
		JOIN market.accounts a ON a.id=ap.account_id
		WHERE ap.market_id=$1 AND ap.status='active' AND a.status='active'
		ORDER BY ap.name`, uuidParam(marketID))
	if err != nil {
		return res, err
	}
	type aiRow struct {
		aiID, accountID, style, identity string
		config                           []byte
	}
	var ais []aiRow
	for rows.Next() {
		var a aiRow
		if err := rows.Scan(&a.aiID, &a.accountID, &a.style, &a.identity, &a.config); err != nil {
			rows.Close()
			return res, err
		}
		ais = append(ais, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}
	res.AIs = len(ais)
	recordErr := func(e error) {
		res.Errors++
		res.LastError = e.Error()
	}
	for _, a := range ais {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		var cfg ai.Config
		if err := json.Unmarshal(a.config, &cfg); err != nil {
			recordErr(fmt.Errorf("ai %s config: %w", a.aiID, err))
			continue
		}
		if err := ai.ValidateConfig(a.identity, cfg); err != nil {
			recordErr(fmt.Errorf("ai %s config invalid: %w", a.aiID, err))
			continue
		}
		var seq int64
		if err := r.Pool.QueryRow(ctx, `
			INSERT INTO market.ai_runner_state (ai_id, trade_date, decision_seq)
			VALUES ($1, $2, 1)
			ON CONFLICT (ai_id, trade_date) DO UPDATE
			SET decision_seq = market.ai_runner_state.decision_seq + 1, updated_at = now()
			RETURNING decision_seq`, uuidParam(a.aiID), pgDateParam(tradeDate)).Scan(&seq); err != nil {
			recordErr(fmt.Errorf("ai %s decision_seq: %w", a.aiID, err))
			continue
		}
		view, err := r.Svc.AIPublicView(ctx, marketID, a.accountID)
		if err != nil {
			recordErr(fmt.Errorf("ai %s public view: %w", a.aiID, err))
			continue
		}
		intents, err := ai.Plan(a.identity, a.style, cfg, ai.Seed(marketID, a.aiID, tradeDate, seq), view)
		if err != nil {
			recordErr(fmt.Errorf("ai %s plan: %w", a.aiID, err))
			continue
		}
		res.Decisions++
		compactDate := strings.ReplaceAll(tradeDate, "-", "")
		for idx, in := range intents {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			switch in.Kind {
			case ai.ActionCancel:
				if in.OrderID == "" {
					recordErr(fmt.Errorf("ai %s cancel without order id", a.aiID))
					continue
				}
				if _, err := r.Svc.RequestCancel(ctx, marketID, a.accountID, in.OrderID); err != nil {
					if errors.Is(err, ErrNotCancelable) || errors.Is(err, ErrNotFound) {
						continue
					}
					recordErr(fmt.Errorf("ai %s cancel %s: %w", a.aiID, in.OrderID, err))
					continue
				}
				res.Cancelled++
			case ai.ActionPlace:
				clientOrderID := fmt.Sprintf("ai:%s:%s:%d:%d", shortAIID(a.aiID), compactDate, seq, idx)
				order, err := r.Svc.SubmitOrder(ctx, SubmitOrderRequest{
					MarketID: marketID, AccountID: a.accountID, ClientOrderID: clientOrderID,
					Symbol: in.Symbol, Side: in.Side, OrderType: in.OrderType, TIF: in.TIF,
					PriceCents: in.PriceCents, Qty: in.Qty, Origin: "ai",
				})
				if err != nil {
					recordErr(fmt.Errorf("ai %s place %s: %w", a.aiID, in.Symbol, err))
					continue
				}
				if order.Status == domain.StatusRejected {
					res.Rejected++
				} else {
					res.Placed++
				}
			default:
				recordErr(fmt.Errorf("ai %s unknown intent kind %q", a.aiID, in.Kind))
			}
		}
	}
	return res, nil
}

// MarketsWithActiveAI lists markets that currently have active AI participants
// and are in continuous trading.
func (r *AIRunner) MarketsWithActiveAI(ctx context.Context) ([]string, error) {
	rows, err := r.Pool.Query(ctx, `
		SELECT DISTINCT m.id::text FROM market.markets m
		JOIN market.ai_participants ap ON ap.market_id=m.id AND ap.status='active'
		WHERE m.status IN ('preopen','trading') AND m.phase='continuous'
		ORDER BY m.id::text`)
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
