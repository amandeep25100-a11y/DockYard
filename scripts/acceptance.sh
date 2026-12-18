#!/usr/bin/env bash
# Complete production acceptance run.
#
#   ./scripts/acceptance.sh
#
# It starts the real production Compose stack under its own project name, deploys
# a real Git repository through the real proxy, proves that a managed volume
# keeps its data across redeploy and rollback, rotates the master key, restarts
# the worker during a deployment, backs up and restores both the database and the
# volume, and tears everything down.
#
# It refuses to run against the production project name: the teardown removes
# the stack's volumes, which is only acceptable for a test installation.
#
# The account, password and secret value below are fixed test fixtures in a
# database that is deleted at the end. They are not credentials for any real
# installation and grant nothing outside this run.
#
# It does not restart the Docker daemon, does not scan the image for CVEs (that
# is the CI security job) and does not push or publish anything.
#
# Acceptance addresses are independent of the production addresses in
# deploy/.env (which is read for credentials and copied to a temporary file,
# never modified):
#   DOCKYARD_ACCEPT_PROJECT        Compose project (default dockyard-accept-<run id>)
#   DOCKYARD_ACCEPT_VERSION        image tag (default acceptance)
#   DOCKYARD_ACCEPT_API_ADDR       API bind/URL (default 127.0.0.1:18190)
#   DOCKYARD_ACCEPT_PROXY_ADDR     proxy bind/URL (default 127.0.0.1:18180)
#   DOCKYARD_ACCEPT_POSTGRES_ADDR  PostgreSQL bind/host (default 127.0.0.1:15532)
#   DOCKYARD_ACCEPT_PUBLIC_HOST    application host suffix (default localhost)
#   DOCKYARD_ACCEPT_GIT_PORT       test Git HTTP port (default 18099)
#   DOCKYARD_ACCEPT_LOCK_FILE      host lock file (default /tmp/dockyard-acceptance.lock)
#
# One acceptance run holds a host-wide lock. A second concurrent run is refused
# before it creates files, changes state or invokes Compose. Cleanup verifies the
# ownership labels of the exact volume records this run created and preserves
# anything it cannot prove it owns.
#
# An occupied acceptance port is refused before Compose is touched.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
export PATH="$ROOT/.toolchain/go/bin:$PATH"

step() { printf '\n\033[1m== %s\033[0m\n' "$1"; }
fail() { printf '\nFAILED: %s\n' "$1" >&2; exit 1; }
refuse() { printf '\nREFUSED: %s\n' "$1" >&2; exit 2; }
ok()   { printf '   ok: %s\n' "$1"; }

# shellcheck source=scripts/acceptance-lib.sh
. "$ROOT/scripts/acceptance-lib.sh"

# A unique run identifier gives both this run's application project slug and
# its default Compose project a fresh identity. It is bounded and uses only
# lowercase hex letters and digits.
RUN_ID="$(acceptance_new_run_id)"
SLUG="$(acceptance_project_slug "$RUN_ID")"
acceptance_valid_slug "$SLUG" || refuse "generated project slug '$SLUG' is invalid"
PROJECT="${DOCKYARD_ACCEPT_PROJECT:-dockyard-accept-${RUN_ID}}"
case "$PROJECT" in
  dockyard|dockyard-accept|dockyard-selftest|dock_yard)
    refuse "$PROJECT is an existing shared Compose project; choose a unique DOCKYARD_ACCEPT_PROJECT" ;;
esac

# Acquire the host-side lock before any temporary file, state change or
# Compose invocation. Process exit releases the lock automatically.
LOCK_FILE="${DOCKYARD_ACCEPT_LOCK_FILE:-/tmp/dockyard-acceptance.lock}"
acceptance_lock_acquire "$LOCK_FILE" || exit 2

BASE_ENV="${DOCKYARD_ACCEPT_BASE_ENV:-$ROOT/deploy/.env}"
[ -f "$BASE_ENV" ] || refuse "missing $BASE_ENV; copy deploy/.env.production.example to deploy/.env first"

# Credentials and deployment defaults come from the operator's env file.
# Acceptance overrides are written to a separate temporary copy below.
# Do not export the base file here: its production addresses must not override
# the acceptance addresses during Compose interpolation.
# shellcheck disable=SC1090
. "$BASE_ENV"

API_ADDR="${DOCKYARD_ACCEPT_API_ADDR:-127.0.0.1:18190}"
PROXY_ADDR="${DOCKYARD_ACCEPT_PROXY_ADDR:-127.0.0.1:18180}"
POSTGRES_ADDR="${DOCKYARD_ACCEPT_POSTGRES_ADDR:-127.0.0.1:15532}"
PUBLIC_HOST="${DOCKYARD_ACCEPT_PUBLIC_HOST:-localhost}"
GIT_PORT="${DOCKYARD_ACCEPT_GIT_PORT:-18099}"
ACCEPT_VERSION="${DOCKYARD_ACCEPT_VERSION:-acceptance}"

