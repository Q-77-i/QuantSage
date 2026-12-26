#!/usr/bin/env bash
# P6-Sm S4c control script (run from the Mac / control host over SSH).
#
# Commands:
#   bootstrap   build linux/amd64 market-core + market-bench, install Docker on
#               Node B if missing, create /opt/quantsage/s4 and upload binaries,
#               node scripts and compose/env template to both nodes
#   deploy      render 0600 s4.env, stop Node A app stack + old bench compose,
#               start S4 compose, seed a fresh drill DB (or reuse), start roles
#               on both nodes and health-check
#   smoke       run node/smoke.py on Node A through S4_LB_URL and pull results
#               into docs/private/Pn-n/P6-Sm/baseline/
#   collect     pull redacted environment metadata / raw configs into baseline
#   start / stop / status [role]   proxy roles.sh on both nodes
#   backup      run node/backup.sh on Node A
#
# Connection settings come from the environment or flags (no cloud addresses
# or secrets are committed):
#   S4_NODE_A=root@<node-a-ip> S4_NODE_B=root@<node-b-ip> [S4_LB_URL=http://<lb>]
# Optional: S4_NODE_A_PRIVATE_IP / S4_NODE_B_PRIVATE_IP override auto-detection.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../../../.." && pwd)"
MARKET_DIR="$REPO_ROOT/market"
NODE_SCRIPT_DIR="$SCRIPT_DIR/node"
PRIVATE_ROOT="$REPO_ROOT/docs/private/Pn-n/P6-Sm"
BASELINE_DIR="$PRIVATE_ROOT/baseline"
BUILD_DIR="$PRIVATE_ROOT/tmp/s4c-build"

S4_NODE_A="${S4_NODE_A:-}"
S4_NODE_B="${S4_NODE_B:-}"
S4_LB_URL="${S4_LB_URL:-}"
SSH_OPTS=(-o BatchMode=yes -o ConnectTimeout=10 -o StrictHostKeyChecking=accept-new)

REMOTE_HOME=/opt/quantsage/s4
REMOTE_ENV="$REMOTE_HOME/config/s4.env"

usage() {
  cat <<'EOF'
usage: bash s4ctl.sh <command> [options]

commands:
  bootstrap                         build + upload binaries/scripts; init Node B Docker
  deploy [--reseed]                 render env, compose up, seed/reuse DB, start roles
  reseed                            seed a fresh drill DB, update both envs, restart roles
  smoke [--lb-url URL]              run S4c dual-node smoke and pull baseline results
  collect [--out-dir DIR]           pull redacted env metadata / raw configs
  start [--role ROLE]               start roles on both nodes (all if no role)
  stop [--role ROLE]                stop roles on both nodes
  status                            show role status on both nodes
  backup                            run PostgreSQL backup on Node A
  help

environment:
  S4_NODE_A / S4_NODE_B             SSH targets, e.g. root@<node-a-ip>
  S4_LB_URL                         LB base URL for smoke, e.g. http://<lb-address>
  S4_NODE_A_PRIVATE_IP              optional override for private IP auto-detection
  S4_NODE_B_PRIVATE_IP              optional override for private IP auto-detection

flags: --node-a TARGET --node-b TARGET --lb-url URL --reseed --role ROLE --out-dir DIR
EOF
}

die() { echo "error: $*" >&2; exit 1; }
log() { echo "== $* =="; }

ssh_node() {
  local target="$1"
  shift
  ssh "${SSH_OPTS[@]}" "$target" "$@"
}

scp_to() {
  local src="$1" target="$2" dest="$3"
  scp "${SSH_OPTS[@]}" -q "$src" "$target:$dest"
}

require_nodes() {
  [[ -n "$S4_NODE_A" ]] || die "S4_NODE_A is required (e.g. S4_NODE_A=root@<node-a-ip>)"
  [[ -n "$S4_NODE_B" ]] || die "S4_NODE_B is required (e.g. S4_NODE_B=root@<node-b-ip>)"
}

detect_private_ip() {
  ssh_node "$1" "ip -4 -o addr show scope global | awk '{print \$4}' | cut -d/ -f1 | head -n 1" | tr -d '\r\n'
}

resolve_private_ips() {
  S4_NODE_A_IP="${S4_NODE_A_PRIVATE_IP:-$(detect_private_ip "$S4_NODE_A")}"
  S4_NODE_B_IP="${S4_NODE_B_PRIVATE_IP:-$(detect_private_ip "$S4_NODE_B")}"
  [[ "$S4_NODE_A_IP" =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ ]] || die "invalid Node A private IP: '$S4_NODE_A_IP'"
  [[ "$S4_NODE_B_IP" =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ ]] || die "invalid Node B private IP: '$S4_NODE_B_IP'"
  export S4_NODE_A_IP S4_NODE_B_IP
}

