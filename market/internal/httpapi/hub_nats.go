package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"

	"quantsage/market/internal/marketpg"
	"quantsage/market/internal/wsbus"
	"quantsage/market/internal/wsstate"
)

const natsPendingLimit = 512

type natsPendingDelta struct {
	seq int64
	raw []byte
}

type natsConnSub struct {
	key             string
	spec            wsstate.Spec
	ready           bool
	seq             int64
	pending         []natsPendingDelta
	pendingOverflow bool
}

// natsHub is the API's NATS-mode WS backend: connections stay local, snapshots
// / replay come from the relay leader via NATS control requests, and live
// deltas arrive via the MARKET_WS JetStream stream.
type natsHub struct {
	pool           *pgxpool.Pool
	svc            *marketpg.Service
	instanceID     string
	natsURL        string
	controlTimeout time.Duration
	interestTTL    time.Duration
	historyLimit   int
	metrics        *metrics
	logger         *slog.Logger

	mu          sync.Mutex
	nc          *nats.Conn
	js          nats.JetStreamContext
	ready       bool
	conns       map[*wsConn]bool
	connSubs    map[*wsConn]map[string]*natsConnSub // connection -> channel name -> sub
	channelSubs map[string]map[*wsConn]*natsConnSub // channel_key -> connection -> sub
	localCounts map[string]int
}

func newNATSHub(cfg Config, svc *marketpg.Service, m *metrics, logger *slog.Logger) *natsHub {
	instanceID := strings.TrimSpace(cfg.InstanceID)
	if instanceID == "" {
		instanceID = "api-" + marketpg.NewUUID()[:8]
	}
	controlTimeout := cfg.WSControlTimeout
	if controlTimeout <= 0 {
		controlTimeout = 2 * time.Second
	}
	interestTTL := cfg.WSInterestTTL
	if interestTTL <= 0 {
		interestTTL = 15 * time.Second
	}
	history := cfg.WSHistory
	if history <= 0 {
		history = 256
	}
	return &natsHub{
		pool: cfg.Pool, svc: svc, instanceID: instanceID, natsURL: strings.TrimSpace(cfg.NATSURL),
		controlTimeout: controlTimeout, interestTTL: interestTTL, historyLimit: history,
		metrics: m, logger: logger,
		conns:       map[*wsConn]bool{},
		connSubs:    map[*wsConn]map[string]*natsConnSub{},
		channelSubs: map[string]map[*wsConn]*natsConnSub{},
		localCounts: map[string]int{},
	}
}

func (h *natsHub) start(ctx context.Context) {
	go h.connectLoop(ctx)
	go h.heartbeatLoop(ctx)
}

func (h *natsHub) connectLoop(ctx context.Context) {
	backoff := 500 * time.Millisecond
	for {
		if ctx.Err() != nil {
			return
		}
		err := h.connectOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			h.logger.Warn("ws nats unavailable, retrying", "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 5*time.Second {
			backoff *= 2
			if backoff > 5*time.Second {
				backoff = 5 * time.Second
			}
		}
	}
}

func (h *natsHub) connectOnce(ctx context.Context) error {
	nc, err := wsbus.Connect(h.natsURL, "market-api-"+h.instanceID)
	if err != nil {
		return err
	}
	js, err := nc.JetStream()
	if err != nil {
		nc.Close()
		return err
	}
	if err := wsbus.EnsureStream(js); err != nil {
		nc.Close()
		return err
	}
	nc.SetReconnectHandler(func(*nats.Conn) {
		h.logger.Info("ws nats reconnected", "instance_id", h.instanceID)
		h.sendResyncAll("push_reconnected")
	})
	durable := "api-" + h.instanceID
	sub, err := js.Subscribe(wsbus.StreamSubjects, func(m *nats.Msg) {
		h.handleDelta(m)
	}, nats.Durable(durable), nats.DeliverNew(), nats.ManualAck(), nats.AckExplicit(),
		nats.BindStream(wsbus.StreamName), nats.MaxAckPending(wsbus.DefaultMaxInFlight))
	if err != nil {
		nc.Close()
		return fmt.Errorf("subscribe ws stream: %w", err)
	}
	bsub, err := nc.Subscribe(wsbus.BroadcastSubject, func(m *nats.Msg) {
		h.handleBroadcast(m)
	})
	if err != nil {
		_ = sub.Unsubscribe()
		nc.Close()
		return fmt.Errorf("subscribe ws broadcast: %w", err)
	}
	h.mu.Lock()
	h.nc = nc
	h.js = js
	h.ready = true
	h.mu.Unlock()
	h.logger.Info("ws nats connected", "instance_id", h.instanceID)
	<-ctx.Done()
	_ = bsub.Unsubscribe()
	_ = sub.Unsubscribe()
	h.mu.Lock()
	if h.nc == nc {
		h.nc = nil
		h.js = nil
		h.ready = false
	}
	h.mu.Unlock()
	nc.Close()
	return nil
}

