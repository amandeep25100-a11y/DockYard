#!/usr/bin/env bash
# Run the control plane, worker and edge proxy together for local development.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

if [ -f .env ]; then
  set -a
  # shellcheck disable=SC1091
  . ./.env
  set +a
fi

mkdir -p .run
if [ ! -x bin/dockyard-api ]; then
  echo "error: binaries not built. Run ./scripts/bootstrap.sh first." >&2
  exit 1
fi

pids=()
cleanup() {
  echo
  echo "==> stopping Dockyard"
  for pid in "${pids[@]}"; do
    kill "$pid" 2>/dev/null || true
  done
  wait 2>/dev/null || true
}
trap cleanup EXIT INT TERM

./bin/dockyard-api    > >(tee -a .run/api.log)    2>&1 & pids+=($!)
./bin/dockyard-worker > >(tee -a .run/worker.log) 2>&1 & pids+=($!)
./bin/dockyard-proxy  > >(tee -a .run/proxy.log)  2>&1 & pids+=($!)

echo "==> dashboard  http://${DOCKYARD_API_ADDR}/"
echo "==> edge       http://${DOCKYARD_PUBLIC_HOST}:${DOCKYARD_PROXY_PORT}/"
echo "==> logs       .run/{api,worker,proxy}.log"
wait
