#!/usr/bin/env bash
# Sign and verify the release statement with Cosign (key-based).
#
# Trust model: Dockyard is self-hosted and its release build is not tied to a
# public OIDC identity, so a long-lived release key is the practical default.
# Keyless signing is possible with the same statement, but it needs an OIDC
# issuer and a Fulcio/Rekor dependency that a self-hosted release cannot assume.
#
# Local development works without a key. A production release must set
# DOCKYARD_REQUIRE_SIGNATURE=1; then a missing key, a failed sign or a failed
# verification exits non-zero and the release gate stops.
#
#   COSIGN_KEY=/secure/cosign.key COSIGN_PASSWORD=... COSIGN_PUBLIC_KEY=/secure/cosign.pub \
#     DOCKYARD_REQUIRE_SIGNATURE=1 ./scripts/sign-release.sh
#
# The password is read from the environment by cosign and is never printed.
set -euo pipefail

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT="${1:-$DIR/dist/release}"
STATEMENT="$OUT/release-statement.json"
BUNDLE="$OUT/release-statement.sigstore.json"
SIGNING="$OUT/signing.json"
COSIGN_BIN="${DOCKYARD_COSIGN_BIN:-cosign}"
REQUIRE="${DOCKYARD_REQUIRE_SIGNATURE:-0}"

fail() { echo "signing: $*" >&2; exit 1; }
step() { printf '\n== %s\n' "$1"; }

[ -f "$STATEMENT" ] || fail "the release statement is missing; run scripts/release-statement.sh first"

if ! command -v "$COSIGN_BIN" >/dev/null 2>&1; then
  if [ "$REQUIRE" = "1" ]; then
    fail "DOCKYARD_REQUIRE_SIGNATURE=1 but cosign is not installed ($COSIGN_BIN)"
  fi
  echo "cosign is not installed; the release is unsigned and that fact is recorded"
  python3 - "$SIGNING" "$STATEMENT" <<'PY'
import hashlib, json, os, sys
signing, statement = sys.argv[1], sys.argv[2]
body = {
    "signed": False,
    "verified": False,
    "reason": "cosign is not installed and the release is not declared as requiring a signature",
    "statement_sha256": hashlib.sha256(open(statement, "rb").read()).hexdigest(),
}
with open(signing, "w") as f:
    json.dump(body, f, indent=2, sort_keys=True); f.write("\n")
PY
  exit 0
fi

VERSION="$("$COSIGN_BIN" version 2>/dev/null | awk '/GitVersion:/{print $2; exit}')"
if [ -z "$VERSION" ]; then VERSION="unknown"; fi

if [ -z "${COSIGN_KEY:-}" ]; then
  if [ "$REQUIRE" = "1" ]; then
    fail "DOCKYARD_REQUIRE_SIGNATURE=1 but COSIGN_KEY is not set"
  fi
  echo "COSIGN_KEY is not set; the release is unsigned and that fact is recorded"
  python3 - "$SIGNING" "$STATEMENT" "$VERSION" <<'PY'
import hashlib, json, sys
signing, statement, version = sys.argv[1:4]
body = {
    "signed": False, "verified": False, "cosign_version": version,
    "reason": "no release key was configured and a signature is not required",
    "statement_sha256": hashlib.sha256(open(statement, "rb").read()).hexdigest(),
}
with open(signing, "w") as f:
    json.dump(body, f, indent=2, sort_keys=True); f.write("\n")
PY
  exit 0
fi

[ -f "$COSIGN_KEY" ] || fail "COSIGN_KEY points at a file that does not exist"
if [ -z "${COSIGN_PUBLIC_KEY:-}" ]; then
  if [ -f "$COSIGN_KEY.pub" ]; then COSIGN_PUBLIC_KEY="$COSIGN_KEY.pub"; else fail "COSIGN_PUBLIC_KEY is not set and $COSIGN_KEY.pub does not exist"; fi
fi
[ -f "$COSIGN_PUBLIC_KEY" ] || fail "the public key does not exist"
if [ -z "${COSIGN_PASSWORD:-}" ]; then
  fail "COSIGN_PASSWORD is empty; non-interactive signing requires it"
fi

# Consistency is checked before signing: a statement that does not match the
# artifacts must never be signed.
step "statement consistency"
"$DIR/scripts/check-release-statement.sh" "$OUT"

step "sign"
rm -f "$BUNDLE" "$OUT/release-statement.sig"
# A Sigstore bundle carries the signature and the verification material. With a
# key reference and no certificate the operation is offline: nothing is
# uploaded to a transparency log.
"$COSIGN_BIN" sign-blob --yes --key "$COSIGN_KEY" \
  --bundle "$BUNDLE" "$STATEMENT" >/dev/null

step "verify"
"$COSIGN_BIN" verify-blob --key "$COSIGN_PUBLIC_KEY" \
  --bundle "$BUNDLE" "$STATEMENT" >/dev/null

IDENTITY="$(sha256sum "$COSIGN_PUBLIC_KEY" | awk '{print $1}')"
python3 - "$SIGNING" "$STATEMENT" "$BUNDLE" "$COSIGN_PUBLIC_KEY" "$VERSION" "$IDENTITY" <<'PY'
import hashlib, json, os, sys
signing, statement, bundle, pub, version, identity = sys.argv[1:7]
body = {
    "signed": True,
    "verified": True,
    "scheme": "cosign-key-based",
    "cosign_version": version,
    "signing_identity_sha256": identity,
    "public_key_sha256": hashlib.sha256(open(pub, "rb").read()).hexdigest(),
    "statement_sha256": hashlib.sha256(open(statement, "rb").read()).hexdigest(),
    "bundle_sha256": hashlib.sha256(open(bundle, "rb").read()).hexdigest(),
    "bundle": os.path.basename(bundle),
    "transparency_log": False,
    "note": "key-based signature over the canonical release statement; verification is offline with the release public key",
}
with open(signing, "w") as f:
    json.dump(body, f, indent=2, sort_keys=True); f.write("\n")
print(f"signing identity (sha256 of public key): {identity}")
PY

echo "release statement signed and verified"
