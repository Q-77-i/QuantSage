#!/bin/sh
# P6-Sm S3a local smoke run (SPEC §7.5).
#
# Local smoke ONLY: validates the benchmark tool chain end to end on a local
# PostgreSQL (default: the market compose instance on 127.0.0.1:5543). It is
# NOT a capacity measurement; never cite its numbers as 8C16G capacity.
#
# Usage:
#   sh market/scripts/bench/run_smoke.sh [out-dir]
# Default output: docs/private/Pn-n/P6-Sm/baseline/s3-smoke-<UTC timestamp>/
#
# Requirements: go, curl, python3, and a running PostgreSQL reachable through
# MARKET_BENCH_ADMIN_DSN (a superuser / CREATEDB role).
# Env:
#   MARKET_BENCH_ADMIN_DSN  admin PostgreSQL URL (default local compose)
#   JWT_SECRET              session secret >= 32 bytes used by seed + api
#   MARKET_BENCH_HTTP_PORT  local API port (default 18090)
#   KEEP_DB=1               keep the temporary benchmark database for debugging
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
MARKET_DIR=$(CDPATH= cd -- "$SCRIPT_DIR/../.." && pwd)
ROOT=$(CDPATH= cd -- "$MARKET_DIR/.." && pwd)
ADMIN_DSN="${MARKET_BENCH_ADMIN_DSN:-postgres://quantsage:local-dev-only@127.0.0.1:5543/quantsage_market?sslmode=disable}"
JWT_SECRET="${JWT_SECRET:-bench-smoke-secret-0123456789abcdef}"
PORT="${MARKET_BENCH_HTTP_PORT:-18090}"
STAMP=$(date -u +%Y%m%d-%H%M%S)
OUT="${1:-$ROOT/docs/private/Pn-n/P6-Sm/baseline/s3-smoke-$STAMP}"

say() { printf '%s\n' "$*"; }

mkdir -p "$OUT/bin" "$OUT/runs" "$OUT/logs"
OUT=$(CDPATH= cd -- "$OUT" && pwd)
BENCH="$OUT/bin/market-bench"
CORE="$OUT/bin/market-core"

say "→ building market-core + market-bench into $OUT/bin"
(cd "$MARKET_DIR" && go build -o "$CORE" ./cmd/market-core && go build -o "$BENCH" ./cmd/market-bench)
MARKET_BENCH_GIT_COMMIT=$(cd "$MARKET_DIR" && git rev-parse --short HEAD 2>/dev/null || true)
export MARKET_BENCH_GIT_COMMIT

PIDS=""
cleanup() {
    for pid in $PIDS; do
        kill "$pid" 2>/dev/null || true
    done
    wait 2>/dev/null || true
    if [ -f "$OUT/seed.json" ] && [ "${KEEP_DB:-0}" != "1" ]; then
        "$BENCH" cleanup --seed-file "$OUT/seed.json" >/dev/null 2>&1 || true
    fi
}
trap cleanup EXIT INT TERM

say "→ seed (symbols=3 humans=4 ai=11)"
"$BENCH" seed --admin-dsn "$ADMIN_DSN" --out-dir "$OUT" \
    --symbols 3 --humans 4 --ai-total 11 --jwt-secret "$JWT_SECRET" >"$OUT/logs/seed.log" 2>&1
DB_URL=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["database_url"])' "$OUT/seed.json")

LAST_PID=""
start_role() {
    name=$1
    shift
    env "$@" "$CORE" "$name" >"$OUT/logs/$name.log" 2>&1 &
    LAST_PID=$!
    PIDS="$PIDS $LAST_PID"
}

say "→ starting roles api/engine/settler/ai + monitor on port $PORT"
start_role api MARKET_DATABASE_URL="$DB_URL" JWT_SECRET="$JWT_SECRET" \
    MARKET_HTTP_ADDR="127.0.0.1:$PORT" MARKET_LOCAL_WORKER=0 MARKET_WS_POLL_INTERVAL_MS=100