func (h *natsHub) heartbeatLoop(ctx context.Context) {
	interval := h.interestTTL / 3
	if interval > 5*time.Second {
		interval = 5 * time.Second
	}
	if interval < 200*time.Millisecond {
		interval = 200 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			h.mu.Lock()
			keys := make([]string, 0, len(h.localCounts))
			for key, count := range h.localCounts {
				if count > 0 {
					keys = append(keys, key)
				}
			}
			h.mu.Unlock()
			if len(keys) == 0 {
				continue
			}
			if err := marketpg.RenewWSInterests(ctx, h.pool, h.instanceID, keys, h.interestTTL); err != nil && ctx.Err() == nil {
				h.logger.Warn("ws interest heartbeat failed", "error", err.Error())
			}
		}
	}
}

func (h *natsHub) addConn(wc *wsConn) {
	h.mu.Lock()
	h.conns[wc] = true
	h.connSubs[wc] = map[string]*natsConnSub{}
	h.mu.Unlock()
	wc.setHub(h)
}

func (h *natsHub) removeConn(wc *wsConn) {
	h.mu.Lock()
	delete(h.conns, wc)
	var deleteKeys []string
	if subs := h.connSubs[wc]; subs != nil {
		for _, cs := range subs {
			if key := h.removeSubLocked(wc, cs); key != "" {
				deleteKeys = append(deleteKeys, key)
			}
		}
	}
	delete(h.connSubs, wc)
	h.mu.Unlock()
	h.deleteInterests(deleteKeys)
}

func (h *natsHub) removeSubLocked(wc *wsConn, cs *natsConnSub) string {
	if subs := h.connSubs[wc]; subs != nil {
		if cur, ok := subs[cs.spec.Channel]; ok && cur == cs {
			delete(subs, cs.spec.Channel)
		}
	}
	if cm := h.channelSubs[cs.key]; cm != nil {
		delete(cm, wc)
		if len(cm) == 0 {
			delete(h.channelSubs, cs.key)
		}
	}
	wc.removeSubscription(cs.spec.Channel)
	h.localCounts[cs.key]--
	if h.localCounts[cs.key] <= 0 {
		delete(h.localCounts, cs.key)
		return cs.key
	}
	return ""
}

func (h *natsHub) deleteInterests(keys []string) {
	if len(keys) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, key := range keys {
		if err := marketpg.DeleteWSInterest(ctx, h.pool, h.instanceID, key); err != nil {
			h.logger.Warn("ws interest delete failed", "channel_key", key, "error", err.Error())
		}
	}
}

func (h *natsHub) sendError(wc *wsConn, channel, code, message string) {
	wc.enqueue(wsMessage{Type: "error", Channel: channel, Seq: 0, Ts: wsNow(), Data: map[string]any{"code": code, "message": message}})
}

func (h *natsHub) sendResyncRequired(wc *wsConn) {
	h.mu.Lock()
	type item struct {
		channel string
		seq     int64
	}
	var items []item
	for _, cs := range h.connSubs[wc] {
		items = append(items, item{channel: cs.spec.Channel, seq: cs.seq})
	}
	h.mu.Unlock()
	for _, it := range items {
		wc.enqueue(wsMessage{
			Type: "resync_required", Channel: it.channel, Seq: it.seq, Ts: wsNow(),
			Data: map[string]any{"reason": "slow_consumer", "seq": it.seq},
		})
	}
}

