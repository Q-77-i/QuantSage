package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"quantsage/market/internal/marketpg"
	"quantsage/market/internal/wsstate"
)

type wsMessage struct {
	Type    string `json:"type"`
	Channel string `json:"channel"`
	Seq     int64  `json:"seq"`
	Ts      string `json:"ts"`
	Data    any    `json:"data"`
}

func wsNow() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

type channelSpec = wsstate.Spec

func parseChannelSpec(marketID, accountID, channel string) (channelSpec, *apiError) {
	spec, err := wsstate.ParseChannelSpec(marketID, accountID, channel)
	if err != nil {
		return spec, &apiError{Status: err.Status, Code: err.Code, Message: err.Message}
	}
	return spec, nil
}

type channelState struct {
	spec        channelSpec
	seq         int64
	history     []wsMessage
	subscribers map[*wsConn]bool
	state       *wsstate.State
}

// wsHub is the WS backend contract used by ws.go. Local mode uses *hub
// (in-process polling); NATS mode uses *natsHub (relay + JetStream fanout).
type wsHub interface {
	start(ctx context.Context)
	addConn(wc *wsConn)
	removeConn(wc *wsConn)
	sendError(wc *wsConn, channel, code, message string)
	sendResyncRequired(wc *wsConn)
	subscribe(ctx context.Context, wc *wsConn, marketID, accountID string, channels []string, lastSeq map[string]int64)
	unsubscribe(wc *wsConn, channels []string)
	resync(ctx context.Context, wc *wsConn, channels []string)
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
	if st.state != nil {
		st.state.SnapshotData = data
		st.state.LastHash = wsstate.HashJSON(data)
	}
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
	state, err := wsstate.BuildSnapshot(ctx, h.svc, st.spec)
	if err != nil {
		return err
	}
	st.state = state
	return nil
}

// refreshLocked pulls the latest PG projection for a channel and publishes a
// delta when the derived state changed.
func (h *hub) refreshLocked(ctx context.Context, st *channelState) error {
	if st.state == nil {
		if err := h.buildInitialStateLocked(ctx, st); err != nil {
			return err
		}
	}
	changed, delta, err := wsstate.Refresh(ctx, h.svc, st.state)
	if err != nil {
		return err
	}
	if changed {
		h.publishDeltaLocked(st, delta)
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
	msg := wsMessage{Type: "snapshot", Channel: spec.Channel, Seq: st.seq, Ts: wsNow(), Data: st.state.SnapshotData}
	st.history = append(st.history, msg)
	h.channels[spec.Key] = st
	return st, nil
}

func (h *hub) addConn(conn *wsConn) {
	h.mu.Lock()
	defer h.mu.Unlock()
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
			conn.enqueue(wsMessage{Type: "snapshot", Channel: channel, Seq: st.seq, Ts: wsNow(), Data: st.state.SnapshotData})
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
			conn.enqueue(wsMessage{Type: "snapshot", Channel: channel, Seq: st.seq, Ts: wsNow(), Data: st.state.SnapshotData})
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
		h.publishSnapshotLocked(st, st.state.SnapshotData, true)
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
