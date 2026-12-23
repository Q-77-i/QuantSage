package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"quantsage/market/internal/marketpg"
)

const testSecret = "0123456789abcdef0123456789abcdef"

type testEnv struct {
	t        *testing.T
	pool     *pgxpool.Pool
	svc      *marketpg.Service
	srv      *Server
	httpSrv  *httptest.Server
	baseURL  string
	secret   []byte
	worker   *marketpg.LocalWorker
	closeAll func()
}

func newTestEnv(t *testing.T, mutators ...func(*Config)) *testEnv {
	t.Helper()
	adminURL := os.Getenv("MARKET_TEST_DATABASE_URL")
	if adminURL == "" {
		t.Skip("MARKET_TEST_DATABASE_URL not set; skipping real-PG HTTP integration test")
	}
	ctx := context.Background()
	adminPool, err := pgxpool.New(ctx, adminURL)
	if err != nil {
		t.Fatalf("connect admin db: %v", err)
	}
	if err := adminPool.Ping(ctx); err != nil {
		adminPool.Close()
		t.Fatalf("ping admin db: %v", err)
	}
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		adminPool.Close()
		t.Fatalf("rand: %v", err)
	}
	dbName := "qs_market_http_test_" + time.Now().UTC().Format("20060102150405") + "_" + hex.EncodeToString(suffix[:])
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{dbName}.Sanitize()); err != nil {
		adminPool.Close()
		t.Fatalf("create temp database: %v", err)
	}
	parsed, err := url.Parse(adminURL)
	if err != nil {
		adminPool.Close()
		t.Fatalf("parse MARKET_TEST_DATABASE_URL: %v", err)
	}
	parsed.Path = "/" + dbName
	pool, err := pgxpool.New(ctx, parsed.String())
	if err != nil {
		adminPool.Close()
		t.Fatalf("connect temp database: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS public.users (
			id BIGSERIAL PRIMARY KEY,
			email TEXT UNIQUE,
			password_hash TEXT NOT NULL DEFAULT '',
			created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			token_version INT NOT NULL DEFAULT 0,
			role TEXT NOT NULL DEFAULT 'user'
		);
		CREATE TABLE IF NOT EXISTS public.strategies (
			id UUID PRIMARY KEY, user_id BIGINT NOT NULL, name TEXT NOT NULL, code TEXT NOT NULL,
			params JSONB NOT NULL DEFAULT '{}'::jsonb, version INT NOT NULL DEFAULT 1,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now(), updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
		);
		CREATE TABLE IF NOT EXISTS public.strategy_versions (
			id UUID PRIMARY KEY, strategy_id UUID NOT NULL, version_no INT NOT NULL,
			name TEXT NOT NULL, code TEXT NOT NULL, params JSONB NOT NULL DEFAULT '{}'::jsonb,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now()
		);
		CREATE TABLE IF NOT EXISTS public.backtest_runs (
			id UUID PRIMARY KEY, user_id BIGINT NOT NULL, created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			request JSONB NOT NULL, report JSONB NOT NULL, strategy_id UUID, strategy_version INT, task_id UUID
		);
		CREATE TABLE IF NOT EXISTS public.tasks (
			id UUID PRIMARY KEY, user_id BIGINT, kind TEXT, status TEXT,
			request JSONB NOT NULL DEFAULT '{}'::jsonb, progress JSONB NOT NULL DEFAULT '{}'::jsonb
		)`); err != nil {
		pool.Close()
		adminPool.Close()
		t.Fatalf("create public tables: %v", err)
	}
	if _, err := marketpg.Migrate(ctx, pool); err != nil {
		pool.Close()
		adminPool.Close()
		t.Fatalf("migrate: %v", err)
	}
	worker := marketpg.NewLocalWorker(pool)
	cfg := Config{
		Pool:           pool,
		JWTSecret:      []byte(testSecret),
		CORSOrigins:    []string{"http://127.0.0.1:3001"},
		WSHistory:      256,
		WSPollInterval: 20 * time.Millisecond,
		WSHeartbeat:    5 * time.Second,
		Drain:          worker.Drain,
		Logger:         slog.New(slog.NewJSONHandler(io.Discard, nil)),
	}
	for _, m := range mutators {
		m(&cfg)
	}
	srv, err := NewServer(cfg)
	if err != nil {
		pool.Close()
		adminPool.Close()
		t.Fatalf("new server: %v", err)
	}
	httpSrv := httptest.NewServer(srv.Handler())
	env := &testEnv{
		t: t, pool: pool, svc: marketpg.NewService(pool), srv: srv, httpSrv: httpSrv,
		baseURL: httpSrv.URL, secret: []byte(testSecret), worker: worker,
	}
	env.closeAll = func() {
		httpSrv.Close()
		srv.Close()
		pool.Close()
		dropCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _ = adminPool.Exec(dropCtx, "DROP DATABASE IF EXISTS "+pgx.Identifier{dbName}.Sanitize()+" WITH (FORCE)")
		adminPool.Close()
	}
	t.Cleanup(env.closeAll)
	return env
}

func (e *testEnv) insertUser(role string) (int64, string) {
	e.t.Helper()
	var b [4]byte
	_, _ = rand.Read(b[:])
	email := fmt.Sprintf("%s-%s@example.com", role, hex.EncodeToString(b[:]))
	var id int64
	if err := e.pool.QueryRow(context.Background(), `
		INSERT INTO public.users (email, role) VALUES ($1, $2) RETURNING id`, email, role).Scan(&id); err != nil {
		e.t.Fatalf("insert user: %v", err)
	}
	token, err := signSessionToken(e.secret, id, 0, time.Now(), time.Hour)
	if err != nil {
		e.t.Fatalf("sign token: %v", err)
	}
	return id, token
}

func (e *testEnv) do(method, path, token, idem string, body any) (int, map[string]any, []byte) {
	e.t.Helper()
	return e.doRaw(method, path, token, idem, body, nil)
}

func (e *testEnv) doRaw(method, path, token, idem string, body any, headers map[string]string) (int, map[string]any, []byte) {
	e.t.Helper()
	var reader io.Reader
	if body != nil {
		switch v := body.(type) {
		case string:
			reader = strings.NewReader(v)
		case []byte:
			reader = bytes.NewReader(v)
		default:
			b, err := json.Marshal(body)
			if err != nil {
				e.t.Fatalf("marshal body: %v", err)
			}
			reader = bytes.NewReader(b)
		}
	}
	req, err := http.NewRequest(method, e.baseURL+path, reader)
	if err != nil {
		e.t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.AddCookie(&http.Cookie{Name: "qs_session", Value: token})
	}
	if idem != "" {
		req.Header.Set("Idempotency-Key", idem)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := e.httpSrv.Client().Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatalf("read body: %v", err)
	}
	var parsed map[string]any
	_ = json.Unmarshal(raw, &parsed)
	return resp.StatusCode, parsed, raw
}

func defaultSymbol() map[string]any {
	return map[string]any{
		"symbol": "600519", "display_name": "贵州茅台", "shard_id": 0,
		"prev_close": 150000, "issued_shares": 1000000, "float_shares": 1000000,
	}
}

func (e *testEnv) createOpenMarket(adminToken string, days []string, symbols ...map[string]any) string {
	e.t.Helper()
	if len(symbols) == 0 {
		symbols = []map[string]any{defaultSymbol()}
	}
	body := map[string]any{
		"name": "测试赛季", "season_no": 1, "season_label": "S1",
		"start_date": days[0], "end_date": days[len(days)-1],
		"trading_days": days, "symbols": symbols,
	}
	status, resp, raw := e.do("POST", "/api/v1/admin/market/markets", adminToken, "", body)
	if status != 201 {
		e.t.Fatalf("create market status=%d body=%s", status, raw)
	}
	id, _ := resp["id"].(string)
	if id == "" {
		e.t.Fatalf("missing market id: %s", raw)
	}
	status, resp, raw = e.do("POST", "/api/v1/admin/market/markets/"+id+"/open", adminToken, "", map[string]any{})
	if status != 200 {
		e.t.Fatalf("open market status=%d body=%s", status, raw)
	}
	if resp["status"] != "trading" || resp["phase"] != "continuous" {
		e.t.Fatalf("unexpected open state: %s", raw)
	}
	return id
}

func (e *testEnv) join(userToken, marketID, key string) map[string]any {
	e.t.Helper()
	status, resp, raw := e.do("POST", "/api/v1/market/"+marketID+"/accounts", userToken, key, nil)
	if status != 201 && status != 200 {
		e.t.Fatalf("join status=%d body=%s", status, raw)
	}
	return resp
}

func (e *testEnv) drain(marketID string) {
	e.t.Helper()
	if err := e.worker.Drain(context.Background(), marketID); err != nil {
		e.t.Fatalf("drain: %v", err)
	}
}

func (e *testEnv) submitOrder(token, marketID string, body map[string]any) (int, map[string]any, []byte) {
	e.t.Helper()
	return e.do("POST", "/api/v1/market/"+marketID+"/orders", token, "", body)
}

func (e *testEnv) auditCount(marketID, action string) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), `
		SELECT COUNT(*) FROM market.admin_audit WHERE market_id=$1 AND action=$2`,
		marketID, action).Scan(&n); err != nil {
		e.t.Fatalf("audit count: %v", err)
	}
	return n
}

func (e *testEnv) adminAuditPayload(marketID, action string) map[string]any {
	e.t.Helper()
	var raw []byte
	if err := e.pool.QueryRow(context.Background(), `
		SELECT payload FROM market.admin_audit WHERE market_id=$1 AND action=$2
		ORDER BY id DESC LIMIT 1`, marketID, action).Scan(&raw); err != nil {
		e.t.Fatalf("audit payload: %v", err)
	}
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out
}