start_role engine MARKET_DATABASE_URL="$DB_URL" MARKET_ENGINE_ID=smoke-engine \
    MARKET_ENGINE_POLL_MS=25 MARKET_SNAPSHOT_EVERY=100
start_role settler MARKET_DATABASE_URL="$DB_URL" MARKET_SETTLER_ID=smoke-settler \
    MARKET_SETTLER_POLL_MS=25
start_role ai MARKET_DATABASE_URL="$DB_URL" MARKET_AI_ID=smoke-ai MARKET_AI_POLL_MS=500
AI_PID=$LAST_PID

"$BENCH" monitor --out "$OUT/monitor.csv" --interval 1s --dsn "$DB_URL" \
    --roles api,engine,settler,ai >"$OUT/logs/monitor.log" 2>&1 &
PIDS="$PIDS $!"

i=0
until curl -fsS "http://127.0.0.1:$PORT/healthz" >/dev/null 2>&1; do
    i=$((i + 1))
    if [ "$i" -gt 50 ]; then
        say "api did not become ready; see $OUT/logs/api.log"
        exit 1
    fi
    sleep 0.2
done
sleep 2

say "→ micro (continuous, 20000 orders, depth 5)"
"$BENCH" micro --mode continuous --orders 20000 --depth 5 --out "$OUT/micro.json" >"$OUT/logs/micro.log"

say "→ replay (memory + pg, 10000 commands, snapshot tail 1000)"
"$BENCH" replay --mode memory --commands 10000 --snapshot-tail 1000 --out "$OUT/replay-memory.json" >"$OUT/logs/replay-memory.log"
"$BENCH" replay --mode pg --commands 10000 --snapshot-tail 1000 --admin-dsn "$ADMIN_DSN" --out "$OUT/replay-pg.json" >"$OUT/logs/replay-pg.log"

say "→ load ws + load http (6s, concurrency 8, mixed cancel/market/read)"
"$BENCH" load ws --seed-file "$OUT/seed.json" --base-url "http://127.0.0.1:$PORT" \
    --scenario smoke --tier t1 --tier-index 1 --conns 4 \
    --channels "book.600001,trades.600001,market.status" --duration 6s \
    --out "$OUT/runs/load-ws.json" >"$OUT/logs/load-ws.log" 2>&1 &
WS_PID=$!
"$BENCH" load http --seed-file "$OUT/seed.json" --base-url "http://127.0.0.1:$PORT" \
    --scenario smoke --tier t1 --tier-index 1 --concurrency 8 --duration 6s \
    --accounts 4 --symbols 2 --qty 100 --cancel-ratio 0.2 --market-ratio 0.15 \
    --read-ratio 0.1 --price-mode aggressive --out "$OUT/runs/load-http.json" \
    >"$OUT/logs/load-http.log" 2>&1
wait "$WS_PID" || true

curl -fsS "http://127.0.0.1:$PORT/metrics" >"$OUT/metrics-api.txt" 2>/dev/null || true
# Stop the AI load source so the pipeline can drain; summarize also waits for
# zero pending engine commands / settlement tasks before DB queries + reconcile.
kill "$AI_PID" 2>/dev/null || true
wait "$AI_PID" 2>/dev/null || true

say "→ summarize + on_demand reconcile"
"$BENCH" summarize --results-dir "$OUT" --seed-file "$OUT/seed.json" \
    --base-url "http://127.0.0.1:$PORT" --reconcile --out-dir "$OUT" >"$OUT/logs/summarize.log"

python3 - "$OUT/summary.json" <<'PY'
import json, sys
s = json.load(open(sys.argv[1], encoding="utf-8"))
rec = s.get("reconciliation") or {}
print("reconciliation:", rec.get("status"), "passed:", rec.get("passed"), "breaks:", rec.get("breaks"))
if not rec.get("passed") or rec.get("breaks", 0) != 0:
    raise SystemExit("smoke gate failed: reconciliation not passed / breaks != 0")
PY

say "smoke complete (local smoke / NOT capacity): $OUT"
say "  summary: $OUT/summary.md"
