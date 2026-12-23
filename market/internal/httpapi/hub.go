package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"quantsage/market/internal/marketpg"
)

type wsMessage struct {
	Type    string `json:"type"`
	Channel string `json:"channel"`
	Seq     int64  `json:"seq"`
	Ts      string `json:"ts"`
	Data    any    `json:"data"`
}

func wsNow() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

type channelSpec struct {
	Channel   string
	Kind      string
	Symbol    string
	MarketID  string
	AccountID string
	Key       string
}

func parseChannelSpec(marketID, accountID, channel string) (channelSpec, *apiError) {
	spec := channelSpec{Channel: channel, MarketID: marketID, AccountID: accountID}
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
		return spec, &apiError{Status: 400, Code: "UNKNOWN_CHANNEL", Message: "未知频道 " + channel}
	}
	if (spec.Kind == "private_orders" || spec.Kind == "private_account") && accountID == "" {
		return spec, &apiError{Status: 403, Code: "ACCOUNT_NOT_JOINED", Message: "私有频道需要先加入本赛季"}
	}
	if spec.Kind == "book" || spec.Kind == "trades" || spec.Kind == "bars1m" {
		if spec.Symbol == "" || strings.Contains(spec.Symbol, ".") {
			return spec, &apiError{Status: 400, Code: "UNKNOWN_CHANNEL", Message: "频道缺少合法标的"}
		}
	}
	spec.Key = marketID + "|" + accountID + "|" + channel
	return spec, nil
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

func hashJSON(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func eventIDFor(prefix, key string) string {
	sum := sha256.Sum256([]byte(prefix + "|" + key))
	return hex.EncodeToString(sum[:8])
}

type channelState struct {
	spec         channelSpec
	seq          int64
	history      []wsMessage
	subscribers  map[*wsConn]bool
	lastHash     string
	snapshotData any
	seenTrades   map[string]bool
	orderStates  map[string]orderStateKey
}

type hub struct {
	pool         *pgxpool.Pool
	svc          *marketpg.Service
	historyLimit int
	pollInterval time.Duration
	metrics      *metrics
	logger       *slog.Logger

	mu       sync.Mutex
	channels map[string]*channelState
	conns    map[*wsConn]bool
}

func newHub(pool *pgxpool.Pool, svc *marketpg.Service, historyLimit int, pollInterval time.Duration, m *metrics, logger *slog.Logger) *hub {
	return &hub{
		pool: pool, svc: svc, historyLimit: historyLimit, pollInterval: pollInterval,
		metrics: m, logger: logger,
		channels: map[string]*channelState{},
		conns:    map[*wsConn]bool{},
	}
}

func (h *hub) start(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(h.pollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				h.poll(ctx)
			}
		}
	}()
}

func (h *hub) poll(ctx context.Context) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, st := range h.channels {
		if len(st.subscribers) == 0 {
			continue
		}
		if err := h.refreshLocked(ctx, st); err != nil {
			h.logger.Warn("ws channel refresh failed", "channel", st.spec.Channel, "error", err.Error())
		}
	}
}

func (h *hub) appendHistoryLocked(st *channelState, msg wsMessage) {
	st.history = append(st.history, msg)
	if len(st.history) > h.historyLimit {
		st.history = st.history[len(st.history)-h.historyLimit:]
	}
}

func (h *hub) broadcastLocked(st *channelState, msg wsMessage) {
	for conn := range st.subscribers {
		conn.enqueue(msg)
	}
}

func (h *hub) publishSnapshotLocked(st *channelState, data any, increment bool) {
	if increment {
		st.seq++
	}
	st.snapshotData = data
	st.lastHash = hashJSON(data)
	msg := wsMessage{Type: "snapshot", Channel: st.spec.Channel, Seq: st.seq, Ts: wsNow(), Data: data}
	h.appendHistoryLocked(st, msg)
	h.broadcastLocked(st, msg)
}

func (h *hub) publishDeltaLocked(st *channelState, data any) {
	st.seq++
	msg := wsMessage{Type: "delta", Channel: st.spec.Channel, Seq: st.seq, Ts: wsNow(), Data: data}
	h.appendHistoryLocked(st, msg)
	h.broadcastLocked(st, msg)
}

func (h *hub) sendError(conn *wsConn, channel, code, message string) {
	conn.enqueue(wsMessage{
		Type: "error", Channel: channel, Seq: 0, Ts: wsNow(),
		Data: map[string]any{"code": code, "message": message},
	})
}

func (h *hub) sendResyncRequiredLocked(conn *wsConn, st *channelState, reason string) {
	conn.enqueue(wsMessage{
		Type: "resync_required", Channel: st.spec.Channel, Seq: st.seq, Ts: wsNow(),
		Data: map[string]any{"reason": reason, "seq": st.seq},
	})
}

