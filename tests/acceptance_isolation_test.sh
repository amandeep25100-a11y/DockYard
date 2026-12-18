#!/usr/bin/env bash
# Regression checks for acceptance resource isolation. These tests create only
# uniquely named Docker resources and remove only those exact resources.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
# shellcheck source=../scripts/acceptance-lib.sh
. "$ROOT/scripts/acceptance-lib.sh"

fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
ok() { printf 'ok: %s\n' "$*"; }

NS="$$_$(date +%s)"
TMP="$(mktemp -d /tmp/dockyard-accept-test.XXXXXX)"
CLEAN_VOLUMES=()
CLEAN_CONTAINERS=()
CLEAN_NETWORKS=()

cleanup_test() {
  local c v n
  if [ "${#CLEAN_CONTAINERS[@]}" -gt 0 ]; then
    for c in "${CLEAN_CONTAINERS[@]}"; do
      docker rm -f "$c" >/dev/null 2>&1 || true
    done
  fi
  if [ "${#CLEAN_VOLUMES[@]}" -gt 0 ]; then
    for v in "${CLEAN_VOLUMES[@]}"; do
      docker volume rm -f "$v" >/dev/null 2>&1 || true
    done
  fi
  if [ "${#CLEAN_NETWORKS[@]}" -gt 0 ]; then
    for n in "${CLEAN_NETWORKS[@]}"; do
      docker network rm "$n" >/dev/null 2>&1 || true
    done
  fi
  rm -rf "$TMP"
}
trap cleanup_test EXIT

# ---------------------------------------------------------------------------
# Generated project slugs are valid, bounded and unique.
declare -A SEEN=()
for _ in $(seq 1 200); do
  id=$(acceptance_new_run_id)
  slug=$(acceptance_project_slug "$id")
  acceptance_valid_slug "$slug" || fail "generated slug '$slug' is not valid"
  [[ "$slug" =~ ^acceptance-[0-9a-f]{12}$ ]] || fail "unexpected slug shape: $slug"
  [ "${#slug}" -le 40 ] || fail "slug is too long: $slug"
  [ "${#slug}" -ge 3 ] || fail "slug is too short: $slug"
  [ "${#slug}" -le 120 ] || fail "slug does not fit a Docker name"
  SEEN["$slug"]=1
done
[ "${#SEEN[@]}" -eq 200 ] || fail "generated slugs collided: ${#SEEN[@]} unique of 200"
for bad in "" "a" "Acceptance-123" "-accept-123" "accept_123" "accept-123-" \
  "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"; do
  if acceptance_valid_slug "$bad"; then
    fail "invalid slug '$bad' was accepted"
  fi
done
ok "generated project slugs are valid, bounded and unique"

# ---------------------------------------------------------------------------
# A second acceptance invocation refuses while the host lock is held and does
# not create a temporary working directory or change any test state.
LOCK="$TMP/acceptance.lock"
( exec 8>>"$LOCK"; flock -n 8 || exit 1; sleep 60 ) &
HOLDER=$!
held=0
for _ in $(seq 1 100); do
  if ! flock -n "$LOCK" true 2>/dev/null; then held=1; break; fi
  sleep 0.1
done
[ "$held" = 1 ] || fail "test lock was not acquired"
before_dirs=$(find /tmp -maxdepth 1 -mindepth 1 -name 'dockyard-accept.*' 2>/dev/null | wc -l)
set +e
out=$(DOCKYARD_ACCEPT_LOCK_FILE="$LOCK" \
  DOCKYARD_ACCEPT_BASE_ENV="$TMP/does-not-exist.env" \
  bash scripts/acceptance.sh 2>&1)
status=$?
set -e
kill "$HOLDER" 2>/dev/null || true
wait "$HOLDER" 2>/dev/null || true
[ "$status" = 2 ] || fail "concurrent invocation exited $status, want 2: $out"
case "$out" in
  *"another acceptance run is already active"*) ;;
  *) fail "concurrent invocation did not report the lock: $out" ;;