cmd_bootstrap() {
  require_nodes
  mkdir -p "$BUILD_DIR"
  local commit
  commit="$(git -C "$REPO_ROOT" rev-parse --short HEAD 2>/dev/null || echo unknown)"
  log "building linux/amd64 binaries (commit $commit)"
  (cd "$MARKET_DIR" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$BUILD_DIR/market-core" ./cmd/market-core)
  (cd "$MARKET_DIR" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$BUILD_DIR/market-bench" ./cmd/market-bench)
  local core_sha bench_sha
  if command -v sha256sum >/dev/null 2>&1; then
    core_sha="$(sha256sum "$BUILD_DIR/market-core" | awk '{print $1}')"
    bench_sha="$(sha256sum "$BUILD_DIR/market-bench" | awk '{print $1}')"
  else
    core_sha="$(shasum -a 256 "$BUILD_DIR/market-core" | awk '{print $1}')"
    bench_sha="$(shasum -a 256 "$BUILD_DIR/market-bench" | awk '{print $1}')"
  fi
  echo "market-core sha256=$core_sha"
  echo "market-bench sha256=$bench_sha"

  local node
  for node in "$S4_NODE_A" "$S4_NODE_B"; do
    log "bootstrap $node"
    if ! ssh_node "$node" 'command -v docker >/dev/null 2>&1'; then
      echo "installing docker / compose on $node ..."
      ssh_node "$node" 'export DEBIAN_FRONTEND=noninteractive NEEDRESTART_MODE=a; apt-get update -qq >/dev/null && apt-get install -y -qq docker.io docker-compose-v2 ca-certificates curl >/dev/null && systemctl enable --now docker >/dev/null'
    fi
    ssh_node "$node" 'mkdir -p /opt/quantsage/s4/bin /opt/quantsage/s4/config /opt/quantsage/s4/logs /opt/quantsage/s4/run /opt/quantsage/s4/scripts /opt/quantsage/s4/results /opt/quantsage/s4/backups /opt/quantsage/s4/natsdata; chmod 700 /opt/quantsage/s4/config /opt/quantsage/s4/backups /opt/quantsage/s4/results'
    # Upload binaries beside the target and rename: overwriting a running
    # executable in place fails with ETXTBSY ("Failure"). Atomic mv replaces
    # the inode safely; restart roles afterwards to pick up the new binary.
    scp_to "$BUILD_DIR/market-core" "$node" "$REMOTE_HOME/bin/market-core.new"
    scp_to "$BUILD_DIR/market-bench" "$node" "$REMOTE_HOME/bin/market-bench.new"
    ssh_node "$node" 'chmod 755 /opt/quantsage/s4/bin/market-core.new /opt/quantsage/s4/bin/market-bench.new && mv -f /opt/quantsage/s4/bin/market-core.new /opt/quantsage/s4/bin/market-core && mv -f /opt/quantsage/s4/bin/market-bench.new /opt/quantsage/s4/bin/market-bench'
    local f
    for f in roles.sh smoke.py backup.sh restore.sh collect_env.sh ops.sh; do
      scp_to "$NODE_SCRIPT_DIR/$f" "$node" "$REMOTE_HOME/scripts/$f"
    done
    for f in compose.s4.yml env.template; do
      scp_to "$NODE_SCRIPT_DIR/$f" "$node" "$REMOTE_HOME/config/$f"
    done
    ssh_node "$node" 'chmod 755 /opt/quantsage/s4/bin/market-core /opt/quantsage/s4/bin/market-bench /opt/quantsage/s4/scripts/roles.sh /opt/quantsage/s4/scripts/smoke.py /opt/quantsage/s4/scripts/backup.sh /opt/quantsage/s4/scripts/restore.sh /opt/quantsage/s4/scripts/collect_env.sh /opt/quantsage/s4/scripts/ops.sh; chmod 644 /opt/quantsage/s4/config/compose.s4.yml /opt/quantsage/s4/config/env.template'
    local remote_core remote_bench
    remote_core="$(ssh_node "$node" "sha256sum /opt/quantsage/s4/bin/market-core | awk '{print \$1}'" | tr -d '\r\n')"
    remote_bench="$(ssh_node "$node" "sha256sum /opt/quantsage/s4/bin/market-bench | awk '{print \$1}'" | tr -d '\r\n')"
    [[ "$remote_core" == "$core_sha" ]] || die "market-core sha256 mismatch on $node"
    [[ "$remote_bench" == "$bench_sha" ]] || die "market-bench sha256 mismatch on $node"
    echo "verified binaries on $node (sha256 match)"
  done
  echo "bootstrap_status=ok"
}

cmd_deploy() {
  require_nodes
  resolve_private_ips
  local node
  for node in "$S4_NODE_A" "$S4_NODE_B"; do
    ssh_node "$node" "test -x /opt/quantsage/s4/bin/market-core && test -f /opt/quantsage/s4/scripts/roles.sh && test -f /opt/quantsage/s4/config/compose.s4.yml" \
      || die "missing deployed files on $node; run bootstrap first"
  done

  log "rendering Node A env (0600) and checking existing PG credential"
  ssh_node "$S4_NODE_A" bash -s -- "$S4_NODE_A_IP" "$S4_NODE_B_IP" "$RESEED" <<'REMOTE'
set -euo pipefail
umask 077
HOME_DIR=/opt/quantsage/s4
ENV_FILE="$HOME_DIR/config/s4.env"
IP_A="$1"
IP_B="$2"
RESEED="$3"
mkdir -p "$HOME_DIR/config" "$HOME_DIR/results" "$HOME_DIR/run" "$HOME_DIR/logs" "$HOME_DIR/natsdata"

get_env() {
  local k="$1" d="${2:-}" line=""
  [[ -f "$ENV_FILE" ]] || { printf '%s' "$d"; return; }
  line=$(grep -E "^${k}=" "$ENV_FILE" | tail -n 1 || true)
  if [[ -n "$line" ]]; then printf '%s' "${line#*=}"; else printf '%s' "$d"; fi
}

PG_USER="$(get_env S4_PG_USER quantsage)"
PG_PASS="$(get_env S4_PG_PASSWORD '')"
if [[ -z "$PG_PASS" && -f /opt/quantsage/config/docker-compose.bench.yml ]]; then
  PG_PASS=$(awk -F': *' '/POSTGRES_PASSWORD:/ {print $2; exit}' /opt/quantsage/config/docker-compose.bench.yml 2>/dev/null | tr -d "\"' " || true)
fi
if [[ -z "$PG_PASS" ]]; then
  old="$(docker ps -aq --filter 'name=market-postgres' | head -n 1 || true)"
  if [[ -n "$old" ]]; then
    PG_PASS=$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$old" 2>/dev/null | sed -n 's/^POSTGRES_PASSWORD=//p' | head -n 1 || true)
  fi
fi
if [[ -z "$PG_PASS" ]]; then
  echo "cannot determine existing PostgreSQL password; set S4_PG_PASSWORD in $ENV_FILE" >&2
  exit 1
fi
JWT_SECRET="$(get_env JWT_SECRET '')"
if [[ -z "$JWT_SECRET" ]]; then JWT_SECRET="$(python3 -c 'import secrets; print(secrets.token_hex(32))')"; fi
INTERNAL_TOKEN="$(get_env MARKET_INTERNAL_TOKEN '')"
if [[ -z "$INTERNAL_TOKEN" ]]; then INTERNAL_TOKEN="$(python3 -c 'import secrets; print(secrets.token_hex(32))')"; fi
DB_URL="$(get_env MARKET_DATABASE_URL '')"
SEED_FILE="$(get_env S4_SEED_FILE '')"
if [[ "$RESEED" == "1" ]]; then DB_URL=""; SEED_FILE=""; fi

cat >"$ENV_FILE" <<EOF
S4_NODE_NAME=node-a
S4_NODE_A_IP=$IP_A
S4_NODE_B_IP=$IP_B
S4_PG_USER=$PG_USER
S4_PG_PASSWORD=$PG_PASS
S4_PG_DEFAULT_DB=quantsage_market
MARKET_DATABASE_URL=$DB_URL
JWT_SECRET=$JWT_SECRET
MARKET_NATS_URL=nats://$IP_A:4222
MARKET_INTERNAL_TOKEN=$INTERNAL_TOKEN
MARKET_STRATEGY_ENDPOINT=http://$IP_A:8000/internal/market/strategy-decision
MARKET_ROLE_LEASE_TTL_MS=10000
MARKET_LEASE_TTL_MS=10000
S4_SEED_FILE=$SEED_FILE
MARKET_HTTP_ADDR=$IP_A:8090
EOF
chmod 600 "$ENV_FILE"
echo "env_node_a_ready=true"
REMOTE

  local deploy_stamp
  deploy_stamp="$(date -u +%Y%m%dT%H%M%SZ)"
  log "switching Node A infrastructure from old bench compose to S4 compose"
  ssh_node "$S4_NODE_A" bash -s -- "$deploy_stamp" <<'REMOTE'
set -euo pipefail
STAMP="$1"
set -a
. /opt/quantsage/s4/config/s4.env
set +a
RES="/opt/quantsage/s4/results/deploy-$STAMP"
mkdir -p "$RES"
chmod 700 "$RES"
if [[ -f /opt/quantsage/config/docker-compose.bench.yml ]]; then
  docker compose -f /opt/quantsage/config/docker-compose.bench.yml down >/dev/null
fi
# Never start a second postgres against /opt/quantsage/pgdata.
LEFTOVER="$(docker ps -q --filter 'name=quantsage-market-bench-market-postgres' | head -n 1 || true)"
if [[ -n "$LEFTOVER" ]]; then
  docker stop "$LEFTOVER" >/dev/null || { echo "failed to stop old postgres container $LEFTOVER" >&2; exit 1; }
fi
docker compose -f /opt/quantsage/s4/config/compose.s4.yml up -d
PG_C="$(docker ps -q --filter 'label=com.docker.compose.project=quantsage-market-s4' --filter 'label=com.docker.compose.service=market-postgres' | head -n 1 || true)"
[[ -n "$PG_C" ]] || { echo "postgres container missing after compose up" >&2; exit 1; }
HEALTH=""
for _ in $(seq 1 60); do
  HEALTH="$(docker inspect -f '{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' "$PG_C" 2>/dev/null || echo unknown)"
  [[ "$HEALTH" == "healthy" ]] && break
  sleep 1
done
if [[ "$HEALTH" != "healthy" ]]; then
  echo "postgres not healthy: ${HEALTH:-unknown}" >&2
  docker logs --tail 30 "$PG_C" >&2 || true
  exit 1
fi
ss -lnt | grep -q "${S4_NODE_A_IP}:5543" || { echo "PG not listening on ${S4_NODE_A_IP}:5543" >&2; exit 1; }
ss -lnt | grep -q "${S4_NODE_A_IP}:4222" || { echo "NATS not listening on ${S4_NODE_A_IP}:4222" >&2; exit 1; }
echo "pg_healthy=true"
echo "nats_listening=true"
echo "deploy_results=$RES"
REMOTE

  log "checking Node B -> Node A private connectivity (5543 / 4222)"
  local port port_ok=1
  for port in 5543 4222; do
    if ! ssh_node "$S4_NODE_B" "timeout 3 bash -c '</dev/tcp/$S4_NODE_A_IP/$port'"; then
      port_ok=0
      break
    fi
  done
  if [[ "$port_ok" != "1" ]]; then
    echo "Node B cannot reach Node A private ports; rolling back S4 compose to old bench compose (app stack untouched)" >&2
    ssh_node "$S4_NODE_A" bash -s <<'REMOTE' || true
set -euo pipefail
docker compose -f /opt/quantsage/s4/config/compose.s4.yml down >/dev/null || true
if [[ -f /opt/quantsage/config/docker-compose.bench.yml ]]; then
  docker compose -f /opt/quantsage/config/docker-compose.bench.yml up -d >/dev/null
fi
echo "rollback_status=old_compose_up"
REMOTE
    die "Node B cannot reach Node A:5543/4222 (check security group: allow 5543/4222 from Node B and Node A)"
  fi
  echo "node_b_to_node_a_ports=ok"

  log "stopping Node A existing app stack (recorded in deploy results)"
  ssh_node "$S4_NODE_A" bash -s -- "$deploy_stamp" <<'REMOTE'
set -euo pipefail
STAMP="$1"
RES="/opt/quantsage/s4/results/deploy-$STAMP"
mkdir -p "$RES"
chmod 700 "$RES"
capture_app() {
  echo "captured_at_utc=$(date -u +%Y%m%dT%H%M%SZ)"
  echo "-- qdrant container --"
  docker ps -a --filter name=quantsage-qdrant --format '{{.Names}} | {{.Status}}' || true
  echo "-- app python processes --"
  ps -eo pid,rss,cmd | grep -E 'uvicorn app\.main:app|app\.rag\.service' | grep -v grep || true
}
capture_app >"$RES/app-stack-before.txt"
if docker ps -q --filter name=quantsage-qdrant | grep -q .; then
  docker stop quantsage-qdrant >/dev/null 2>&1 || true
fi
PIDS="$( (pgrep -f 'uvicorn app\.main:app' || true; pgrep -f 'app\.rag\.service' || true) | sort -u | tr '\n' ' ')"
if [[ -n "${PIDS// /}" ]]; then
  # shellcheck disable=SC2086
  kill -TERM $PIDS 2>/dev/null || true
  for _ in $(seq 1 20); do
    ALIVE=0
    for p in $PIDS; do kill -0 "$p" 2>/dev/null && ALIVE=1 || true; done
    [[ "$ALIVE" == "0" ]] && break
    sleep 0.5
  done
fi
capture_app >"$RES/app-stack-after.txt"
echo "app_stack_stopped=true"
REMOTE

  log "seeding drill database (or reusing current seed)"
  local seed_out seed_action
  seed_out="$(ssh_node "$S4_NODE_A" bash -s -- "$RESEED" <<'REMOTE'
set -euo pipefail
umask 077
ENV_FILE=/opt/quantsage/s4/config/s4.env
set -a
. "$ENV_FILE"
set +a
RESEED="${1:-0}"

find_pg_c() {
  docker ps -q --filter 'label=com.docker.compose.project=quantsage-market-s4' --filter 'label=com.docker.compose.service=market-postgres' | head -n 1 || true
}
db_name_from_url() {
  MARKET_DATABASE_URL="${1:-}" python3 -c 'import os,urllib.parse; print(urllib.parse.urlparse(os.environ.get("MARKET_DATABASE_URL","")).path.lstrip("/"))' 2>/dev/null || true
}
db_exists() {
  local db="$1" c
  [[ -n "$db" ]] || return 1
  c="$(find_pg_c)"
  [[ -n "$c" ]] || return 1
  [[ "$(docker exec "$c" psql -U "$S4_PG_USER" -d postgres -Atc "SELECT 1 FROM pg_database WHERE datname='$db'" 2>/dev/null || true)" == "1" ]]
}

CUR_DB="$(db_name_from_url "${MARKET_DATABASE_URL:-}")"
if [[ "$RESEED" != "1" && -n "$CUR_DB" && -f "${S4_SEED_FILE:-}" ]] && db_exists "$CUR_DB"; then
  echo "seed_action=reused"
  echo "database=$CUR_DB"
  echo "seed_file=$S4_SEED_FILE"
  exit 0
fi

STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
OUT_DIR="/opt/quantsage/s4/results/seed-$STAMP"
mkdir -p "$OUT_DIR"
chmod 700 "$OUT_DIR"
ADMIN_DSN="postgres://$S4_PG_USER:$S4_PG_PASSWORD@$S4_NODE_A_IP:5543/${S4_PG_DEFAULT_DB:-quantsage_market}?sslmode=disable"
SEED_OUT="$(MARKET_BENCH_ADMIN_DSN="$ADMIN_DSN" JWT_SECRET="$JWT_SECRET" /opt/quantsage/s4/bin/market-bench seed \
  --out-dir "$OUT_DIR" --symbols 8 --humans 10 --ai-total 11 --shards 4 --seed-shares 100000 \
  --market-name "s4c smoke $STAMP")"
printf '%s\n' "$SEED_OUT" | grep -E '^seeded ' || true
DB_NAME="$(printf '%s\n' "$SEED_OUT" | sed -n 's/^seeded database=\([^ ]*\).*/\1/p' | head -n 1)"
[[ -n "$DB_NAME" ]] || { echo "cannot parse seeded database from market-bench seed output" >&2; exit 1; }
NEW_DB_URL="postgres://$S4_PG_USER:$S4_PG_PASSWORD@$S4_NODE_A_IP:5543/$DB_NAME?sslmode=disable"
NEW_SEED_FILE="$OUT_DIR/seed.json"
ENV_FILE="$ENV_FILE" NEW_DB_URL="$NEW_DB_URL" NEW_SEED_FILE="$NEW_SEED_FILE" python3 -c '
import os, pathlib
p = pathlib.Path(os.environ["ENV_FILE"])
updates = {"MARKET_DATABASE_URL": os.environ["NEW_DB_URL"], "S4_SEED_FILE": os.environ["NEW_SEED_FILE"]}
lines = p.read_text().splitlines()
out = []
seen = set()
for line in lines:
    k = line.split("=", 1)[0] if ("=" in line and not line.lstrip().startswith("#")) else ""
    if k in updates:
        out.append(k + "=" + updates[k])
        seen.add(k)
    else:
        out.append(line)
for k in ("MARKET_DATABASE_URL", "S4_SEED_FILE"):
    if k not in seen:
        out.append(k + "=" + updates[k])
p.write_text("\n".join(out) + "\n")
'
chmod 600 "$ENV_FILE"
echo "seed_action=seeded"
echo "database=$DB_NAME"
echo "seed_file=$NEW_SEED_FILE"
REMOTE
)"
  printf '%s\n' "$seed_out"
  seed_action="$(printf '%s\n' "$seed_out" | sed -n 's/^seed_action=//p' | head -n 1)"

  log "rendering Node B env (0600) from shared Node A env"
  ssh_node "$S4_NODE_A" bash -s -- "$S4_NODE_B_IP" <<'REMOTE'
set -euo pipefail
umask 077
IP_B="$1"
ENV_FILE=/opt/quantsage/s4/config/s4.env
OUT=/opt/quantsage/s4/config/s4.env.node-b
ENV_FILE="$ENV_FILE" OUT="$OUT" IP_B="$IP_B" python3 -c '
import os, pathlib
p = pathlib.Path(os.environ["ENV_FILE"])
out = []
for line in p.read_text().splitlines():
    if line.startswith("S4_NODE_NAME="):
        out.append("S4_NODE_NAME=node-b")
    elif line.startswith("MARKET_HTTP_ADDR="):
        out.append("MARKET_HTTP_ADDR=" + os.environ["IP_B"] + ":8090")
    else:
        out.append(line)
pathlib.Path(os.environ["OUT"]).write_text("\n".join(out) + "\n")
'
chmod 600 "$OUT"
REMOTE
  ssh_node "$S4_NODE_A" "cat $REMOTE_HOME/config/s4.env.node-b" | ssh_node "$S4_NODE_B" "umask 077; mkdir -p $REMOTE_HOME/config; cat > $REMOTE_ENV; chmod 600 $REMOTE_ENV"
  ssh_node "$S4_NODE_A" "rm -f $REMOTE_HOME/config/s4.env.node-b"
  local mode_b
  mode_b="$(ssh_node "$S4_NODE_B" "stat -c '%a' $REMOTE_ENV" | tr -d '\r\n')"
  [[ "$mode_b" == "600" ]] || die "Node B env mode is '$mode_b' (expected 600)"
  echo "node_b_env_mode=600"

  log "stopping any existing roles before start (ensures new env is loaded)"
  ssh_node "$S4_NODE_A" "bash $REMOTE_HOME/scripts/roles.sh stop" || true
  ssh_node "$S4_NODE_B" "bash $REMOTE_HOME/scripts/roles.sh stop" || true
  log "starting roles on Node A"
  ssh_node "$S4_NODE_A" "bash $REMOTE_HOME/scripts/roles.sh start"
  log "starting roles on Node B"
  ssh_node "$S4_NODE_B" "bash $REMOTE_HOME/scripts/roles.sh start"

  log "waiting for both node APIs"
  local i a_code b_code
  a_code=000; b_code=000
  for i in $(seq 1 30); do
    a_code="$(ssh_node "$S4_NODE_A" "curl -sS -o /dev/null -w '%{http_code}' --max-time 3 http://$S4_NODE_A_IP:8090/readyz" 2>/dev/null || echo 000)"
    b_code="$(ssh_node "$S4_NODE_A" "curl -sS -o /dev/null -w '%{http_code}' --max-time 3 http://$S4_NODE_B_IP:8090/readyz" 2>/dev/null || echo 000)"
    if [[ "$a_code" == "200" && "$b_code" == "200" ]]; then break; fi
    sleep 1
  done
  [[ "$a_code" == "200" && "$b_code" == "200" ]] || die "node APIs not ready (node_a=$a_code node_b=$b_code)"
  echo "node_a_ready=200 node_b_ready=200"
  if [[ -n "$S4_LB_URL" ]]; then
    local lb_code=000
    for i in $(seq 1 20); do
      lb_code="$(curl -sS -o /dev/null -w '%{http_code}' --max-time 3 "${S4_LB_URL%/}/readyz" 2>/dev/null || echo 000)"
      [[ "$lb_code" == "200" ]] && break
      sleep 1
    done
    echo "lb_ready=$lb_code url=${S4_LB_URL%/}"
    if [[ "$lb_code" != "200" ]]; then echo "warning: LB /readyz returned $lb_code (check LB backends / security group; smoke will require 200)" >&2; fi
  fi
  echo "deploy_status=ok seed_action=${seed_action:-unknown}"
}

cmd_reseed() {
  require_nodes
  resolve_private_ips
  log "stopping roles on both nodes for reseed"
  ssh_node "$S4_NODE_A" "bash $REMOTE_HOME/scripts/roles.sh stop" >/dev/null 2>&1 || true
  ssh_node "$S4_NODE_B" "bash $REMOTE_HOME/scripts/roles.sh stop" >/dev/null 2>&1 || true

  log "seeding a fresh drill database on Node A"
  local seed_out
  seed_out="$(ssh_node "$S4_NODE_A" bash -s <<'REMOTE'
set -euo pipefail
umask 077
ENV_FILE=/opt/quantsage/s4/config/s4.env
set -a
. "$ENV_FILE"
set +a
PG_C="$(docker ps -q --filter 'label=com.docker.compose.project=quantsage-market-s4' --filter 'label=com.docker.compose.service=market-postgres' | head -n 1 || true)"
[[ -n "$PG_C" ]] || { echo "postgres container missing; run deploy first" >&2; exit 1; }
STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
OUT_DIR="/opt/quantsage/s4/results/seed-$STAMP"
mkdir -p "$OUT_DIR"
chmod 700 "$OUT_DIR"
ADMIN_DSN="postgres://$S4_PG_USER:$S4_PG_PASSWORD@$S4_NODE_A_IP:5543/${S4_PG_DEFAULT_DB:-quantsage_market}?sslmode=disable"
SEED_OUT="$(MARKET_BENCH_ADMIN_DSN="$ADMIN_DSN" JWT_SECRET="$JWT_SECRET" /opt/quantsage/s4/bin/market-bench seed \
  --out-dir "$OUT_DIR" --symbols 8 --humans 10 --ai-total 11 --shards 4 --seed-shares 100000 \
  --market-name "s4d drill $STAMP")"
printf '%s\n' "$SEED_OUT" | grep -E '^seeded ' || true
DB_NAME="$(printf '%s\n' "$SEED_OUT" | sed -n 's/^seeded database=\([^ ]*\).*/\1/p' | head -n 1)"
[[ -n "$DB_NAME" ]] || { echo "cannot parse seeded database from market-bench seed output" >&2; exit 1; }
NEW_DB_URL="postgres://$S4_PG_USER:$S4_PG_PASSWORD@$S4_NODE_A_IP:5543/$DB_NAME?sslmode=disable"
NEW_SEED_FILE="$OUT_DIR/seed.json"
ENV_FILE="$ENV_FILE" NEW_DB_URL="$NEW_DB_URL" NEW_SEED_FILE="$NEW_SEED_FILE" python3 -c '
import os, pathlib
p = pathlib.Path(os.environ["ENV_FILE"])
updates = {"MARKET_DATABASE_URL": os.environ["NEW_DB_URL"], "S4_SEED_FILE": os.environ["NEW_SEED_FILE"]}
lines = p.read_text().splitlines()
out = []
seen = set()
for line in lines:
    k = line.split("=", 1)[0] if ("=" in line and not line.lstrip().startswith("#")) else ""
    if k in updates:
        out.append(k + "=" + updates[k])
        seen.add(k)
    else:
        out.append(line)
for k in ("MARKET_DATABASE_URL", "S4_SEED_FILE"):
    if k not in seen:
        out.append(k + "=" + updates[k])
p.write_text("\n".join(out) + "\n")
'
chmod 600 "$ENV_FILE"
echo "seed_action=seeded"
echo "database=$DB_NAME"
echo "seed_file=$NEW_SEED_FILE"
REMOTE
)"
  printf '%s\n' "$seed_out"

  log "rendering Node B env (0600) from shared Node A env"
  ssh_node "$S4_NODE_A" bash -s -- "$S4_NODE_B_IP" <<'REMOTE'
set -euo pipefail
umask 077
IP_B="$1"
ENV_FILE=/opt/quantsage/s4/config/s4.env
OUT=/opt/quantsage/s4/config/s4.env.node-b
ENV_FILE="$ENV_FILE" OUT="$OUT" IP_B="$IP_B" python3 -c '
import os, pathlib
p = pathlib.Path(os.environ["ENV_FILE"])
out = []
for line in p.read_text().splitlines():
    if line.startswith("S4_NODE_NAME="):
        out.append("S4_NODE_NAME=node-b")
    elif line.startswith("MARKET_HTTP_ADDR="):
        out.append("MARKET_HTTP_ADDR=" + os.environ["IP_B"] + ":8090")
    else:
        out.append(line)
pathlib.Path(os.environ["OUT"]).write_text("\n".join(out) + "\n")
'
chmod 600 "$OUT"
REMOTE
  ssh_node "$S4_NODE_A" "cat $REMOTE_HOME/config/s4.env.node-b" | ssh_node "$S4_NODE_B" "umask 077; cat > $REMOTE_ENV; chmod 600 $REMOTE_ENV"
  ssh_node "$S4_NODE_A" "rm -f $REMOTE_HOME/config/s4.env.node-b"

  log "starting roles on Node A"
  ssh_node "$S4_NODE_A" "bash $REMOTE_HOME/scripts/roles.sh start"
  log "starting roles on Node B"
  ssh_node "$S4_NODE_B" "bash $REMOTE_HOME/scripts/roles.sh start"

  local i a_code b_code
  a_code=000; b_code=000
  for i in $(seq 1 30); do
    a_code="$(ssh_node "$S4_NODE_A" "curl -sS -o /dev/null -w '%{http_code}' --max-time 3 http://$S4_NODE_A_IP:8090/readyz" 2>/dev/null || echo 000)"
    b_code="$(ssh_node "$S4_NODE_A" "curl -sS -o /dev/null -w '%{http_code}' --max-time 3 http://$S4_NODE_B_IP:8090/readyz" 2>/dev/null || echo 000)"
    if [[ "$a_code" == "200" && "$b_code" == "200" ]]; then break; fi
    sleep 1
  done
  [[ "$a_code" == "200" && "$b_code" == "200" ]] || die "node APIs not ready after reseed (node_a=$a_code node_b=$b_code)"
  echo "node_a_ready=200 node_b_ready=200"
  echo "reseed_status=ok"
}

