package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/puddle/v2"

	"quantsage/market/internal/marketpg"
)

func TestIsDBUnavailableErrors(t *testing.T) {
	dbErrs := []error{
		&pgconn.PgError{Code: "08006"},
		&pgconn.PgError{Code: "57P01"},
		&pgconn.PgError{Code: "57P02"},
		&pgconn.PgError{Code: "57P03"},
		&pgconn.PgError{Code: "53300"},
		fmt.Errorf("load user: %w", &pgconn.PgError{Code: "08003"}),
		puddle.ErrClosedPool,
		context.DeadlineExceeded,
		syscall.ECONNREFUSED,
		&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")},
	}
	for _, err := range dbErrs {
		if !isDBUnavailable(err) {
			t.Errorf("isDBUnavailable(%v) = false, want true", err)
		}
	}
	otherErrs := []error{
		nil,
		marketpg.ErrInvalidRequest,
		errors.New("boom"),
		&pgconn.PgError{Code: "23505"},
		&pgconn.PgError{Code: "42P01"},
	}
	for _, err := range otherErrs {
		if isDBUnavailable(err) {
			t.Errorf("isDBUnavailable(%v) = true, want false", err)
		}
	}
}

func TestAdminRoleLeasesEndpoint(t *testing.T) {
	env := newTestEnv(t)
	_, adminToken := env.insertUser("admin")
	_, userToken := env.insertUser("user")
	ctx := context.Background()
	marketID := env.createOpenMarket(adminToken, []string{"2026-12-24"})
	if _, acquired, err := marketpg.AcquireRoleLease(ctx, env.pool, "settler", marketID, 0, "settler-a", 10*time.Second); err != nil || !acquired {
		t.Fatalf("acquire settler lease: acquired=%v err=%v", acquired, err)
	}
	if _, acquired, err := marketpg.AcquireRoleLease(ctx, env.pool, "controller", "", -1, "controller-a", 10*time.Second); err != nil || !acquired {
		t.Fatalf("acquire controller lease: acquired=%v err=%v", acquired, err)
	}

	status, _, _ := env.do("GET", "/api/v1/admin/market/role-leases", "", "", nil)
	if status != 401 {
		t.Fatalf("unauthenticated role-leases status = %d want 401", status)
	}
	status, _, _ = env.do("GET", "/api/v1/admin/market/role-leases", userToken, "", nil)
	if status != 403 {
		t.Fatalf("non-admin role-leases status = %d want 403", status)
	}
	status, body, raw := env.do("GET", "/api/v1/admin/market/role-leases", adminToken, "", nil)
	if status != 200 {
		t.Fatalf("admin role-leases status=%d body=%s", status, raw)
	}
	items := arr(t, body["items"])
	if len(items) != 2 {
		t.Fatalf("role-leases items = %d want 2: %s", len(items), raw)
	}
	first := obj(t, items[0])
	if first["role"] != "controller" || first["market_id"] != marketpg.GlobalRoleMarketID ||
		num(t, first["shard_id"]) != -1 || first["leader_id"] != "controller-a" ||
		num(t, first["epoch"]) != 1 || str(t, first["expires_at"]) == "" || str(t, first["updated_at"]) == "" {
		t.Fatalf("controller lease view = %v", first)
	}
	second := obj(t, items[1])
	if second["role"] != "settler" || second["market_id"] != marketID ||
		num(t, second["shard_id"]) != 0 || second["leader_id"] != "settler-a" ||
		num(t, second["epoch"]) != 1 {
		t.Fatalf("settler lease view = %v", second)
	}
}

func TestDBUnavailableReturns503(t *testing.T) {
	env := newTestEnv(t)
	_, adminToken := env.insertUser("admin")
	_, userToken := env.insertUser("user")
	marketID := env.createOpenMarket(adminToken, []string{"2026-12-24"})
	env.join(userToken, marketID, "join-s4a")

	// Simulate PostgreSQL becoming unavailable for this API instance.
	env.pool.Close()

	status, body, raw := env.do("GET", "/api/v1/market/"+marketID+"/me/account", userToken, "", nil)
	if status != 503 || obj(t, body["error"])["code"] != "DB_UNAVAILABLE" {
		t.Fatalf("business DB-down status=%d body=%s, want 503 DB_UNAVAILABLE", status, raw)
	}
	// Auth user lookup must also map DB errors to 503 (not 401 / 500).
	status, body, raw = env.do("GET", "/api/v1/market/markets", userToken, "", nil)
	if status != 503 || obj(t, body["error"])["code"] != "DB_UNAVAILABLE" {
		t.Fatalf("auth DB-down status=%d body=%s, want 503 DB_UNAVAILABLE", status, raw)
	}
	// WebSocket upgrade auth uses the same 503 mapping before upgrading.
	status, body, raw = env.do("GET", "/api/v1/market/ws", userToken, "", nil)
	if status != 503 || obj(t, body["error"])["code"] != "DB_UNAVAILABLE" {
		t.Fatalf("ws auth DB-down status=%d body=%s, want 503 DB_UNAVAILABLE", status, raw)
	}
	status, body, raw = env.do("GET", "/readyz", "", "", nil)
	if status != 503 || body["status"] != "not_ready" {
		t.Fatalf("readyz DB-down status=%d body=%s, want 503 not_ready", status, raw)
	}
	status, _, raw = env.do("GET", "/healthz", "", "", nil)
	if status != 200 {
		t.Fatalf("healthz while DB down status=%d body=%s, want 200", status, raw)
	}
	status, _, raw = env.do("GET", "/metrics", "", "", nil)
	if status != 200 {
		t.Fatalf("metrics status=%d", status)
	}
	if !strings.Contains(string(raw), "market_http_db_unavailable_total 3\n") {
		t.Fatalf("metrics missing db_unavailable counter = 3:\n%s", raw)
	}
	if !strings.Contains(string(raw), `market_http_requests_total{method="GET",pattern="GET /readyz",status="503"}`) {
		t.Fatalf("metrics missing readyz 503 observation:\n%s", raw)
	}
}
