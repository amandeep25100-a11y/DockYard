#!/usr/bin/env bash
# One-command local setup for Dockyard.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

GO_VERSION="${GO_VERSION:-go1.24.6}"
GO_BIN="$ROOT/.toolchain/go/bin/go"

need() { command -v "$1" >/dev/null 2>&1 || { echo "error: $1 is required" >&2; exit 1; }; }

need docker
need git

if ! docker info >/dev/null 2>&1; then
  echo "error: the Docker daemon is not reachable. Dockyard's worker requires it." >&2
  exit 1
fi

if [ ! -x "$GO_BIN" ]; then
  if command -v go >/dev/null 2>&1; then
    GO_BIN="$(command -v go)"
  else
    echo "==> installing Go $GO_VERSION into .toolchain (no sudo)"
    mkdir -p .toolchain
    curl -fsSL -o .toolchain/go.tgz "https://go.dev/dl/${GO_VERSION}.linux-amd64.tar.gz"
    tar -C .toolchain -xzf .toolchain/go.tgz
    rm -f .toolchain/go.tgz
  fi
fi
echo "==> $("$GO_BIN" version)"

if [ ! -f secrets/encryption.key ]; then
  echo "==> generating encryption key at secrets/encryption.key"
  mkdir -p secrets
  chmod 700 secrets
  head -c 32 /dev/urandom | base64 | tr -d '\n' > secrets/encryption.key
  chmod 600 secrets/encryption.key
fi

echo "==> starting PostgreSQL"
docker compose up -d postgres
for i in $(seq 1 60); do
  if docker exec dockyard-postgres pg_isready -U dockyard -d dockyard >/dev/null 2>&1; then
    break
  fi
  sleep 1
  if [ "$i" -eq 60 ]; then
    echo "error: PostgreSQL did not become ready" >&2
    docker logs --tail 30 dockyard-postgres >&2 || true
    exit 1
  fi
done
echo "==> PostgreSQL ready on 127.0.0.1:55432"

echo "==> creating demo repositories (local git commits you can deploy)"
./scripts/make-examples.sh

echo "==> building binaries into bin/"
mkdir -p bin
"$GO_BIN" build -o bin/dockyard-api ./cmd/dockyard-api
"$GO_BIN" build -o bin/dockyard-worker ./cmd/dockyard-worker
"$GO_BIN" build -o bin/dockyard-proxy ./cmd/dockyard-proxy

if [ ! -f .env ]; then
  cp .env.example .env
  echo "==> wrote .env from .env.example"
fi

echo
echo "Setup complete. Start everything with:"
echo "  ./scripts/dev.sh"
echo "Then open http://127.0.0.1:8090 and create the first operator account."