valid_addr() { # host:port
  local host=${1%:*} port=${1##*:}
  [ -n "$host" ] && [ "$host" != "$1" ] || return 1
  case "$port" in ''|*[!0-9]*) return 1 ;; esac
  [ "$port" -ge 1 ] && [ "$port" -le 65535 ]
}
valid_addr "$API_ADDR" || refuse "DOCKYARD_ACCEPT_API_ADDR must be host:port with a port from 1 to 65535 (got '$API_ADDR')"
valid_addr "$PROXY_ADDR" || refuse "DOCKYARD_ACCEPT_PROXY_ADDR must be host:port with a port from 1 to 65535 (got '$PROXY_ADDR')"
valid_addr "$POSTGRES_ADDR" || refuse "DOCKYARD_ACCEPT_POSTGRES_ADDR must be host:port with a port from 1 to 65535 (got '$POSTGRES_ADDR')"
case "$GIT_PORT" in ''|*[!0-9]*) refuse "DOCKYARD_ACCEPT_GIT_PORT must be a port number (got '$GIT_PORT')" ;; esac
[ "$GIT_PORT" -ge 1 ] && [ "$GIT_PORT" -le 65535 ] || refuse "DOCKYARD_ACCEPT_GIT_PORT is out of range (got '$GIT_PORT')"

