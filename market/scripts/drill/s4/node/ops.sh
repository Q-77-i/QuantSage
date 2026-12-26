#!/usr/bin/env bash
# P6-Sm S4d node-side drill operations helper (runs on Node A / Node B).
#
# Small, explicit operations used by drill.py:
#   pid <role> | kill9 <role> | stop <role> | cont <role>
#   container-id <pg|nats|redis> | container-stop <kind> | container-start <kind>
#   container-status <kind> | pg-wait <timeout_s>
#   psql [--db NAME]            (SQL on stdin; default DB from MARKET_DATABASE_URL)
#   log-tail <role> [lines]
# Never prints env values / credentials. Only touches quantsage-market-s4
# compose containers and role PIDs recorded in $S4_HOME/run.
set -euo pipefail

S4_HOME="${S4_HOME:-/opt/quantsage/s4}"
ENV_FILE="${S4_ENV_FILE:-$S4_HOME/config/s4.env}"
RUN_DIR="${S4_RUN_DIR:-$S4_HOME/run}"
LOG_DIR="${S4_LOG_DIR:-$S4_HOME/logs}"

valid_role() {
  case "${1:-}" in
    api|engine-01|engine-23|settler|controller|ai|surveillance|strategy|reconciler|relay) return 0 ;;
    *) return 1 ;;
  esac
}

pid_file() { echo "$RUN_DIR/$1.pid"; }

role_pid() {
  local role=$1 pf pid cmdline
  pf=$(pid_file "$role")
  [[ -f "$pf" ]] || { echo "role $role has no pid file" >&2; return 1; }
  pid=$(cat "$pf" 2>/dev/null || true)
  [[ "$pid" =~ ^[0-9]+$ ]] || { echo "role $role has invalid pid file" >&2; return 1; }
  kill -0 "$pid" 2>/dev/null || { echo "role $role pid $pid not running" >&2; return 1; }
  if [[ -r "/proc/$pid/cmdline" ]]; then
    cmdline=$(tr '\0' ' ' <"/proc/$pid/cmdline" 2>/dev/null || true)
    [[ "$cmdline" == *market-core* ]] || { echo "pid $pid is not market-core" >&2; return 1; }
  fi
  echo "$pid"
}

container_id() {
  local kind=$1 service c
  case "$kind" in
    pg) service=market-postgres ;;
    nats) service=market-nats ;;
    redis) service=market-redis ;;
    *) echo "unknown container kind: $kind" >&2; return 2 ;;
  esac
  c=$(docker ps -aq \
    --filter 'label=com.docker.compose.project=quantsage-market-s4' \
    --filter "label=com.docker.compose.service=$service" | head -n 1 || true)
  [[ -n "$c" ]] || { echo "container not found: $service" >&2; return 1; }
  echo "$c"
}

load_env() {
  if [[ ! -f "$ENV_FILE" ]]; then
    echo "env file missing: $ENV_FILE" >&2
    exit 2
  fi
  set -a
  # shellcheck disable=SC1090
  . "$ENV_FILE"
  set +a
}

current_db() {
  MARKET_DATABASE_URL="${MARKET_DATABASE_URL:-}" python3 -c 'import os,urllib.parse; print(urllib.parse.urlparse(os.environ["MARKET_DATABASE_URL"]).path.lstrip("/"))'
}

cmd="${1:-}"
shift || true
case "$cmd" in
  pid)
    role="${1:-}"
    valid_role "$role" || { echo "unknown role: $role" >&2; exit 2; }
    role_pid "$role"
    ;;
  kill9|stop|cont)
    role="${1:-}"
    valid_role "$role" || { echo "unknown role: $role" >&2; exit 2; }
    pid=$(role_pid "$role")
    case "$cmd" in
      kill9)
        kill -KILL "$pid" 2>/dev/null || true
        for _ in $(seq 1 50); do kill -0 "$pid" 2>/dev/null || break; sleep 0.1; done
        echo "signal=KILL role=$role pid=$pid"
        ;;
      stop)
        kill -STOP "$pid"
        echo "signal=STOP role=$role pid=$pid"
        ;;
      cont)
        kill -CONT "$pid"
        echo "signal=CONT role=$role pid=$pid"
        ;;
    esac
    ;;
  container-id)
    container_id "${1:-}"
    ;;
  container-stop)
    c=$(container_id "${1:-}")
    docker stop -t 5 "$c" >/dev/null
    echo "container_stopped=${1:-} id=$c"
    ;;
  container-start)
    c=$(container_id "${1:-}")
    docker start "$c" >/dev/null
    echo "container_started=${1:-} id=$c"
    ;;
  container-status)
    c=$(container_id "${1:-}")
    docker inspect -f '{{.State.Status}} {{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' "$c"
    ;;
  pg-wait)
    timeout="${1:-60}"
    c=$(container_id pg)
    deadline=$(( $(date +%s) + timeout ))
    while true; do
      st=$(docker inspect -f '{{.State.Status}} {{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' "$c" 2>/dev/null || echo unknown)
      if [[ "$st" == "running healthy" ]]; then echo "pg_status=$st"; exit 0; fi
      if (( $(date +%s) >= deadline )); then echo "pg not healthy before timeout: $st" >&2; exit 1; fi
      sleep 0.5
    done
    ;;
  psql)
    load_env
    db=""
    if [[ "${1:-}" == "--db" ]]; then
      db="${2:-}"
      shift 2
    fi
    if [[ -z "$db" ]]; then
      db=$(current_db)
    fi
    if [[ ! "$db" =~ ^[a-z_][a-z0-9_]*$ ]]; then
      echo "invalid database name: '$db'" >&2
      exit 2
    fi
    c=$(container_id pg)
    docker exec -i "$c" psql -U "${S4_PG_USER:-quantsage}" -d "$db" -At -F '|' -v ON_ERROR_STOP=1
    ;;
  log-tail)
    role="${1:-}"
    n="${2:-80}"
    valid_role "$role" || { echo "unknown role: $role" >&2; exit 2; }
    log="$LOG_DIR/$role.log"
    [[ -f "$log" ]] || { echo "no log file: $log" >&2; exit 1; }
    tail -n "$n" "$log"
    ;;
  *)
    echo "usage: ops.sh <pid|kill9|stop|cont|container-id|container-stop|container-start|container-status|pg-wait|psql|log-tail> ..." >&2
    exit 2
    ;;
esac
