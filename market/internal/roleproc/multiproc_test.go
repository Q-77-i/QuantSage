package roleproc

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"quantsage/market/internal/marketpg"
)

const mpTestSecret = "0123456789abcdef0123456789abcdef"

// TestRoleChild is the subprocess helper that runs one market-core role in a
// separate OS process (same entrypoint package as cmd/market-core).
func TestRoleChild(t *testing.T) {
	if os.Getenv("MARKET_ROLE_CHILD") != "1" {
		t.Skip("role child helper")
	}
	role := os.Getenv("MARKET_ROLE_CHILD_NAME")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	code := Run(ctx, role, os.Stdout, os.Stderr)
	if code != 0 {
		os.Exit(code)
	}
}

type mpEnv struct {
	t        *testing.T
	admin    *pgxpool.Pool
	pool     *pgxpool.Pool
	dbURL    string
	dbName   string
	adminID  int64
	userA    int64
	userB    int64
	tokAdm   string
	tokA     string
	tokB     string
	mu       sync.Mutex
	children []*childProc
}

func newMPEnv(t *testing.T) *mpEnv {
	t.Helper()
	adminURL := os.Getenv("MARKET_TEST_DATABASE_URL")
	if adminURL == "" {
		t.Skip("MARKET_TEST_DATABASE_URL not set; skipping multi-process integration test")
	}
	ctx := context.Background()
	adminPool, err := pgxpool.New(ctx, adminURL)
	if err != nil {
		t.Fatalf("connect admin db: %v", err)
	}
	var suffix [6]byte
	_, _ = rand.Read(suffix[:])
	dbName := "qs_market_mp_test_" + time.Now().UTC().Format("20060102150405") + "_" + hex.EncodeToString(suffix[:])
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{dbName}.Sanitize()); err != nil {
		adminPool.Close()
		t.Fatalf("create temp db: %v", err)
	}
	parsed, _ := url.Parse(adminURL)
	parsed.Path = "/" + dbName
	dbURL := parsed.String()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		adminPool.Close()
		t.Fatalf("connect temp db: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS public.users (
			id BIGSERIAL PRIMARY KEY,
			email TEXT UNIQUE,
			role TEXT NOT NULL DEFAULT 'user',
			token_version INT NOT NULL DEFAULT 0
		)`); err != nil {
		t.Fatalf("create public.users: %v", err)
	}
	if _, err := marketpg.Migrate(ctx, pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	seed := func(email, role string) (int64, string) {
		var id int64
		if err := pool.QueryRow(ctx, `INSERT INTO public.users (email, role) VALUES ($1,$2) RETURNING id`, email, role).Scan(&id); err != nil {
			t.Fatalf("insert user: %v", err)
		}
		return id, signToken(id)
	}
	adminID, tokAdm := seed("admin@mp.test", "admin")
	userA, tokA := seed("a@mp.test", "user")
	userB, tokB := seed("b@mp.test", "user")
	env := &mpEnv{t: t, admin: adminPool, pool: pool, dbURL: dbURL, dbName: dbName,
		adminID: adminID, userA: userA, userB: userB, tokAdm: tokAdm, tokA: tokA, tokB: tokB}
	t.Cleanup(func() {
		env.killAll()
		pool.Close()
		dropCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _ = adminPool.Exec(dropCtx, "DROP DATABASE IF EXISTS "+pgx.Identifier{dbName}.Sanitize()+" WITH (FORCE)")
		adminPool.Close()
	})
	return env
}

func signToken(userID int64) string {
	header := []byte(`{"alg":"HS256","typ":"JWT"}`)
	payload, _ := json.Marshal(map[string]any{
		"sub": strconv.FormatInt(userID, 10), "ver": 0,
		"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(), "rem": true,
	})
	input := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, []byte(mpTestSecret))
	_, _ = mac.Write([]byte(input))
	return input + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

type childProc struct {
	env    *mpEnv
	role   string
	cmd    *exec.Cmd
	pid    int
	url    string
	id     string
	once   sync.Once
	exited chan struct{}
}

func (e *mpEnv) startChild(role string, extra map[string]string) *childProc {
	e.t.Helper()
	env := append(os.Environ(),
		"MARKET_ROLE_CHILD=1",
		"MARKET_ROLE_CHILD_NAME="+role,
		"MARKET_DATABASE_URL="+e.dbURL,
		"JWT_SECRET="+mpTestSecret,
		"MARKET_LOG_SILENT=1",
	)
	for k, v := range extra {
		env = append(env, k+"="+v)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestRoleChild$")
	cmd.Env = env
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		e.t.Fatalf("stdout pipe: %v", err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		e.t.Fatalf("start %s child: %v", role, err)
	}
	cp := &childProc{env: e, role: role, cmd: cmd, pid: cmd.Process.Pid, exited: make(chan struct{})}
	lines := make(chan string, 32)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				e.t.Fatalf("%s child exited before READY", role)
			}
			if strings.HasPrefix(line, "READY "+role) {
				fields := strings.Fields(line)
				if role == "api" {
					if len(fields) < 3 {
						e.t.Fatalf("bad READY line %q", line)
					}
					cp.url = fields[2]
				} else if len(fields) >= 3 {
					cp.id = fields[2]
				}
				e.mu.Lock()
				e.children = append(e.children, cp)
				e.mu.Unlock()
				return cp
			}
		case <-deadline:
			_ = cmd.Process.Kill()
			e.t.Fatalf("%s child READY timeout", role)
		}
	}
}

func (c *childProc) kill() time.Duration {
	start := time.Now()
	c.once.Do(func() {
		if c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
		_ = c.cmd.Wait()
		close(c.exited)
	})
	return time.Since(start)
}

func (e *mpEnv) killAll() {
	e.mu.Lock()
	children := append([]*childProc{}, e.children...)
	e.children = nil
	e.mu.Unlock()
	for _, c := range children {
		c.kill()
	}
}

type apiResp struct {
	status int
	body   map[string]any
	raw    []byte
}

func apiDo(t *testing.T, base, method, path, token, idem string, body any) apiResp {
	t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, base+path, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if idem != "" {
		req.Header.Set("Idempotency-Key", idem)
	}
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var parsed map[string]any
	_ = json.Unmarshal(raw, &parsed)
	return apiResp{status: resp.StatusCode, body: parsed, raw: raw}
}

func waitFor(t *testing.T, timeout time.Duration, desc string, fn func() (bool, error)) time.Duration {
	t.Helper()
	start := time.Now()
	deadline := start.Add(timeout)
	for {
		ok, err := fn()
		if err != nil {
			t.Fatalf("%s: %v", desc, err)
		}
		if ok {
			return time.Since(start)
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s after %s", desc, timeout)
		}
		time.Sleep(40 * time.Millisecond)
	}
}

func numOf(t *testing.T, m map[string]any, key string) int64 {
	t.Helper()
	v, ok := m[key].(float64)
	if !ok {
		t.Fatalf("field %s missing/not number in %v", key, m)
	}
	return int64(v)
}

func objOf(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("want object got %T", v)
	}
	return m
}

func TestLocalMultiProcessRolesAndFaultRecovery(t *testing.T) {
	env := newMPEnv(t)
	ctx := context.Background()
	api1 := env.startChild("api", map[string]string{
		"MARKET_LOCAL_WORKER":        "0",
		"MARKET_HTTP_ADDR":           "127.0.0.1:0",
		"MARKET_CLOSE_WAIT_MS":       "15000",
		"MARKET_WS_POLL_INTERVAL_MS": "100",
		"MARKET_LOG_SILENT":          "1",
	})
	engine1 := env.startChild("engine", map[string]string{
		"MARKET_ENGINE_ID":      "engine-1",
		"MARKET_LEASE_TTL_MS":   "1200",
		"MARKET_ENGINE_POLL_MS": "50",
		"MARKET_SNAPSHOT_EVERY": "2",
		"MARKET_LOG_SILENT":     "1",
	})
	settler1 := env.startChild("settler", map[string]string{
		"MARKET_SETTLER_ID":        "settler-1",
		"MARKET_SETTLER_POLL_MS":   "50",
		"MARKET_ROLE_LEASE_TTL_MS": "1200",
		"MARKET_LOG_SILENT":        "1",
	})
	controller1 := env.startChild("controller", map[string]string{
		"MARKET_CONTROLLER_ID":      "controller-1",
		"MARKET_CONTROLLER_POLL_MS": "50",
		"MARKET_ROLE_LEASE_TTL_MS":  "1200",
		"MARKET_LOG_SILENT":         "1",
	})
	reconciler1 := env.startChild("reconciler", map[string]string{
		"MARKET_RECONCILER_ID":         "reconciler-1",
		"MARKET_RECONCILE_INTERVAL_MS": "200",
		"MARKET_ROLE_LEASE_TTL_MS":     "1200",
		"MARKET_LOG_SILENT":            "1",
	})
	pids := map[string]int{
		"api": api1.pid, "engine": engine1.pid, "settler": settler1.pid,
		"controller": controller1.pid, "reconciler": reconciler1.pid,
	}
	seen := map[int]string{}
	for role, pid := range pids {
		if prev, dup := seen[pid]; dup {
			t.Fatalf("roles %s and %s share pid %d", prev, role, pid)
		}
		seen[pid] = role
	}
	t.Logf("[drill] 5 separate OS processes: api=%d engine=%d settler=%d controller=%d reconciler=%d",
		api1.pid, engine1.pid, settler1.pid, controller1.pid, reconciler1.pid)

	// Create and open a one-day season through the API process.
	create := map[string]any{
		"name": "S1e 多进程演练", "season_no": 1, "season_label": "S1e",
		"start_date": "2026-12-24", "end_date": "2026-12-24",
		"trading_days": []string{"2026-12-24"},
		"symbols": []map[string]any{{
			"symbol": "600519", "display_name": "贵州茅台", "shard_id": 0,
			"prev_close": 150000, "issued_shares": 1000000, "float_shares": 1000000,
		}},
	}
	r := apiDo(t, api1.url, "POST", "/api/v1/admin/market/markets", env.tokAdm, "", create)
	if r.status != 201 {
		t.Fatalf("create market status=%d body=%s", r.status, r.raw)
	}
	marketID := r.body["id"].(string)
	r = apiDo(t, api1.url, "POST", "/api/v1/admin/market/markets/"+marketID+"/open", env.tokAdm, "", map[string]any{})
	if r.status != 200 {
		t.Fatalf("open market status=%d body=%s", r.status, r.raw)
	}
	r = apiDo(t, api1.url, "POST", "/api/v1/market/"+marketID+"/accounts", env.tokA, "mp-join-a", nil)
	if r.status != 201 {
		t.Fatalf("join A status=%d body=%s", r.status, r.raw)
	}
	r = apiDo(t, api1.url, "POST", "/api/v1/market/"+marketID+"/accounts", env.tokB, "mp-join-b", nil)
	if r.status != 201 {
		t.Fatalf("join B status=%d body=%s", r.status, r.raw)
	}
	acctB := r.body["account_id"].(string)
	r = apiDo(t, api1.url, "POST", "/api/v1/admin/market/markets/"+marketID+"/adjustment-requests", env.tokAdm, "mp-stock-b", map[string]any{
		"target_account_id": acctB, "asset_type": "STOCK", "symbol": "600519",
		"delta_cents": 1000, "reason": "S1e 演练初始库存",
	})
	if r.status != 201 {
		t.Fatalf("stock adjustment status=%d body=%s", r.status, r.raw)
	}

	submit := func(cid, token, side string, price int64) string {
		t.Helper()
		res := apiDo(t, api1.url, "POST", "/api/v1/market/"+marketID+"/orders", token, "", map[string]any{
			"client_order_id": cid, "symbol": "600519", "side": side,
			"order_type": "limit", "tif": "day", "price": price, "qty": 100,
		})
		if res.status != 201 {
			t.Fatalf("submit %s status=%d body=%s", cid, res.status, res.raw)
		}
		return res.body["order_id"].(string)
	}
	orderStatus := func(orderID, token string) string {
		res := apiDo(t, api1.url, "GET", "/api/v1/market/orders/"+orderID, token, "", nil)
		if res.status != 200 {
			return ""
		}
		s, _ := res.body["status"].(string)
		return s
	}
	waitPendingZero := func(desc string) time.Duration {
		return waitFor(t, 10*time.Second, desc, func() (bool, error) {
			var cmds, tasks int64
			if err := env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.engine_commands WHERE market_id=$1 AND status='pending'`, marketID).Scan(&cmds); err != nil {
				return false, err
			}
			if err := env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.settlement_tasks WHERE market_id=$1 AND status='pending'`, marketID).Scan(&tasks); err != nil {
				return false, err
			}
			return cmds == 0 && tasks == 0, nil
		})
	}

	// Trade 1: A buys 100 @150000, B sells 100 @150000.
	buy1 := submit("mp-buy-1", env.tokA, "buy", 150000)
	sell1 := submit("mp-sell-1", env.tokB, "sell", 150000)
	waitFor(t, 10*time.Second, "trade 1 filled", func() (bool, error) {
		return orderStatus(buy1, env.tokA) == "filled" && orderStatus(sell1, env.tokB) == "filled", nil
	})
	waitPendingZero("trade 1 settled")
	waitFor(t, 8*time.Second, "reconciler role run", func() (bool, error) {
		var n int
		if err := env.pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM market.reconciliation_runs
			WHERE market_id=$1 AND status='passed' AND triggered_by LIKE 'reconciler:%'`, marketID).Scan(&n); err != nil {
			return false, err
		}
		return n > 0, nil
	})

	// Drill 1: kill the engine process while a new command is queued.
	engine1.kill()
	killEngineAt := time.Now()
	buy2 := submit("mp-buy-2", env.tokA, "buy", 149000)
	time.Sleep(250 * time.Millisecond)
	if st := orderStatus(buy2, env.tokA); st != "queued" {
		t.Fatalf("expected queued order while engine is down, got %q", st)
	}
	engine2 := env.startChild("engine", map[string]string{
		"MARKET_ENGINE_ID":      "engine-2",
		"MARKET_LEASE_TTL_MS":   "1200",
		"MARKET_ENGINE_POLL_MS": "50",
		"MARKET_SNAPSHOT_EVERY": "2",
		"MARKET_LOG_SILENT":     "1",
	})
	recoverEngine := waitFor(t, 10*time.Second, "engine recovery processed queued order", func() (bool, error) {
		return orderStatus(buy2, env.tokA) == "open", nil
	})
	var journalCount, maxSeq int64
	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*)::bigint, COALESCE(MAX(seq),0)::bigint FROM market.engine_journal
		WHERE market_id=$1 AND shard_id=0`, marketID).Scan(&journalCount, &maxSeq); err != nil {
		t.Fatalf("journal stats: %v", err)
	}
	if journalCount != maxSeq {
		t.Fatalf("journal not contiguous: count=%d max_seq=%d", journalCount, maxSeq)
	}
	var snapCount int
	if err := env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.engine_snapshots WHERE market_id=$1 AND shard_id=0`, marketID).Scan(&snapCount); err != nil {
		t.Fatalf("snapshot count: %v", err)
	}
	t.Logf("[drill] engine killed pid=%d; replacement engine pid=%d (id=%s); queued order processed in %s (since kill %s); journal=%d contiguous, snapshots=%d",
		engine1.pid, engine2.pid, engine2.id, recoverEngine, time.Since(killEngineAt), maxSeq, snapCount)

	// Drill 2: kill the settler process while a trade awaits settlement.
	settler1.kill()
	settlerKillAt := time.Now()
	sell2 := submit("mp-sell-2", env.tokB, "sell", 149000)
	waitFor(t, 10*time.Second, "trade 2 waits for settlement", func() (bool, error) {
		if orderStatus(sell2, env.tokB) != "filled" {
			return false, nil
		}
		var pending int
		if err := env.pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM market.settlement_tasks
			WHERE market_id=$1 AND status='pending'`, marketID).Scan(&pending); err != nil {
			return false, err
		}
		return pending > 0, nil
	})
	settler2 := env.startChild("settler", map[string]string{
		"MARKET_SETTLER_ID":        "settler-2",
		"MARKET_SETTLER_POLL_MS":   "50",
		"MARKET_ROLE_LEASE_TTL_MS": "1200",
		"MARKET_LOG_SILENT":        "1",
	})
	recoverSettler := waitPendingZero("settler recovery drained pending tasks")
	t.Logf("[drill] settler killed pid=%d; replacement settler pid=%d (id=%s); pending settlement drained in %s (since kill %s)",
		settler1.pid, settler2.pid, settler2.id, recoverSettler, time.Since(settlerKillAt))
	// Reconcile immediately after both restarts: must be zero differences.
	r = apiDo(t, api1.url, "POST", "/api/v1/admin/market/markets/"+marketID+"/reconcile", env.tokAdm, "", nil)
	if r.status != 200 || r.body["passed"] != true {
		t.Fatalf("post-recovery reconcile failed status=%d body=%s", r.status, r.raw)
	}

	// Drill 3: kill the API process; committed state must remain readable from a new API process.
	api1.kill()
	apiKillAt := time.Now()
	api2 := env.startChild("api", map[string]string{
		"MARKET_LOCAL_WORKER":        "0",
		"MARKET_HTTP_ADDR":           "127.0.0.1:0",
		"MARKET_CLOSE_WAIT_MS":       "15000",
		"MARKET_WS_POLL_INTERVAL_MS": "100",
		"MARKET_LOG_SILENT":          "1",
	})
	apiRecover := time.Since(apiKillAt)
	if api2.url == api1.url {
		t.Fatalf("new API process should bind a new port: %s", api2.url)
	}
	r = apiDo(t, api2.url, "GET", "/api/v1/market/"+marketID+"/me/account", env.tokA, "", nil)
	if r.status != 200 || numOf(t, r.body, "cash_available_cents") != 70_092_525 {
		t.Fatalf("A account after API restart status=%d body=%s", r.status, r.raw)
	}
	r = apiDo(t, api2.url, "GET", "/api/v1/market/"+marketID+"/me/positions", env.tokA, "", nil)
	if r.status != 200 || len(r.body["items"].([]any)) != 1 {
		t.Fatalf("A positions after API restart status=%d body=%s", r.status, r.raw)
	}
	posA := objOf(t, r.body["items"].([]any)[0])
	if numOf(t, posA, "total_qty") != 200 || numOf(t, posA, "locked_qty") != 200 {
		t.Fatalf("A position after trades: %s", r.raw)
	}
	r = apiDo(t, api2.url, "GET", "/api/v1/market/"+marketID+"/me/account", env.tokB, "", nil)
	if r.status != 200 || numOf(t, r.body, "cash_available_cents") != 129_877_575 {
		t.Fatalf("B account after API restart status=%d body=%s", r.status, r.raw)
	}
	var ledgerCount int
	if err := env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.ledger_entries le JOIN market.ledger_tx lt ON lt.id=le.tx_id WHERE lt.market_id=$1`, marketID).Scan(&ledgerCount); err != nil {
		t.Fatalf("ledger count: %v", err)
	}
	t.Logf("[drill] api killed pid=%d; replacement api pid=%d ready+serving in %s; persisted state readable (ledger_entries=%d)",
		api1.pid, api2.pid, apiRecover, ledgerCount)

	// Daily close flows through API -> engine + settler -> controller finalize.
	closeStart := time.Now()
	r = apiDo(t, api2.url, "POST", "/api/v1/admin/market/markets/"+marketID+"/close", env.tokAdm, "", nil)
	closeElapsed := time.Since(closeStart)
	if r.status != 200 {
		t.Fatalf("remote close status=%d body=%s", r.status, r.raw)
	}
	if r.body["status"] != "closed" || r.body["phase"] != "closed" || r.body["is_last_day"] != true || r.body["freezing_at"] == nil {
		t.Fatalf("unexpected close result: %s", r.raw)
	}
	if r.body["reconciliation"] == nil || objOf(t, r.body["reconciliation"])["passed"] != true {
		t.Fatalf("close reconciliation not passed: %s", r.raw)
	}
	waitFor(t, 5*time.Second, "controller daily reconciliation run", func() (bool, error) {
		var n int
		if err := env.pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM market.reconciliation_runs
			WHERE market_id=$1 AND scope='daily' AND status='passed' AND triggered_by LIKE 'controller:%'`,
			marketID).Scan(&n); err != nil {
			return false, err
		}
		return n > 0, nil
	})
	var equityRows int
	if err := env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.account_equity_daily WHERE market_id=$1`, marketID).Scan(&equityRows); err != nil {
		t.Fatalf("equity rows: %v", err)
	}
	if equityRows != 2 {
		t.Fatalf("equity_rows = %d want 2", equityRows)
	}
	var dayStatus string
	if err := env.pool.QueryRow(ctx, `SELECT status FROM market.trading_days WHERE market_id=$1 AND trade_date='2026-12-24'`, marketID).Scan(&dayStatus); err != nil {
		t.Fatalf("trading day status: %v", err)
	}
	if dayStatus != "closed" {
		t.Fatalf("trading day status = %q", dayStatus)
	}
	t.Logf("[drill] close via API->engine/settler->controller in %s; daily reconciliation passed; equity_rows=%d; day=%s; controller pid=%d",
		closeElapsed, equityRows, dayStatus, controller1.pid)

	// Final full reconcile after close: zero differences.
	r = apiDo(t, api2.url, "POST", "/api/v1/admin/market/markets/"+marketID+"/reconcile", env.tokAdm, "", nil)
	if r.status != 200 || r.body["passed"] != true {
		t.Fatalf("final reconcile failed status=%d body=%s", r.status, r.raw)
	}
	// Keep controller / reconciler evidence explicit.
	var ctlRuns, recRuns int
	_ = env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.reconciliation_runs WHERE market_id=$1 AND triggered_by LIKE 'controller:%'`, marketID).Scan(&ctlRuns)
	_ = env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM market.reconciliation_runs WHERE market_id=$1 AND triggered_by LIKE 'reconciler:%'`, marketID).Scan(&recRuns)
	t.Logf("[drill] reconciliation runs: controller=%d reconciler=%d", ctlRuns, recRuns)
}