# Fail before Compose or cleanup can touch anything if an address is occupied.
declare -A USED_ADDRS=()
check_free_addr() { # label, host:port, env name
  local label=$1 addr=$2 var=$3 host port key
  host=${addr%:*}
  port=${addr##*:}
  key="$host:$port"
  if [ -n "${USED_ADDRS[$key]:-}" ]; then
    refuse "$label address $addr is also configured for another acceptance service; set $var independently"
  fi
  USED_ADDRS[$key]=1
  if ! python3 - "$host" "$port" <<'PY'
import socket
import sys

host, port = sys.argv[1], int(sys.argv[2])
family = socket.AF_INET6 if ":" in host else socket.AF_INET
sock = socket.socket(family, socket.SOCK_STREAM)
try:
    sock.bind((host, port))
except OSError:
    sys.exit(1)
finally:
    sock.close()
PY
  then
    refuse "$label port $addr is already in use; stop the listener or set $var to a free address"
  fi
}
check_free_addr "API" "$API_ADDR" DOCKYARD_ACCEPT_API_ADDR
check_free_addr "proxy" "$PROXY_ADDR" DOCKYARD_ACCEPT_PROXY_ADDR
check_free_addr "PostgreSQL" "$POSTGRES_ADDR" DOCKYARD_ACCEPT_POSTGRES_ADDR
check_free_addr "git server" "127.0.0.1:$GIT_PORT" DOCKYARD_ACCEPT_GIT_PORT

# Refuse to take over a Compose project that already exists on this host. With
# the unique default above this is normally empty; an explicit override must not
# point at another project's containers or volumes.
# A failed Docker query is an unknown state, not an empty project: refuse it
# instead of assuming the name is free.
if ! existing_containers=$(docker ps -aq --filter "label=com.docker.compose.project=$PROJECT" 2>/dev/null); then
  refuse "cannot list containers for Compose project $PROJECT; refusing to assume the name is free"
fi
if ! existing_volumes=$(docker volume ls -q --filter "label=com.docker.compose.project=$PROJECT" 2>/dev/null); then
  refuse "cannot list volumes for Compose project $PROJECT; refusing to assume the name is free"
fi
if ! existing_networks=$(docker network ls -q --filter "label=com.docker.compose.project=$PROJECT" 2>/dev/null); then
  refuse "cannot list networks for Compose project $PROJECT; refusing to assume the name is free"
fi
if [ -n "$existing_containers" ] || [ -n "$existing_volumes" ] || [ -n "$existing_networks" ]; then
  refuse "Compose project $PROJECT already exists on this host; leave it untouched and choose a unique DOCKYARD_ACCEPT_PROJECT"
fi

API="http://${API_ADDR}"
PROXY="http://${PROXY_ADDR}"
PG_CONTAINER="${PROJECT}-postgres-1"
PG_PORT="${POSTGRES_ADDR##*:}"
PG_BIND_ADDR="${POSTGRES_ADDR%:*}"
DATABASE_URL="postgres://${POSTGRES_USER}:${POSTGRES_PASSWORD}@${POSTGRES_ADDR}/${POSTGRES_DB}?sslmode=disable"

# State used by cleanup. Initialised before the trap so an early signal is safe.
WORK=""
JAR=""
ACCEPT_ENV=""
GIT_SERVER_PID=""
PID=""
INSTANCE_ID=""
DOCKER_VOLUME=""
RDOCKER=""
OWNED_VOLUMES=()
COMPOSE=()
CLEANUP_DONE=0

db_instance_id() {
  docker exec "$PG_CONTAINER" psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Atc \
    "SELECT value FROM platform_settings WHERE key='instance_id'" 2>/dev/null | head -n 1
}

container_identity() { # container id or name -> name<TAB>id<TAB>deployment
  local target=$1 raw
  raw=$(docker container inspect --format '{{json .}}' "$target" 2>/dev/null) || return 1
  python3 - "$raw" "$SLUG" <<'PY'
import json
import sys

raw, slug = sys.argv[1:3]
try:
    info = json.loads(raw)
except Exception:
    sys.exit(1)
labels = ((info.get("Config") or {}).get("Labels")) or {}
name = (info.get("Name") or "").lstrip("/")
cid = info.get("Id") or ""
dep = labels.get("dockyard.deployment") or ""
if labels.get("dockyard.managed") != "true" or labels.get("dockyard.project") != slug:
    sys.exit(1)
if not name or not cid or not dep:
    sys.exit(1)
print(f"{name}\t{cid}\t{dep}")
PY
}

container_record_owned() { # name docker id deployment id
  local cname=$1 cid=$2 dep=$3 found
  found=$(docker exec -i "$PG_CONTAINER" psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" \
    -v ON_ERROR_STOP=1 -v cname="$cname" -v cid="$cid" -v pid="$PID" \
    -v dep="$dep" -v instance="$INSTANCE_ID" -At <<'SQL'
SELECT 1 FROM containers c
JOIN deployments d ON d.id=c.deployment_id
WHERE c.name = :'cname'
  AND d.project_id = :'pid'::uuid
  AND d.id::text = :'dep'
  AND (c.docker_id = '' OR c.docker_id = :'cid')
  AND (SELECT value FROM platform_settings WHERE key='instance_id') = :'instance'
LIMIT 1;
SQL
) || return 1
  [ "$found" = "1" ]
}

remove_app_containers() {
  [ -n "${SLUG:-}" ] && [ -n "${PID:-}" ] && [ -n "${INSTANCE_ID:-}" ] || return 0
  [ -n "${PG_CONTAINER:-}" ] || return 0
  local cid identity cname did dep
  while IFS= read -r cid; do
    [ -n "$cid" ] || continue
    if ! identity=$(container_identity "$cid"); then
      echo "   preserved container $cid: labels do not prove project $SLUG" >&2
      continue
    fi
    IFS=$'\t' read -r cname did dep <<<"$identity"
    if ! container_record_owned "$cname" "$did" "$dep"; then
      echo "   preserved container $cname: no matching record in this acceptance database" >&2
      continue
    fi
    if ! docker rm -f "$did" >/dev/null 2>&1; then
      echo "   could not remove container $cname" >&2
    fi
  done < <(docker ps -aq --filter "label=dockyard.managed=true" \
    --filter "label=dockyard.project=$SLUG" 2>/dev/null || true)
}

remove_project_network() {
  [ -n "${SLUG:-}" ] && [ -n "${PID:-}" ] && [ -n "${INSTANCE_ID:-}" ] || return 0
  [ -n "${PG_CONTAINER:-}" ] || return 0
  local network="dockyard-project-$SLUG" found
  if ! docker network inspect "$network" >/dev/null 2>&1; then
    return 0
  fi
  if ! acceptance_network_owned "$network" "$SLUG"; then
    echo "   preserved network $network: labels do not prove project $SLUG" >&2
    return 0
  fi
  found=$(docker exec -i "$PG_CONTAINER" psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" \
    -v ON_ERROR_STOP=1 -v pid="$PID" -v slug="$SLUG" -v instance="$INSTANCE_ID" -At <<'SQL'
SELECT 1 FROM projects
WHERE id = :'pid'::uuid AND slug = :'slug' AND deleted_at IS NULL
  AND (SELECT value FROM platform_settings WHERE key='instance_id') = :'instance'
LIMIT 1;
SQL
) || found=""
  if [ "$found" != "1" ]; then
    echo "   preserved network $network: no matching project record in this acceptance database" >&2
    return 0
  fi
  docker network rm "$network" >/dev/null 2>&1 || echo "   could not remove network $network" >&2
}

remove_owned_volumes() {
  local entry name instance project volume
  if [ "${#OWNED_VOLUMES[@]}" -eq 0 ]; then
    return 0
  fi
  for entry in "${OWNED_VOLUMES[@]}"; do
    IFS='|' read -r name instance project volume <<<"$entry"
    acceptance_remove_owned_volume "$name" "$instance" "$project" "$volume" || true
  done
}

register_owned_volume() { # docker_name api_volume_id
  local docker_name=$1 volume_id=$2 row
  if [ -z "${INSTANCE_ID:-}" ]; then
    INSTANCE_ID="$(db_instance_id)" || true
  fi
  [ -n "${INSTANCE_ID:-}" ] || return 1
  row=$(docker exec -i "$PG_CONTAINER" psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" \
    -v ON_ERROR_STOP=1 -v vid="$volume_id" -v pid="$PID" -v dname="$docker_name" -At <<'SQL'
SELECT id::text || '|' || project_id::text || '|' || docker_name
FROM managed_volumes
WHERE id = :'vid'::uuid AND project_id = :'pid'::uuid AND status='active';
SQL
) || return 1
  [ "$row" = "${volume_id}|${PID}|${docker_name}" ] || return 1
  OWNED_VOLUMES+=("${docker_name}|${INSTANCE_ID}|${PID}|${volume_id}")
}

restore_original_key() {
  [ -n "${WORK:-}" ] && [ -f "$WORK/keyring.orig" ] || return 0
  if [ -f deploy/secrets/encryption.key ] && ! cmp -s "$WORK/keyring.orig" deploy/secrets/encryption.key; then
    # Keep the acceptance keyring in the inspection directory before the
    # operator's original keyring is put back.
    cp deploy/secrets/encryption.key "$WORK/encryption.key.acceptance" || return 1
    chmod 600 "$WORK/encryption.key.acceptance" || return 1
  fi
  cp "$WORK/keyring.orig" deploy/secrets/encryption.key || return 1
  chmod 600 deploy/secrets/encryption.key || return 1
}

cleanup() {
  local status=$?
  # Ignore further signals while cleanup runs: a second signal must not stop
  # cleanup halfway or release the lock before cleanup finishes.
  trap '' INT TERM HUP
  trap - EXIT
  if [ "${CLEANUP_DONE:-0}" = 1 ]; then
    exit "$status"
  fi
  CLEANUP_DONE=1
  if [ -n "${GIT_SERVER_PID:-}" ]; then
    kill "$GIT_SERVER_PID" 2>/dev/null || true
    wait "$GIT_SERVER_PID" 2>/dev/null || true
  fi
  if [ "${DOCKYARD_ACCEPT_KEEP:-0}" = "1" ]; then
    restore_original_key || echo "   could not restore the original encryption key" >&2
    echo "keeping the stack and ${WORK:-temporary files} for inspection"
    if [ -n "${WORK:-}" ] && [ -f "$WORK/keyring.orig" ]; then
      echo "original encryption key backup: $WORK/keyring.orig"
      [ -f "$WORK/encryption.key.acceptance" ] && echo "acceptance rotation keyring: $WORK/encryption.key.acceptance"
    fi
  else
    # Verify and remove only this run's application containers while its own
    # database is still available to prove each record, then only the exact
    # managed volumes this run registered after label verification, then only
    # this run's Compose project.
    remove_app_containers || true
    remove_project_network || true
    remove_owned_volumes || true
    if [ "${#COMPOSE[@]}" -gt 0 ]; then
      "${COMPOSE[@]}" down -v >/dev/null 2>&1 || true
    fi
    restore_original_key || echo "   could not restore the original encryption key" >&2
    if [ -n "${WORK:-}" ]; then
      rm -rf -- "$WORK"
    fi
  fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

WORK="$(mktemp -d /tmp/dockyard-accept.XXXXXX)"
chmod 700 "$WORK"
JAR="$WORK/jar"
ACCEPT_ENV="$WORK/accept.env"

# Derive an isolated Compose environment file from deploy/.env. The operator's
# file is never modified, and each overridden key is written once so env_file
# has no duplicate entries.
ACCEPT_VERSION="$ACCEPT_VERSION" \
ACCEPT_API_ADDR="$API_ADDR" \
ACCEPT_PROXY_ADDR="$PROXY_ADDR" \
ACCEPT_PROXY_PORT="${PROXY_ADDR##*:}" \
ACCEPT_PUBLIC_HOST="$PUBLIC_HOST" \
ACCEPT_POSTGRES_BIND_ADDR="$PG_BIND_ADDR" \
ACCEPT_POSTGRES_PORT="$PG_PORT" \
ACCEPT_DATABASE_URL="$DATABASE_URL" \
python3 - "$BASE_ENV" "$ACCEPT_ENV" <<'PY'
import os
import sys

base, out_path = sys.argv[1], sys.argv[2]
overrides = {
    "DOCKYARD_VERSION": os.environ["ACCEPT_VERSION"],
    "DOCKYARD_API_ADDR": os.environ["ACCEPT_API_ADDR"],
    "DOCKYARD_API_BASE_URL": "http://" + os.environ["ACCEPT_API_ADDR"],
    "DOCKYARD_PROXY_ADDR": os.environ["ACCEPT_PROXY_ADDR"],
    "DOCKYARD_PROXY_PORT": os.environ["ACCEPT_PROXY_PORT"],
    "DOCKYARD_PUBLIC_HOST": os.environ["ACCEPT_PUBLIC_HOST"],
    "DOCKYARD_COOKIE_SECURE": "false",
    "POSTGRES_BIND_ADDR": os.environ["ACCEPT_POSTGRES_BIND_ADDR"],
    "POSTGRES_PORT": os.environ["ACCEPT_POSTGRES_PORT"],
    "DATABASE_URL": os.environ["ACCEPT_DATABASE_URL"],
}
seen = set()
with open(base, encoding="utf-8") as src, open(out_path, "w", encoding="utf-8") as dst:
    for line in src.read().splitlines(keepends=True):
        stripped = line.strip()
        if stripped and not stripped.startswith("#") and "=" in line:
            key = line.split("=", 1)[0].strip()
            if key in overrides:
                if key not in seen:
                    dst.write(f"{key}={overrides[key]}\n")
                    seen.add(key)
                continue
        dst.write(line if line.endswith("\n") else line + "\n")
    for key, value in overrides.items():
        if key not in seen:
            dst.write(f"{key}={value}\n")
PY
chmod 600 "$ACCEPT_ENV"
# Export the acceptance values so Compose interpolation, container env_file,
# health checks, test clients and cleanup all see the same configuration even
# if the caller's shell has other Dockyard variables exported.
export POSTGRES_USER POSTGRES_PASSWORD POSTGRES_DB
export DOCKYARD_VERSION="$ACCEPT_VERSION"
export DOCKYARD_API_ADDR="$API_ADDR"
export DOCKYARD_API_BASE_URL="http://${API_ADDR}"
export DOCKYARD_PROXY_ADDR="$PROXY_ADDR"
export DOCKYARD_PROXY_PORT="${PROXY_ADDR##*:}"
export DOCKYARD_PUBLIC_HOST="$PUBLIC_HOST"
export DOCKYARD_COOKIE_SECURE=false
export POSTGRES_BIND_ADDR="$PG_BIND_ADDR"
export POSTGRES_PORT="$PG_PORT"
export DATABASE_URL
export DOCKYARD_COMPOSE_ENV_FILE="$ACCEPT_ENV"
COMPOSE=(docker compose --env-file "$ACCEPT_ENV" -p "$PROJECT" -f deploy/compose.production.yml)

json() { python3 -c "import json,sys;d=json.load(sys.stdin);print($1)"; }

wait_http() { # url, seconds
  for _ in $(seq 1 "$2"); do
    if curl -fsS -o /dev/null "$1" 2>/dev/null; then return 0; fi
    sleep 1
  done
  return 1
}

wait_state() { # deployment id, wanted state, seconds
  local id=$1 want=$2 limit=$3 state
  for _ in $(seq 1 $((limit / 3))); do
    state=$(curl -sS -b "$JAR" "$API/api/deployments/$id" | json 'd.get("deployment",d)["state"]')
    [ "$state" = "$want" ] && return 0
    case "$state" in FAILED|CANCELLED|STOPPED) echo "   deployment $id ended in $state"; return 1 ;; esac
    sleep 3
  done
  echo "   deployment $id still $state after ${limit}s"
  return 1
}

deploy() { # project id -> deployment id
  curl -sS -b "$JAR" -X POST "$API/api/projects/$1/deployments" \
    -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" -d '{}' | json 'd["id"]'
}

app_curl() { curl -sS -H "Host: $1.$PUBLIC_HOST" "$PROXY/"; }

# ---------------------------------------------------------------------------
# The keyring is mounted read-only into the containers, so rotation runs on the
# host. The original file is restored at the end: this run must not leave the
# operator's keyring changed.
cp deploy/secrets/encryption.key "$WORK/keyring.orig"

step "1. clean production installation"
"${COMPOSE[@]}" down -v >/dev/null 2>&1 || true
"${COMPOSE[@]}" up -d >/dev/null
wait_http "$API/healthz" 90 || fail "API did not become healthy"
for svc in api worker proxy postgres; do
  health=""
  for _ in $(seq 1 90); do
    health=$(docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}{{.State.Status}}{{end}}' "${PROJECT}-${svc}-1" 2>/dev/null || echo missing)
    [ "$health" = "healthy" ] && break
    sleep 1
  done
  [ "$health" = "healthy" ] || fail "$svc is $health"
  ok "$svc healthy"
done

# ---------------------------------------------------------------------------
step "2. first administrator, then registration is closed"
curl -sS -c "$JAR" -X POST "$API/api/auth/register" -H 'Content-Type: application/json' \
  -d '{"email":"accept@example.test","username":"accept","password":"acceptance-password-1","display_name":"Acceptance"}' \
  -o "$WORK/register.json" -w '%{http_code}' >"$WORK/register.code"
[ "$(cat "$WORK/register.code")" = "200" ] || fail "first registration returned $(cat "$WORK/register.code")"
ok "first administrator created"
code=$(curl -sS -o /dev/null -w '%{http_code}' -X POST "$API/api/auth/register" -H 'Content-Type: application/json' \
  -d '{"email":"second@example.test","username":"second","password":"acceptance-password-2","display_name":"Second"}')
[ "$code" = "403" ] || [ "$code" = "409" ] || fail "second registration returned $code, expected a refusal"
ok "second registration refused ($code)"

CSRF=$(json 'd["csrf_token"]' <"$WORK/register.json")
curl -sS -c "$JAR" -b "$JAR" -X POST "$API/api/auth/login" -H 'Content-Type: application/json' \
  -d '{"email":"accept@example.test","password":"acceptance-password-1"}' -o "$WORK/login.json"
CSRF=$(json 'd["csrf_token"]' <"$WORK/login.json")
ok "authenticated"

# ---------------------------------------------------------------------------
step "3. Git repository served over HTTP"
mkdir -p "$WORK/repo" "$WORK/serve"
cat >"$WORK/repo/Dockerfile" <<'EOF'
FROM alpine:3.20
RUN apk add --no-cache busybox-extras && mkdir -p /data
COPY server.sh /app/server.sh
RUN chmod +x /app/server.sh
EXPOSE 8080
CMD ["/app/server.sh"]
EOF
cat >"$WORK/repo/server.sh" <<'EOF'
#!/bin/sh
set -e
[ -f /data/marker ] || echo "written-by-v1" > /data/marker
echo v1 > /data/version
echo "<h1>v1</h1>" > /data/index.html
exec httpd -f -p 8080 -h /data
EOF
( cd "$WORK/repo" && git init -q -b main . && git add -A \
  && git -c user.email=accept@example.test -c user.name=acceptance commit -qm v1 )
git clone -q --bare "$WORK/repo" "$WORK/serve/app.git"
git -C "$WORK/serve/app.git" update-server-info
# Close the lock descriptor in the long-lived background server so an
# interrupted run cannot leave the lock held by an orphan child.
( exec 9>&-; cd "$WORK/serve" && exec python3 -m http.server "$GIT_PORT" --bind 127.0.0.1 >"$WORK/git.log" 2>&1 ) &
GIT_SERVER_PID=$!
sleep 1
curl -fsS -o /dev/null "http://127.0.0.1:$GIT_PORT/app.git/info/refs?service=git-upload-pack" || fail "git server did not start"
ok "repository reachable at http://127.0.0.1:$GIT_PORT/app.git"

# ---------------------------------------------------------------------------
step "4. project, managed volume and service"
# The project slug is generated per run, so the managed volume name is unique
# and no global name-prefix cleanup is needed or allowed.
EXPECTED_NAME="Acceptance $RUN_ID"
PID=$(curl -sS -b "$JAR" -X POST "$API/api/projects" -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
  -d "{\"name\":\"$EXPECTED_NAME\",\"repo_provider\":\"git\",\"repo_url\":\"http://127.0.0.1:$GIT_PORT/app.git\",\"repo_branch\":\"main\"}" | json 'd["id"]')
[ -n "$PID" ] || fail "project was not created"
PROJECT_SLUG=$(curl -sS -b "$JAR" "$API/api/projects/$PID" | json 'd.get("project",d)["slug"]')
[ "$PROJECT_SLUG" = "$SLUG" ] || fail "project slug '$PROJECT_SLUG' differs from this run's expected slug '$SLUG'"
ok "project $SLUG"

curl -sS -b "$JAR" -X POST "$API/api/projects/$PID/volumes" -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
  -d '{"name":"app-data","description":"acceptance"}' -o "$WORK/volume.json" -w '%{http_code}' >"$WORK/volume.code"
[ "$(cat "$WORK/volume.code")" = "201" ] || fail "volume creation returned $(cat "$WORK/volume.code"): $(cat "$WORK/volume.json")"
VID=$(json 'd["id"]' <"$WORK/volume.json")
DOCKER_VOLUME=$(curl -sS -b "$JAR" "$API/api/projects/$PID/volumes" | json '[v for v in (d.get("volumes") or d) if v["id"]=="'"$VID"'"][0]["docker_name"]')
register_owned_volume "$DOCKER_VOLUME" "$VID" || fail "could not register the volume record for isolated cleanup"
ok "volume $DOCKER_VOLUME"

curl -sS -b "$JAR" -X POST "$API/api/projects/$PID/services" -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
  -d "{\"name\":\"web\",\"type\":\"frontend\",\"internal_port\":8080,\"health_path\":\"/\",\"public\":true,\"build_config\":{\"port\":8080,\"health_path\":\"/\",\"volumes\":[{\"volume_id\":\"$VID\",\"mount_path\":\"/data\"}]}}" \
  -o /dev/null -w '%{http_code}' >"$WORK/service.code"
[ "$(cat "$WORK/service.code")" = "201" ] || fail "service creation returned $(cat "$WORK/service.code")"
ok "service web mounts /data"

# ---------------------------------------------------------------------------
step "5. deploy v1, readiness, proxy"
D1=$(deploy "$PID")
wait_state "$D1" RUNNING 240 || fail "v1 did not reach RUNNING"
body=$(app_curl "$SLUG")
case "$body" in *v1*) ok "proxy served v1" ;; *) fail "proxy did not serve v1: $body" ;; esac
C1=$(docker ps --filter "label=dockyard.project=$SLUG" --format '{{.Names}}' | head -1)
[ -n "$C1" ] || fail "no container for the project"
docker exec "$C1" test -f /data/marker || fail "the application did not write to its volume"
ok "container $C1 wrote /data/marker"

