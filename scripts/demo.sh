#!/usr/bin/env bash
# Reproducible end-to-end demonstration against a running Dockyard instance.
#
# Every check below asserts on real observed behaviour: real Git commits, real
# BuildKit output, real containers, real HTTP responses and real metric samples.
# The script exits non-zero if an expectation is not met.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

API="${API:-http://127.0.0.1:8090}"
EDGE="${EDGE:-http://127.0.0.1:8080}"
HOSTNAME_APP="${HOSTNAME_APP:-go-api.localhost}"
REPO="$ROOT/examples/go-api"
EMAIL="${DEMO_EMAIL:-aman@dockyard.local}"
PASSWORD="${DEMO_PASSWORD:-dockyard-demo-password}"
JAR="$(mktemp)"
CSRF=""
PID=""

pass() { printf '  \033[32mPASS\033[0m %s\n' "$*"; }
fail() { printf '  \033[31mFAIL\033[0m %s\n' "$*" >&2; exit 1; }
step() { printf '\n== %s ==\n' "$*"; }

cleanup() { rm -f "$JAR"; }
trap cleanup EXIT

req() { curl -sS -b "$JAR" -H "X-CSRF-Token: $CSRF" "$@"; }

auth() {
  local body
  body=$(curl -sS -c "$JAR" -X POST "$API/api/auth/register" -H 'Content-Type: application/json' \
    -d "{\"email\":\"$EMAIL\",\"username\":\"aman\",\"password\":\"$PASSWORD\",\"display_name\":\"Aman\"}" || true)
  local token
  token=$(echo "$body" | jq -r '.csrf_token // empty' 2>/dev/null || true)
  if [ -z "$token" ]; then
    body=$(curl -sS -c "$JAR" -X POST "$API/api/auth/login" -H 'Content-Type: application/json' \
      -d "{\"email\":\"$EMAIL\",\"password\":\"$PASSWORD\"}")
    token=$(echo "$body" | jq -r '.csrf_token // empty')
  fi
  [ -n "$token" ] || fail "could not authenticate against $API"
  CSRF="$token"
  pass "authenticated as $EMAIL"
}

ensure_project() {
  PID=$(req "$API/api/projects" | jq -r '.projects[] | select(.slug=="go-api") | .id' | head -1)
  if [ -z "$PID" ]; then
    PID=$(req -X POST "$API/api/projects" -H 'Content-Type: application/json' \
      -d '{"name":"Go API","repo_provider":"git","repo_url":"'"$REPO"'","repo_branch":"master","build_config":{"language":"go","port":8080,"health_path":"/healthz"}}' \
      | jq -r '.id')
  fi
  [ -n "$PID" ] && [ "$PID" != "null" ] || fail "could not resolve project"
  pass "project $PID"
}

deploy() {
  local ref="${1:-master}"
  req -X POST "$API/api/projects/$PID/deployments" -H 'Content-Type: application/json' \
    -d "{\"ref\":\"$ref\",\"idempotency_key\":\"demo-$(date +%s%N)\"}" | jq -r '.id'
}

deployment_state() { req "$API/api/deployments/$1" | jq -r '.deployment.state'; }
deployment_number() { req "$API/api/deployments/$1" | jq -r '.deployment.number'; }

wait_state() {
  local id="$1" want="$2" timeout="${3:-240}" elapsed=0
  local state
  while [ "$elapsed" -lt "$timeout" ]; do
    state=$(deployment_state "$id")
    case "$state" in
      "$want") printf '  state=%s after %ss\n' "$state" "$elapsed"; return 0 ;;
      FAILED|CANCELLED|STOPPED) [ "$want" = "$state" ] && return 0 ;;
    esac
    sleep 3
    elapsed=$((elapsed + 3))
  done
  fail "deployment $id did not reach $want (last state: $state)"
}

