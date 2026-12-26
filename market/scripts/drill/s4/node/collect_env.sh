#!/usr/bin/env bash
# P6-Sm S4c environment metadata collector (runs on Node A / Node B).
#
# Prints redacted host / container / listener / binary / process metadata for
# the private baseline. Never prints secret values: only env KEY NAMES.
set -uo pipefail

S4_HOME="${S4_HOME:-/opt/quantsage/s4}"
ENV_FILE="${S4_ENV_FILE:-$S4_HOME/config/s4.env}"

section() { printf '\n=== %s ===\n' "$1"; }

NODE_NAME="unknown"
IP_A=""
IP_B=""
section env_file
if [[ -f "$ENV_FILE" ]]; then
  MODE="$(stat -c '%a' "$ENV_FILE" 2>/dev/null || echo unknown)"
  set -a
  # shellcheck disable=SC1090
  . "$ENV_FILE" 2>/dev/null || true
  set +a
  NODE_NAME="${S4_NODE_NAME:-unknown}"
  IP_A="${S4_NODE_A_IP:-}"
  IP_B="${S4_NODE_B_IP:-}"
  echo "env_file=$ENV_FILE"
  echo "env_file_mode=$MODE"
  echo "node_name=$NODE_NAME"
  echo "node_a_private_ip=$IP_A"
  echo "node_b_private_ip=$IP_B"
  echo "env_keys=$(grep -E '^[A-Za-z_][A-Za-z0-9_]*=' "$ENV_FILE" | cut -d= -f1 | sort | paste -sd, -)"
else
  echo "env_file=missing ($ENV_FILE)"
fi

section host
echo "collected_at_utc=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
echo "hostname=$(hostname)"
echo "kernel=$(uname -srm)"
if [[ -r /etc/os-release ]]; then grep -E '^(PRETTY_NAME|VERSION_ID)=' /etc/os-release; fi
echo "nproc=$(nproc 2>/dev/null || echo unknown)"
echo "memory:"
free -h 2>/dev/null || true
echo "disk:"
df -h / /opt/quantsage 2>/dev/null || df -h / 2>/dev/null || true
echo "addresses:"
ip -4 -o addr show scope global 2>/dev/null | awk '{print $2, $4}' || true

section docker
if command -v docker >/dev/null 2>&1; then
  docker --version
  docker compose version 2>/dev/null || true
  echo "containers:"
  docker ps --format '{{.Names}} | {{.Image}} | {{.Status}} | {{.Ports}}' 2>/dev/null || true
  echo "image_digests:"
  for c in $(docker ps -q 2>/dev/null || true); do
    docker inspect -f '{{.Name}} image_id={{.Image}} image={{.Config.Image}}' "$c" 2>/dev/null || true
  done
  docker images --digests --format '{{.Repository}}:{{.Tag}} digests={{.Digest}} id={{.ID}}' 2>/dev/null | grep -E 'postgres|redis|nats' || true
else
  echo "docker=missing"
fi

section listeners
ss -lntp 2>/dev/null | grep -E ':(5543|4222|8222|8090|6480)\b' || echo "no market/monitor listeners matched"

section binaries_configs
sha256sum "$S4_HOME"/bin/* 2>/dev/null || echo "binaries=missing"
stat -c '%a %n' "$S4_HOME"/config/* 2>/dev/null || true
sha256sum "$S4_HOME"/config/compose.s4.yml "$S4_HOME"/config/env.template 2>/dev/null || true

section roles
if [[ -f "$S4_HOME/scripts/roles.sh" ]]; then
  bash "$S4_HOME/scripts/roles.sh" status 2>&1 || true
else
  echo "roles.sh missing"
fi

if [[ "$NODE_NAME" == "node-a" ]]; then
  section postgres
  PG_CONTAINER="${S4_PG_CONTAINER:-$(docker ps -q \
    --filter 'label=com.docker.compose.project=quantsage-market-s4' \
    --filter 'label=com.docker.compose.service=market-postgres' | head -n 1 || true)}"
  if [[ -n "$PG_CONTAINER" ]]; then
    PG_USER="${S4_PG_USER:-quantsage}"
    docker exec "$PG_CONTAINER" psql -U "$PG_USER" -d postgres -Atc 'SHOW server_version' 2>/dev/null || echo "pg_version=unavailable"
    docker exec "$PG_CONTAINER" psql -U "$PG_USER" -d postgres -At -F '=' -c \
      "SELECT name, setting FROM pg_settings WHERE name IN ('shared_buffers','effective_cache_size','max_connections','synchronous_commit','wal_compression','max_wal_size','checkpoint_timeout') ORDER BY name" 2>/dev/null || true
  else
    echo "pg_container=missing"
  fi
  section nats
  python3 - <<'PY' 2>/dev/null || echo "nats_monitor=unavailable"
import json, urllib.request
v = json.load(urllib.request.urlopen("http://127.0.0.1:8222/varz", timeout=2))
print("nats_version=%s server_name=%s" % (v.get("version"), v.get("server_name")))
j = json.load(urllib.request.urlopen("http://127.0.0.1:8222/jsz", timeout=2))
s = j.get("streams")
if isinstance(s, list):
    print("streams=%s" % [(x.get("name"), x.get("messages"), x.get("bytes")) for x in s])
else:
    print("jetstream_streams=%s consumers=%s messages=%s bytes=%s" % (
        s, j.get("consumers"), j.get("messages"), j.get("bytes")))
PY
fi

section network_rtt
OTHER_IP=""
if [[ "$NODE_NAME" == "node-a" ]]; then OTHER_IP="$IP_B"; elif [[ "$NODE_NAME" == "node-b" ]]; then OTHER_IP="$IP_A"; fi
if [[ -n "$OTHER_IP" && -n "$(command -v ping 2>/dev/null || true)" ]]; then
  ping -c 4 -W 2 "$OTHER_IP" 2>&1 | tail -n 2 || true
else
  echo "other_node_ip=${OTHER_IP:-unknown} ping=unavailable"
fi

section done
echo "collect_env_status=ok"
