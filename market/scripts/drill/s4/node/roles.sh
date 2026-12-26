#!/usr/bin/env bash
# P6-Sm S4c role process manager (runs on Node A / Node B).
#
# Roles (one process per instance; PID files in $S4_HOME/run, logs in
# $S4_HOME/logs): api, engine-01 (shards 0,1), engine-23 (shards 2,3),
# settler, controller, ai, surveillance, strategy, reconciler, relay.
# Stable instance IDs are derived from S4_NODE_NAME (node-a / node-b).
# Shared runtime env is /opt/quantsage/s4/config/s4.env (mode 0600).
set -euo pipefail

S4_HOME="${S4_HOME:-/opt/quantsage/s4}"
ENV_FILE="${S4_ENV_FILE:-$S4_HOME/config/s4.env}"
BIN="${S4_BIN:-$S4_HOME/bin/market-core}"
LOG_DIR="${S4_LOG_DIR:-$S4_HOME/logs}"
RUN_DIR="${S4_RUN_DIR:-$S4_HOME/run}"

STATUS_ORDER=(api engine-01 engine-23 settler controller ai surveillance strategy reconciler relay)
START_ORDER=(controller ai surveillance strategy reconciler relay engine-01 engine-23 settler api)
STOP_ORDER=(api settler engine-01 engine-23 relay reconciler strategy surveillance ai controller)

usage() {
  cat <<'EOF'
usage: roles.sh <command> [role]

commands:
  start [role]     start all roles, or one role
  stop [role]      stop all roles (graceful SIGTERM), or one role
  restart [role]   stop then start
  status           show pid / running state for every role
  health           check the local API /healthz and /readyz
  logs <role> [n]  tail a role log (default 50 lines)

roles: api engine-01 engine-23 settler controller ai surveillance strategy reconciler relay
EOF
}

valid_role() {
  case "${1:-}" in
    api|engine-01|engine-23|settler|controller|ai|surveillance|strategy|reconciler|relay) return 0 ;;
    *) return 1 ;;
  esac
}

load_env() {
  if [[ ! -f "$ENV_FILE" ]]; then
    echo "env file missing: $ENV_FILE (run s4ctl.sh deploy first)" >&2
    exit 2
  fi
  local mode
  mode=$(stat -c '%a' "$ENV_FILE" 2>/dev/null || true)
  if [[ -n "$mode" && "$mode" != "600" ]]; then
    echo "warning: $ENV_FILE mode is $mode (expected 600)" >&2
  fi
  set -a
  # shellcheck disable=SC1090
  . "$ENV_FILE"
  set +a
  if [[ -z "${S4_NODE_NAME:-}" ]]; then
    echo "S4_NODE_NAME missing in $ENV_FILE" >&2
    exit 2
  fi
  if [[ -z "${MARKET_DATABASE_URL:-}" ]]; then
    echo "MARKET_DATABASE_URL missing in $ENV_FILE" >&2
    exit 2
  fi
}

pid_file() { echo "$RUN_DIR/$1.pid"; }
log_file() { echo "$LOG_DIR/$1.log"; }

role_pid() {
  local role=$1 pf pid
  pf=$(pid_file "$role")
  [[ -f "$pf" ]] || return 1
  pid=$(cat "$pf" 2>/dev/null || true)
  [[ "$pid" =~ ^[0-9]+$ ]] || return 1
  kill -0 "$pid" 2>/dev/null || return 1
  if [[ -r "/proc/$pid/cmdline" ]]; then
    local cmdline
    cmdline=$(tr '\0' ' ' < "/proc/$pid/cmdline" 2>/dev/null || true)
    [[ "$cmdline" == *market-core* ]] || return 1
  fi
  echo "$pid"
}

