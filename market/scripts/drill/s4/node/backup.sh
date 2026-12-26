#!/usr/bin/env bash
# P6-Sm S4c PostgreSQL backup (runs on Node A).
#
# Dumps the market database in custom format via the Node A PG container,
# writes a sha256 file + manifest, and verifies the archive with
# `pg_restore --list`. No password is printed or placed on a command line.
set -euo pipefail

S4_HOME="${S4_HOME:-/opt/quantsage/s4}"
ENV_FILE="${S4_ENV_FILE:-$S4_HOME/config/s4.env}"
BACKUP_ROOT="${S4_BACKUP_ROOT:-$S4_HOME/backups}"

usage() {
  cat <<'EOF'
usage: backup.sh [--db NAME] [--out-root DIR]

Default database is taken from MARKET_DATABASE_URL in the runtime env file.
Writes <out-root>/s4-backup-<UTC>-<db>/{db.dump,db.dump.sha256,manifest.txt}.
EOF
}

DB_OVERRIDE=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --db) DB_OVERRIDE="${2:-}"; shift 2 ;;
    --out-root) BACKUP_ROOT="${2:-}"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

if [[ ! -f "$ENV_FILE" ]]; then
  echo "env file missing: $ENV_FILE" >&2
  exit 2
fi
set -a
# shellcheck disable=SC1090
. "$ENV_FILE"
set +a
umask 077

find_pg_container() {
  local c
  c=$(docker ps -q \
    --filter 'label=com.docker.compose.project=quantsage-market-s4' \
    --filter 'label=com.docker.compose.service=market-postgres' | head -n 1 || true)
  if [[ -z "$c" ]]; then
    c=$(docker ps -q --filter 'name=quantsage-market-s4-market-postgres' | head -n 1 || true)
  fi
  [[ -n "$c" ]] || { echo "postgres container not found (is compose.s4.yml up?)" >&2; exit 1; }
  echo "$c"
}

PG_CONTAINER="${S4_PG_CONTAINER:-$(find_pg_container)}"
PG_USER="${S4_PG_USER:-quantsage}"

if [[ -n "$DB_OVERRIDE" ]]; then
  DB="$DB_OVERRIDE"
else
  DB="$(MARKET_DATABASE_URL="${MARKET_DATABASE_URL:?MARKET_DATABASE_URL missing}" python3 -c 'import os,urllib.parse; print(urllib.parse.urlparse(os.environ["MARKET_DATABASE_URL"]).path.lstrip("/"))')"
fi
if [[ ! "$DB" =~ ^[a-z_][a-z0-9_]*$ ]]; then
  echo "invalid database name: $DB" >&2
  exit 2
fi

STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
OUT_DIR="$BACKUP_ROOT/s4-backup-$STAMP-$DB"
if [[ -e "$OUT_DIR" ]]; then
  OUT_DIR="${OUT_DIR}-$$"
fi
mkdir -p "$OUT_DIR"
OUT_DIR="$(cd "$OUT_DIR" && pwd)"

DUMP_FILE="$OUT_DIR/db.dump"
docker exec "$PG_CONTAINER" pg_dump -U "$PG_USER" -d "$DB" -Fc >"$DUMP_FILE"

HASH="$(sha256sum "$DUMP_FILE" | awk '{print $1}')"
printf '%s  db.dump\n' "$HASH" >"$OUT_DIR/db.dump.sha256"
SIZE="$(wc -c <"$DUMP_FILE" | tr -d ' ')"

# Verify the custom-format archive is readable by pg_restore.
docker exec -i "$PG_CONTAINER" pg_restore --list <"$DUMP_FILE" >/dev/null

PG_VERSION="$(docker exec "$PG_CONTAINER" psql -U "$PG_USER" -d "$DB" -Atc 'SHOW server_version' 2>/dev/null || echo unknown)"
COUNTS="$(docker exec "$PG_CONTAINER" psql -U "$PG_USER" -d "$DB" -At -F '|' -c "
  SELECT (SELECT COALESCE(MAX(version), 0) FROM market.schema_migrations),
         (SELECT COUNT(*) FROM market.markets),
         (SELECT COUNT(*) FROM market.orders),
         (SELECT COUNT(*) FROM market.trades),
         (SELECT COUNT(*) FROM market.ledger_tx)" 2>/dev/null || true)"
SCHEMA_VERSION="unknown"; MARKETS="unknown"; ORDERS="unknown"; TRADES="unknown"; LEDGER_TX="unknown"
if [[ -n "$COUNTS" ]]; then
  IFS='|' read -r SCHEMA_VERSION MARKETS ORDERS TRADES LEDGER_TX <<<"$COUNTS"
fi

cat >"$OUT_DIR/manifest.txt" <<EOF
created_at_utc=$STAMP
database=$DB
dump_file=db.dump
size_bytes=$SIZE
sha256=$HASH
pg_version=$PG_VERSION
pg_restore_list=ok
schema_version=$SCHEMA_VERSION
markets=$MARKETS
orders=$ORDERS
trades=$TRADES
ledger_tx=$LEDGER_TX
EOF
chmod 600 "$DUMP_FILE" "$OUT_DIR/db.dump.sha256" "$OUT_DIR/manifest.txt" 2>/dev/null || true

echo "backup_dir=$OUT_DIR"
echo "database=$DB"
echo "size_bytes=$SIZE"
echo "sha256=$HASH"
echo "pg_restore_list=ok"
echo "schema_version=$SCHEMA_VERSION"
echo "manifest=$OUT_DIR/manifest.txt"
