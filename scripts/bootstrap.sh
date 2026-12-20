#!/usr/bin/env bash
# One-command local setup for Dockyard.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

GO_BIN="$ROOT/.toolchain/go/bin/go"
REQUIRED_GO="$(awk '$1 == "go" { print $2; exit }' go.mod)"

need() { command -v "$1" >/dev/null 2>&1 || { echo "error: $1 is required" >&2; exit 1; }; }

need docker
need git

if [ -z "$REQUIRED_GO" ]; then
  echo "error: could not read the required Go version from go.mod" >&2
  exit 1
fi

if ! printf '%s\n' "$REQUIRED_GO" | grep -Eq '^[0-9]+(\.[0-9]+)*$'; then
  echo "error: invalid Go version '$REQUIRED_GO' in go.mod" >&2
  exit 1
fi

# Default to the version required by go.mod. An explicit GO_VERSION still wins.
GO_VERSION="${GO_VERSION:-go$REQUIRED_GO}"

# Compare dotted Go versions (for example 1.27.5 >= 1.27.4).
version_at_least() {
  local have="${1#go}" need="${2#go}"
  [ -n "$have" ] && [ -n "$need" ] || return 1
  [ "$(printf '%s\n%s\n' "$need" "$have" | sort -V | head -n 1)" = "$need" ]
}

go_bin_version() {
  local out
  if out="$("$1" version 2>/dev/null)"; then
    printf '%s\n' "$out" | awk '{ print $3 }'
  fi
}

if ! version_at_least "$GO_VERSION" "$REQUIRED_GO"; then
  echo "error: GO_VERSION=$GO_VERSION is older than the go $REQUIRED_GO required by go.mod" >&2
  exit 1
fi

if ! docker info >/dev/null 2>&1; then
  echo "error: the Docker daemon is not reachable. Dockyard's worker requires it." >&2
  exit 1
fi

if [ -x "$GO_BIN" ] && version_at_least "$(go_bin_version "$GO_BIN")" "$REQUIRED_GO"; then
  :
else
  GO_BIN=""
  if command -v go >/dev/null 2>&1 && version_at_least "$(go_bin_version "$(command -v go)")" "$REQUIRED_GO"; then
    GO_BIN="$(command -v go)"
  else
    case "$(uname -s)/$(uname -m)" in
      Linux/x86_64|Linux/amd64) GO_ARCH=amd64 ;;
      Linux/aarch64|Linux/arm64) GO_ARCH=arm64 ;;
      *)
        echo "error: unsupported platform $(uname -s)/$(uname -m); install Go $REQUIRED_GO or newer manually" >&2
        exit 1
        ;;
    esac
    echo "==> installing Go $GO_VERSION into .toolchain (no sudo)"
    mkdir -p .toolchain
    archive="$ROOT/.toolchain/go.tgz"
    cleanup_download() { rm -f "$archive"; }
    trap cleanup_download EXIT
    curl -fsSL -o "$archive" "https://go.dev/dl/${GO_VERSION}.linux-${GO_ARCH}.tar.gz"
    tar -C .toolchain -xzf "$archive"
    rm -f "$archive"
    trap - EXIT
    GO_BIN="$ROOT/.toolchain/go/bin/go"
    if [ ! -x "$GO_BIN" ] || ! version_at_least "$(go_bin_version "$GO_BIN")" "$REQUIRED_GO"; then
      echo "error: installed Go at $GO_BIN does not satisfy go $REQUIRED_GO" >&2
      exit 1
    fi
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