esac
after_dirs=$(find /tmp -maxdepth 1 -mindepth 1 -name 'dockyard-accept.*' 2>/dev/null | wc -l)
[ "$after_dirs" = "$before_dirs" ] || fail "concurrent invocation created temporary state"
ok "concurrent acceptance invocation refuses before changing state"

# ---------------------------------------------------------------------------
if ! docker info >/dev/null 2>&1; then
  echo "SKIP: Docker is not reachable; Docker cleanup checks were not run"
  exit 0
fi

make_volume() { # name instance project volume managed role
  local name=$1 instance=$2 project=$3 volume=$4 managed=${5:-true} role=${6:-application-data}
  docker volume create \
    --label "dockyard.managed=$managed" \
    --label "dockyard.instance=$instance" \
    --label "dockyard.project=$project" \
    --label "dockyard.volume=$volume" \
    --label "dockyard.volume.role=$role" \
    "$name" >/dev/null
  CLEAN_VOLUMES+=("$name")
}

volume_exists() { docker volume inspect "$1" >/dev/null 2>&1; }

INSTANCE="itest-instance-$NS"
PROJECT_ID="itest-project-$NS"
VOLUME_ID="itest-volume-$NS"

# Exact current-run volume is removed.
v_exact="dockyard-vol-itest-accept-${NS}-exact"
make_volume "$v_exact" "$INSTANCE" "$PROJECT_ID" "$VOLUME_ID"
acceptance_remove_owned_volume "$v_exact" "$INSTANCE" "$PROJECT_ID" "$VOLUME_ID" ||
  fail "exact owned volume was not removed"
if volume_exists "$v_exact"; then fail "exact owned volume still exists"; fi
ok "exact current-run volume is removed"

# Matching name, different instance label: preserved.
v_instance="dockyard-vol-itest-accept-${NS}-instance"
make_volume "$v_instance" "another-instance" "$PROJECT_ID" "$VOLUME_ID"
if acceptance_remove_owned_volume "$v_instance" "$INSTANCE" "$PROJECT_ID" "$VOLUME_ID" >/dev/null 2>&1; then
  fail "volume with a different instance label was removed"
fi
volume_exists "$v_instance" || fail "volume with a different instance label was deleted"
ok "volume with a different instance label is preserved"

# Matching name, different project ID: preserved.
v_project="dockyard-vol-itest-accept-${NS}-project"
make_volume "$v_project" "$INSTANCE" "another-project" "$VOLUME_ID"
if acceptance_remove_owned_volume "$v_project" "$INSTANCE" "$PROJECT_ID" "$VOLUME_ID" >/dev/null 2>&1; then
  fail "volume with a different project ID was removed"
fi
volume_exists "$v_project" || fail "volume with a different project ID was deleted"
ok "volume with a different project ID is preserved"

# Matching name, different volume ID: preserved.
v_volume="dockyard-vol-itest-accept-${NS}-volume"
make_volume "$v_volume" "$INSTANCE" "$PROJECT_ID" "another-volume"
if acceptance_remove_owned_volume "$v_volume" "$INSTANCE" "$PROJECT_ID" "$VOLUME_ID" >/dev/null 2>&1; then
  fail "volume with a different volume ID was removed"
fi
volume_exists "$v_volume" || fail "volume with a different volume ID was deleted"
ok "volume with a different volume ID is preserved"

# Missing labels: preserved.
v_nomanaged="dockyard-vol-itest-accept-${NS}-nomanaged"
docker volume create --label "dockyard.instance=$INSTANCE" --label "dockyard.project=$PROJECT_ID" \
  --label "dockyard.volume=$VOLUME_ID" --label "dockyard.volume.role=application-data" \
  "$v_nomanaged" >/dev/null
CLEAN_VOLUMES+=("$v_nomanaged")
if acceptance_remove_owned_volume "$v_nomanaged" "$INSTANCE" "$PROJECT_ID" "$VOLUME_ID" >/dev/null 2>&1; then
  fail "volume missing dockyard.managed was removed"
fi
volume_exists "$v_nomanaged" || fail "volume missing dockyard.managed was deleted"

