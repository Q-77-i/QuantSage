package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"

	"quantsage/market/internal/marketpg"
)

const maxChannelsPerConn = 32

type clientMessage struct {
	Type     string          `json:"type"`
	Channels []string        `json:"channels"`
	Channel  string          `json:"channel"`
	LastSeq  json.RawMessage `json:"last_seq"`
}

type wsConn struct {
	conn      *websocket.Conn
	marketID  string
	accountID string
	send      chan []byte
	done      chan struct{}
	metrics   *metrics
	hub       wsHub

	mu       sync.Mutex
	subs     map[string]string
	desynced bool
	closed   bool
}

func newWSConn(conn *websocket.Conn, marketID, accountID string, m *metrics) *wsConn {
	return &wsConn{
		conn: conn, marketID: marketID, accountID: accountID,
		send: make(chan []byte, 64), done: make(chan struct{}),
		metrics: m, subs: map[string]string{},
	}
}

func (wc *wsConn) setHub(h wsHub) {
	wc.mu.Lock()
	wc.hub = h
	wc.mu.Unlock()
}

func (wc *wsConn) addSubscription(channel, key string) {
	wc.mu.Lock()
	wc.subs[channel] = key
	wc.mu.Unlock()
}

func (wc *wsConn) removeSubscription(channel string) (string, bool) {
	wc.mu.Lock()
	defer wc.mu.Unlock()
	key, ok := wc.subs[channel]
	if ok {
		delete(wc.subs, channel)
	}
	return key, ok
}

func (wc *wsConn) lookupSubscription(channel string) (string, bool) {
	wc.mu.Lock()
	defer wc.mu.Unlock()
	key, ok := wc.subs[channel]
	return key, ok
}

func (wc *wsConn) subscribedChannels() []string {
	wc.mu.Lock()
	defer wc.mu.Unlock()
	out := make([]string, 0, len(wc.subs))
	for ch := range wc.subs {
		out = append(out, ch)
	}
	return out
}

func (wc *wsConn) checkChannelLimit(channel string) *apiError {
	wc.mu.Lock()
	defer wc.mu.Unlock()
	if _, ok := wc.subs[channel]; ok {
		return nil
	}
	if len(wc.subs) >= maxChannelsPerConn {
		return &apiError{Status: 429, Code: "CHANNEL_LIMIT", Message: "每连接订阅频道数已达上限"}
	}
	return nil
}

func (wc *wsConn) enqueue(msg wsMessage) {
	payload, err := json.Marshal(msg)
	if err != nil {
		return
	}
	wc.enqueueRaw(payload)
}

// enqueueRaw queues an already-serialized WS message (NATS-mode fan-out uses
// it to preserve the relay's exact payload bytes).
func (wc *wsConn) enqueueRaw(payload []byte) {
	wc.mu.Lock()
	if wc.closed {
		wc.mu.Unlock()
		return
	}
	select {
	case wc.send <- payload:
	default:
		wc.desynced = true
		wc.metrics.wsDrop()
	}
	wc.mu.Unlock()
}

func (wc *wsConn) isDesynced() bool {
	wc.mu.Lock()
	defer wc.mu.Unlock()
	if wc.desynced {
		wc.desynced = false
		return true
	}
	return false
}

func (wc *wsConn) close() {
	wc.mu.Lock()
	if !wc.closed {
		wc.closed = true
		close(wc.done)
	}
	wc.mu.Unlock()
}

func (wc *wsConn) writeLoop(ctx context.Context, s *Server) {
	heartbeat := time.NewTicker(s.cfg.WSHeartbeat)
	desyncTick := time.NewTicker(100 * time.Millisecond)
	defer heartbeat.Stop()
	defer desyncTick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-wc.done:
			return
		case payload := <-wc.send:
			wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := wc.conn.Write(wctx, websocket.MessageText, payload)
			cancel()
			if err != nil {
				wc.close()
				_ = wc.conn.CloseNow()
				return
			}
			s.metrics.wsMessage("out")
		case <-desyncTick.C:
			if wc.isDesynced() {
				h := wc.hub
				if h != nil {
					h.sendResyncRequired(wc)
				}
			}
		case <-heartbeat.C:
			hctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := wc.conn.Ping(hctx)
			cancel()
			if err != nil {
				wc.close()
				_ = wc.conn.CloseNow()
				return
			}
		}
	}
}