# ---------------------------------------------------------------------------
step "6. redeploy v2 keeps the data"
( cd "$WORK/repo" && sed -i 's/v1/v2/g' server.sh && git add -A \
  && git -c user.email=accept@example.test -c user.name=acceptance commit -qm v2 \
  && git push -q "$WORK/serve/app.git" main )
git -C "$WORK/serve/app.git" update-server-info
D2=$(deploy "$PID")
wait_state "$D2" RUNNING 240 || fail "v2 did not reach RUNNING"
body=$(app_curl "$SLUG")
case "$body" in *v2*) ok "proxy served v2" ;; *) fail "proxy did not serve v2: $body" ;; esac
C2=$(docker ps --filter "label=dockyard.project=$SLUG" --format '{{.Names}}' | head -1)
[ "$C2" != "$C1" ] || fail "the container was not replaced"
[ "$(docker exec "$C2" cat /data/marker)" = "written-by-v1" ] || fail "the marker did not survive redeploy"
ok "marker survived redeploy into $C2"

# ---------------------------------------------------------------------------
step "7. rollback keeps the data"
D3=$(curl -sS -b "$JAR" -X POST "$API/api/deployments/$D1/rollback" -H 'Content-Type: application/json' \
  -H "X-CSRF-Token: $CSRF" -d '{}' | json 'd["id"]')