cmd_smoke() {
  require_nodes
  [[ -n "$S4_LB_URL" ]] || die "S4_LB_URL is required for smoke (e.g. S4_LB_URL=http://<lb-address>)"
  [[ "$S4_LB_URL" != *"'"* && "$S4_LB_URL" != *" "* ]] || die "S4_LB_URL contains unsupported characters"
  local ts remote_dir local_dir rc
  ts="$(date -u +%Y%m%dT%H%M%SZ)"
  remote_dir="$REMOTE_HOME/results/s4c-smoke-$ts"
  local_dir="$BASELINE_DIR/s4c-smoke-$ts"
  log "running S4c smoke on Node A (results $remote_dir)"
  set +e
  ssh_node "$S4_NODE_A" "python3 $REMOTE_HOME/scripts/smoke.py --lb-url '$S4_LB_URL' --results-dir '$remote_dir'"
  rc=$?
  set -e
  mkdir -p "$local_dir"
  if ! scp "${SSH_OPTS[@]}" -q -r "$S4_NODE_A:$remote_dir/." "$local_dir/"; then
    echo "warning: failed to pull smoke results from $S4_NODE_A:$remote_dir" >&2
  fi
  chmod -R go-rwx "$local_dir" 2>/dev/null || true
  if [[ -f "$local_dir/seed.json" ]]; then chmod 600 "$local_dir/seed.json" 2>/dev/null || true; fi
  echo "smoke_baseline=$local_dir"
  exit "$rc"
}

