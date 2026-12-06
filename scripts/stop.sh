#!/usr/bin/env bash
# Stop Dockyard's local processes (not the database) and optionally the database.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

for name in dockyard-api dockyard-worker dockyard-proxy; do
  if pkill -x "$name" 2>/dev/null; then
    echo "stopped $name"
  fi
done

if [ "${1:-}" = "--with-db" ]; then
  docker compose stop postgres
  echo "stopped postgres"
fi