wait_state "$D3" RUNNING 240 || fail "rollback did not reach RUNNING"
body=$(app_curl "$SLUG")
case "$body" in *v1*) ok "proxy served v1 after rollback" ;; *) fail "rollback did not serve v1: $body" ;; esac
C3=$(docker ps --filter "label=dockyard.project=$SLUG" --format '{{.Names}}' | head -1)
[ "$(docker exec "$C3" cat /data/marker)" = "written-by-v1" ] || fail "the marker did not survive rollback"
count=$(docker ps --filter "label=dockyard.project=$SLUG" --format '{{.Names}}' | wc -l)
[ "$count" = "1" ] || fail "$count containers are running for one project"
ok "marker survived rollback; exactly one container is running"

# ---------------------------------------------------------------------------
step "8. secret is encrypted at rest and not exposed"
curl -sS -b "$JAR" -X PUT "$API/api/projects/$PID/env" -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
  -d '{"key":"ACCEPT_SECRET","value":"acceptance-secret-value"}' -o /dev/null -w '%{http_code}' >"$WORK/env.code"
[ "$(cat "$WORK/env.code")" = "200" ] || fail "secret write returned $(cat "$WORK/env.code")"
prefix=$(docker exec "$PG_CONTAINER" psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Atc \
  "SELECT encode(substring(value_enc from 1 for 7),'hex') FROM env_vars WHERE key='ACCEPT_SECRET'")