# A deployment that has been superseded also passed through RUNNING; accept it
# when several deployments overlap (scenario E).
wait_settled() {
  local id="$1" timeout="${2:-300}" elapsed=0 state
  while [ "$elapsed" -lt "$timeout" ]; do
    state=$(deployment_state "$id")
    case "$state" in
      RUNNING|SUPERSEDED|FAILED|STOPPED|CANCELLED) printf '  state=%s after %ss\n' "$state" "$elapsed"; return 0 ;;
    esac
    sleep 3
    elapsed=$((elapsed + 3))
  done
  fail "deployment $id did not settle (last state: $state)"
}

edge_version() {
  curl -sS -H "Host: $HOSTNAME_APP" "$EDGE/version" 2>/dev/null | jq -r '.version // empty' | tr -d '\n'
}

edge_status() {
  curl -sS -o /dev/null -w '%{http_code}' -H "Host: $HOSTNAME_APP" "$EDGE/" 2>/dev/null || true
}

live_deployment_id() {
  req "$API/api/projects/$PID" | jq -r '.live_deployment.id // empty'
}

auth
ensure_project

step "Scenario A — successful deployment"
A=$(deploy master)
wait_state "$A" RUNNING
VER=$(edge_version)
[ "$VER" = "1.0.0" ] || [ "$VER" = "2.0.0" ] || fail "edge served unexpected version '$VER'"
STATUS=$(edge_status)
[ "$STATUS" = "200" ] || fail "edge returned HTTP $STATUS"
pass "deployment #$(deployment_number "$A") is RUNNING; edge served version $VER with HTTP 200"

step "Scenario B — successful upgrade, then a real build failure"
if [ "$(tr -d '\n' < "$REPO/VERSION")" != "2.0.0" ]; then
  echo "2.0.0" > "$REPO/VERSION"
  git -C "$REPO" commit -qam "feat: release 2.0.0"
  pass "committed go-api 2.0.0 ($(git -C "$REPO" rev-parse --short HEAD))"
else
  pass "go-api is already at 2.0.0"
fi
B=$(deploy master)
wait_state "$B" RUNNING
[ "$(edge_version)" = "2.0.0" ] || fail "upgrade did not serve 2.0.0"
OLD_STATE=$(req "$API/api/deployments/$A" | jq -r .deployment.state)
[ "$OLD_STATE" = "SUPERSEDED" ] || fail "previous deployment should be SUPERSEDED, got $OLD_STATE"
pass "upgrade served 2.0.0; previous deployment is $OLD_STATE"

git -C "$REPO" checkout -q -B broken-build master
cat > "$REPO/main.go" <<'GO'
package main

import "net/http"

// Deliberately invalid: handleRequest is undefined, so the Go compiler fails.
func main() {
	http.HandleFunc("/", handleRequest)
	http.ListenAndServe(":8080", nil)
}
GO
git -C "$REPO" commit -qam "chore: broken build for the failure demo"
git -C "$REPO" checkout -q master
pass "created broken-build branch ($(git -C "$REPO" rev-parse --short broken-build))"

C=$(deploy broken-build)
wait_state "$C" FAILED
REASON=$(req "$API/api/deployments/$C" | jq -r .deployment.failure_reason)
BUILD_LOG=$(req "$API/api/deployments/$C/logs?type=build&limit=2000" | jq -r '.logs[].line')
echo "$BUILD_LOG" | grep -q "undefined: handleRequest" || fail "real compiler error not found in build logs"
[ "$(edge_version)" = "2.0.0" ] || fail "failed build replaced the working deployment"
LIVE=$(live_deployment_id)
[ "$LIVE" = "$B" ] || fail "live deployment changed after a failed build ($LIVE vs $B)"
pass "build failed with the real compiler error; live deployment #$(deployment_number "$B") still serves 2.0.0"

step "Scenario C — container crash is detected"
DOCKER_ID=$(req "$API/api/projects/$PID/containers" | jq -r '.containers[0].docker_id')
[ -n "$DOCKER_ID" ] || fail "no live container to crash"
docker kill "$DOCKER_ID" >/dev/null
pass "killed container ${DOCKER_ID:0:12}"
for i in $(seq 1 20); do
  state=$(deployment_state "$B")
  [ "$state" = "FAILED" ] && break
  sleep 2
