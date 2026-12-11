#!/usr/bin/env bash
# Restore a volume backup into a Dockyard-managed Docker volume.
#
#   ./scripts/volume-restore.sh --backup FILE --target dockyard-vol-my-app-data-restored
#
# Safety rules:
#   * The checksum is verified before anything is read from the archive.
#   * Every archive entry is validated: absolute paths, ".." segments and
#     symlinks that point outside the volume are refused.
#   * The target must be a Dockyard-managed volume (ownership label present).
#   * A non-empty target is refused unless --overwrite is passed, and that is an
#     explicit destructive choice.
#   * The source volume is never touched. Restore into a new volume by default.
#
# The archive is extracted on the host first, so a bad archive cannot write into
# the volume. The copy into the volume is the last step.
set -euo pipefail

BACKUP=""; TARGET=""; OVERWRITE="false"
while [ $# -gt 0 ]; do
  case "$1" in
    --backup) BACKUP="${2:-}"; shift 2 ;;
    --target) TARGET="${2:-}"; shift 2 ;;
    --overwrite) OVERWRITE="true"; shift ;;
    -h|--help) sed -n '2,20p' "$0"; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done
[ -n "$BACKUP" ] || { echo "--backup is required" >&2; exit 2; }
[ -n "$TARGET" ] || { echo "--target is required" >&2; exit 2; }
[ -f "$BACKUP" ] || { echo "no such backup: $BACKUP" >&2; exit 2; }

need() { command -v "$1" >/dev/null 2>&1 || { echo "error: $1 is required" >&2; exit 1; }; }
need docker
need tar
need sha256sum

echo "==> verifying checksum"
if [ -f "$BACKUP.sha256" ]; then
  (cd "$(dirname "$BACKUP")" && sha256sum -c --quiet "$(basename "$BACKUP").sha256")
elif [ -f "${BACKUP%.tar.gz}.json" ]; then
  WANT=$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["sha256"])' "${BACKUP%.tar.gz}.json")
  GOT=$(sha256sum "$BACKUP" | cut -d' ' -f1)
  [ "$WANT" = "$GOT" ] || { echo "checksum mismatch: archive is corrupt" >&2; exit 1; }
else
  echo "refusing: no checksum or manifest next to $BACKUP" >&2
  exit 1
fi

echo "==> validating archive entries"
LIST=$(tar -tzf "$BACKUP")
while IFS= read -r entry; do
  [ -z "$entry" ] && continue
  case "$entry" in
    /*) echo "refusing: absolute path in archive: $entry" >&2; exit 1 ;;
  esac
  case "/$entry/" in
    */../*) echo "refusing: traversal path in archive: $entry" >&2; exit 1 ;;
  esac
done <<<"$LIST"

# Symlinks must stay inside the volume. A link to /etc/passwd or ../../x would
# let a later write escape the mount.
while IFS= read -r line; do
  case "$line" in
    l*)
      target=$(printf '%s\n' "$line" | sed -n 's/.* -> //p')
      case "$target" in
        /*) echo "refusing: symlink to an absolute path: $line" >&2; exit 1 ;;
      esac
      case "/$target/" in
        */../*) echo "refusing: symlink escaping the volume: $line" >&2; exit 1 ;;
      esac
      ;;
  esac
done <<<"$(tar -tvzf "$BACKUP")"

LABELS=$(docker volume inspect --format '{{json .Labels}}' "$TARGET" 2>/dev/null) || {
  echo "no such Docker volume: $TARGET" >&2; exit 1
}
case "$LABELS" in
  *'"dockyard.managed":"true"'*) ;;
  *) echo "refusing: $TARGET is not a Dockyard-managed volume" >&2; exit 1 ;;
esac

TMP="$(mktemp -d)"
HELPER="dockyard-volrestore-$$"
cleanup() {
  docker rm -f "$HELPER" >/dev/null 2>&1 || true
  rm -rf "$TMP"
}
trap cleanup EXIT

echo "==> extracting to a temporary directory"
tar -xzf "$BACKUP" -C "$TMP" --no-same-owner

echo "==> checking the target"
docker run -d --name "$HELPER" --network none -v "$TARGET":/data alpine:3.20 sleep 600 >/dev/null
EXISTING=$(docker run --rm --network none -v "$TARGET":/data:ro alpine:3.20 \
  sh -c 'find /data -mindepth 1 -maxdepth 1 | head -n 1')
if [ -n "$EXISTING" ] && [ "$OVERWRITE" != "true" ]; then
  echo "refusing: $TARGET is not empty; pass --overwrite to replace its contents" >&2
  exit 1
fi

echo "==> copying into $TARGET"
docker cp "$TMP/." "$HELPER":/data/

COUNT=$(docker run --rm --network none -v "$TARGET":/data:ro alpine:3.20 \
  sh -c 'find /data -mindepth 1 | wc -l')
echo "==> restore complete"
echo "    target  $TARGET"
echo "    entries $COUNT"
echo "    the original volume was not modified"