# 7 bytes: magic \x89DKY (4), format (1), key version big-endian (2).
case "$prefix" in 89444b59010001) ok "ciphertext is version 1 ($prefix)" ;; *) fail "unexpected ciphertext prefix $prefix" ;; esac
listed=$(curl -sS -b "$JAR" "$API/api/projects/$PID/env")
case "$listed" in *acceptance-secret-value*) fail "the secret value is exposed in the listing" ;; *) ok "listing does not contain the value" ;; esac

# ---------------------------------------------------------------------------
step "9. master-key rotation"
KEYS="$WORK/dockyard-keys"
go build -o "$KEYS" ./cmd/dockyard-keys
export DOCKYARD_ENCRYPTION_KEY_FILE="$ROOT/deploy/secrets/encryption.key"
export DATABASE_URL
"$KEYS" add --version 2 --generate >/dev/null
"${COMPOSE[@]}" restart api worker proxy >/dev/null
wait_http "$API/healthz" 90 || fail "API did not return after the keyring change"
"$KEYS" rewrite | tail -2
"$KEYS" verify | tail -1
prefix=$(docker exec "$PG_CONTAINER" psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Atc \
  "SELECT encode(substring(value_enc from 1 for 7),'hex') FROM env_vars WHERE key='ACCEPT_SECRET'")
