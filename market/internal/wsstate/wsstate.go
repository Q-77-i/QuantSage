// Package wsstate holds the channel specification parser and the snapshot /
// delta derivation logic shared by the in-process WS hub (local mode) and the
// NATS relay role (S4b federation mode). It keeps the WS payload shapes and
// diff rules identical across both modes.
package wsstate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"quantsage/market/internal/marketpg"
)

// Error is the structured validation error for channel specifications.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Spec describes one WS channel (and its per-connection key).
type Spec struct {
	Channel   string
	Kind      string
	Symbol    string
	MarketID  string
	AccountID string
	Key       string
}

func ParseChannelSpec(marketID, accountID, channel string) (Spec, *Error) {
	spec := Spec{Channel: channel, MarketID: marketID, AccountID: accountID}
	switch {
	case channel == "market.status":
		spec.Kind = "market_status"
	case strings.HasPrefix(channel, "book."):
		spec.Kind = "book"
		spec.Symbol = strings.TrimPrefix(channel, "book.")
	case strings.HasPrefix(channel, "trades."):
		spec.Kind = "trades"
		spec.Symbol = strings.TrimPrefix(channel, "trades.")
	case strings.HasPrefix(channel, "bars.1m."):
		spec.Kind = "bars1m"
		spec.Symbol = strings.TrimPrefix(channel, "bars.1m.")
	case channel == "private.orders":
		spec.Kind = "private_orders"
	case channel == "private.account":
		spec.Kind = "private_account"
	default:
		return spec, &Error{Status: 400, Code: "UNKNOWN_CHANNEL", Message: "未知频道 " + channel}
	}
	if (spec.Kind == "private_orders" || spec.Kind == "private_account") && accountID == "" {
		return spec, &Error{Status: 403, Code: "ACCOUNT_NOT_JOINED", Message: "私有频道需要先加入本赛季"}
	}
	if spec.Kind == "book" || spec.Kind == "trades" || spec.Kind == "bars1m" {
		if spec.Symbol == "" || strings.Contains(spec.Symbol, ".") {
			return spec, &Error{Status: 400, Code: "UNKNOWN_CHANNEL", Message: "频道缺少合法标的"}
		}
	}
	spec.Key = marketID + "|" + accountID + "|" + channel
	return spec, nil
}