start_role() {
  local role=$1
  valid_role "$role" || { echo "unknown role: $role" >&2; return 2; }
  load_env
  local existing
  if existing=$(role_pid "$role"); then
    echo "$role already running pid=$existing"
    return 0
  fi
  rm -f "$(pid_file "$role")"
  if [[ ! -x "$BIN" ]]; then
    echo "binary missing or not executable: $BIN" >&2
    return 1
  fi
  mkdir -p "$LOG_DIR" "$RUN_DIR"
  local log before node pid
  log=$(log_file "$role")
  touch "$log"
  before=$(grep -c '^READY ' "$log" 2>/dev/null || true)
  node="${S4_NODE_NAME}"
  printf '\n--- %s start %s (%s) ---\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$role" "$node" >>"$log"

  case "$role" in
    api)
      if [[ -z "${MARKET_HTTP_ADDR:-}" ]]; then
        echo "MARKET_HTTP_ADDR missing in $ENV_FILE" >&2
        return 1
      fi
      nohup env \
        MARKET_LOCAL_WORKER=0 \
        MARKET_HTTP_ADDR="$MARKET_HTTP_ADDR" \
        MARKET_API_INSTANCE_ID="api-$node" \
        MARKET_CLOSE_WAIT_MS="${S4_CLOSE_WAIT_MS:-20000}" \
        MARKET_DB_MAX_CONNS="${S4_API_DB_MAX_CONNS:-64}" \
        MARKET_DB_MIN_CONNS="${S4_API_DB_MIN_CONNS:-8}" \
        "$BIN" api >>"$log" 2>&1 </dev/null &
      pid=$!
      ;;
    engine-01|engine-23)
      local shards="0,1" suffix="01"
      if [[ "$role" == "engine-23" ]]; then shards="2,3"; suffix="23"; fi
      nohup env \
        MARKET_ENGINE_ID="engine-$node-$suffix" \
        MARKET_ENGINE_SHARDS="$shards" \
        MARKET_ENGINE_POLL_MS=100 \
        MARKET_ENGINE_BATCH=100 \
        MARKET_SNAPSHOT_EVERY=5000 \
        MARKET_LEASE_TTL_MS="${MARKET_LEASE_TTL_MS:-10000}" \
        MARKET_DB_MAX_CONNS=8 \
        "$BIN" engine >>"$log" 2>&1 </dev/null &
      pid=$!
      ;;
    settler)
      nohup env -u MARKET_SETTLER_SHARDS \
        MARKET_SETTLER_ID="settler-$node" \
        MARKET_SETTLER_POLL_MS=100 \
        MARKET_DB_MAX_CONNS=4 \
        "$BIN" settler >>"$log" 2>&1 </dev/null &
      pid=$!
      ;;
    controller)
      nohup env \
        MARKET_CONTROLLER_ID="controller-$node" \
        MARKET_CONTROLLER_POLL_MS=200 \
        MARKET_DB_MAX_CONNS=4 \
        "$BIN" controller >>"$log" 2>&1 </dev/null &
      pid=$!
      ;;
    ai)
      nohup env \
        MARKET_AI_ID="ai-$node" \
        MARKET_AI_POLL_MS=500 \
        MARKET_DB_MAX_CONNS=4 \
        "$BIN" ai >>"$log" 2>&1 </dev/null &
      pid=$!
      ;;
    surveillance)
      nohup env \
        MARKET_SURVEILLANCE_ID="surveillance-$node" \
        MARKET_SURVEILLANCE_INTERVAL_MS=5000 \
        MARKET_DB_MAX_CONNS=4 \
        "$BIN" surveillance >>"$log" 2>&1 </dev/null &
      pid=$!
      ;;
    strategy)
      if [[ -z "${MARKET_STRATEGY_ENDPOINT:-}" ]]; then
        echo "MARKET_STRATEGY_ENDPOINT missing in $ENV_FILE" >&2
        return 1
      fi
      nohup env \
        MARKET_STRATEGY_ID="strategy-$node" \
        MARKET_STRATEGY_POLL_MS=500 \
        MARKET_DB_MAX_CONNS=4 \
        "$BIN" strategy >>"$log" 2>&1 </dev/null &
      pid=$!
      ;;
    reconciler)
      nohup env \
        MARKET_RECONCILER_ID="reconciler-$node" \
        MARKET_RECONCILE_INTERVAL_MS=30000 \
        MARKET_DB_MAX_CONNS=4 \
        "$BIN" reconciler >>"$log" 2>&1 </dev/null &
      pid=$!
      ;;
    relay)
      nohup env \
        MARKET_RELAY_ID="relay-$node" \
        MARKET_RELAY_POLL_MS=50 \
        MARKET_RELAY_SWEEP_MS=5000 \
        MARKET_WS_HISTORY=256 \
        MARKET_DB_MAX_CONNS=4 \
        "$BIN" relay >>"$log" 2>&1 </dev/null &
      pid=$!
      ;;
  esac
  echo "$pid" >"$(pid_file "$role")"

  local i now
  for ((i = 0; i < 60; i++)); do
    if ! kill -0 "$pid" 2>/dev/null; then
      echo "role $role exited during startup; log tail:" >&2
      tail -n 20 "$log" >&2 || true
      rm -f "$(pid_file "$role")"
      return 1
    fi
    now=$(grep -c '^READY ' "$log" 2>/dev/null || true)
    if [[ "$now" -gt "$before" ]]; then
      echo "started $role pid=$pid"
      return 0
    fi
    sleep 0.5
  done
  echo "role $role did not become ready within 30s; log tail:" >&2
  tail -n 20 "$log" >&2 || true
  return 1
}

