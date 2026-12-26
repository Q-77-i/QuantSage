package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/puddle/v2"

	"quantsage/market/internal/marketpg"
)

// Config configures the market HTTP / WebSocket server.
type Config struct {
	Pool           *pgxpool.Pool
	JWTSecret      []byte
	CORSOrigins    []string
	WSHistory      int
	WSPollInterval time.Duration
	WSHeartbeat    time.Duration
	Drain          marketpg.DrainFunc
	// CloseWait bounds how long an API without an in-process Drain waits for
	// the controller process to finalize a requested daily close.
	CloseWait time.Duration
	Logger    *slog.Logger
	Now       func() time.Time
	// S4b NATS-mode WebSocket fan-out (optional; empty NATSURL keeps the S1d
	// in-process polling hub).
	NATSURL          string
	InstanceID       string
	WSControlTimeout time.Duration
	WSInterestTTL    time.Duration
}

// Server serves the login-gated market REST API and WebSocket hub.
type Server struct {
	cfg            Config
	svc            *marketpg.Service
	hub            wsHub
	metrics        *metrics
	logger         *slog.Logger
	now            func() time.Time
	allowedOrigins map[string]bool
	wsOriginPats   []string
	cancel         context.CancelFunc
}

// NewServer validates config and builds the router and WebSocket hub.
func NewServer(cfg Config) (*Server, error) {
	if cfg.Pool == nil {
		return nil, fmt.Errorf("httpapi: pool is required")
	}
	if len(cfg.JWTSecret) < 32 {
		return nil, fmt.Errorf("httpapi: JWT_SECRET must be at least 32 bytes")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	}
	if cfg.WSPollInterval <= 0 {
		cfg.WSPollInterval = 200 * time.Millisecond
	}
	if cfg.WSHistory <= 0 {
		cfg.WSHistory = 256
	}
	if cfg.WSHeartbeat <= 0 {
		cfg.WSHeartbeat = 20 * time.Second
	}
	s := &Server{
		cfg:            cfg,
		svc:            marketpg.NewService(cfg.Pool),
		metrics:        newMetrics(),
		logger:         cfg.Logger,
		now:            cfg.Now,
		allowedOrigins: map[string]bool{},
	}
	for _, o := range cfg.CORSOrigins {
		o = strings.TrimSpace(o)
		if o == "" {
			continue
		}
		s.allowedOrigins[o] = true
		u := o
		u = strings.TrimPrefix(u, "http://")
		u = strings.TrimPrefix(u, "https://")
		if u != "" {
			s.wsOriginPats = append(s.wsOriginPats, u)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	if strings.TrimSpace(cfg.NATSURL) != "" {
		nh := newNATSHub(cfg, s.svc, s.metrics, s.logger)
		s.hub = nh
		nh.start(ctx)
	} else {
		h := newHub(cfg.Pool, s.svc, cfg.WSHistory, cfg.WSPollInterval, s.metrics, s.logger)
		s.hub = h
		h.start(ctx)
	}
	return s, nil
}

// Close stops background hub goroutines.
func (s *Server) Close() {
	if s.cancel != nil {
		s.cancel()
	}
}

// Handler returns the root HTTP handler with middleware applied.
func (s *Server) Handler() http.Handler {
	return s.middleware(http.HandlerFunc(s.dispatch))
}

// Service exposes the persistence service (handy for wiring / tests).
func (s *Server) Service() *marketpg.Service { return s.svc }

// Drain runs the configured local worker as an httpapi.DrainFunc-compatible hook.
func LocalDrain(pool *pgxpool.Pool) marketpg.DrainFunc {
	w := marketpg.NewLocalWorker(pool)
	return w.Drain
}

// apiError is the uniform error envelope of SPEC §6.1.
type apiError struct {
	Status  int
	Code    string
	Message string
	Detail  any
}

func (e *apiError) Error() string { return e.Code + ": " + e.Message }

func newError(status int, code, message string) *apiError {
	return &apiError{Status: status, Code: code, Message: message}
}

type ctxKey int

const (
	ctxRequestID ctxKey = iota + 1
	ctxUser
	ctxPattern
	ctxErrorCode
)

type patternHolder struct{ pattern string }

type errorCodeHolder struct{ code string }

func setPattern(r *http.Request, pattern string) {
	if h, ok := r.Context().Value(ctxPattern).(*patternHolder); ok {
		h.pattern = pattern
	}
}

type requestIDHolder struct{ id string }

func requestIDFromContext(ctx context.Context) string {
	if h, ok := ctx.Value(ctxRequestID).(*requestIDHolder); ok {
		return h.id
	}
	return ""
}

func withRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, ctxRequestID, &requestIDHolder{id: id})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	ae := toAPIError(err)
	if h, ok := r.Context().Value(ctxErrorCode).(*errorCodeHolder); ok {
		h.code = ae.Code
	}
	detail := ae.Detail
	if detail == nil {
		detail = map[string]any{}
	}
	writeJSON(w, ae.Status, map[string]any{
		"error": map[string]any{
			"code":       ae.Code,
			"message":    ae.Message,
			"detail":     detail,
			"request_id": requestIDFromContext(r.Context()),
		},
	})
}

