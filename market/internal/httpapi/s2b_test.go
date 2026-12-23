package httpapi

import (
	"strings"
	"testing"
)

func TestS2BAIPopulationAndParticipantsHTTP(t *testing.T) {
	env := newTestEnv(t)
	_, adminToken := env.insertUser("admin")
	_, userToken := env.insertUser("user")

	createBody := map[string]any{
		"name": "S2b 赛季", "season_no": 1, "season_label": "S1",
		"start_date": "2026-12-24", "end_date": "2026-12-25",
		"trading_days": []string{"2026-12-24", "2026-12-25"},
		"symbols":      []map[string]any{defaultSymbol()},
	}
	status, mkt, raw := env.do("POST", "/api/v1/admin/market/markets", adminToken, "", createBody)
	if status != 201 {
		t.Fatalf("create market status=%d body=%s", status, raw)
	}
	marketID := str(t, mkt["id"])

	// Unauthenticated / non-admin access denied.
	status, _, _ = env.do("GET", "/api/v1/admin/market/markets/"+marketID+"/ai-population", "", "", nil)
	if status != 401 {
		t.Fatalf("anonymous ai-population status=%d want 401", status)
	}
	status, _, _ = env.do("PUT", "/api/v1/admin/market/markets/"+marketID+"/ai-population", userToken, "", map[string]any{
		"version": 0, "targets": []map[string]any{},
	})
	if status != 403 {
		t.Fatalf("non-admin put ai-population status=%d want 403", status)
	}
	status, state, raw := env.do("GET", "/api/v1/admin/market/markets/"+marketID+"/ai-population", adminToken, "", nil)
	if status != 200 || num(t, state["version"]) != 0 || len(arr(t, state["targets"])) != 0 {
		t.Fatalf("initial ai-population status=%d body=%s", status, raw)
	}
	// PUT with optimistic lock.
	status, state, raw = env.do("PUT", "/api/v1/admin/market/markets/"+marketID+"/ai-population", adminToken, "", map[string]any{
		"version": 0,
		"targets": []map[string]any{{"identity": "retail", "style": "conservative", "count": 2}},
		"note":    "first",
	})
	if status != 200 || num(t, state["version"]) != 1 || num(t, state["applied_version"]) != 0 {
		t.Fatalf("put ai-population status=%d body=%s", status, raw)
	}
	targets := arr(t, state["targets"])
	if len(targets) != 1 {
		t.Fatalf("targets = %s", raw)
	}
	cfg := obj(t, obj(t, targets[0])["config"])
	if str(t, cfg["version"]) != "ai_constraints_v1" || num(t, cfg["initial_capital_cents"]) <= 0 {
		t.Fatalf("resolved default config = %s", raw)
	}
	status, body, raw := env.do("PUT", "/api/v1/admin/market/markets/"+marketID+"/ai-population", adminToken, "", map[string]any{
		"version": 0, "targets": []map[string]any{{"identity": "retail", "style": "conservative", "count": 1}},
	})
	if status != 409 || errCode(body) != "AI_POPULATION_CONFLICT" {
		t.Fatalf("stale version status=%d body=%s", status, raw)
	}
	status, body, raw = env.do("PUT", "/api/v1/admin/market/markets/"+marketID+"/ai-population", adminToken, "", map[string]any{
		"version": 1, "targets": []map[string]any{{"identity": "nope", "style": "conservative", "count": 1}},
	})
	if status != 422 || errCode(body) != "VALIDATION_FAILED" {
		t.Fatalf("invalid target status=%d body=%s", status, raw)
	}
	// Total count cap.
	status, body, raw = env.do("PUT", "/api/v1/admin/market/markets/"+marketID+"/ai-population", adminToken, "", map[string]any{
		"version": 1, "targets": []map[string]any{{"identity": "retail", "style": "conservative", "count": 1001}},
	})
	if status != 422 || errCode(body) != "VALIDATION_FAILED" {
		t.Fatalf("too many targets status=%d body=%s", status, raw)
	}

	// Opening the market applies the pending population at the boundary.
	status, openResp, raw := env.do("POST", "/api/v1/admin/market/markets/"+marketID+"/open", adminToken, "", map[string]any{})
	if status != 200 || openResp["status"] != "trading" {
		t.Fatalf("open status=%d body=%s", status, raw)
	}
	status, state, raw = env.do("GET", "/api/v1/admin/market/markets/"+marketID+"/ai-population", adminToken, "", nil)
	if status != 200 || num(t, state["applied_version"]) != 1 || state["applied_at"] == nil {
		t.Fatalf("applied ai-population = %s", raw)
	}
	status, participants, raw := env.do("GET", "/api/v1/admin/market/markets/"+marketID+"/ai-participants", adminToken, "", nil)
	if status != 200 || len(arr(t, participants["items"])) != 2 {
		t.Fatalf("admin ai-participants status=%d body=%s", status, raw)
	}
	names := map[string]bool{}
	for _, it := range arr(t, participants["items"]) {
		p := obj(t, it)
		names[str(t, p["name"])] = true
		if p["status"] != "active" || num(t, p["seed"]) == 0 || obj(t, p["config"])["version"] != "ai_constraints_v1" {
			t.Fatalf("ai participant row = %s", raw)
		}
	}
	if !names["AI 散户·保守型"] || !names["AI 散户·保守型 #02"] {
		t.Fatalf("ai names = %v", names)
	}
	// Public participants shows AI labels but never config / seed.
	status, publicParts, raw := env.do("GET", "/api/v1/market/"+marketID+"/participants", userToken, "", nil)
	if status != 200 || len(arr(t, publicParts["items"])) != 2 {
		t.Fatalf("participants status=%d body=%s", status, raw)
	}
	if strings.Contains(string(raw), "seed") || strings.Contains(string(raw), "config") ||
		strings.Contains(string(raw), "initial_capital") {
		t.Fatalf("public participants leaked AI config/seed: %s", raw)
	}
	// Updating targets after open does not change the effective population.
	status, state, raw = env.do("PUT", "/api/v1/admin/market/markets/"+marketID+"/ai-population", adminToken, "", map[string]any{
		"version": 1, "targets": []map[string]any{}, "note": "retire later",
	})
	if status != 200 || num(t, state["version"]) != 2 || num(t, state["applied_version"]) != 1 {
		t.Fatalf("second put ai-population = %s", raw)
	}
	status, participants, raw = env.do("GET", "/api/v1/admin/market/markets/"+marketID+"/ai-participants", adminToken, "", nil)
	if status != 200 || len(arr(t, participants["items"])) != 2 {
		t.Fatalf("mid-day targets must not apply: %s", raw)
	}
	if env.auditCount(marketID, "AI_POPULATION_UPDATED") != 2 || env.auditCount(marketID, "AI_POPULATION_APPLIED") != 1 ||
		env.auditCount(marketID, "AI_CREATED") != 2 {
		t.Fatalf("unexpected AI audit counts")
	}
	// Market without population config opens with zero AI.
	market2 := env.createOpenMarket(adminToken, []string{"2026-12-24"})
	status, participants, raw = env.do("GET", "/api/v1/admin/market/markets/"+market2+"/ai-participants", adminToken, "", nil)
	if status != 200 || len(arr(t, participants["items"])) != 0 {
		t.Fatalf("empty ai-participants status=%d body=%s", status, raw)
	}
	status, _, _ = env.do("GET", "/api/v1/admin/market/markets/00000000-0000-0000-0000-000000000000/ai-population", adminToken, "", nil)
	if status != 404 {
		t.Fatalf("unknown market ai-population status=%d want 404", status)
	}
}
