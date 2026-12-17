#!/usr/bin/env bash
# Check that a release statement describes the artifacts that are actually in
# the release directory. It answers: does the signed document still correspond
# to the files, the SBOMs and the image identity?
#
#   ./scripts/check-release-statement.sh [release-dir]
#
# The signature itself is verified by scripts/verify-release.sh and by
# scripts/sign-release.sh, which call this check first.
set -euo pipefail

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT="${1:-$DIR/dist/release}"

python3 - "$OUT" <<'PY'
import hashlib, json, os, sys

out = sys.argv[1]
def load(name):
    path = os.path.join(out, name)
    if not os.path.exists(path):
        raise SystemExit(f"release statement check: {name} is missing")
    return path, json.load(open(path))

manifest_path, manifest = load("manifest.json")
statement_path, statement = load("release-statement.json")

def sha(path):
    return hashlib.sha256(open(path, "rb").read()).hexdigest()

problems = []

# 1. Subject identity.
expected_subject = manifest.get("image_digest") or manifest.get("image_id")
if statement.get("subject_value") != expected_subject:
    problems.append("statement subject does not equal the manifest image identity")
if (manifest.get("image_digest") and statement.get("subject") != "image_digest") or \
   (not manifest.get("image_digest") and statement.get("subject") != "image_id"):
    problems.append("statement names the wrong subject kind for this manifest")

# 2. SBOM association: the statement must list the SBOMs that exist, with their
# current checksums.
for name, want in sorted((statement.get("sbom_sha256") or {}).items()):
    path = os.path.join(out, "sbom", name)
    if not os.path.exists(path):
        problems.append(f"SBOM {name} is listed in the statement but missing")
        continue
    if sha(path) != want:
        problems.append(f"SBOM {name} does not match the signed checksum")

# 3. Artifact checksums still match the files they name.
for name, want in sorted((statement.get("artifacts") or {}).items()):
    path = os.path.join(out, name.lstrip("./"))
    if not os.path.exists(path):
        problems.append(f"artifact {name} is listed in the statement but missing")
        continue
    if sha(path) != want:
        problems.append(f"artifact {name} does not match the signed checksum")

# 4. The statement must carry the scan outcome, so a signed release cannot hide
# a failed gate.
scanners = statement.get("scanners") or {}
for key in ("image_scan_high_critical", "frontend_scan_high_critical"):
    if scanners.get(key) not in ("pass",):
        problems.append(f"scanner result {key} in the statement is {scanners.get(key)!r}, not 'pass'")

# 5. Required identity and build fields must be non-empty.
for key in ("statement_version", "subject", "subject_value", "version", "commit", "image", "image_id"):
    if not statement.get(key):
        problems.append(f"required field {key} is empty")
if statement.get("version") != manifest.get("version"):
    problems.append("statement version does not match the manifest")
if statement.get("commit") != manifest.get("commit"):
    problems.append("statement commit does not match the manifest")
if statement.get("image") != manifest.get("image"):
    problems.append("statement image does not match the manifest")
if statement.get("image_id") != manifest.get("image_id"):
    problems.append("statement image_id does not match the manifest")
build = statement.get("build") or {}
if not build.get("go_version"):
    problems.append("build.go_version is empty")
if not build.get("platform"):
    problems.append("build.platform is empty")
manifest_build = manifest.get("build") or {}
if build.get("go_version") != manifest_build.get("go_version"):
    problems.append("build.go_version does not match the manifest")
if build.get("platform") != manifest_build.get("platform"):
    problems.append("build.platform does not match the manifest")

if problems:
    print("release statement check FAILED:", file=sys.stderr)
    for p in problems:
        print(" - " + p, file=sys.stderr)
    raise SystemExit(1)
print(f"release statement check: ok (subject {statement.get('subject')} {statement.get('subject_value')})")
print(f"statement sha256: {sha(statement_path)}")
PY

# If a signature and a public key are supplied, prove the statement is the one
# that was signed. This is the same verification an operator runs offline.
if [ -f "$OUT/release-statement.sigstore.json" ] && [ -n "${COSIGN_PUBLIC_KEY:-}" ]; then
  COSIGN_BIN="${DOCKYARD_COSIGN_BIN:-cosign}"
  command -v "$COSIGN_BIN" >/dev/null 2>&1 || {
    echo "release statement check: a signature exists but cosign is not installed" >&2
    exit 1
  }
  "$COSIGN_BIN" verify-blob --key "$COSIGN_PUBLIC_KEY" \
    --bundle "$OUT/release-statement.sigstore.json" \
    "$OUT/release-statement.json" >/dev/null
  echo "release statement signature: verified with $COSIGN_PUBLIC_KEY"
fi