// isDBUnavailable reports whether err indicates PostgreSQL is unreachable or
// refusing work (connection failure, shutdown, pool closed, network timeout).
func isDBUnavailable(err error) bool {
	if err == nil {
		return false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		if strings.HasPrefix(pgErr.Code, "08") {
			return true
		}
		switch pgErr.Code {
		case "57P01", "57P02", "57P03", "53300":
			return true
		}
		return false
	}
	var connectErr *pgconn.ConnectError
	if errors.As(err, &connectErr) {
		return true
	}
	if errors.Is(err, puddle.ErrClosedPool) ||
		errors.Is(err, net.ErrClosed) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, os.ErrDeadlineExceeded) ||
		errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EPIPE) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

func toAPIError(err error) *apiError {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae
	}
	if isDBUnavailable(err) {
		return &apiError{Status: 503, Code: "DB_UNAVAILABLE", Message: "数据库暂不可用，请稍后重试"}
	}
	var sf *marketpg.SettlementFailedError
	if errors.As(err, &sf) {
		return &apiError{Status: 409, Code: "SEASON_SETTLEMENT_FAILED", Message: "赛季结算对账未通过",
			Detail: map[string]any{"run_id": sf.RunID, "breaks": sf.Breaks, "checks": sf.Checks}}
	}
	var nc *marketpg.NotCancelableError
	if errors.As(err, &nc) {
		status := strings.ToLower(string(nc.Status))
		msg := "这张订单已终态，不能撤单"
		switch status {
		case "filled":
			msg = "这张订单已成交，不能撤单"
		case "expired":
			msg = "这张订单已过期，不能撤单"
		case "rejected":
			msg = "这张订单已被拒绝，不能撤单"
		}
		return &apiError{Status: 409, Code: "ORDER_NOT_CANCELABLE", Message: msg, Detail: map[string]any{"status": status}}
	}
	switch {
	case errors.Is(err, marketpg.ErrInvalidRequest):
		return &apiError{Status: 422, Code: "VALIDATION_FAILED", Message: err.Error()}
	case errors.Is(err, marketpg.ErrConflict):
		msg := err.Error()
		if strings.Contains(msg, "CLIENT_ORDER_ID_CONFLICT") {
			return &apiError{Status: 409, Code: "CLIENT_ORDER_ID_CONFLICT", Message: "client_order_id 已使用且请求内容不一致"}
		}
		return &apiError{Status: 409, Code: "CONFLICT", Message: msg}
	case errors.Is(err, marketpg.ErrMarketState):
		return &apiError{Status: 409, Code: "MARKET_STATE_CONFLICT", Message: err.Error()}
	case errors.Is(err, marketpg.ErrClosePending):
		return &apiError{Status: 503, Code: "CLOSE_PENDING", Message: "收盘处理尚未完成，请稍后重试", Detail: map[string]any{"reason": err.Error()}}
	case errors.Is(err, marketpg.ErrAccountNotJoined):
		return &apiError{Status: 409, Code: "ACCOUNT_NOT_JOINED", Message: "尚未加入本赛季，请先开户"}
	case errors.Is(err, marketpg.ErrStrategyBindingConflict):
		return &apiError{Status: 409, Code: "STRATEGY_BINDING_CONFLICT", Message: "该账户已有不同的活跃策略绑定"}
	case errors.Is(err, marketpg.ErrAIPopulationConflict):
		return &apiError{Status: 409, Code: "AI_POPULATION_CONFLICT", Message: "AI 人群配置版本冲突，请刷新后重试"}
	case errors.Is(err, marketpg.ErrSeasonNotSettled):
		return &apiError{Status: 409, Code: "SEASON_NOT_SETTLED", Message: "赛季尚未结算"}
	case errors.Is(err, marketpg.ErrNotFound):
		return &apiError{Status: 404, Code: "NOT_FOUND", Message: err.Error()}
	default:
		return &apiError{Status: 500, Code: "INTERNAL_ERROR", Message: "服务器内部错误"}
	}
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			writeError(w, r, &apiError{Status: 400, Code: "INVALID_JSON", Message: "请求体不能为空"})
			return false
		}
		writeError(w, r, &apiError{Status: 400, Code: "INVALID_JSON", Message: "请求体不是合法 JSON: " + err.Error()})
		return false
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeError(w, r, &apiError{Status: 400, Code: "INVALID_JSON", Message: "请求体只能包含一个 JSON 对象"})
		return false
	}
	return true
}