// buildInitialStateLocked computes the first snapshot for a newly created channel.
func (h *hub) buildInitialStateLocked(ctx context.Context, st *channelState) error {
	switch st.spec.Kind {
	case "book":
		view, err := h.svc.Orderbook(ctx, st.spec.MarketID, st.spec.Symbol, 20)
		if err != nil {
			return err
		}
		data := map[string]any{
			"symbol": st.spec.Symbol, "bids": view.Bids, "asks": view.Asks,
			"prev_close": view.PrevClose, "last_price": view.LastPrice,
			"engine_seq": view.Seq, "ts": view.Ts,
		}
		st.snapshotData = data
		st.lastHash = hashJSON(data)
	case "trades":
		items, _, err := h.svc.SymbolTrades(ctx, st.spec.MarketID, st.spec.Symbol, "", 50)
		if err != nil {
			return err
		}
		st.seenTrades = map[string]bool{}
		for _, t := range items {
			st.seenTrades[t.TradeID] = true
		}
		st.snapshotData = map[string]any{"symbol": st.spec.Symbol, "trades": items}
		st.lastHash = hashJSON(st.snapshotData)
	case "bars1m":
		items, err := h.svc.SymbolBars(ctx, st.spec.MarketID, st.spec.Symbol, "1m", "", "")
		if err != nil {
			return err
		}
		data := map[string]any{"symbol": st.spec.Symbol, "interval": "1m", "bars": items}
		st.snapshotData = data
		st.lastHash = hashJSON(data)
	case "market_status":
		detail, err := h.svc.GetMarket(ctx, st.spec.MarketID)
		if err != nil {
			return err
		}
		data := map[string]any{
			"market_id": detail.ID, "status": detail.Status, "phase": detail.Phase,
			"phase_seq": detail.PhaseSeq, "trade_date": detail.TradeDate,
		}
		st.snapshotData = data
		st.lastHash = hashJSON(data)
	case "private_orders":
		items, _, err := h.svc.AccountOrders(ctx, st.spec.MarketID, st.spec.AccountID, "", "", "", "", "", 100)
		if err != nil {
			return err
		}
		st.orderStates = map[string]orderStateKey{}
		for _, o := range items {
			st.orderStates[o.OrderID] = orderKeyFromView(o)
		}
		st.snapshotData = map[string]any{"account_id": st.spec.AccountID, "orders": items}
		st.lastHash = hashJSON(st.snapshotData)
	case "private_account":
		sum, err := h.svc.AccountSummary(ctx, st.spec.MarketID, st.spec.AccountID)
		if err != nil {
			return err
		}
		st.snapshotData = sum
		st.lastHash = hashJSON(sum)
	default:
		return errors.New("unsupported channel kind")
	}
	return nil
}