stop_role() {
  local role=$1
  valid_role "$role" || { echo "unknown role: $role" >&2; return 2; }
  local pf pid
  pf=$(pid_file "$role")
  if ! pid=$(role_pid "$role"); then
    rm -f "$pf"
    echo "$role not running"
    return 0
  fi
  kill -TERM "$pid" 2>/dev/null || true
  local i
  for ((i = 0; i < 60; i++)); do
    kill -0 "$pid" 2>/dev/null || break
    sleep 0.25
  done
  if kill -0 "$pid" 2>/dev/null; then
    echo "role $role did not exit after 15s; sending SIGKILL" >&2
    kill -KILL "$pid" 2>/dev/null || true
    sleep 0.2
  fi
  rm -f "$pf"
  echo "stopped $role pid=$pid"
}

cmd_status() {
  load_env
  local role pid state
  for role in "${STATUS_ORDER[@]}"; do
    if pid=$(role_pid "$role"); then
      state="running pid=$pid"
    else
      state="stopped"
    fi
    printf '%-12s %s\n' "$role" "$state"
  done
}

cmd_health() {
  load_env
  if [[ -z "${MARKET_HTTP_ADDR:-}" ]]; then
    echo "MARKET_HTTP_ADDR missing in $ENV_FILE" >&2
    return 2
  fi
  local base="http://${MARKET_HTTP_ADDR}" rc=0
  local hz rz
  hz=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 5 "$base/healthz" 2>/dev/null || echo "000")
  rz=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 5 "$base/readyz" 2>/dev/null || echo "000")
  echo "healthz=$hz readyz=$rz base=$base"
  [[ "$hz" == "200" && "$rz" == "200" ]] || rc=1
  return "$rc"
}

cmd_logs() {
  local role="${1:-}"
  if ! valid_role "$role"; then echo "usage: roles.sh logs <role> [lines]" >&2; return 2; fi
  local n="${2:-50}"
  [[ -f "$(log_file "$role")" ]] || { echo "no log file for $role" >&2; return 1; }
  tail -n "$n" "$(log_file "$role")"
}

cmd="${1:-}"
if [[ -z "$cmd" ]]; then usage; exit 2; fi
shift || true
case "$cmd" in
  start)
    if [[ $# -ge 1 ]]; then start_role "$1"; else for r in "${START_ORDER[@]}"; do start_role "$r"; done; fi
    ;;
  stop)
    if [[ $# -ge 1 ]]; then stop_role "$1"; else for r in "${STOP_ORDER[@]}"; do stop_role "$r"; done; fi
    ;;
  restart)
    if [[ $# -ge 1 ]]; then stop_role "$1"; start_role "$1"; else for r in "${STOP_ORDER[@]}"; do stop_role "$r"; done; for r in "${START_ORDER[@]}"; do start_role "$r"; done; fi
    ;;
  status) cmd_status ;;
  health) cmd_health ;;
  logs) cmd_logs "$@" ;;
  help|-h|--help) usage ;;
  *) usage >&2; exit 2 ;;
esac
