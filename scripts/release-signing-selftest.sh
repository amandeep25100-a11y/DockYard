#!/usr/bin/env bash
# Exercise the release signing path with real Cosign operations and disposable
# keys. Nothing is pushed, published or uploaded: the transparency log is off and
# all keys live in a temporary directory that is removed at exit.
#
#   DOCKYARD_COSIGN_BIN=/path/to/cosign ./scripts/release-signing-selftest.sh
set -euo pipefail

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
COSIGN_BIN="${DOCKYARD_COSIGN_BIN:-cosign}"
command -v "$COSIGN_BIN" >/dev/null 2>&1 || { echo "cosign is not installed ($COSIGN_BIN)" >&2; exit 1; }

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
export COSIGN_PASSWORD="selftest-$$-$RANDOM"
export DOCKYARD_COSIGN_BIN="$COSIGN_BIN"
RELEASE="$TMP/release"
mkdir -p "$RELEASE/sbom"

pass() { echo "PASS: $1"; }
expect_fail() {
  local name="$1"; shift
  if "$@" >/dev/null 2>&1; then
    echo "FAIL: $name unexpectedly succeeded" >&2
    exit 1
  fi
  pass "$name"
}

cat >"$RELEASE/sbom/go.cdx.json" <<'JSON'
{"bomFormat":"CycloneDX","specVersion":"1.5","components":[]}
JSON
cat >"$RELEASE/sbom/frontend.cdx.json" <<'JSON'
{"bomFormat":"CycloneDX","specVersion":"1.5","components":[]}
JSON
cat >"$RELEASE/sbom/image.cdx.json" <<'JSON'
{"bomFormat":"CycloneDX","specVersion":"1.5","components":[]}
JSON
( cd "$RELEASE" && find . -type f -name '*.json' -print0 | sort -z | xargs -0 sha256sum > checksums.txt )

python3 - "$RELEASE" <<'PY'
import hashlib, json, os, sys
out = sys.argv[1]
artifacts = {}
for line in open(os.path.join(out, "checksums.txt")):
    digest, path = line.split()
    artifacts[path] = digest
manifest = {
    "version": "selftest",
    "commit": "0" * 40,
    "image": "dockyard/dockyard:selftest",
    "image_id": "sha256:" + "1" * 64,
    "image_digest": None,
    "govulncheck": "pass",
    "image_scan_high_critical": "pass",
    "frontend_scan_high_critical": "pass",
    "trivy_version": "selftest",
    "artifacts": artifacts,
}
json.dump(manifest, open(os.path.join(out, "manifest.json"), "w"), indent=2, sort_keys=True)
PY

echo "== build the statement"
"$DIR/scripts/release-statement.sh" "$RELEASE" >/dev/null
pass "statement built from manifest and SBOMs"

echo "== generate disposable key pairs"
( cd "$TMP" && "$COSIGN_BIN" generate-key-pair --output-key-prefix "$TMP/cosign" >/dev/null 2>&1 )
( cd "$TMP" && "$COSIGN_BIN" generate-key-pair --output-key-prefix "$TMP/other" >/dev/null 2>&1 )
[ -f "$TMP/cosign.key" ] && [ -f "$TMP/cosign.pub" ] || { echo "key generation failed" >&2; exit 1; }
pass "two disposable key pairs created"

echo "== sign and verify"
( cd "$TMP" && COSIGN_KEY="$TMP/cosign.key" COSIGN_PUBLIC_KEY="$TMP/cosign.pub" \
    "$DIR/scripts/sign-release.sh" "$RELEASE" >/dev/null )
pass "signature created and verified"
( cd "$TMP" && COSIGN_PUBLIC_KEY="$TMP/cosign.pub" DOCKYARD_REQUIRE_SIGNATURE=1 \
    "$DIR/scripts/verify-release.sh" "$RELEASE" >/dev/null )
pass "independent verification with the release public key"

echo "== rejection paths"
expect_fail "wrong signer rejected" env COSIGN_PUBLIC_KEY="$TMP/other.pub" DOCKYARD_REQUIRE_SIGNATURE=1 \
  "$DIR/scripts/verify-release.sh" "$RELEASE"

cp "$RELEASE/release-statement.json" "$TMP/statement.bak"
python3 - "$RELEASE/release-statement.json" <<'PY'
import json, sys
p = sys.argv[1]
d = json.load(open(p))
d["image_id"] = "sha256:" + "2" * 64
json.dump(d, open(p, "w"), indent=2, sort_keys=True)
PY
expect_fail "an altered statement fails signature verification" env COSIGN_PUBLIC_KEY="$TMP/cosign.pub" \
  "$DIR/scripts/verify-release.sh" "$RELEASE"
cp "$TMP/statement.bak" "$RELEASE/release-statement.json"

python3 - "$RELEASE/manifest.json" <<'PY'
import json, sys
p = sys.argv[1]
d = json.load(open(p))
d["image_id"] = "sha256:" + "3" * 64
json.dump(d, open(p, "w"), indent=2, sort_keys=True)
PY
expect_fail "a manifest with a different image id is rejected" env COSIGN_PUBLIC_KEY="$TMP/cosign.pub" \
  "$DIR/scripts/check-release-statement.sh" "$RELEASE"

cp "$RELEASE/sbom/frontend.cdx.json" "$TMP/frontend.bak"
rm "$RELEASE/sbom/frontend.cdx.json"
expect_fail "a missing SBOM is rejected" env COSIGN_PUBLIC_KEY="$TMP/cosign.pub" \
  "$DIR/scripts/check-release-statement.sh" "$RELEASE"
cp "$TMP/frontend.bak" "$RELEASE/sbom/frontend.cdx.json"

rm -f "$RELEASE/release-statement.sigstore.json"
expect_fail "a required but missing signature is rejected" env COSIGN_PUBLIC_KEY="$TMP/cosign.pub" \
  DOCKYARD_REQUIRE_SIGNATURE=1 "$DIR/scripts/verify-release.sh" "$RELEASE"

expect_fail "production signing without a key fails closed" env -u COSIGN_KEY DOCKYARD_REQUIRE_SIGNATURE=1 \
  "$DIR/scripts/sign-release.sh" "$RELEASE"

echo
echo "release signing self-test passed"