// HashJSON returns the canonical SHA-256 hex hash of v's JSON encoding. Go's
// encoding/json sorts map keys, so equal values hash identically.
func HashJSON(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func EventIDFor(prefix, key string) string {
	sum := sha256.Sum256([]byte(prefix + "|" + key))
	return hex.EncodeToString(sum[:8])
}

type orderStateKey struct {
	status     string
	filledQty  int64
	remainQty  int64
	resCash    int64
	resSec     int64
	rejectCode string
}

func orderKeyFromView(o marketpg.OrderPublicView) orderStateKey {
	return orderStateKey{
		status: o.Status, filledQty: o.FilledQty, remainQty: o.RemainingQty,
		resCash: o.Reservation.CashCents, resSec: o.Reservation.SecurityShares,
		rejectCode: o.RejectCode,
	}
}

// State is the per-channel derived state the hub / relay maintains between
// refreshes.
type State struct {
	Spec         Spec
	SnapshotData any
	LastHash     string
	SeenTrades   map[string]bool
	OrderStates  map[string]orderStateKey
}

// Clone returns a copy of the state safe to mutate independently (maps are
// copied; SnapshotData is treated as immutable per refresh).
func (s *State) Clone() *State {
	if s == nil {
		return nil
	}
	out := *s
	if s.SeenTrades != nil {
		out.SeenTrades = make(map[string]bool, len(s.SeenTrades))
		for k, v := range s.SeenTrades {
			out.SeenTrades[k] = v
		}
	}
	if s.OrderStates != nil {
		out.OrderStates = make(map[string]orderStateKey, len(s.OrderStates))
		for k, v := range s.OrderStates {
			out.OrderStates[k] = v
		}
	}
	return &out
}

// BuildSnapshot builds the initial snapshot data and diff baseline for a
// channel. It validates that the symbol / account exists (marketpg.ErrNotFound
// when missing).
func BuildSnapshot(ctx context.Context, svc *marketpg.Service, spec Spec) (*State, error) {
	st := &State{Spec: spec}
	switch spec.Kind {
	case "book":
		view, err := svc.Orderbook(ctx, spec.MarketID, spec.Symbol, 20)
		if err != nil {
			return nil, err
		}
		data := map[string]any{
			"symbol": spec.Symbol, "bids": view.Bids, "asks": view.Asks,
			"prev_close": view.PrevClose, "last_price": view.LastPrice,
			"engine_seq": view.Seq, "ts": view.Ts,
		}
		st.SnapshotData = data
		st.LastHash = HashJSON(data)
	case "trades":
		items, _, err := svc.SymbolTrades(ctx, spec.MarketID, spec.Symbol, "", 50)
		if err != nil {
			return nil, err
		}
		st.SeenTrades = map[string]bool{}
		for _, t := range items {
			st.SeenTrades[t.TradeID] = true
		}
		st.SnapshotData = map[string]any{"symbol": spec.Symbol, "trades": items}
		st.LastHash = HashJSON(st.SnapshotData)
	case "bars1m":
		items, err := svc.SymbolBars(ctx, spec.MarketID, spec.Symbol, "1m", "", "")
		if err != nil {
			return nil, err
		}
		data := map[string]any{"symbol": spec.Symbol, "interval": "1m", "bars": items}
		st.SnapshotData = data
		st.LastHash = HashJSON(data)
	case "market_status":
		detail, err := svc.GetMarket(ctx, spec.MarketID)
		if err != nil {
			return nil, err
		}
		data := map[string]any{
			"market_id": detail.ID, "status": detail.Status, "phase": detail.Phase,
			"phase_seq": detail.PhaseSeq, "trade_date": detail.TradeDate,
		}
		st.SnapshotData = data
		st.LastHash = HashJSON(data)
	case "private_orders":
		// AccountOrders returns an empty list for an unknown account; check
		// existence explicitly like the local hub did.
		if _, err := svc.AccountSummary(ctx, spec.MarketID, spec.AccountID); err != nil {
			return nil, err
		}
		items, _, err := svc.AccountOrders(ctx, spec.MarketID, spec.AccountID, "", "", "", "", "", 100)
		if err != nil {
			return nil, err
		}
		st.OrderStates = map[string]orderStateKey{}
		for _, o := range items {
			st.OrderStates[o.OrderID] = orderKeyFromView(o)
		}
		st.SnapshotData = map[string]any{"account_id": spec.AccountID, "orders": items}
		st.LastHash = HashJSON(st.SnapshotData)
	case "private_account":
		sum, err := svc.AccountSummary(ctx, spec.MarketID, spec.AccountID)
		if err != nil {
			return nil, err
		}
		st.SnapshotData = sum
		st.LastHash = HashJSON(sum)
	default:
		return nil, errors.New("unsupported channel kind")
	}
	return st, nil
}

// Refresh pulls the latest PG projection for the channel and mutates st when
// the derived state changed, returning the delta payload. It mirrors the S1d
// hub's per-channel refresh rules exactly.
func Refresh(ctx context.Context, svc *marketpg.Service, st *State) (bool, any, error) {
	spec := st.Spec
	switch spec.Kind {
	case "book":
		view, err := svc.Orderbook(ctx, spec.MarketID, spec.Symbol, 20)
		if err != nil {
			return false, nil, err
		}
		data := map[string]any{
			"symbol": spec.Symbol, "bids": view.Bids, "asks": view.Asks,
			"prev_close": view.PrevClose, "last_price": view.LastPrice,
			"engine_seq": view.Seq, "ts": view.Ts,
		}
		if HashJSON(data) != st.LastHash {
			st.SnapshotData = data
			st.LastHash = HashJSON(data)
			return true, data, nil
		}
		return false, nil, nil
	case "bars1m":
		items, err := svc.SymbolBars(ctx, spec.MarketID, spec.Symbol, "1m", "", "")
		if err != nil {
			return false, nil, err
		}
		data := map[string]any{"symbol": spec.Symbol, "interval": "1m", "bars": items}
		if HashJSON(data) != st.LastHash {
			st.SnapshotData = data
			st.LastHash = HashJSON(data)
			return true, data, nil
		}
		return false, nil, nil
	case "market_status":
		detail, err := svc.GetMarket(ctx, spec.MarketID)
		if err != nil {
			return false, nil, err
		}
		data := map[string]any{
			"market_id": detail.ID, "status": detail.Status, "phase": detail.Phase,
			"phase_seq": detail.PhaseSeq, "trade_date": detail.TradeDate,
		}
		if HashJSON(data) != st.LastHash {
			st.SnapshotData = data
			st.LastHash = HashJSON(data)
			return true, data, nil
		}
		return false, nil, nil
	case "trades":
		items, _, err := svc.SymbolTrades(ctx, spec.MarketID, spec.Symbol, "", 100)
		if err != nil {
			return false, nil, err
		}
		if st.SeenTrades == nil {
			st.SeenTrades = map[string]bool{}
		}
		var fresh []marketpg.TradeView
		for _, t := range items {
			if !st.SeenTrades[t.TradeID] {
				fresh = append(fresh, t)
			}
		}
		if len(st.SeenTrades) > 1000 {
			st.SeenTrades = map[string]bool{}
			for _, t := range items {
				st.SeenTrades[t.TradeID] = true
			}
		}
		if len(fresh) == 0 {
			return false, nil, nil
		}
		for _, t := range fresh {
			st.SeenTrades[t.TradeID] = true
		}
		sort.Slice(fresh, func(i, j int) bool {
			if fresh[i].EngineSeq != fresh[j].EngineSeq {
				return fresh[i].EngineSeq < fresh[j].EngineSeq
			}
			return fresh[i].TradeID < fresh[j].TradeID
		})
		all := append([]marketpg.TradeView{}, items...)
		if len(all) > 50 {
			all = all[:50]
		}
		st.SnapshotData = map[string]any{"symbol": spec.Symbol, "trades": all}
		st.LastHash = HashJSON(st.SnapshotData)
		return true, map[string]any{"symbol": spec.Symbol, "trades": fresh}, nil
	case "private_orders":
		items, _, err := svc.AccountOrders(ctx, spec.MarketID, spec.AccountID, "", "", "", "", "", 100)
		if err != nil {
			return false, nil, err
		}
		if st.OrderStates == nil {
			st.OrderStates = map[string]orderStateKey{}
		}
		var events []map[string]any
		seen := map[string]bool{}
		for i := len(items) - 1; i >= 0; i-- {
			o := items[i]
			key := orderKeyFromView(o)
			seen[o.OrderID] = true
			if prev, ok := st.OrderStates[o.OrderID]; !ok || prev != key {
				st.OrderStates[o.OrderID] = key
				events = append(events, map[string]any{
					"event_id": EventIDFor(o.OrderID, fmt.Sprintf("%s|%d|%d|%d|%d|%s", o.Status, o.FilledQty, o.RemainingQty, o.Reservation.CashCents, o.Reservation.SecurityShares, o.RejectCode)),
					"order_id": o.OrderID, "client_order_id": o.ClientOrderID, "symbol": o.Symbol,
					"side": o.Side, "order_type": o.OrderType, "tif": o.TIF, "price": o.Price,
					"qty": o.Qty, "filled_qty": o.FilledQty, "remaining_qty": o.RemainingQty,
					"status": o.Status, "status_label": o.StatusLabel, "reserved": o.Reservation,
					"reject_code": o.RejectCode, "reject_reason": o.RejectReason,
					"updated_at": o.UpdatedAt,
				})
			}
		}
		for id := range st.OrderStates {
			if !seen[id] {
				delete(st.OrderStates, id)
			}
		}
		if len(events) == 0 {
			return false, nil, nil
		}
		st.SnapshotData = map[string]any{"account_id": spec.AccountID, "orders": items}
		st.LastHash = HashJSON(st.SnapshotData)
		return true, map[string]any{"account_id": spec.AccountID, "events": events}, nil
	case "private_account":
		sum, err := svc.AccountSummary(ctx, spec.MarketID, spec.AccountID)
		if err != nil {
			return false, nil, err
		}
		sum.Replayed = false
		if HashJSON(sum) != st.LastHash {
			st.SnapshotData = sum
			st.LastHash = HashJSON(sum)
			return true, map[string]any{
				"event_id": EventIDFor("account", HashJSON(sum)), "account": sum,
			}, nil
		}
		return false, nil, nil
	default:
		return false, nil, errors.New("unsupported channel kind")
	}
}