// decodeOptionalJSON decodes a JSON body when present and ignores an empty body.
func decodeOptionalJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if r.Body == nil || r.ContentLength == 0 {
		return true
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return true
		}
		writeError(w, r, &apiError{Status: 400, Code: "INVALID_JSON", Message: "请求体不是合法 JSON: " + err.Error()})
		return false
	}
	return true
}

func requireIdempotencyKey(w http.ResponseWriter, r *http.Request) (string, bool) {
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" {
		writeError(w, r, &apiError{Status: 400, Code: "IDEMPOTENCY_KEY_REQUIRED", Message: "缺少 Idempotency-Key 请求头"})
		return "", false
	}
	if len(key) > 128 {
		writeError(w, r, &apiError{Status: 400, Code: "IDEMPOTENCY_KEY_REQUIRED", Message: "Idempotency-Key 过长"})
		return "", false
	}
	return key, true
}

func parseIntQuery(r *http.Request, name string, def, min, max int) (int, bool) {
	v := strings.TrimSpace(r.URL.Query().Get(name))
	if v == "" {
		return def, true
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < min || n > max {
		return 0, false
	}
	return n, true
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"status": "ok", "time": s.now().UTC().Format(time.RFC3339)})
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.cfg.Pool.Ping(ctx); err != nil {
		writeJSON(w, 503, map[string]any{"status": "not_ready", "error": "database unavailable"})
		return
	}
	writeJSON(w, 200, map[string]any{"status": "ready"})
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.WriteHeader(200)
	_, _ = io.WriteString(w, s.metrics.render(s.now()))
}

type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = 200
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += n
	return n, err
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap / Hijack let WebSocket upgrades and ResponseController reach the
// underlying net/http writer through the middleware wrapper.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("hijack not supported")
	}
	conn, rw, err := h.Hijack()
	if err == nil {
		w.status = http.StatusSwitchingProtocols
	}
	return conn, rw, err
}

func (s *Server) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := s.now()
		reqID := strings.TrimSpace(r.Header.Get("X-Request-ID"))
		if reqID == "" || len(reqID) > 64 {
			reqID = marketpg.NewUUID()
		}
		ph := &patternHolder{}
		eh := &errorCodeHolder{}
		ctx := withRequestID(r.Context(), reqID)
		ctx = context.WithValue(ctx, ctxPattern, ph)
		ctx = context.WithValue(ctx, ctxErrorCode, eh)
		r = r.WithContext(ctx)
		w.Header().Set("X-Request-ID", reqID)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")

		origin := r.Header.Get("Origin")
		if origin != "" && s.allowedOrigins[origin] {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Idempotency-Key, X-Request-ID")
			w.Header().Set("Access-Control-Expose-Headers", "X-Request-ID")
		}
		if r.Method == http.MethodOptions {
			if origin != "" && s.allowedOrigins[origin] {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			writeError(w, r, &apiError{Status: 403, Code: "CORS_FORBIDDEN", Message: "不允许的跨域来源"})
			return
		}
		sw := &statusWriter{ResponseWriter: w}
		defer func() {
			if rec := recover(); rec != nil {
				s.logger.Error("panic serving request", "request_id", reqID, "panic", fmt.Sprint(rec))
				if sw.status == 0 {
					writeError(w, r, &apiError{Status: 500, Code: "INTERNAL_ERROR", Message: "服务器内部错误"})
				}
			}
		}()
		next.ServeHTTP(sw, r)
		elapsed := s.now().Sub(start)
		status := sw.status
		if status == 0 {
			status = 200
		}
		pattern := ph.pattern
		if pattern == "" {
			pattern = "unmatched"
		}
		s.metrics.observe(r.Method, pattern, status, elapsed)
		if eh.code == "DB_UNAVAILABLE" {
			s.metrics.dbUnavailableInc()
		}
		s.logger.Info("http request",
			"request_id", reqID, "method", r.Method, "path", r.URL.Path,
			"pattern", pattern, "status", status, "duration_ms", elapsed.Milliseconds())
	})
}

type metricKey struct {
	method  string
	pattern string
	status  int
}

type metrics struct {
	mu                 sync.Mutex
	requests           map[metricKey]int64
	durations          map[string]float64
	durationCnt        map[string]int64
	wsActive           int64
	wsIn               int64
	wsOut              int64
	wsDropped          int64
	wsConnTotal        int64
	dbUnavailableTotal int64
}

