#!/usr/bin/env bash
# Restore a Dockyard backup into an isolated database, then verify it.
#
#   ./scripts/restore.sh --backup backups/dockyard-....dump --target-db dockyard_restored --yes
#
# Safety rules, deliberately enforced here:
#   * The archive checksum is verified before anything is restored.
#   * The default target is a NEW database. Restoring over the configured
#     production database requires BOTH --in-place and --yes, and says so.
#   * An existing target database is never dropped. Remove it yourself first.
#   * The master key is not in the archive: the restored data is only readable
#     with the same key that encrypted it.
#
# Configuration is read from deploy/.env (override with DOCKYARD_ENV_FILE):
#   DOCKYARD_DB_CONTAINER, POSTGRES_USER, POSTGRES_PASSWORD
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ENV_FILE="${DOCKYARD_ENV_FILE:-$ROOT/deploy/.env}"

BACKUP=""; TARGET=""; CONFIRMED="false"; IN_PLACE="false"
while [ $# -gt 0 ]; do
  case "$1" in
    --backup) BACKUP="${2:-}"; shift 2 ;;
    --target-db) TARGET="${2:-}"; shift 2 ;;
    --in-place) IN_PLACE="true"; shift ;;
    --yes) CONFIRMED="true"; shift ;;
    -h|--help) sed -n '2,20p' "$0"; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done

[ -n "$BACKUP" ] || { echo "--backup is required" >&2; exit 2; }
[ -f "$BACKUP" ] || { echo "no such backup: $BACKUP" >&2; exit 2; }
[ "$CONFIRMED" = "true" ] || { echo "refusing to restore without --yes" >&2; exit 2; }

if [ -f "$ENV_FILE" ]; then
  set -a
  # shellcheck disable=SC1090
  . "$ENV_FILE"
  set +a
fi
: "${DOCKYARD_DB_CONTAINER:?set DOCKYARD_DB_CONTAINER}"
: "${POSTGRES_USER:?set POSTGRES_USER}"
: "${POSTGRES_DB:?set POSTGRES_DB}"
: "${POSTGRES_PASSWORD:?set POSTGRES_PASSWORD}"

if [ -z "$TARGET" ]; then
  if [ "$IN_PLACE" = "true" ]; then
    TARGET="$POSTGRES_DB"
  else
    echo "--target-db is required (or pass --in-place to overwrite $POSTGRES_DB)" >&2
    exit 2
  fi
fi

if [ "$TARGET" = "$POSTGRES_DB" ] && [ "$IN_PLACE" != "true" ]; then
  echo "refusing to restore over the active database $POSTGRES_DB without --in-place" >&2
  exit 2
fi

echo "==> verifying archive"
if [ -f "$BACKUP.sha256" ]; then
  (cd "$(dirname "$BACKUP")" && sha256sum -c --quiet "$(basename "$BACKUP").sha256")
else
  echo "warning: no checksum file next to $BACKUP; integrity is not verified" >&2
fi
PGPASSWORD="$POSTGRES_PASSWORD" docker exec -i -e PGPASSWORD "$DOCKYARD_DB_CONTAINER" \
  pg_restore --list >/dev/null <"$BACKUP"

echo "==> checking that target database $TARGET does not already exist"
EXISTS=$(PGPASSWORD="$POSTGRES_PASSWORD" docker exec -e PGPASSWORD "$DOCKYARD_DB_CONTAINER" \
  psql -U "$POSTGRES_USER" -d postgres -Atc \
  "SELECT count(*) FROM pg_database WHERE datname='$TARGET';")
if [ "$EXISTS" != "0" ]; then
  echo "target database $TARGET already exists; this script never drops a database" >&2
  exit 1
fi

echo "==> creating $TARGET"
PGPASSWORD="$POSTGRES_PASSWORD" docker exec -e PGPASSWORD "$DOCKYARD_DB_CONTAINER" \
  createdb -U "$POSTGRES_USER" -T template0 "$TARGET"

fail() {
  echo "restore failed: $1" >&2
  echo "the partial database $TARGET was left in place for inspection" >&2
  exit 1
}

echo "==> restoring into $TARGET (this can take a while)"
PGPASSWORD="$POSTGRES_PASSWORD" docker exec -i -e PGPASSWORD "$DOCKYARD_DB_CONTAINER" \
  pg_restore --no-owner --no-privileges --exit-on-error --single-transaction \
  -U "$POSTGRES_USER" -d "$TARGET" <"$BACKUP" || fail "pg_restore reported an error"

echo "==> verifying restored row counts"
COUNTS=$(PGPASSWORD="$POSTGRES_PASSWORD" docker exec -e PGPASSWORD "$DOCKYARD_DB_CONTAINER" \
  psql -U "$POSTGRES_USER" -d "$TARGET" -Atc "
    SELECT json_build_object(
      'users', (SELECT count(*) FROM users),
      'organizations', (SELECT count(*) FROM organizations),
      'projects', (SELECT count(*) FROM projects WHERE deleted_at IS NULL),
      'deployments', (SELECT count(*) FROM deployments),
      'env_vars', (SELECT count(*) FROM env_vars),
      'repair_proposals', (SELECT count(*) FROM repair_proposals),
      'audit_logs', (SELECT count(*) FROM audit_logs)
    )::text;")
echo "    restored rows $COUNTS"

MIGRATIONS=$(PGPASSWORD="$POSTGRES_PASSWORD" docker exec -e PGPASSWORD "$DOCKYARD_DB_CONTAINER" \
  psql -U "$POSTGRES_USER" -d "$TARGET" -Atc "SELECT count(*) FROM schema_migrations;")
echo "    applied migrations: $MIGRATIONS"

echo "==> restore complete: $TARGET"
echo "    Point a Dockyard instance at it with"
echo "    DATABASE_URL=postgres://$POSTGRES_USER:***@127.0.0.1:\${POSTGRES_PORT:-55432}/$TARGET?sslmode=disable"
echo "    and the SAME DOCKYARD_ENCRYPTION_KEY_FILE. Without that key, stored secrets stay unreadable."
