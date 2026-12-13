#!/usr/bin/env bash
# Verify a Dockyard release offline.
#
#   COSIGN_PUBLIC_KEY=/secure/cosign.pub ./scripts/verify-release.sh dist/release
#
# Optional:
#   DOCKYARD_REQUIRE_SIGNATURE=1        fail when no verified signature exists
#   DOCKYARD_EXPECTED_SIGNER_SHA256=... fail when the signing key is not the
#                                       expected one (sha256 of the public key)
#   DOCKYARD_VERIFY_IMAGE=1             also compare the local image id
#
# It fails closed: a missing statement, a missing SBOM, a digest that does not
# match, a wrong key or an absent signature when one is required all exit 1.
set -euo pipefail

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT="${1:-$DIR/dist/release}"
REQUIRE="${DOCKYARD_REQUIRE_SIGNATURE:-0}"
COSIGN_BIN="${DOCKYARD_COSIGN_BIN:-cosign}"

fail() { echo "verify release: $*" >&2; exit 1; }
step() { printf '\n== %s\n' "$1"; }

step "statement and SBOM association"
"$DIR/scripts/check-release-statement.sh" "$OUT"

STEP_SIGNED="$(python3 -c 'import json,sys; d=json.load(open(sys.argv[1]+"/signing.json")); print("yes" if d.get("signed") and d.get("verified") else "no")' "$OUT" 2>/dev/null || echo no)"

if [ "$STEP_SIGNED" = "no" ]; then
  if [ "$REQUIRE" = "1" ]; then
    fail "DOCKYARD_REQUIRE_SIGNATURE=1 but this release has no verified signature"
  fi
  echo "this release is unsigned; signature verification was not claimed"
  exit 0
fi

step "signature"
[ -f "$OUT/release-statement.sigstore.json" ] || fail "signing.json says signed but the signature bundle is missing"
[ -n "${COSIGN_PUBLIC_KEY:-}" ] || fail "COSIGN_PUBLIC_KEY is required to verify a signed release"
[ -f "$COSIGN_PUBLIC_KEY" ] || fail "COSIGN_PUBLIC_KEY does not exist"
command -v "$COSIGN_BIN" >/dev/null 2>&1 || fail "cosign is not installed ($COSIGN_BIN)"
"$COSIGN_BIN" verify-blob --key "$COSIGN_PUBLIC_KEY" \
  --bundle "$OUT/release-statement.sigstore.json" \
  "$OUT/release-statement.json" >/dev/null

step "signer identity"
IDENTITY="$(sha256sum "$COSIGN_PUBLIC_KEY" | awk '{print $1}')"
RECORDED="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]+"/signing.json")).get("signing_identity_sha256",""))' "$OUT")"
[ "$IDENTITY" = "$RECORDED" ] || fail "the public key does not match the recorded signing identity"
if [ -n "${DOCKYARD_EXPECTED_SIGNER_SHA256:-}" ] && [ "$IDENTITY" != "$DOCKYARD_EXPECTED_SIGNER_SHA256" ]; then
  fail "the signing identity is not the expected one"
fi
echo "signing identity: $IDENTITY"

if [ "${DOCKYARD_VERIFY_IMAGE:-0}" = "1" ]; then
  step "local image identity"
  IMAGE_ID="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]+"/manifest.json"))["image_id"])' "$OUT")"
  IMAGE="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]+"/manifest.json"))["image"])' "$OUT")"
  GOT="$(docker image inspect --format '{{.Id}}' "$IMAGE")"
  [ "$GOT" = "$IMAGE_ID" ] || fail "local image $IMAGE is $GOT, manifest records $IMAGE_ID"
  echo "local image id matches the manifest"
fi

echo
echo "release verification passed"