case "$prefix" in 89444b59010002) ok "ciphertext is now version 2 ($prefix)" ;; *) fail "rotation left prefix $prefix" ;; esac
curl -sS -c "$JAR" -b "$JAR" -X POST "$API/api/auth/login" -H 'Content-Type: application/json' \
  -d '{"email":"accept@example.test","password":"acceptance-password-1"}' -o "$WORK/login2.json"
CSRF=$(json 'd["csrf_token"]' <"$WORK/login2.json")
value=$(curl -sS -b "$JAR" "$API/api/projects/$PID/env?reveal=true" | json '[v["value"] for v in d["env"] if v["key"]=="ACCEPT_SECRET"][0]')
[ "$value" = "acceptance-secret-value" ] || fail "the rotated secret did not decrypt"
ok "rotated secret decrypts through the API"

# ---------------------------------------------------------------------------
step "10. worker restart during a deployment"
D4=$(deploy "$PID")
sleep 2
"${COMPOSE[@]}" restart worker >/dev/null
wait_http "$API/healthz" 60 || fail "API unreachable after the worker restart"
state=""
for _ in $(seq 1 80); do
  state=$(curl -sS -b "$JAR" "$API/api/deployments/$D4" | json 'd.get("deployment",d)["state"]')
  case "$state" in RUNNING|FAILED|CANCELLED|STOPPED) break ;; esac
  sleep 3
done
ok "deployment $D4 settled in $state after the restart"
body=$(app_curl "$SLUG")
case "$body" in *v1*|*v2*) ok "the application still serves traffic" ;; *) fail "the application is unreachable after the worker restart: $body" ;; esac
count=$(docker ps --filter "label=dockyard.project=$SLUG" --format '{{.Names}}' | wc -l)
[ "$count" = "1" ] || fail "$count containers are running after the restart"
ok "exactly one container is running"

# ---------------------------------------------------------------------------
step "11. reconciliation"
sleep 25
rec=$(curl -sS -b "$JAR" "$API/api/reconciliation")
last_ok=$(echo "$rec" | json 'd["last"]["ok"] if d.get("last") else "none"')
[ "$last_ok" = "True" ] || [ "$last_ok" = "true" ] || fail "the last reconciliation pass is not ok: $last_ok"
ok "last pass ok, open differences: $(echo "$rec" | json 'd["open_drift"]')"

