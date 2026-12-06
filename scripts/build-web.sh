#!/usr/bin/env bash
# Build the dashboard into the Go embed directory.
# Bun is used as the bundler so no Node.js installation is required; it produces
# a static bundle that the API serves from the binary.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

if ! command -v bun >/dev/null 2>&1; then
  echo "error: bun is required to build the dashboard (https://bun.sh)" >&2
  exit 1
fi

echo "==> installing web dependencies"
(cd web && bun install --frozen-lockfile 2>/dev/null || bun install)

echo "==> typechecking"
(cd web && bun x tsc --noEmit -p .)

echo "==> bundling dashboard"
rm -rf internal/api/static
mkdir -p internal/api/static
bun build web/index.html --outdir internal/api/static --minify --target browser

echo "==> dashboard built into internal/api/static"
ls -la internal/api/static