func (h *natsHub) sendResyncAll(reason string) {
	h.mu.Lock()
	type item struct {
		wc      *wsConn
		channel string
		seq     int64
	}
	var items []item
	for wc, subs := range h.connSubs {
		for _, cs := range subs {
			items = append(items, item{wc: wc, channel: cs.spec.Channel, seq: cs.seq})
		}
	}
	h.mu.Unlock()
	for _, it := range items {
		it.wc.enqueue(wsMessage{
			Type: "resync_required", Channel: it.channel, Seq: it.seq, Ts: wsNow(),
			Data: map[string]any{"reason": reason, "seq": it.seq},
		})
	}
}

func (h *natsHub) handleBroadcast(m *nats.Msg) {
	var b wsbus.Broadcast
	if err := json.Unmarshal(m.Data, &b); err != nil {
		return
	}
	if b.Type == "resync_all" {
		h.sendResyncAll("relay_failover")
	}
}

func (h *natsHub) handleDelta(m *nats.Msg) {
	var env wsbus.Envelope
	if err := json.Unmarshal(m.Data, &env); err != nil {
		_ = m.Ack()
		return
	}
	var msg wsbus.Message
	if err := json.Unmarshal(env.Message, &msg); err != nil {
		_ = m.Ack()
		return
	}
	raw := append([]byte(nil), env.Message...)
	type delivery struct {
		wc  *wsConn
		raw []byte
	}
	var deliveries []delivery
	h.mu.Lock()
	for wc, cs := range h.channelSubs[env.ChannelKey] {
		if cs.ready {
			if msg.Seq > cs.seq {
				cs.seq = msg.Seq
				deliveries = append(deliveries, delivery{wc: wc, raw: raw})
			}
			continue
		}
		cs.pending = append(cs.pending, natsPendingDelta{seq: msg.Seq, raw: raw})
		if len(cs.pending) > natsPendingLimit {
			cs.pending = cs.pending[len(cs.pending)-natsPendingLimit:]
			cs.pendingOverflow = true
		}
	}
	h.mu.Unlock()
	for _, d := range deliveries {
		d.wc.enqueueRaw(d.raw)
	}
	_ = m.Ack()
}

func (h *natsHub) subscribe(ctx context.Context, wc *wsConn, marketID, accountID string, channels []string, lastSeq map[string]int64) {
	h.mu.Lock()
	nc := h.nc
	ready := h.ready
	h.mu.Unlock()
	for _, channel := range channels {
		channel = strings.TrimSpace(channel)
		if channel == "" {
			continue
		}
		spec, verr := wsstate.ParseChannelSpec(marketID, accountID, channel)
		if verr != nil {
			h.sendError(wc, channel, verr.Code, verr.Message)
			continue
		}
		if err := wc.checkChannelLimit(channel); err != nil {
			h.sendError(wc, channel, err.Code, err.Message)
			continue
		}
		if !ready || nc == nil {
			h.sendError(wc, channel, "PUSH_UNAVAILABLE", "推送服务暂不可用，请稍后重试")
			continue
		}
		cs := h.registerSub(wc, spec)
		ref := marketpg.MarketChannelRef{ChannelKey: spec.Key, MarketID: spec.MarketID, AccountID: spec.AccountID, Channel: spec.Channel}
		if err := marketpg.UpsertWSInterest(ctx, h.pool, h.instanceID, ref, h.interestTTL); err != nil {
			h.dropSub(wc, cs)
			h.sendError(wc, channel, "SUBSCRIPTION_FAILED", "订阅失败")
			continue
		}
		last := int64(0)
		if lastSeq != nil {
			last = lastSeq[channel]
		}
		h.prepareSub(ctx, wc, cs, nc, last)
	}
}