done
[ "$state" = "FAILED" ] || fail "crash was not detected (state $state)"
CRASH_REASON=$(req "$API/api/deployments/$B" | jq -r .deployment.failure_reason)
pass "deployment marked FAILED: $CRASH_REASON"
# The edge caches the route table for at most one second, so allow that window
# to expire; a 502 during the window is a real upstream failure, not a claim.
EDGE_AFTER_CRASH=""
for i in $(seq 1 10); do
  EDGE_AFTER_CRASH=$(edge_status)
  [ "$EDGE_AFTER_CRASH" = "503" ] && break
  sleep 1
done
[ "$EDGE_AFTER_CRASH" = "503" ] || fail "edge should report 503 for an unhealthy app, got $EDGE_AFTER_CRASH"
pass "edge returned $EDGE_AFTER_CRASH and did not forward traffic"

step "Scenario D — rollback to the previous image"
TARGET=$(req "$API/api/deployments?project_id=$PID&limit=100" | jq -r '[.deployments[] | select(.image_digest != "" and (.state=="SUPERSEDED" or .state=="STOPPED"))] | sort_by(.number) | .[0].id')
[ -n "$TARGET" ] && [ "$TARGET" != "null" ] || fail "no earlier deployment available for rollback"
D=$(req -X POST "$API/api/deployments/$TARGET/rollback" | jq -r .id)
wait_state "$D" RUNNING
ROLLED=$(edge_version)
[ "$ROLLED" = "1.0.0" ] || fail "rollback served '$ROLLED', expected 1.0.0"
ROLLBACK_OF=$(req "$API/api/deployments/$D" | jq -r '.deployment.rollback_of')
[ "$ROLLBACK_OF" = "$TARGET" ] || fail "rollback record does not reference its source"
pass "rollback deployment #$(deployment_number "$D") serves 1.0.0 and records rollback_of=$TARGET"

step "Scenario E — concurrent deployments"
IDS=()
for i in 1 2 3; do
  IDS+=("$(deploy master)")
done
pass "queued deployments: ${IDS[*]}"
for id in "${IDS[@]}"; do
  wait_settled "$id" 300
done
RUNNING_COUNT=$(req "$API/api/deployments?project_id=$PID&state=RUNNING&limit=100" | jq '.deployments | length')
[ "$RUNNING_COUNT" = "1" ] || fail "expected exactly one RUNNING deployment, found $RUNNING_COUNT"
pass "all three completed with exactly one RUNNING deployment"
for id in "${IDS[@]}"; do
  req "$API/api/deployments/$id" | jq -r '"  #\(.deployment.number) created \(.deployment.created_at) build \(.deployment.build_duration_ms // 0)ms deploy \(.deployment.deploy_duration_ms // 0)ms"'
done

step "Scenario F — measured resource usage under controlled load"
LIVE=$(live_deployment_id)
for i in $(seq 1 24); do
  curl -sS -o /dev/null -H "Host: $HOSTNAME_APP" "$EDGE/work?ms=800" &
done
# Sample while the CPU-bound work is still running (metrics interval is 10s).
sleep 14
PEAK=$(req "$API/api/deployments/$LIVE/metrics?minutes=10" | jq '[.samples[].cpu_percent | select(. != null)] | max')
wait
pass "completed 24 concurrent 800ms CPU-bound requests"
[ -n "$PEAK" ] && [ "$PEAK" != "null" ] || fail "no CPU samples recorded"
awk -v peak="$PEAK" 'BEGIN { if (peak <= 1) exit 1 }' || fail "CPU peak was not meaningful: $PEAK"
pass "peak measured CPU for deployment #$(deployment_number "$LIVE"): ${PEAK}% (Docker stats samples)"

step "Final state"
printf '  live deployment: #%s, version served: %s, HTTP %s\n' \
  "$(deployment_number "$LIVE")" "$(edge_version)" "$(edge_status)"
printf '  project: %s\n' "$(req "$API/api/projects/$PID" | jq -r .project.url)"
echo
echo "All scenario assertions passed."
