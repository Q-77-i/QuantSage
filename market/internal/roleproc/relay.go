package roleproc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"

	"quantsage/market/internal/marketpg"
	"quantsage/market/internal/wsbus"
	"quantsage/market/internal/wsstate"
)

// relayPublishTimeout bounds one JetStream publish attempt so a NATS outage
// that leaves an in-flight publish waiting for an ack cannot wedge the relay
// publisher loop; the message stays unpublished and is retried after reconnect.
const relayPublishTimeout = 2 * time.Second

type relayChannel struct {
	ref          marketpg.MarketChannelRef
	spec         wsstate.Spec
	state        *wsstate.State
	seq          int64
	liveSinceSeq int64
}

type relay struct {
	pool         *pgxpool.Pool
	svc          *marketpg.Service
	nc           *nats.Conn
	js           nats.JetStreamContext
	id           string
	historyLimit int
	poll         time.Duration
	sweep        time.Duration
	logger       *slog.Logger

	mu          sync.Mutex
	channels    map[string]*relayChannel
	publishWake chan struct{}
}

func runRelay(ctx context.Context, stdout, stderr io.Writer) int {
	dsn, ok := requiredEnv(stderr, "MARKET_DATABASE_URL")
	if !ok {
		return 2
	}
	natsURL, ok := requiredEnv(stderr, "MARKET_NATS_URL")
	if !ok {
		return 2
	}
	pool, ok := openPool(ctx, dsn, stdout, stderr)
	if !ok {
		return 1
	}
	defer pool.Close()
	logger := newLogger(stderr)
	id := strings.TrimSpace(os.Getenv("MARKET_RELAY_ID"))
	if id == "" {
		id = "relay-" + marketpg.NewUUID()
	}
	poll := envDurationMS("MARKET_RELAY_POLL_MS", 50*time.Millisecond)
	sweep := envDurationMS("MARKET_RELAY_SWEEP_MS", 5000*time.Millisecond)
	history := envInt("MARKET_WS_HISTORY", 256)
	nc, js, err := connectRelayNATS(ctx, natsURL, "market-relay-"+id)
	if err != nil {
		if ctx.Err() == nil {
			fmt.Fprintf(stderr, "nats unavailable: %v\n", err)
		}
		return 1
	}
	defer nc.Close()
	r := &relay{
		pool: pool, svc: marketpg.NewService(pool), nc: nc, js: js, id: id,
		historyLimit: history, poll: poll, sweep: sweep, logger: logger,
		channels: map[string]*relayChannel{}, publishWake: make(chan struct{}, 1),
	}
	lease := newSingletonLease(pool, "ws_relay", id, roleLeaseTTL(), logger)
	defer lease.releaseOnExit()
	fmt.Fprintf(stdout, "READY relay %s\n", id)
	for {
		if ctx.Err() != nil {
			return 0
		}
		if _, err := lease.lead(ctx, func(runCtx context.Context) { r.runLeader(runCtx) }); err != nil && ctx.Err() == nil {
			logger.Warn("relay lease error", "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return 0
		case <-time.After(poll):
		}
	}
}

func connectRelayNATS(ctx context.Context, url, name string) (*nats.Conn, nats.JetStreamContext, error) {
	backoff := 500 * time.Millisecond
	for {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		nc, err := wsbus.Connect(url, name)
		if err == nil {
			js, jsErr := nc.JetStream()
			if jsErr == nil {
				if streamErr := wsbus.EnsureStream(js); streamErr == nil {
					return nc, js, nil
				} else {
					err = streamErr
				}
			} else {
				err = jsErr
			}
			nc.Close()
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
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

func (r *relay) runLeader(runCtx context.Context) {
	r.mu.Lock()
	r.channels = map[string]*relayChannel{}
	r.mu.Unlock()
	sub, err := r.nc.Subscribe(wsbus.ControlSubject, func(m *nats.Msg) {
		r.handleControl(runCtx, m)
	})
	if err != nil {
		r.logger.Warn("relay control subscribe failed", "error", err.Error())
		return
	}
	defer func() { _ = sub.Unsubscribe() }()
	if data, err := json.Marshal(wsbus.Broadcast{Type: "resync_all", LeaderID: r.id, Ts: wsbus.Now()}); err == nil {
		if err := r.nc.Publish(wsbus.BroadcastSubject, data); err != nil {
			r.logger.Warn("relay broadcast resync_all failed", "error", err.Error())
		}
	}
	r.logger.Info("relay leadership acquired", "leader", r.id)
	pubCtx, cancelPub := context.WithCancel(runCtx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		r.publisherLoop(pubCtx)
	}()
	r.pollLoop(runCtx)
	cancelPub()
	wg.Wait()
	r.logger.Info("relay leadership lost", "leader", r.id)
}

func (r *relay) notifyPublish() {
	select {
	case r.publishWake <- struct{}{}:
	default:
	}
}

func (r *relay) pollLoop(ctx context.Context) {
	ticker := time.NewTicker(r.poll)
	defer ticker.Stop()
	var lastSweep, lastCleanup time.Time
	for {
		if ctx.Err() != nil {
			return
		}
		now := time.Now()
		doSweep := lastSweep.IsZero() || now.Sub(lastSweep) >= r.sweep
		if err := r.pollOnce(ctx, doSweep); err != nil && ctx.Err() == nil {
			r.logger.Warn("relay poll failed", "error", err.Error())
		}
		if doSweep {
			lastSweep = now
		}
		if lastCleanup.IsZero() || now.Sub(lastCleanup) >= 30*time.Second {
			if err := marketpg.CleanupOutbox(ctx, r.pool); err != nil && ctx.Err() == nil {
				r.logger.Warn("relay outbox cleanup failed", "error", err.Error())
			}
			if err := marketpg.CleanupWSInterests(ctx, r.pool); err != nil && ctx.Err() == nil {
				r.logger.Warn("relay interest cleanup failed", "error", err.Error())
			}
			if err := marketpg.CleanupWSMessages(ctx, r.pool); err != nil && ctx.Err() == nil {
				r.logger.Warn("relay ws message cleanup failed", "error", err.Error())
			}
			lastCleanup = now
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (r *relay) pollOnce(ctx context.Context, sweep bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	refs, err := marketpg.ActiveWSInterests(ctx, r.pool)
	if err != nil {
		return err
	}
	active := make(map[string]marketpg.MarketChannelRef, len(refs))
	for _, ref := range refs {
		active[ref.ChannelKey] = ref
	}
	for key := range r.channels {
		if _, ok := active[key]; !ok {
			delete(r.channels, key)
			r.logger.Info("relay channel deactivated", "channel_key", key)
		}
	}
	for key, ref := range active {
		if _, ok := r.channels[key]; ok {
			continue
		}
		spec, verr := wsstate.ParseChannelSpec(ref.MarketID, ref.AccountID, ref.Channel)
		if verr != nil {
			r.logger.Warn("relay activate invalid channel", "channel_key", key, "error", verr.Error())
			continue
		}
		if _, err := r.activateRefLocked(ctx, spec, ref); err != nil {
			r.logger.Warn("relay channel activation failed", "channel_key", key, "error", err.Error())
		}
	}

	rows, err := marketpg.PendingOutbox(ctx, r.pool, 500)
	if err != nil {
		return err
	}
	if len(rows) > 0 {
		dirty := r.dirtyChannelsLocked(rows)
		keys := make([]string, 0, len(dirty))
		for key := range dirty {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			ch := r.channels[key]
			if ch == nil {
				continue
			}
			if err := r.refreshChannelLocked(ctx, ch); err != nil {
				// The 5s sweep re-diffs active channels, so a failed dirty refresh
				// is not allowed to wedge the outbox queue.
				r.logger.Warn("relay refresh failed", "channel_key", key, "error", err.Error())
			}
		}
		ids := make([]int64, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, row.ID)
		}
		tx, err := r.pool.Begin(ctx)
		if err != nil {
			return err
		}
		if err := marketpg.MarkOutboxRelayedTx(ctx, tx, ids); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
	}
	if sweep {
		keys := sortedRelayKeys(r.channels)
		for _, key := range keys {
			ch := r.channels[key]
			if ch == nil {
				continue
			}
			if err := r.refreshChannelLocked(ctx, ch); err != nil && ctx.Err() == nil {
				r.logger.Warn("relay sweep refresh failed", "channel_key", key, "error", err.Error())
			}
		}
	}
	return nil
}

func sortedRelayKeys(m map[string]*relayChannel) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (r *relay) dirtyChannelsLocked(rows []marketpg.OutboxRow) map[string]bool {
	dirty := map[string]bool{}
	byMarket := map[string][]string{}
	bySymbol := map[string][]string{}
	byAccount := map[string][]string{}
	for key, ch := range r.channels {
		byMarket[ch.ref.MarketID] = append(byMarket[ch.ref.MarketID], key)
		switch ch.spec.Kind {
		case "book", "trades", "bars1m":
			symKey := ch.ref.MarketID + "|" + ch.spec.Symbol
			bySymbol[symKey] = append(bySymbol[symKey], key)
		case "private_orders", "private_account":
			accKey := ch.ref.MarketID + "|" + ch.ref.AccountID
			byAccount[accKey] = append(byAccount[accKey], key)
		}
	}
	for _, row := range rows {
		switch row.Topic {
		case marketpg.OutboxTopicMarket:
			for _, key := range byMarket[row.MarketID] {
				dirty[key] = true
			}
		case marketpg.OutboxTopicSymbol:
			for _, key := range bySymbol[row.MarketID+"|"+row.Symbol] {
				dirty[key] = true
			}
		case marketpg.OutboxTopicAccount:
			for _, key := range byAccount[row.MarketID+"|"+row.AccountID] {
				dirty[key] = true
			}
		}
	}
	return dirty
}

func (r *relay) activateRefLocked(ctx context.Context, spec wsstate.Spec, ref marketpg.MarketChannelRef) (*relayChannel, error) {
	if ch := r.channels[ref.ChannelKey]; ch != nil {
		return ch, nil
	}
	state, err := wsstate.BuildSnapshot(ctx, r.svc, spec)
	if err != nil {
		return nil, err
	}
	ch := &relayChannel{ref: ref, spec: spec, state: state}
	if _, seq, _, err := r.insertSnapshotLocked(ctx, ch); err != nil {
		return nil, err
	} else {
		ch.liveSinceSeq = seq
	}
	r.channels[ref.ChannelKey] = ch
	r.logger.Info("relay channel activated", "channel_key", ref.ChannelKey, "seq", ch.seq)
	return ch, nil
}

// insertSnapshotLocked allocates the next per-channel seq and records a
// snapshot row (published_at set; not broadcast).
func (r *relay) insertSnapshotLocked(ctx context.Context, ch *relayChannel) (int64, int64, string, error) {
	dataBytes, err := json.Marshal(ch.state.SnapshotData)
	if err != nil {
		return 0, 0, "", err
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return 0, 0, "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	seq, err := marketpg.NextWSChannelSeqTx(ctx, tx, ch.ref)
	if err != nil {
		return 0, 0, "", err
	}
	id, created, err := marketpg.InsertWSMessageTx(ctx, tx, ch.ref.MarketID, ch.ref, seq, "snapshot", dataBytes, true)
	if err != nil {
		return 0, 0, "", err
	}
	if err := marketpg.TrimWSChannelHistoryTx(ctx, tx, ch.ref.ChannelKey, seq, r.historyLimit); err != nil {
		return 0, 0, "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, "", err
	}
	ch.seq = seq
	return id, seq, wsbus.FormatTime(created), nil
}

func (r *relay) refreshChannelLocked(ctx context.Context, ch *relayChannel) error {
	trial := ch.state.Clone()
	changed, delta, err := wsstate.Refresh(ctx, r.svc, trial)
	if err != nil {
		return err
	}
	if !changed {
		return nil
	}
	dataBytes, err := json.Marshal(delta)
	if err != nil {
		return err
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	seq, err := marketpg.NextWSChannelSeqTx(ctx, tx, ch.ref)
	if err != nil {
		return err
	}
	if _, _, err := marketpg.InsertWSMessageTx(ctx, tx, ch.ref.MarketID, ch.ref, seq, "delta", dataBytes, false); err != nil {
		return err
	}
	if err := marketpg.TrimWSChannelHistoryTx(ctx, tx, ch.ref.ChannelKey, seq, r.historyLimit); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	ch.state = trial
	ch.seq = seq
	r.notifyPublish()
	return nil
}

func (r *relay) handleControl(ctx context.Context, m *nats.Msg) {
	if ctx.Err() != nil {
		return
	}
	var req wsbus.ControlRequest
	if err := json.Unmarshal(m.Data, &req); err != nil {
		r.respondControl(m, wsbus.ControlResponse{Mode: "error", Code: "INVALID_REQUEST", ErrorMessage: "控制请求不是合法 JSON"})
		return
	}
	r.mu.Lock()
	resp := r.handleControlLocked(ctx, &req)
	r.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	r.respondControl(m, resp)
}

func (r *relay) respondControl(m *nats.Msg, resp wsbus.ControlResponse) {
	data, err := json.Marshal(resp)
	if err != nil {
		return
	}
	_ = m.Respond(data)
}

func controlError(code, message string) wsbus.ControlResponse {
	return wsbus.ControlResponse{Mode: "error", Code: code, ErrorMessage: message}
}

func (r *relay) handleControlLocked(ctx context.Context, req *wsbus.ControlRequest) wsbus.ControlResponse {
	if req.Op != "prepare" && req.Op != "resync" {
		return controlError("VALIDATION_FAILED", "未知控制操作")
	}
	if _, err := marketpg.UUIDString(req.MarketID); err != nil {
		return controlError("VALIDATION_FAILED", "market_id 不是合法 UUID")
	}
	if req.AccountID != "" {
		if _, err := marketpg.UUIDString(req.AccountID); err != nil {
			return controlError("VALIDATION_FAILED", "account_id 不是合法 UUID")
		}
	}
	spec, verr := wsstate.ParseChannelSpec(req.MarketID, req.AccountID, req.Channel)
	if verr != nil {
		return controlError(verr.Code, verr.Message)
	}
	ref := marketpg.MarketChannelRef{
		ChannelKey: spec.Key, MarketID: req.MarketID, AccountID: req.AccountID, Channel: req.Channel,
	}
	ch, err := r.activateRefLocked(ctx, spec, ref)
	if err != nil {
		if errors.Is(err, marketpg.ErrNotFound) {
			switch spec.Kind {
			case "private_orders", "private_account":
				return controlError("ACCOUNT_NOT_FOUND", "账户不存在")
			case "market_status":
				return controlError("MARKET_NOT_FOUND", "市场不存在")
			default:
				return controlError("SYMBOL_NOT_FOUND", "标的不存在: "+spec.Symbol)
			}
		}
		return controlError("SUBSCRIPTION_FAILED", "订阅失败")
	}
	if err := r.refreshChannelLocked(ctx, ch); err != nil {
		r.logger.Warn("relay control refresh failed", "channel_key", ref.ChannelKey, "error", err.Error())
		return controlError("SUBSCRIPTION_FAILED", "订阅失败")
	}
	if req.Op == "resync" {
		_, seq, ts, err := r.insertSnapshotLocked(ctx, ch)
		if err != nil {
			return controlError("RESYNC_FAILED", "重同步失败")
		}
		dataBytes, _ := json.Marshal(ch.state.SnapshotData)
		msg := wsbus.NewMessage("snapshot", ch.ref.Channel, seq, ts, dataBytes)
		return wsbus.ControlResponse{Mode: "snapshot", Message: &msg}
	}
	if req.LastSeq == nil || *req.LastSeq <= 0 {
		dataBytes, _ := json.Marshal(ch.state.SnapshotData)
		msg := wsbus.NewMessage("snapshot", ch.ref.Channel, ch.seq, wsbus.Now(), dataBytes)
		return wsbus.ControlResponse{Mode: "snapshot", Message: &msg}
	}
	last := *req.LastSeq
	if last > ch.seq {
		return wsbus.ControlResponse{Mode: "resync_required", Reason: "last_seq_ahead", Seq: ch.seq}
	}
	if last < ch.liveSinceSeq {
		return wsbus.ControlResponse{Mode: "resync_required", Reason: "history_unavailable", Seq: ch.seq}
	}
	oldest, err := marketpg.WSHistoryBounds(ctx, r.pool, ch.ref.ChannelKey)
	if err != nil {
		return controlError("SUBSCRIPTION_FAILED", "订阅失败")
	}
	if oldest > 0 && last < oldest-1 {
		return wsbus.ControlResponse{Mode: "resync_required", Reason: "history_expired", Seq: ch.seq}
	}
	from, to := last, ch.seq
	return wsbus.ControlResponse{Mode: "replay", From: &from, To: &to}
}

func (r *relay) publisherLoop(ctx context.Context) {
	backoff := 100 * time.Millisecond
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.publishWake:
		case <-ticker.C:
		}
		for {
			if ctx.Err() != nil {
				return
			}
			n, err := r.publishOnce(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				r.logger.Warn("relay publish failed", "error", err.Error())
				select {
				case <-ctx.Done():
					return
				case <-time.After(backoff):
				}
				if backoff < 2*time.Second {
					backoff *= 2
					if backoff > 2*time.Second {
						backoff = 2 * time.Second
					}
				}
				break
			}
			backoff = 100 * time.Millisecond
			if n < 200 {
				break
			}
		}
	}
}

func (r *relay) publishOnce(ctx context.Context) (int, error) {
	rows, err := marketpg.PendingWSMessages(ctx, r.pool, 200)
	if err != nil {
		return 0, err
	}
	published := 0
	for _, row := range rows {
		if ctx.Err() != nil {
			return published, ctx.Err()
		}
		msg := wsbus.NewMessage(row.Type, row.Channel, row.Seq, wsbus.FormatTime(row.CreatedAt), row.Data)
		msgBytes, err := json.Marshal(msg)
		if err != nil {
			_ = marketpg.RecordWSMessagePublishFailure(context.Background(), r.pool, row.ID, err.Error())
			return published, err
		}
		envBytes, err := json.Marshal(wsbus.Envelope{MarketID: row.MarketID, ChannelKey: row.ChannelKey, Message: msgBytes})
		if err != nil {
			_ = marketpg.RecordWSMessagePublishFailure(context.Background(), r.pool, row.ID, err.Error())
			return published, err
		}
		nmsg := &nats.Msg{
			Subject: wsbus.SubjectForMarket(row.MarketID),
			Data:    envBytes,
			Header:  nats.Header{},
		}
		nmsg.Header.Set("Nats-Msg-Id", wsbus.MsgIDPrefix+row.MarketID+"-"+strconv.FormatInt(row.ID, 10))
		pubCtx, cancel := context.WithTimeout(ctx, relayPublishTimeout)
		_, err = r.js.PublishMsg(nmsg, nats.Context(pubCtx))
		cancel()
		if err != nil {
			_ = marketpg.RecordWSMessagePublishFailure(context.Background(), r.pool, row.ID, err.Error())
			return published, err
		}
		if err := marketpg.MarkWSMessagePublished(ctx, r.pool, row.ID); err != nil {
			return published, err
		}
		published++
	}
	return published, nil
}
