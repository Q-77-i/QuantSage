#!/usr/bin/env bash
# P6-Sm S4c PostgreSQL restore (runs on Node A).
#
# Restores a backup.sh backup into an explicit NEW scratch database whose name
# starts with qs_restore_. It refuses to overwrite a live database; --force
# only drops an existing qs_restore_* target so a retry is possible.
set -euo pipefail

S4_HOME="${S4_HOME:-/opt/quantsage/s4}"
ENV_FILE="${S4_ENV_FILE:-$S4_HOME/config/s4.env}"

usage() {
  cat <<'EOF'
usage: restore.sh --backup-dir DIR --target-db qs_restore_<name> [--force]

Verifies db.dump.sha256 + pg_restore --list, creates target-db (must match
^qs_restore_[a-z0-9_]+$) and restores the custom-format dump into it.
Never touches the source/live database. Prints timing and key row counts.
EOF
}

BACKUP_DIR=""
TARGET_DB=""
FORCE=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --backup-dir) BACKUP_DIR="${2:-}"; shift 2 ;;
    --target-db) TARGET_DB="${2:-}"; shift 2 ;;
    --force) FORCE=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

if [[ -z "$BACKUP_DIR" || -z "$TARGET_DB" ]]; then
  usage >&2
  exit 2
fi
if [[ ! -d "$BACKUP_DIR" ]]; then
  echo "backup dir not found: $BACKUP_DIR" >&2
  exit 2
fi
if [[ ! "$TARGET_DB" =~ ^qs_restore_[a-z0-9_]+$ ]]; then
  echo "refusing target db '$TARGET_DB': must match ^qs_restore_[a-z0-9_]+\$ (scratch database only)" >&2
  exit 2
fi
if [[ ! -f "$ENV_FILE" ]]; then
  echo "env file missing: $ENV_FILE" >&2
  exit 2
fi
set -a
# shellcheck disable=SC1090
. "$ENV_FILE"
set +a
umask 077

DUMP_FILE="$BACKUP_DIR/db.dump"
SHA_FILE="$BACKUP_DIR/db.dump.sha256"
MANIFEST="$BACKUP_DIR/manifest.txt"
for f in "$DUMP_FILE" "$SHA_FILE" "$MANIFEST"; do
  [[ -f "$f" ]] || { echo "missing backup file: $f" >&2; exit 1; }
done

SOURCE_DB="$(sed -n 's/^database=//p' "$MANIFEST" | head -n 1)"
if [[ -z "$SOURCE_DB" ]]; then
  echo "manifest lacks database= line: $MANIFEST" >&2
  exit 1
fi
if [[ "$TARGET_DB" == "$SOURCE_DB" ]]; then
  echo "refusing to restore over source database: $TARGET_DB" >&2
  exit 2
fi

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

(cd "$BACKUP_DIR" && sha256sum -c db.dump.sha256 >/dev/null)
docker exec -i "$PG_CONTAINER" pg_restore --list <"$DUMP_FILE" >/dev/null

EXISTS="$(docker exec "$PG_CONTAINER" psql -U "$PG_USER" -d postgres -Atc "SELECT 1 FROM pg_database WHERE datname='$TARGET_DB'")"
if [[ -n "$EXISTS" ]]; then
  if [[ "$FORCE" != "1" ]]; then
    echo "target database already exists: $TARGET_DB (use --force to drop this qs_restore_* scratch db)" >&2
    exit 1
  fi
  docker exec "$PG_CONTAINER" psql -U "$PG_USER" -d postgres -v ON_ERROR_STOP=1 \
    -c "DROP DATABASE \"$TARGET_DB\" WITH (FORCE)" >/dev/null
fi

docker exec "$PG_CONTAINER" psql -U "$PG_USER" -d postgres -v ON_ERROR_STOP=1 \
  -c "CREATE DATABASE \"$TARGET_DB\"" >/dev/null

T0="$(date +%s%N)"
docker exec -i "$PG_CONTAINER" pg_restore -U "$PG_USER" -d "$TARGET_DB" \
  --no-owner --exit-on-error <"$DUMP_FILE"
T1="$(date +%s%N)"
DUR_MS=$(( (T1 - T0) / 1000000 ))

COUNTS="$(docker exec "$PG_CONTAINER" psql -U "$PG_USER" -d "$TARGET_DB" -At -F '|' -c "
  SELECT (SELECT COALESCE(MAX(version), 0) FROM market.schema_migrations),
         (SELECT COUNT(*) FROM market.markets),
         (SELECT COUNT(*) FROM market.orders),
         (SELECT COUNT(*) FROM market.trades),
         (SELECT COUNT(*) FROM market.ledger_tx)" 2>/dev/null || true)"
SCHEMA_VERSION="unknown"; MARKETS="unknown"; ORDERS="unknown"; TRADES="unknown"; LEDGER_TX="unknown"
if [[ -n "$COUNTS" ]]; then
  IFS='|' read -r SCHEMA_VERSION MARKETS ORDERS TRADES LEDGER_TX <<<"$COUNTS"
fi

echo "restore_status=ok"
echo "backup_dir=$BACKUP_DIR"
echo "source_database=$SOURCE_DB"
echo "target_db=$TARGET_DB"
echo "duration_ms=$DUR_MS"
echo "schema_version=$SCHEMA_VERSION"
echo "markets=$MARKETS"
echo "orders=$ORDERS"
echo "trades=$TRADES"
echo "ledger_tx=$LEDGER_TX"