func newMetrics() *metrics {
	return &metrics{
		requests:    map[metricKey]int64{},
		durations:   map[string]float64{},
		durationCnt: map[string]int64{},
	}
}

func (m *metrics) observe(method, pattern string, status int, d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests[metricKey{method, pattern, status}]++
	key := method + "|" + pattern
	m.durations[key] += d.Seconds()
	m.durationCnt[key]++
}

func (m *metrics) wsConn(delta int64) {
	m.mu.Lock()
	m.wsActive += delta
	if delta > 0 {
		m.wsConnTotal += delta
	}
	m.mu.Unlock()
}

func (m *metrics) wsMessage(direction string) {
	m.mu.Lock()
	if direction == "in" {
		m.wsIn++
	} else {
		m.wsOut++
	}
	m.mu.Unlock()
}

func (m *metrics) wsDrop() {
	m.mu.Lock()
	m.wsDropped++
	m.mu.Unlock()
}

func (m *metrics) dbUnavailableInc() {
	m.mu.Lock()
	m.dbUnavailableTotal++
	m.mu.Unlock()
}

func promEscape(v string) string {
	v = strings.ReplaceAll(v, `\`, `\\`)
	v = strings.ReplaceAll(v, `"`, `\"`)
	v = strings.ReplaceAll(v, "\n", `\n`)
	return v
}

func (m *metrics) render(now time.Time) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var b strings.Builder
	keys := make([]metricKey, 0, len(m.requests))
	for k := range m.requests {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].pattern != keys[j].pattern {
			return keys[i].pattern < keys[j].pattern
		}
		if keys[i].method != keys[j].method {
			return keys[i].method < keys[j].method
		}
		return keys[i].status < keys[j].status
	})
	b.WriteString("# HELP market_http_requests_total Total HTTP requests handled.\n")
	b.WriteString("# TYPE market_http_requests_total counter\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "market_http_requests_total{method=%q,pattern=%q,status=%q} %d\n",
			promEscape(k.method), promEscape(k.pattern), strconv.Itoa(k.status), m.requests[k])
	}
	b.WriteString("# HELP market_http_request_duration_seconds HTTP request latency.\n")
	b.WriteString("# TYPE market_http_request_duration_seconds summary\n")
	dkeys := make([]string, 0, len(m.durations))
	for k := range m.durations {
		dkeys = append(dkeys, k)
	}
	sort.Strings(dkeys)
	for _, k := range dkeys {
		parts := strings.SplitN(k, "|", 2)
		method, pattern := parts[0], parts[1]
		fmt.Fprintf(&b, "market_http_request_duration_seconds_sum{method=%q,pattern=%q} %g\n",
			promEscape(method), promEscape(pattern), m.durations[k])
		fmt.Fprintf(&b, "market_http_request_duration_seconds_count{method=%q,pattern=%q} %d\n",
			promEscape(method), promEscape(pattern), m.durationCnt[k])
	}
	b.WriteString("# HELP market_ws_connections_active Active WebSocket connections.\n")
	b.WriteString("# TYPE market_ws_connections_active gauge\n")
	fmt.Fprintf(&b, "market_ws_connections_active %d\n", m.wsActive)
	b.WriteString("# HELP market_ws_connections_total Total accepted WebSocket connections.\n")
	b.WriteString("# TYPE market_ws_connections_total counter\n")
	fmt.Fprintf(&b, "market_ws_connections_total %d\n", m.wsConnTotal)
	b.WriteString("# HELP market_ws_messages_total WebSocket messages by direction.\n")
	b.WriteString("# TYPE market_ws_messages_total counter\n")
	fmt.Fprintf(&b, "market_ws_messages_total{direction=\"in\"} %d\n", m.wsIn)
	fmt.Fprintf(&b, "market_ws_messages_total{direction=\"out\"} %d\n", m.wsOut)
	b.WriteString("# HELP market_ws_dropped_deltas_total Dropped WebSocket deltas for slow consumers.\n")
	b.WriteString("# TYPE market_ws_dropped_deltas_total counter\n")
	fmt.Fprintf(&b, "market_ws_dropped_deltas_total %d\n", m.wsDropped)
	b.WriteString("# HELP market_http_db_unavailable_total HTTP requests answered with 503 DB_UNAVAILABLE.\n")
	b.WriteString("# TYPE market_http_db_unavailable_total counter\n")
	fmt.Fprintf(&b, "market_http_db_unavailable_total %d\n", m.dbUnavailableTotal)
	return b.String()
}