cmd_collect() {
  require_nodes
  resolve_private_ips
  local ts out
  ts="$(date -u +%Y%m%dT%H%M%SZ)"
  out="${OUT_DIR:-$BASELINE_DIR/s4c-env-$ts}"
  mkdir -p "$out"
  chmod 700 "$out" 2>/dev/null || true
  log "collecting environment metadata into $out"
  ssh_node "$S4_NODE_A" "bash $REMOTE_HOME/scripts/collect_env.sh" >"$out/env-node-a.txt"
  ssh_node "$S4_NODE_B" "bash $REMOTE_HOME/scripts/collect_env.sh" >"$out/env-node-b.txt"
  cp "$NODE_SCRIPT_DIR/compose.s4.yml" "$out/compose.s4.yml"
  cp "$NODE_SCRIPT_DIR/env.template" "$out/env.template"
  python3 - "$MARKET_DIR" "$out/scripts.sha256" <<'PY'
import hashlib, pathlib, sys
market = pathlib.Path(sys.argv[1])
out = pathlib.Path(sys.argv[2])
paths = [market / "scripts/drill/s4/s4ctl.sh"] + sorted((market / "scripts/drill/s4/node").glob("*"))
lines = []
for p in paths:
    if p.is_file():
        h = hashlib.sha256(p.read_bytes()).hexdigest()
        lines.append(f"{h}  {p.relative_to(market)}")
out.write_text("\n".join(lines) + "\n")
PY
  local f latest
  for f in app-stack-before.txt app-stack-after.txt; do
    ssh_node "$S4_NODE_A" "latest=\$(ls -1dt /opt/quantsage/s4/results/deploy-* 2>/dev/null | head -n 1 || true); if [[ -n \"\$latest\" && -f \"\$latest/$f\" ]]; then cat \"\$latest/$f\"; fi" >"$out/$f" 2>/dev/null || true
  done
  {
    echo "collected_at_utc=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    echo "commit=$(git -C "$REPO_ROOT" rev-parse HEAD 2>/dev/null || true)"
    echo "node_a_private_ip=$S4_NODE_A_IP"
    echo "node_b_private_ip=$S4_NODE_B_IP"
  } >"$out/meta.txt"
  chmod 600 "$out"/*.txt 2>/dev/null || true
  echo "collect_baseline=$out"
}

run_roles_cmd() {
  local cmd="$1" role="${2:-}"
  require_nodes
  local remote="bash $REMOTE_HOME/scripts/roles.sh $cmd"
  if [[ -n "$role" ]]; then remote="$remote $role"; fi
  log "Node A: roles.sh $cmd ${role:-all}"
  ssh_node "$S4_NODE_A" "$remote"
  log "Node B: roles.sh $cmd ${role:-all}"
  ssh_node "$S4_NODE_B" "$remote"
}

cmd_backup() {
  require_nodes
  ssh_node "$S4_NODE_A" "bash $REMOTE_HOME/scripts/backup.sh"
}

COMMAND=""
RESEED=0
ROLE_ARG=""
OUT_DIR=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --node-a) S4_NODE_A="${2:-}"; shift 2 ;;
    --node-b) S4_NODE_B="${2:-}"; shift 2 ;;
    --lb-url) S4_LB_URL="${2:-}"; shift 2 ;;
    --reseed) RESEED=1; shift ;;
    --role) ROLE_ARG="${2:-}"; shift 2 ;;
    --out-dir) OUT_DIR="${2:-}"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    -*) die "unknown option: $1" ;;
    *)
      if [[ -z "$COMMAND" ]]; then COMMAND="$1"; shift; else die "unexpected argument: $1"; fi
      ;;
  esac
done

if [[ -z "$COMMAND" ]]; then usage; exit 2; fi
case "$COMMAND" in
  bootstrap) cmd_bootstrap ;;
  deploy) cmd_deploy ;;
  reseed) cmd_reseed ;;
  smoke) cmd_smoke ;;
  collect) cmd_collect ;;
  start) run_roles_cmd start "$ROLE_ARG" ;;
  stop) run_roles_cmd stop "$ROLE_ARG" ;;
  status) run_roles_cmd status ;;
  backup) cmd_backup ;;
  help) usage ;;
  *) usage >&2; exit 2 ;;
esac