func parseLastSeq(raw json.RawMessage) (map[string]int64, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, true
	}
	var scalar int64
	if err := json.Unmarshal(raw, &scalar); err == nil {
		if scalar < 0 {
			return nil, false
		}
		return map[string]int64{"*": scalar}, true
	}
	var per map[string]int64
	if err := json.Unmarshal(raw, &per); err == nil {
		for _, v := range per {
			if v < 0 {
				return nil, false
			}
		}
		return per, true
	}
	return nil, false
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	marketID := strings.TrimSpace(r.URL.Query().Get("market_id"))
	if marketID == "" {
		err := s.cfg.Pool.QueryRow(r.Context(), `
			SELECT id::text FROM market.markets
			ORDER BY CASE WHEN status IN ('preopen','trading','closing_freezing') THEN 0 ELSE 1 END,
			         season_no DESC, created_at DESC, id
			LIMIT 1`).Scan(&marketID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeError(w, r, &apiError{Status: 404, Code: "MARKET_NOT_FOUND", Message: "暂无可用市场"})
				return
			}
			writeError(w, r, err)
			return
		}
	} else {
		if _, err := marketpg.UUIDString(marketID); err != nil {
			writeError(w, r, &apiError{Status: 400, Code: "VALIDATION_FAILED", Message: "market_id 不是合法 UUID"})
			return
		}
		if _, err := s.svc.GetMarket(r.Context(), marketID); err != nil {
			if errors.Is(err, marketpg.ErrNotFound) {
				writeError(w, r, &apiError{Status: 404, Code: "MARKET_NOT_FOUND", Message: "市场不存在"})
				return
			}
			writeError(w, r, err)
			return
		}
	}
	accountID := ""
	if id, err := s.svc.AccountIDForUser(r.Context(), marketID, u.ID); err == nil {
		accountID = id
	} else if !errors.Is(err, marketpg.ErrNotFound) {
		writeError(w, r, err)
		return
	}
	opts := &websocket.AcceptOptions{OriginPatterns: s.wsOriginPats}
	conn, err := websocket.Accept(w, r, opts)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	s.metrics.wsConn(1)
	defer s.metrics.wsConn(-1)

	wc := newWSConn(conn, marketID, accountID, s.metrics)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	s.hub.addConn(wc)
	go wc.writeLoop(ctx, s)

	for {
		msgType, data, err := conn.Read(ctx)
		if err != nil {
			break
		}
		if msgType != websocket.MessageText {
			continue
		}
		s.metrics.wsMessage("in")
		var cm clientMessage
		if err := json.Unmarshal(data, &cm); err != nil {
			s.hub.sendError(wc, "system", "INVALID_MESSAGE", "消息不是合法 JSON")
			continue
		}
		switch cm.Type {
		case "subscribe":
			if len(cm.Channels) == 0 {
				s.hub.sendError(wc, "system", "VALIDATION_FAILED", "channels 不能为空")
				continue
			}
			ls, ok := parseLastSeq(cm.LastSeq)
			if !ok {
				s.hub.sendError(wc, "system", "VALIDATION_FAILED", "last_seq 必须是非负整数或通道映射")
				continue
			}
			per := map[string]int64{}
			if ls != nil {
				wild := ls["*"]
				for _, ch := range cm.Channels {
					if v, exists := ls[ch]; exists {
						per[ch] = v
					} else if wild > 0 {
						per[ch] = wild
					}
				}
			}
			s.hub.subscribe(ctx, wc, marketID, accountID, cm.Channels, per)
		case "unsubscribe":
			s.hub.unsubscribe(wc, cm.Channels)
		case "resync":
			channels := cm.Channels
			if len(channels) == 0 && cm.Channel != "" {
				channels = []string{cm.Channel}
			}
			s.hub.resync(ctx, wc, channels)
		case "ping":
			wc.enqueue(wsMessage{Type: "pong", Channel: "system", Seq: 0, Ts: wsNow(), Data: map[string]any{}})
		default:
			s.hub.sendError(wc, "system", "UNKNOWN_MESSAGE", "未知消息类型: "+cm.Type)
		}
	}
	wc.close()
	cancel()
	s.hub.removeConn(wc)
}
