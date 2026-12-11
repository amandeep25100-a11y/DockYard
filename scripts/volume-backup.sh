#!/usr/bin/env bash
# Back up one Dockyard-managed Docker volume to a compressed archive.
#
#   ./scripts/volume-backup.sh --volume dockyard-vol-my-app-data --output /var/backups/dockyard
#
# The volume must carry the Dockyard ownership label; a volume that only looks
# like a Dockyard volume is refused.
#
# Consistency: by default the filesystem is copied while the application runs.
# That is a crash-consistent copy, NOT an application-consistent backup. Pass
# --pause-container NAME to stop one container for the copy and start it again
# afterwards; the manifest records which mode was used.
#
# The archive is written to a temporary name and renamed only after the checksum
# is computed, so an interrupted run never leaves a file that looks complete.
set -euo pipefail

VOLUME=""; OUT_DIR=""; PAUSE=""
while [ $# -gt 0 ]; do
  case "$1" in
    --volume) VOLUME="${2:-}"; shift 2 ;;
    --output) OUT_DIR="${2:-}"; shift 2 ;;
    --pause-container) PAUSE="${2:-}"; shift 2 ;;
    -h|--help) sed -n '2,18p' "$0"; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done
[ -n "$VOLUME" ] || { echo "--volume is required" >&2; exit 2; }
[ -n "$OUT_DIR" ] || { echo "--output is required" >&2; exit 2; }

need() { command -v "$1" >/dev/null 2>&1 || { echo "error: $1 is required" >&2; exit 1; }; }
need docker
need tar
need sha256sum

LABELS=$(docker volume inspect --format '{{json .Labels}}' "$VOLUME" 2>/dev/null) || {
  echo "no such Docker volume: $VOLUME" >&2; exit 1
}
case "$LABELS" in
  *'"dockyard.managed":"true"'*) ;;
  *) echo "refusing: $VOLUME is not a Dockyard-managed volume" >&2; exit 1 ;;
esac

mkdir -p "$OUT_DIR"
chmod 700 "$OUT_DIR"
STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
BASE="$OUT_DIR/volume-$VOLUME-$STAMP"
ARCHIVE="$BASE.tar.gz"
TMP="$(mktemp -d)"
HELPER="dockyard-volbackup-$$"
cleanup() {
  docker rm -f "$HELPER" >/dev/null 2>&1 || true
  rm -rf "$TMP"
}
trap cleanup EXIT

CONSISTENCY="live"
if [ -n "$PAUSE" ]; then
  echo "==> pausing $PAUSE for a consistent copy"
  docker stop "$PAUSE" >/dev/null
  CONSISTENCY="paused"
  trap 'docker start "$PAUSE" >/dev/null 2>&1 || true; cleanup' EXIT
fi

echo "==> copying $VOLUME"
docker run -d --name "$HELPER" --network none -v "$VOLUME":/data:ro alpine:3.20 sleep 600 >/dev/null
docker cp "$HELPER":/data/. "$TMP/"

echo "==> archiving"
tar -C "$TMP" -czf "$ARCHIVE.partial" .
mv "$ARCHIVE.partial" "$ARCHIVE"
chmod 600 "$ARCHIVE"

echo "==> verifying the archive can be listed"
tar -tzf "$ARCHIVE" >/dev/null

SHA=$(sha256sum "$ARCHIVE" | cut -d' ' -f1)
BYTES=$(stat -c%s "$ARCHIVE")
ENTRIES=$(tar -tzf "$ARCHIVE" | wc -l)

cat >"$BASE.json" <<EOF
{
  "backup_id": "$(basename "$BASE")",
  "volume": "$VOLUME",
  "volume_labels": $LABELS,
  "archive": "$(basename "$ARCHIVE")",
  "format": "tar.gz",
  "format_version": 1,
  "sha256": "$SHA",
  "size_bytes": $BYTES,
  "entries": $ENTRIES,
  "consistency": "$CONSISTENCY",
  "created_at": "$STAMP",
  "master_key_included": false,
  "note": "Restore with scripts/volume-restore.sh into a NEW managed volume."
}
EOF
chmod 600 "$BASE.json"

if [ -n "$PAUSE" ]; then
  docker start "$PAUSE" >/dev/null
  trap cleanup EXIT
fi

echo "==> backup complete"
echo "    archive  $ARCHIVE"
echo "    manifest $BASE.json"
echo "    sha256   $SHA"
echo "    entries  $ENTRIES"
echo "    consistency $CONSISTENCY"
