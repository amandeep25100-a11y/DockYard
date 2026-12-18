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
# Never leave an earlier release's signed metadata in place while a new gate
# run is in progress or after it fails.
rm -f "$OUT/manifest.json" "$OUT/release-statement.json" "$OUT/signing.json" \
  "$OUT/release-statement.sigstore.json" "$OUT/checksums.txt"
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
# Rebuild from scratch so `apk upgrade` in the runtime stage cannot reuse a
# cached layer that predates a published security fix.
docker build -q --no-cache --pull -f deploy/Dockerfile -t "$IMAGE" . >/dev/null
DIGEST="$(docker image inspect --format '{{index .RepoDigests 0}}' "$IMAGE" 2>/dev/null || true)"
IMAGE_ID="$(docker image inspect --format '{{.Id}}' "$IMAGE")"
echo "id $IMAGE_ID"
[ -n "$DIGEST" ] && echo "digest $DIGEST" || echo "no registry digest: the image has not been pushed"

step "build metadata"
BUILD_META_DIR="$OUT/.build-metadata"
rm -rf "$BUILD_META_DIR"
mkdir -p "$BUILD_META_DIR"
CID="$(docker create "$IMAGE")"
docker cp "$CID:/usr/local/bin/dockyard-api" "$BUILD_META_DIR/dockyard-api"
docker rm "$CID" >/dev/null
GO_VERSION="$("$GO_BIN" version -m "$BUILD_META_DIR/dockyard-api" | awk 'NR==1{print $2}')"
GO_OS="$("$GO_BIN" version -m "$BUILD_META_DIR/dockyard-api" | grep -o 'GOOS=[A-Za-z0-9]*' | head -1 | cut -d= -f2)"
GO_ARCH="$("$GO_BIN" version -m "$BUILD_META_DIR/dockyard-api" | grep -o 'GOARCH=[A-Za-z0-9]*' | head -1 | cut -d= -f2)"
rm -rf "$BUILD_META_DIR"
GO_PLATFORM="${GO_OS}/${GO_ARCH}"
echo "go $GO_VERSION $GO_PLATFORM"
[ -n "$GO_VERSION" ] || { echo "release blocked: could not determine Go version from the built API binary" >&2; exit 1; }
[ -n "$GO_OS" ] && [ -n "$GO_ARCH" ] || { echo "release blocked: could not determine platform from the built API binary" >&2; exit 1; }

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
# A scanner needs a vulnerability database. Updating it needs network access;
# when that is unavailable an operator may explicitly reuse the cached database,
# and the manifest then records its age so nobody mistakes it for current.
TRIVY_EXTRA=()
if [ "${DOCKYARD_TRIVY_SKIP_DB_UPDATE:-0}" = "1" ]; then
  TRIVY_EXTRA+=(--skip-db-update)
fi
TRIVY_DB_UPDATED=""
if [ -f "${HOME}/.cache/trivy/db/metadata.json" ]; then
  TRIVY_DB_UPDATED="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["UpdatedAt"])' "${HOME}/.cache/trivy/db/metadata.json" 2>/dev/null || true)"
fi
if command -v trivy >/dev/null 2>&1; then
  TRIVY_VERSION="$(trivy --version | awk 'NR==1{print $2}')"
  set +e
  trivy image --quiet --timeout 20m "${TRIVY_EXTRA[@]}" --exit-code 1 --severity HIGH,CRITICAL --ignore-unfixed=false \
    --format json --output "$OUT/trivy-image.json" "$IMAGE" 2>"$OUT/trivy-image.err"
  SCAN_EXIT=$?
  set -e
  if grep -q 'FATAL' "$OUT/trivy-image.err"; then
    # A scanner that could not run is not a finding report. It still blocks the
    # release, but the manifest must not claim a scan happened.
    IMAGE_SCAN="not_run"
    echo "trivy $TRIVY_VERSION could not run: $(tail -1 "$OUT/trivy-image.err")"
  elif [ "$SCAN_EXIT" -eq 0 ]; then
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
  trivy fs --quiet --timeout 20m "${TRIVY_EXTRA[@]}" --exit-code 1 --scanners vuln --include-dev-deps --severity HIGH,CRITICAL \
    --format json --output "$OUT/trivy-frontend.json" web/ 2>"$OUT/trivy-frontend.err"
  FE_EXIT=$?
  set -e
  if grep -q 'FATAL' "$OUT/trivy-frontend.err"; then
    FRONTEND_SCAN="not_run"
    echo "the frontend scan could not run: $(tail -1 "$OUT/trivy-frontend.err")"
  elif [ "$FE_EXIT" -eq 0 ]; then FRONTEND_SCAN="pass"; else FRONTEND_SCAN="findings"; fi
  echo "frontend lockfile: $FRONTEND_SCAN (web/bun.lock, dev dependencies included)"
else
  echo "trivy is not installed; the frontend scan did NOT run"
fi

if [ "$IMAGE_SCAN" != "pass" ] || [ "$FRONTEND_SCAN" != "pass" ]; then
  echo "release blocked: a required scan did not pass (image=$IMAGE_SCAN frontend=$FRONTEND_SCAN)" >&2
  exit 1
fi

step "checksums"
# Only the SBOMs are covered here. The manifest is written after this step and
# references these checksums; it cannot contain its own hash.
( cd "$OUT" && find sbom -type f -name '*.json' -print0 | sort -z | xargs -0 sha256sum > checksums.txt )
cat "$OUT/checksums.txt"

step "manifest"
python3 - "$OUT" "$IMAGE" "$IMAGE_ID" "$DIGEST" "$VERSION" "$COMMIT" "$SCAN_STATUS" \
  "$IMAGE_SCAN" "$FRONTEND_SCAN" "${TRIVY_VERSION:-}" "${TRIVY_DB_UPDATED:-}" \
  "${GO_VERSION}" "${GO_PLATFORM}" <<'PY'
import json, os, sys
out, image, image_id, digest, version, commit, scan, image_scan, frontend_scan, trivy_version, trivy_db, go_version, go_platform = sys.argv[1:14]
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
    "trivy_db_updated_at": trivy_db or None,
    "build": {
        "go_version": go_version or None,
        "platform": go_platform or None,
    },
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

step "release statement and signature"
./scripts/release-statement.sh "$OUT"
./scripts/sign-release.sh "$OUT"
# A production release sets DOCKYARD_REQUIRE_SIGNATURE=1; sign-release.sh then
# fails closed. Verify the statement against the SBOMs in every case.
./scripts/check-release-statement.sh "$OUT"

if [ "${DOCKYARD_REQUIRE_SIGNATURE:-0}" = "1" ]; then
  COSIGN_PUBLIC_KEY="${COSIGN_PUBLIC_KEY:-${COSIGN_KEY:+$COSIGN_KEY.pub}}" \
    DOCKYARD_REQUIRE_SIGNATURE=1 ./scripts/verify-release.sh "$OUT"
fi

echo
echo "release checks complete; artifacts in $OUT"
