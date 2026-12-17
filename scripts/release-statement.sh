#!/usr/bin/env bash
# Build the canonical release statement that is signed.
#
# It binds one document to the exact artifact: the image id and digest, the git
# commit, the SBOM checksums and the scanner results. A signature over this
# statement therefore covers the association, not only a digest string.
#
#   ./scripts/release-statement.sh [release-dir]
set -euo pipefail

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT="${1:-$DIR/dist/release}"
MANIFEST="$OUT/manifest.json"

if [ ! -f "$MANIFEST" ]; then
  echo "release statement: $MANIFEST does not exist; run scripts/release-check.sh first" >&2
  exit 1
fi

python3 - "$OUT" <<'PY'
import datetime, hashlib, json, os, sys

out = sys.argv[1]
manifest = json.load(open(os.path.join(out, "manifest.json")))

# Required manifest fields must be present before the statement is generated.
for field in ("version", "commit", "image", "image_id"):
    if not manifest.get(field):
        raise SystemExit(f"release statement: manifest field {field!r} is empty")
build_meta = manifest.get("build") or {}
go_version = build_meta.get("go_version")
platform = build_meta.get("platform")
if not go_version:
    raise SystemExit("release statement: build.go_version is empty; rebuild the manifest from the image")
if not platform:
    raise SystemExit("release statement: build.platform is empty; rebuild the manifest from the image")
sboms = {}
for name in ("go.cdx.json", "frontend.cdx.json", "image.cdx.json"):
    path = os.path.join(out, "sbom", name)
    if not os.path.exists(path):
        raise SystemExit(f"release statement: required SBOM {name} is missing")
    sboms[name] = hashlib.sha256(open(path, "rb").read()).hexdigest()

epoch = os.environ.get("SOURCE_DATE_EPOCH")
if epoch:
    created = datetime.datetime.fromtimestamp(int(epoch), datetime.timezone.utc)
else:
    created = datetime.datetime.now(datetime.timezone.utc)

digest = manifest.get("image_digest")
if not digest:
    # A local build has no registry digest. The immutable image id is still an
    # exact artifact identity, and the statement says which one it used.
    digest = manifest.get("image_id")
    subject = "image_id"
else:
    subject = "image_digest"
if not digest:
    raise SystemExit("release statement: the manifest has neither an image digest nor an image id")

statement = {
    "statement_version": 1,
    "created_at": created.strftime("%Y-%m-%dT%H:%M:%SZ"),
    "subject": subject,
    "subject_value": digest,
    "version": manifest.get("version"),
    "commit": manifest.get("commit"),
    "image": manifest.get("image"),
    "image_id": manifest.get("image_id"),
    "image_digest": manifest.get("image_digest"),
    "build": {
        "go_version": go_version,
        "platform": platform,
    },
    "scanners": {
        "govulncheck": manifest.get("govulncheck"),
        "trivy_version": manifest.get("trivy_version"),
        "trivy_db_updated_at": manifest.get("trivy_db_updated_at"),
        "image_scan_high_critical": manifest.get("image_scan_high_critical"),
        "frontend_scan_high_critical": manifest.get("frontend_scan_high_critical"),
    },
    "sbom_sha256": sboms,
    "artifacts": manifest.get("artifacts", {}),
}

path = os.path.join(out, "release-statement.json")
with open(path, "w") as f:
    json.dump(statement, f, indent=2, sort_keys=True)
    f.write("\n")
print(f"release statement: {path}")
print(f"subject: {subject} {digest}")
PY