// refreshLocked pulls the latest PG projection for a channel and publishes a
// delta when the derived state changed.
func (h *hub) refreshLocked(ctx context.Context, st *channelState) error {
	switch st.spec.Kind {
	case "book":
		view, err := h.svc.Orderbook(ctx, st.spec.MarketID, st.spec.Symbol, 20)
		if err != nil {
			return err
		}
		data := map[string]any{
			"symbol": st.spec.Symbol, "bids": view.Bids, "asks": view.Asks,
			"prev_close": view.PrevClose, "last_price": view.LastPrice,
			"engine_seq": view.Seq, "ts": view.Ts,
		}
		if hashJSON(data) != st.lastHash {
			st.snapshotData = data
			st.lastHash = hashJSON(data)
			h.publishDeltaLocked(st, data)
		}
	case "bars1m":
		items, err := h.svc.SymbolBars(ctx, st.spec.MarketID, st.spec.Symbol, "1m", "", "")
		if err != nil {
			return err
		}
		data := map[string]any{"symbol": st.spec.Symbol, "interval": "1m", "bars": items}
		if hashJSON(data) != st.lastHash {
			st.snapshotData = data
			st.lastHash = hashJSON(data)
			h.publishDeltaLocked(st, data)
		}
	case "market_status":
		detail, err := h.svc.GetMarket(ctx, st.spec.MarketID)
		if err != nil {
			return err
		}
		data := map[string]any{
			"market_id": detail.ID, "status": detail.Status, "phase": detail.Phase,
			"phase_seq": detail.PhaseSeq, "trade_date": detail.TradeDate,
		}
		if hashJSON(data) != st.lastHash {
			st.snapshotData = data
			st.lastHash = hashJSON(data)
			h.publishDeltaLocked(st, data)
		}
	case "trades":
		items, _, err := h.svc.SymbolTrades(ctx, st.spec.MarketID, st.spec.Symbol, "", 100)
		if err != nil {
			return err
		}
		if st.seenTrades == nil {
			st.seenTrades = map[string]bool{}
		}
		var fresh []marketpg.TradeView
		for _, t := range items {
			if !st.seenTrades[t.TradeID] {
				fresh = append(fresh, t)
			}
		}
		if len(st.seenTrades) > 1000 {
			st.seenTrades = map[string]bool{}
			for _, t := range items {
				st.seenTrades[t.TradeID] = true
			}
		}
		if len(fresh) > 0 {
			for _, t := range fresh {
				st.seenTrades[t.TradeID] = true
			}
			sort.Slice(fresh, func(i, j int) bool {
				if fresh[i].EngineSeq != fresh[j].EngineSeq {
					return fresh[i].EngineSeq < fresh[j].EngineSeq
				}
				return fresh[i].TradeID < fresh[j].TradeID
			})
			// Maintain the latest 50 trades (newest first) for future snapshots.
			all := append([]marketpg.TradeView{}, items...)
			if len(all) > 50 {
				all = all[:50]
			}
			st.snapshotData = map[string]any{"symbol": st.spec.Symbol, "trades": all}
			st.lastHash = hashJSON(st.snapshotData)
			h.publishDeltaLocked(st, map[string]any{"symbol": st.spec.Symbol, "trades": fresh})
		}
	case "private_orders":
		items, _, err := h.svc.AccountOrders(ctx, st.spec.MarketID, st.spec.AccountID, "", "", "", "", "", 100)
		if err != nil {
			return err
		}
		if st.orderStates == nil {
			st.orderStates = map[string]orderStateKey{}
		}
		var events []map[string]any
		seen := map[string]bool{}
		// Oldest first for deterministic delta ordering.
		for i := len(items) - 1; i >= 0; i-- {
			o := items[i]
			key := orderKeyFromView(o)
			seen[o.OrderID] = true
			if prev, ok := st.orderStates[o.OrderID]; !ok || prev != key {
				st.orderStates[o.OrderID] = key
				events = append(events, map[string]any{
					"event_id": eventIDFor(o.OrderID, fmt.Sprintf("%s|%d|%d|%d|%d|%s", o.Status, o.FilledQty, o.RemainingQty, o.Reservation.CashCents, o.Reservation.SecurityShares, o.RejectCode)),
					"order_id": o.OrderID, "client_order_id": o.ClientOrderID, "symbol": o.Symbol,
					"side": o.Side, "order_type": o.OrderType, "tif": o.TIF, "price": o.Price,
					"qty": o.Qty, "filled_qty": o.FilledQty, "remaining_qty": o.RemainingQty,
					"status": o.Status, "status_label": o.StatusLabel, "reserved": o.Reservation,
					"reject_code": o.RejectCode, "reject_reason": o.RejectReason,
					"updated_at": o.UpdatedAt,
				})
			}
		}
		for id := range st.orderStates {
			if !seen[id] {
				delete(st.orderStates, id)
			}
		}
		if len(events) > 0 {
			st.snapshotData = map[string]any{"account_id": st.spec.AccountID, "orders": items}
			st.lastHash = hashJSON(st.snapshotData)
			h.publishDeltaLocked(st, map[string]any{"account_id": st.spec.AccountID, "events": events})
		}
	case "private_account":
		sum, err := h.svc.AccountSummary(ctx, st.spec.MarketID, st.spec.AccountID)
		if err != nil {
			return err
		}
		sum.Replayed = false
		if hashJSON(sum) != st.lastHash {
			st.snapshotData = sum
			st.lastHash = hashJSON(sum)
			h.publishDeltaLocked(st, map[string]any{
				"event_id": eventIDFor("account", hashJSON(sum)), "account": sum,
			})
		}
	default:
		return errors.New("unsupported channel kind")
	}
	return nil
}

func (h *hub) ensureChannelLocked(ctx context.Context, spec channelSpec) (*channelState, error) {
	if st, ok := h.channels[spec.Key]; ok {
		return st, nil
	}
	st := &channelState{
		spec: spec, seq: 1, subscribers: map[*wsConn]bool{},
		history: []wsMessage{},
	}
	if spec.Kind == "book" || spec.Kind == "trades" || spec.Kind == "bars1m" {
		if _, err := h.svc.Orderbook(ctx, spec.MarketID, spec.Symbol, 1); err != nil {
			if errors.Is(err, marketpg.ErrNotFound) {
				return nil, &apiError{Status: 404, Code: "SYMBOL_NOT_FOUND", Message: "标的不存在: " + spec.Symbol}
			}
			return nil, err
		}
	}
	if spec.Kind == "private_orders" || spec.Kind == "private_account" {
		if _, err := h.svc.AccountSummary(ctx, spec.MarketID, spec.AccountID); err != nil {
			if errors.Is(err, marketpg.ErrNotFound) {
				return nil, &apiError{Status: 404, Code: "ACCOUNT_NOT_FOUND", Message: "账户不存在"}
			}
			return nil, err
		}
	}
	if err := h.buildInitialStateLocked(ctx, st); err != nil {
		return nil, err
	}
	msg := wsMessage{Type: "snapshot", Channel: spec.Channel, Seq: st.seq, Ts: wsNow(), Data: st.snapshotData}
	st.history = append(st.history, msg)
	h.channels[spec.Key] = st
	return st, nil
}

