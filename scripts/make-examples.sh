#!/usr/bin/env bash
# Initialise the example applications as real local git repositories.
# They are excluded from the Dockyard repository (.gitignore) so each run
# produces reproducible commits with fresh timestamps.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

init_repo() {
  local dir="$1" message="$2"
  if [ -d "$dir/.git" ]; then
    echo "    ${dir} already initialised"
    return
  fi
  git -C "$dir" init -q
  git -C "$dir" config user.name "Dockyard Demo"
  git -C "$dir" config user.email "demo@dockyard.local"
  git -C "$dir" add -A
  git -C "$dir" commit -q -m "$message"
  echo "    ${dir} committed $(git -C "$dir" rev-parse --short HEAD)"
}

echo "==> example repositories"
init_repo examples/go-api "feat: go api v1.0.0"
init_repo examples/node-api "feat: node api v1.0.0"
init_repo examples/python-api "feat: python api v1.0.0"
init_repo examples/broken-go "chore: intentionally broken build for Failure Demo"