v_novolume="dockyard-vol-itest-accept-${NS}-novolume"
docker volume create --label "dockyard.managed=true" --label "dockyard.instance=$INSTANCE" \
  --label "dockyard.project=$PROJECT_ID" --label "dockyard.volume.role=application-data" \
  "$v_novolume" >/dev/null
CLEAN_VOLUMES+=("$v_novolume")
if acceptance_remove_owned_volume "$v_novolume" "$INSTANCE" "$PROJECT_ID" "$VOLUME_ID" >/dev/null 2>&1; then
  fail "volume missing dockyard.volume was removed"
fi
volume_exists "$v_novolume" || fail "volume missing dockyard.volume was deleted"

# Malformed label values: preserved.
v_badmanaged="dockyard-vol-itest-accept-${NS}-badmanaged"
make_volume "$v_badmanaged" "$INSTANCE" "$PROJECT_ID" "$VOLUME_ID" "yes"
if acceptance_remove_owned_volume "$v_badmanaged" "$INSTANCE" "$PROJECT_ID" "$VOLUME_ID" >/dev/null 2>&1; then
  fail "volume with malformed dockyard.managed was removed"
fi
volume_exists "$v_badmanaged" || fail "volume with malformed dockyard.managed was deleted"

v_badrole="dockyard-vol-itest-accept-${NS}-badrole"
make_volume "$v_badrole" "$INSTANCE" "$PROJECT_ID" "$VOLUME_ID" "true" "wrong-role"
if acceptance_remove_owned_volume "$v_badrole" "$INSTANCE" "$PROJECT_ID" "$VOLUME_ID" >/dev/null 2>&1; then
  fail "volume with malformed role label was removed"
fi
volume_exists "$v_badrole" || fail "volume with malformed role label was deleted"
ok "missing and malformed ownership labels cause cleanup to refuse deletion"

# Application network ownership requires the exact name and labels.
n_good="dockyard-project-itest-accept-${NS}"
docker network create --label "dockyard.managed=true" \
  --label "dockyard.project=itest-accept-${NS}" "$n_good" >/dev/null
CLEAN_NETWORKS+=("$n_good")
acceptance_network_owned "$n_good" "itest-accept-${NS}" || fail "owned network was not recognised"
if acceptance_network_owned "$n_good" "another-project"; then
  fail "network with a different project label was accepted as owned"
fi
n_other="dockyard-project-itest-accept-${NS}-other"
docker network create --label "dockyard.managed=true" \
  --label "dockyard.project=another-project" "$n_other" >/dev/null
CLEAN_NETWORKS+=("$n_other")
if acceptance_network_owned "$n_other" "itest-accept-${NS}"; then
  fail "network with another project label was accepted as owned"
fi
ok "application network ownership requires the exact name and labels"

# ---------------------------------------------------------------------------
# A failed run before volume creation leaves unrelated resources untouched.
SENTINEL_VOL="dockyard-vol-itest-sentinel-${NS}"
docker volume create --label "dockyard.managed=true" \
  --label "dockyard.project=acceptance-sentinel-${NS}" "$SENTINEL_VOL" >/dev/null
CLEAN_VOLUMES+=("$SENTINEL_VOL")
SENTINEL_CTR="itest-accept-sentinel-${NS}"
if docker image inspect alpine:3.20 >/dev/null 2>&1; then
  docker create --name "$SENTINEL_CTR" \
    --label "dockyard.managed=true" \
    --label "dockyard.project=acceptance-sentinel-${NS}" \
    alpine:3.20 sleep 600 >/dev/null
  CLEAN_CONTAINERS+=("$SENTINEL_CTR")
else
  SENTINEL_CTR=""
fi

free_port() {
  python3 - <<'PY'
import socket
s = socket.socket()
s.bind(("127.0.0.1", 0))
print(s.getsockname()[1])
s.close()
PY
}

# A pre-existing Compose project represented only by its network must be
# refused too, before Compose or cleanup can touch it.
EXISTING_PROJECT="dockyard-accept-existing-$NS"
EXISTING_NETWORK="${EXISTING_PROJECT}_default"
docker network create --label "com.docker.compose.project=$EXISTING_PROJECT" \
  --label "com.docker.compose.network=default" "$EXISTING_NETWORK" >/dev/null
