#!/usr/bin/env bash
# Back up a Dockyard PostgreSQL database to a portable archive.
#
#   ./scripts/backup.sh [output-directory]
#
# Configuration is read from deploy/.env (override with DOCKYARD_ENV_FILE):
#   DOCKYARD_DB_CONTAINER  container running PostgreSQL (required)
#   POSTGRES_USER, POSTGRES_PASSWORD, POSTGRES_DB
#
# The archive is a custom-format pg_dump written to stdout and streamed to disk,
# so the database is never copied into memory. Next to it the script writes a
# .sha256 checksum and a .json manifest with the row counts of the tables an
# operator checks after a restore.
#
# The master encryption key is deliberately NOT in the archive. Encrypted
# columns are only useful with a separately stored key; see
# docs/PRODUCTION_INSTALLATION.md.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ENV_FILE="${DOCKYARD_ENV_FILE:-$ROOT/deploy/.env}"
OUT_DIR="${1:-$ROOT/backups}"

if [ -f "$ENV_FILE" ]; then
  set -a
  # shellcheck disable=SC1090
  . "$ENV_FILE"
  set +a
fi

: "${DOCKYARD_DB_CONTAINER:?set DOCKYARD_DB_CONTAINER to the PostgreSQL container name}"
: "${POSTGRES_USER:?set POSTGRES_USER}"
: "${POSTGRES_DB:?set POSTGRES_DB}"
: "${POSTGRES_PASSWORD:?set POSTGRES_PASSWORD}"

mkdir -p "$OUT_DIR"
chmod 700 "$OUT_DIR"
STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
BASE="$OUT_DIR/dockyard-$STAMP"
ARCHIVE="$BASE.dump"

echo "==> dumping $POSTGRES_DB from $DOCKYARD_DB_CONTAINER"
# PGPASSWORD is inherited by `docker exec -e PGPASSWORD`, so it does not appear
# in the host process arguments.
if ! PGPASSWORD="$POSTGRES_PASSWORD" docker exec -e PGPASSWORD "$DOCKYARD_DB_CONTAINER" \
    pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Fc >"$ARCHIVE"; then
  rm -f "$ARCHIVE"
  echo "backup failed; no archive was kept" >&2
  exit 1
fi
chmod 600 "$ARCHIVE"

if [ ! -s "$ARCHIVE" ]; then
  rm -f "$ARCHIVE"
  echo "backup produced an empty archive; nothing was kept" >&2
  exit 1
fi

echo "==> verifying the archive is readable"
PGPASSWORD="$POSTGRES_PASSWORD" docker exec -i -e PGPASSWORD "$DOCKYARD_DB_CONTAINER" \
  pg_restore --list >/dev/null <"$ARCHIVE"

(cd "$OUT_DIR" && sha256sum "$(basename "$ARCHIVE")" >"$(basename "$ARCHIVE").sha256")

COUNTS=$(PGPASSWORD="$POSTGRES_PASSWORD" docker exec -e PGPASSWORD "$DOCKYARD_DB_CONTAINER" \
  psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Atc "
    SELECT json_build_object(
      'users', (SELECT count(*) FROM users),
      'organizations', (SELECT count(*) FROM organizations),
      'projects', (SELECT count(*) FROM projects WHERE deleted_at IS NULL),
      'deployments', (SELECT count(*) FROM deployments),
      'env_vars', (SELECT count(*) FROM env_vars),
      'repair_proposals', (SELECT count(*) FROM repair_proposals),
      'audit_logs', (SELECT count(*) FROM audit_logs)
    )::text;")

cat >"$BASE.json" <<EOF
{
  "archive": "$(basename "$ARCHIVE")",
  "sha256": "$(cut -d' ' -f1 "$ARCHIVE.sha256")",
  "size_bytes": $(stat -c%s "$ARCHIVE"),
  "created_at": "$STAMP",
  "database": "$POSTGRES_DB",
  "container": "$DOCKYARD_DB_CONTAINER",
  "row_counts": $COUNTS,
  "master_key_included": false,
  "note": "Restore with scripts/restore.sh. Store the encryption key separately."
}
EOF
chmod 600 "$BASE.json"

echo "==> backup written"
echo "    archive  $ARCHIVE"
echo "    checksum $ARCHIVE.sha256"
echo "    manifest $BASE.json"
echo "    rows     $COUNTS"