func (h *natsHub) registerSub(wc *wsConn, spec wsstate.Spec) *natsConnSub {
	h.mu.Lock()
	defer h.mu.Unlock()
	existing := h.connSubs[wc][spec.Channel]
	if existing != nil && existing.key == spec.Key {
		existing.ready = false
		existing.seq = 0
		existing.pending = nil
		existing.pendingOverflow = false
		return existing
	}
	cs := &natsConnSub{key: spec.Key, spec: spec}
	h.connSubs[wc][spec.Channel] = cs
	if h.channelSubs[spec.Key] == nil {
		h.channelSubs[spec.Key] = map[*wsConn]*natsConnSub{}
	}
	h.channelSubs[spec.Key][wc] = cs
	h.localCounts[spec.Key]++
	wc.addSubscription(spec.Channel, spec.Key)
	return cs
}

func (h *natsHub) dropSub(wc *wsConn, cs *natsConnSub) {
	h.mu.Lock()
	key := h.removeSubLocked(wc, cs)
	h.mu.Unlock()
	if key != "" {
		h.deleteInterests([]string{key})
	}
}

func encodeWSRow(row marketpg.WSMessageRow) []byte {
	msg := wsbus.NewMessage(row.Type, row.Channel, row.Seq, wsbus.FormatTime(row.CreatedAt), row.Data)
	b, _ := json.Marshal(msg)
	return b
}

func encodeResyncRequired(channel string, seq int64, reason string) []byte {
	msg := wsMessage{
		Type: "resync_required", Channel: channel, Seq: seq, Ts: wsNow(),
		Data: map[string]any{"reason": reason, "seq": seq},
	}
	b, _ := json.Marshal(msg)
	return b
}

// finishSubLocked enqueues the replay / snapshot payloads and buffered deltas
// in seq order while holding h.mu so concurrent NATS deltas cannot overtake.
func finishSubLocked(wc *wsConn, cs *natsConnSub, prelude [][]byte, seq int64) {
	for _, raw := range prelude {
		wc.enqueueRaw(raw)
	}
	sort.Slice(cs.pending, func(i, j int) bool { return cs.pending[i].seq < cs.pending[j].seq })
	lastSeq := int64(0)
	for _, p := range cs.pending {
		if p.seq > seq && p.seq != lastSeq {
			wc.enqueueRaw(p.raw)
			lastSeq = p.seq
		}
	}
	overflow := cs.pendingOverflow
	cs.pending = nil
	cs.pendingOverflow = false
	cs.ready = true
	cs.seq = seq
	if overflow {
		wc.enqueueRaw(encodeResyncRequired(cs.spec.Channel, seq, "slow_consumer"))
	}
}

func (h *natsHub) prepareSub(ctx context.Context, wc *wsConn, cs *natsConnSub, nc *nats.Conn, last int64) {
	req := wsbus.ControlRequest{
		Op: "prepare", InstanceID: h.instanceID,
		MarketID: cs.spec.MarketID, AccountID: cs.spec.AccountID, Channel: cs.spec.Channel,
	}
	if last > 0 {
		l := last
		req.LastSeq = &l
	}
	resp, err := wsbus.RequestControl(nc, req, h.controlTimeout)
	if err != nil {
		h.dropSub(wc, cs)
		h.sendError(wc, cs.spec.Channel, "PUSH_UNAVAILABLE", "推送服务暂不可用，请稍后重试")
		return
	}
	switch resp.Mode {
	case "snapshot":
		if resp.Message == nil {
			h.dropSub(wc, cs)
			h.sendError(wc, cs.spec.Channel, "SUBSCRIPTION_FAILED", "订阅失败")
			return
		}
		raw, _ := json.Marshal(resp.Message)
		h.mu.Lock()
		finishSubLocked(wc, cs, [][]byte{raw}, resp.Message.Seq)
		h.mu.Unlock()
	case "replay":
		if resp.From == nil || resp.To == nil {
			h.dropSub(wc, cs)
			h.sendError(wc, cs.spec.Channel, "SUBSCRIPTION_FAILED", "订阅失败")
			return
		}
		rows, err := marketpg.ReadWSMessagesRange(ctx, h.pool, cs.key, *resp.From, *resp.To)
		if err != nil {
			h.dropSub(wc, cs)
			h.sendError(wc, cs.spec.Channel, "SUBSCRIPTION_FAILED", "订阅失败")
			return
		}
		prelude := make([][]byte, 0, len(rows))
		for _, row := range rows {
			prelude = append(prelude, encodeWSRow(row))
		}
		h.mu.Lock()
		finishSubLocked(wc, cs, prelude, *resp.To)
		h.mu.Unlock()
	case "resync_required":
		h.mu.Lock()
		cs.pending = nil
		cs.pendingOverflow = false
		cs.ready = true
		cs.seq = resp.Seq
		wc.enqueueRaw(encodeResyncRequired(cs.spec.Channel, resp.Seq, resp.Reason))
		h.mu.Unlock()
	case "error":
		h.dropSub(wc, cs)
		h.sendError(wc, cs.spec.Channel, resp.Code, resp.ErrorMessage)
	default:
		h.dropSub(wc, cs)
		h.sendError(wc, cs.spec.Channel, "SUBSCRIPTION_FAILED", "订阅失败")
	}
}