CLEAN_NETWORKS+=("$EXISTING_NETWORK")
API_PORT=$(free_port)
PROXY_PORT=$(free_port)
PG_PORT=$(free_port)
GIT_PORT=$(free_port)
before_dirs=$(find /tmp -maxdepth 1 -mindepth 1 -name 'dockyard-accept.*' 2>/dev/null | wc -l)
set +e
out=$(DOCKYARD_ACCEPT_LOCK_FILE="$TMP/existing.lock" \
  DOCKYARD_ACCEPT_PROJECT="$EXISTING_PROJECT" \
  DOCKYARD_ACCEPT_API_ADDR="127.0.0.1:$API_PORT" \
  DOCKYARD_ACCEPT_PROXY_ADDR="127.0.0.1:$PROXY_PORT" \
  DOCKYARD_ACCEPT_POSTGRES_ADDR="127.0.0.1:$PG_PORT" \
  DOCKYARD_ACCEPT_GIT_PORT="$GIT_PORT" \
  bash scripts/acceptance.sh 2>&1)
status=$?
set -e
[ "$status" = 2 ] || fail "existing network project invocation exited $status, want 2: $out"
case "$out" in
  *"already exists on this host"*) ;;
  *) fail "existing network project was not refused: $out" ;;
esac
after_dirs=$(find /tmp -maxdepth 1 -mindepth 1 -name 'dockyard-accept.*' 2>/dev/null | wc -l)
[ "$after_dirs" = "$before_dirs" ] || fail "existing network refusal created temporary state"
docker network inspect "$EXISTING_NETWORK" >/dev/null 2>&1 || fail "existing project network was removed"
ok "pre-existing Compose project network is refused and preserved"

API_PORT=$(free_port)
PROXY_PORT=$(free_port)
PG_PORT=$(free_port)
GIT_PORT=$(free_port)
sed 's/^POSTGRES_PASSWORD=.*/POSTGRES_PASSWORD=/' deploy/.env >"$TMP/bad.env"
chmod 600 "$TMP/bad.env"
before_dirs=$(find /tmp -maxdepth 1 -mindepth 1 -name 'dockyard-accept.*' 2>/dev/null | wc -l)
set +e
out=$(DOCKYARD_ACCEPT_LOCK_FILE="$TMP/run.lock" \
  DOCKYARD_ACCEPT_BASE_ENV="$TMP/bad.env" \
  DOCKYARD_ACCEPT_PROJECT="dockyard-accept-test-$NS" \
  DOCKYARD_ACCEPT_VERSION="acceptance-isolation-test" \
  DOCKYARD_ACCEPT_API_ADDR="127.0.0.1:$API_PORT" \
  DOCKYARD_ACCEPT_PROXY_ADDR="127.0.0.1:$PROXY_PORT" \
  DOCKYARD_ACCEPT_POSTGRES_ADDR="127.0.0.1:$PG_PORT" \
  DOCKYARD_ACCEPT_GIT_PORT="$GIT_PORT" \
  DOCKYARD_ACCEPT_KEEP=0 \
  bash scripts/acceptance.sh 2>&1)
status=$?
set -e
[ "$status" -ne 0 ] || fail "invalid acceptance configuration unexpectedly succeeded: $out"
after_dirs=$(find /tmp -maxdepth 1 -mindepth 1 -name 'dockyard-accept.*' 2>/dev/null | wc -l)
[ "$after_dirs" = "$before_dirs" ] || fail "failed run left a temporary working directory"
volume_exists "$SENTINEL_VOL" || fail "failed run removed an unrelated volume"
if [ -n "$SENTINEL_CTR" ]; then
  docker container inspect "$SENTINEL_CTR" >/dev/null 2>&1 || fail "failed run removed an unrelated container"
fi
ok "failed run before volume creation preserves unrelated resources"

echo "all acceptance isolation checks passed"