func (h *hub) addConnLocked(conn *wsConn) {
	h.conns[conn] = true
	conn.setHub(h)
}

// subscribe registers a connection for channels and delivers snapshot or the
// deltas after last_seq (or resync_required when outside the history window).
func (h *hub) subscribe(ctx context.Context, conn *wsConn, marketID, accountID string, channels []string, lastSeq map[string]int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, channel := range channels {
		channel = strings.TrimSpace(channel)
		if channel == "" {
			continue
		}
		spec, aerr := parseChannelSpec(marketID, accountID, channel)
		if aerr != nil {
			h.sendError(conn, channel, aerr.Code, aerr.Message)
			continue
		}
		if err := conn.checkChannelLimit(channel); err != nil {
			h.sendError(conn, channel, err.Code, err.Message)
			continue
		}
		st, err := h.ensureChannelLocked(ctx, spec)
		if err != nil {
			if ae, ok := err.(*apiError); ok {
				h.sendError(conn, channel, ae.Code, ae.Message)
			} else {
				h.sendError(conn, channel, "SUBSCRIPTION_FAILED", "订阅失败")
			}
			continue
		}
		// Refresh the channel first so seq/snapshot reflect the latest state.
		if err := h.refreshLocked(ctx, st); err != nil {
			h.logger.Warn("ws refresh on subscribe failed", "channel", channel, "error", err.Error())
		}
		st.subscribers[conn] = true
		conn.addSubscription(channel, spec.Key)
		last := int64(0)
		if lastSeq != nil {
			last = lastSeq[channel]
		}
		if last <= 0 {
			conn.enqueue(wsMessage{Type: "snapshot", Channel: channel, Seq: st.seq, Ts: wsNow(), Data: st.snapshotData})
			continue
		}
		if last > st.seq {
			h.sendResyncRequiredLocked(conn, st, "last_seq_ahead")
			continue
		}
		oldest := st.seq
		if len(st.history) > 0 {
			oldest = st.history[0].Seq
		}
		if last < oldest-1 {
			h.sendResyncRequiredLocked(conn, st, "history_expired")
			continue
		}
		for _, msg := range st.history {
			if msg.Seq > last {
				conn.enqueue(msg)
			}
		}
	}
}

func (h *hub) unsubscribe(conn *wsConn, channels []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, channel := range channels {
		key, ok := conn.removeSubscription(channel)
		if !ok {
			continue
		}
		if st, exists := h.channels[key]; exists {
			delete(st.subscribers, conn)
		}
	}
}

func (h *hub) resync(ctx context.Context, conn *wsConn, channels []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(channels) == 0 {
		channels = conn.subscribedChannels()
	}
	for _, channel := range channels {
		key, ok := conn.lookupSubscription(channel)
		if !ok {
			// Not subscribed: treat as a fresh subscribe without last_seq.
			spec, aerr := parseChannelSpec(conn.marketID, conn.accountID, channel)
			if aerr != nil {
				h.sendError(conn, channel, aerr.Code, aerr.Message)
				continue
			}
			st, err := h.ensureChannelLocked(ctx, spec)
			if err != nil {
				h.sendError(conn, channel, "RESYNC_FAILED", "重同步失败")
				continue
			}
			conn.enqueue(wsMessage{Type: "snapshot", Channel: channel, Seq: st.seq, Ts: wsNow(), Data: st.snapshotData})
			continue
		}
		st, exists := h.channels[key]
		if !exists {
			continue
		}
		if err := h.refreshLocked(ctx, st); err != nil {
			h.logger.Warn("ws refresh on resync failed", "channel", channel, "error", err.Error())
			continue
		}
		h.publishSnapshotLocked(st, st.snapshotData, true)
	}
}

func (h *hub) sendResyncRequired(conn *wsConn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, channel := range conn.subscribedChannels() {
		key, ok := conn.lookupSubscription(channel)
		if !ok {
			continue
		}
		st, exists := h.channels[key]
		if !exists {
			continue
		}
		h.sendResyncRequiredLocked(conn, st, "slow_consumer")
	}
}

func (h *hub) removeConn(conn *wsConn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.conns, conn)
	for _, channel := range conn.subscribedChannels() {
		if key, ok := conn.lookupSubscription(channel); ok {
			if st, exists := h.channels[key]; exists {
				delete(st.subscribers, conn)
			}
		}
	}
}
