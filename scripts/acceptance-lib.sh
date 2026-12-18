#!/usr/bin/env bash
# Helpers for scripts/acceptance.sh. This file only defines functions and is
# safe to source from tests.

acceptance_new_run_id() {
  python3 - <<'PY'
import secrets
print(secrets.token_hex(6))
PY
}

acceptance_project_slug() { # run id
  printf 'acceptance-%s' "$1"
}

acceptance_valid_slug() {
  local slug=${1:-}
  [[ "$slug" =~ ^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])$ ]]
}

acceptance_lock_acquire() { # lock file
  local lock_file=${1:-}
  if [ -z "$lock_file" ]; then
    echo "REFUSED: acceptance lock file path is empty" >&2
    return 2
  fi
  if ! command -v flock >/dev/null 2>&1; then
    echo "REFUSED: flock is required to serialize acceptance runs" >&2
    return 2
  fi
  mkdir -p "$(dirname "$lock_file")" || {
    echo "REFUSED: cannot create the directory for lock file $lock_file" >&2
    return 2
  }
  # Open without truncating and never unlink the lock file: unlinking lets a
  # second process lock a different inode for the same path. fd 9 stays open
  # in this process until exit, so the kernel releases the lock on every exit
  # path, including errors and signals.
  exec 9>>"$lock_file"
  if ! flock -n 9; then
    echo "REFUSED: another acceptance run is already active (lock $lock_file)" >&2
    exec 9>&-
    return 2
  fi
  return 0
}

# acceptance_volume_owned checks that the exact Docker volume exists and carries
# all ownership labels for this installation and record. A missing label, a
# malformed label document or any mismatch returns non-zero.
acceptance_volume_owned() { # volume_name expected_instance expected_project_uuid expected_volume_uuid
  local name=${1:-} instance=${2:-} project=${3:-} volume=${4:-}
  if [ -z "$name" ] || [ -z "$instance" ] || [ -z "$project" ] || [ -z "$volume" ]; then
    return 1
  fi
  local raw
  raw=$(docker volume inspect --format '{{json .}}' "$name" 2>/dev/null) || return 1
  python3 - "$raw" "$name" "$instance" "$project" "$volume" <<'PY'
import json
import sys

raw, name, instance, project, volume = sys.argv[1:6]
try:
    info = json.loads(raw)
except Exception:
    sys.exit(1)
if not isinstance(info, dict) or info.get("Name") != name:
    sys.exit(1)
labels = info.get("Labels")
if not isinstance(labels, dict):
    sys.exit(1)
required = {
    "dockyard.managed": "true",
    "dockyard.instance": instance,
    "dockyard.project": project,
    "dockyard.volume": volume,
    "dockyard.volume.role": "application-data",
}
for key, want in required.items():
    if labels.get(key) != want:
        sys.exit(1)
PY
}

# acceptance_network_owned checks the exact application network name and its
# ownership labels.
acceptance_network_owned() { # network_name expected_project_slug
  local name=${1:-} slug=${2:-}
  if [ -z "$name" ] || [ -z "$slug" ]; then
    return 1
  fi
  local raw
  raw=$(docker network inspect --format '{{json .}}' "$name" 2>/dev/null) || return 1
  python3 - "$raw" "$name" "$slug" <<'PY'
import json
import sys

raw, name, slug = sys.argv[1:4]
try:
    info = json.loads(raw)
except Exception:
    sys.exit(1)
if not isinstance(info, dict) or info.get("Name") != name:
    sys.exit(1)
labels = info.get("Labels")
if not isinstance(labels, dict):
    sys.exit(1)
if labels.get("dockyard.managed") != "true" or labels.get("dockyard.project") != slug:
    sys.exit(1)
PY
}

# acceptance_remove_owned_volume removes one exact volume only after ownership
# is proven. Otherwise it prints a refusal and preserves the volume.
acceptance_remove_owned_volume() { # volume_name expected_instance expected_project_uuid expected_volume_uuid
  local name=${1:-}
  if ! acceptance_volume_owned "$@"; then
    echo "REFUSED: preserving volume ${name:-<empty>}: ownership labels do not match this acceptance run" >&2
    return 2
  fi
  docker volume rm "$name" >/dev/null
}
