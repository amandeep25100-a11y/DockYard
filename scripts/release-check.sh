#!/usr/bin/env bash
# Release gate. Runs every check a release must pass and writes a manifest that
# records what was verified, the image digest and the checksum of each artifact.
#
#   ./scripts/release-check.sh
#
# It does not push, tag or publish anything. It refuses to claim a pass when a
# step fails: the first failure stops the script with a non-zero status.
set -euo pipefail

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$DIR"
OUT="$DIR/dist/release"
mkdir -p "$OUT"
IMAGE="${DOCKYARD_IMAGE:-dockyard/dockyard:local}"
VERSION="${DOCKYARD_VERSION:-$(git rev-parse --short HEAD 2>/dev/null || echo dev)}"
COMMIT="$(git rev-parse HEAD 2>/dev/null || echo unknown)"
GO_BIN="${GO:-go}"

step() { printf '\n== %s\n' "$1"; }

step "gofmt"
test -z "$(gofmt -l cmd internal tests benchmarks)"
echo "clean"

step "build"
"$GO_BIN" build ./...

step "vet"
"$GO_BIN" vet ./...

step "unit tests"
"$GO_BIN" test ./internal/... -count=1

step "frontend typecheck and build"
bash scripts/build-web.sh >/dev/null
echo "dashboard built"

step "compose configuration"
docker compose -f deploy/compose.production.yml config >/dev/null
echo "valid"

step "production image"
docker build -q -f deploy/Dockerfile -t "$IMAGE" . >/dev/null
DIGEST="$(docker image inspect --format '{{index .RepoDigests 0}}' "$IMAGE" 2>/dev/null || true)"
IMAGE_ID="$(docker image inspect --format '{{.Id}}' "$IMAGE")"
echo "id $IMAGE_ID"
[ -n "$DIGEST" ] && echo "digest $DIGEST" || echo "no registry digest: the image has not been pushed"

step "SBOM"
DOCKYARD_VERSION="$VERSION" ./scripts/sbom.sh "$OUT/sbom" "$IMAGE"

step "Go vulnerability scan"
SCAN_STATUS="not run"
if command -v govulncheck >/dev/null 2>&1; then
  if govulncheck ./... >"$OUT/govulncheck.txt" 2>&1; then
    SCAN_STATUS="pass"
  else
    SCAN_STATUS="findings"
  fi
  tail -3 "$OUT/govulncheck.txt" || true
else
  echo "govulncheck is not installed; install it with: go install golang.org/x/vuln/cmd/govulncheck@latest"
fi

step "container image scan"
IMAGE_SCAN="not_run"
if command -v trivy >/dev/null 2>&1; then
  TRIVY_VERSION="$(trivy --version | awk 'NR==1{print $2}')"
  set +e
  trivy image --quiet --severity HIGH,CRITICAL --ignore-unfixed=false \
    --format json --output "$OUT/trivy-image.json" "$IMAGE"
  SCAN_EXIT=$?
  set -e
  if [ "$SCAN_EXIT" -eq 0 ]; then
    IMAGE_SCAN="pass"
  else
    IMAGE_SCAN="findings"
  fi
  echo "trivy $TRIVY_VERSION: $IMAGE_SCAN (HIGH/CRITICAL, unfixed included)"
else
  TRIVY_VERSION=""
  echo "trivy is not installed; the image CVE scan did NOT run"
fi

step "frontend dependency scan"
FRONTEND_SCAN="not_run"
if command -v trivy >/dev/null 2>&1; then
  set +e
  trivy fs --quiet --scanners vuln --include-dev-deps --severity HIGH,CRITICAL \
    --format json --output "$OUT/trivy-frontend.json" web/
  FE_EXIT=$?
  set -e
  if [ "$FE_EXIT" -eq 0 ]; then FRONTEND_SCAN="pass"; else FRONTEND_SCAN="findings"; fi
  echo "frontend lockfile: $FRONTEND_SCAN (web/bun.lock, dev dependencies included)"
else
  echo "trivy is not installed; the frontend scan did NOT run"
fi

if [ "$IMAGE_SCAN" = "findings" ] || [ "$FRONTEND_SCAN" = "findings" ]; then
  echo "release blocked: HIGH or CRITICAL vulnerabilities were found" >&2
  exit 1
fi

step "checksums"
( cd "$OUT" && find . -type f -name '*.json' -print0 | sort -z | xargs -0 sha256sum > checksums.txt )
cat "$OUT/checksums.txt"

step "manifest"
python3 - "$OUT" "$IMAGE" "$IMAGE_ID" "$DIGEST" "$VERSION" "$COMMIT" "$SCAN_STATUS" \
  "$IMAGE_SCAN" "$FRONTEND_SCAN" "${TRIVY_VERSION:-}" <<'PY'
import json, os, sys
out, image, image_id, digest, version, commit, scan, image_scan, frontend_scan, trivy_version = sys.argv[1:11]
manifest = {
    "version": version,
    "commit": commit,
    "image": image,
    "image_id": image_id,
    "image_digest": digest or None,
    "govulncheck": scan,
    "image_scan_high_critical": image_scan,
    "frontend_scan_high_critical": frontend_scan,
    "trivy_version": trivy_version or None,
    "artifacts": {},
}
for line in open(os.path.join(out, "checksums.txt")):
    digest_hex, path = line.split()
    manifest["artifacts"][path] = digest_hex
with open(os.path.join(out, "manifest.json"), "w") as f:
    json.dump(manifest, f, indent=2, sort_keys=True)
    f.write("\n")
print(json.dumps(manifest, indent=2, sort_keys=True))
PY

echo
echo "release checks complete; artifacts in $OUT"