func (h *natsHub) unsubscribe(wc *wsConn, channels []string) {
	h.mu.Lock()
	var deleteKeys []string
	for _, channel := range channels {
		channel = strings.TrimSpace(channel)
		cs, ok := h.connSubs[wc][channel]
		if !ok {
			continue
		}
		if key := h.removeSubLocked(wc, cs); key != "" {
			deleteKeys = append(deleteKeys, key)
		}
	}
	h.mu.Unlock()
	h.deleteInterests(deleteKeys)
}

func (h *natsHub) resync(ctx context.Context, wc *wsConn, channels []string) {
	if len(channels) == 0 {
		channels = wc.subscribedChannels()
	}
	h.mu.Lock()
	nc := h.nc
	ready := h.ready
	h.mu.Unlock()
	for _, channel := range channels {
		channel = strings.TrimSpace(channel)
		if channel == "" {
			continue
		}
		h.mu.Lock()
		cs := h.connSubs[wc][channel]
		h.mu.Unlock()
		var spec wsstate.Spec
		if cs != nil {
			spec = cs.spec
		} else {
			var verr *wsstate.Error
			spec, verr = wsstate.ParseChannelSpec(wc.marketID, wc.accountID, channel)
			if verr != nil {
				h.sendError(wc, channel, verr.Code, verr.Message)
				continue
			}
		}
		if !ready || nc == nil {
			h.sendError(wc, channel, "PUSH_UNAVAILABLE", "推送服务暂不可用，请稍后重试")
			continue
		}
		if cs != nil {
			h.mu.Lock()
			cs.ready = false
			cs.pending = nil
			cs.pendingOverflow = false
			h.mu.Unlock()
		}
		req := wsbus.ControlRequest{
			Op: "resync", InstanceID: h.instanceID,
			MarketID: spec.MarketID, AccountID: spec.AccountID, Channel: spec.Channel,
		}
		resp, err := wsbus.RequestControl(nc, req, h.controlTimeout)
		if err != nil {
			if cs != nil {
				h.mu.Lock()
				cs.ready = true
				h.mu.Unlock()
			}
			h.sendError(wc, channel, "PUSH_UNAVAILABLE", "推送服务暂不可用，请稍后重试")
			continue
		}
		if resp.Mode == "error" {
			if cs != nil {
				h.mu.Lock()
				cs.ready = true
				h.mu.Unlock()
			}
			h.sendError(wc, channel, resp.Code, resp.ErrorMessage)
			continue
		}
		if resp.Mode != "snapshot" || resp.Message == nil {
			h.sendError(wc, channel, "RESYNC_FAILED", "重同步失败")
			continue
		}
		raw, _ := json.Marshal(resp.Message)
		if cs != nil {
			h.mu.Lock()
			finishSubLocked(wc, cs, [][]byte{raw}, resp.Message.Seq)
			h.mu.Unlock()
		} else {
			wc.enqueueRaw(raw)
		}
	}
}