# ---------------------------------------------------------------------------
step "12. database backup and restore into an isolated database"
cp "$ACCEPT_ENV" "$WORK/env"
echo "DOCKYARD_DB_CONTAINER=$PG_CONTAINER" >>"$WORK/env"
DOCKYARD_ENV_FILE="$WORK/env" ./scripts/backup.sh "$WORK/backups" >/dev/null
BACKUP=$(ls -t "$WORK"/backups/*.dump | head -1)
[ -n "$BACKUP" ] || fail "no database backup was written"
ok "database backup $(basename "$BACKUP")"
DOCKYARD_ENV_FILE="$WORK/env" ./scripts/restore.sh --backup "$BACKUP" --target-db dockyard_accept_restore --yes >/dev/null
ok "restored into dockyard_accept_restore"
live=$(docker exec "$PG_CONTAINER" psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Atc "SELECT count(*) FROM env_vars")
restored=$(docker exec "$PG_CONTAINER" psql -U "$POSTGRES_USER" -d dockyard_accept_restore -Atc "SELECT count(*) FROM env_vars")
[ "$live" = "$restored" ] || fail "restored env_vars count $restored differs from live $live"
ok "row counts match ($restored env_vars)"
restored_value=$(DATABASE_URL="postgres://$POSTGRES_USER:$POSTGRES_PASSWORD@${POSTGRES_ADDR}/dockyard_accept_restore?sslmode=disable" \
  DOCKYARD_ENCRYPTION_KEY_FILE=./deploy/secrets/encryption.key \
  go run ./cmd/dockyard-keys verify 2>&1 | tail -1)
case "$restored_value" in *"verified:"*) ok "restored secrets decrypt: $restored_value" ;; *) fail "restored secrets did not decrypt: $restored_value" ;; esac

# ---------------------------------------------------------------------------
step "13. volume backup and restore into a new managed volume"
./scripts/volume-backup.sh --volume "$DOCKER_VOLUME" --output "$WORK/volumes" >/dev/null
ARCHIVE=$(ls -t "$WORK"/volumes/*.tar.gz | head -1)
[ -n "$ARCHIVE" ] || fail "no volume backup was written"
ok "volume backup $(basename "$ARCHIVE")"
RVID=$(curl -sS -b "$JAR" -X POST "$API/api/projects/$PID/volumes" -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
  -d '{"name":"restored","description":"restore target"}' | json 'd["id"]')
RDOCKER=$(curl -sS -b "$JAR" "$API/api/projects/$PID/volumes" | json '[v for v in (d.get("volumes") or d) if v["id"]=="'"$RVID"'"][0]["docker_name"]')
register_owned_volume "$RDOCKER" "$RVID" || fail "could not register the restored volume record for isolated cleanup"
./scripts/volume-restore.sh --backup "$ARCHIVE" --target "$RDOCKER" >/dev/null
ok "restored into $RDOCKER"
restored_marker=$(docker run --rm -v "$RDOCKER:/data:ro" alpine:3.20 cat /data/marker)
[ "$restored_marker" = "written-by-v1" ] || fail "restored volume marker is '$restored_marker'"
ok "restored volume contains the application data"
# The container that serves traffic now: the restart test in step 10 replaced
# the one that step 7 recorded.
CURRENT=$(docker ps --filter "label=dockyard.project=$SLUG" --format '{{.Names}}' | head -1)
[ -n "$CURRENT" ] || fail "no application container is running"
source_marker=$(docker exec "$CURRENT" cat /data/marker)
[ "$source_marker" = "written-by-v1" ] || fail "the source volume changed during the restore"
ok "the source volume is unchanged"

# ---------------------------------------------------------------------------
step "14. build-cache inventory and refusal paths"
unauth=$(curl -sS -o /dev/null -w '%{http_code}' "$API/api/system/build-cache")
[ "$unauth" = "401" ] || fail "unauthenticated build-cache inventory returned $unauth, expected 401"
ok "build-cache inventory requires authentication"
cache=$(curl -sS -b "$JAR" "$API/api/system/build-cache")
available=$(echo "$cache" | json 'd["inventory"]["available"]')
[ "$available" = "True" ] || fail "build-cache inventory is unavailable: $(echo "$cache" | json 'd["inventory"].get("error")')"
source=$(echo "$cache" | json 'd["inventory"]["source"]')
[ "$source" = "docker-engine:/system/df BuildCache" ] || fail "unexpected inventory source: $source"
records=$(echo "$cache" | json 'd["inventory"]["records"]')
ok "cache inventory: $records records from $source"
bad=$(curl -sS -o /dev/null -w '%{http_code}' -b "$JAR" -X POST "$API/api/system/build-cache/reclaim" \
  -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
  -d '{"confirm":"no","keep_storage_bytes":0,"max_bytes":0}')
[ "$bad" = "400" ] || fail "a wrong reclaim confirmation returned $bad, expected 400"
bad=$(curl -sS -o /dev/null -w '%{http_code}' -b "$JAR" -X POST "$API/api/system/build-cache/reclaim" \
  -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
  -d '{"confirm":"reclaim-build-cache","keep_storage_bytes":1024,"max_bytes":1024}')
[ "$bad" = "400" ] || fail "a reclaim with no keep budget returned $bad, expected 400"
ok "reclaim is refused without confirmation and a keep budget"

# ---------------------------------------------------------------------------
diag=$(curl -sS -b "$JAR" "$API/api/system/diagnostics")
[ "$(echo "$diag" | json 'd["docker"]["reachable"]')" = "True" ] || fail "diagnostics reports Docker unreachable"
[ "$(echo "$diag" | json 'd["database"]["reachable"]')" = "True" ] || fail "diagnostics reports PostgreSQL unreachable"
[ "$(echo "$diag" | json 'd["last_reconciliation"]["ok"]')" = "True" ] || fail "diagnostics has no successful reconciliation"
ok "diagnostics: Docker and PostgreSQL reachable, last reconciliation ok"

# ---------------------------------------------------------------------------
step "15. summary"
echo "deployments: v1=$D1 v2=$D2 rollback=$D3 restart-test=$D4"
echo "volume: $DOCKER_VOLUME (restored copy: $RDOCKER)"
echo "database: live=$live rows, restored=$restored rows"
echo "all acceptance steps passed"
