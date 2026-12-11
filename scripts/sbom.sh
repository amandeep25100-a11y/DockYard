#!/usr/bin/env bash
# Generate CycloneDX SBOMs for the three things Dockyard ships:
#
#   go.cdx.json        every Go module in the build graph
#   frontend.cdx.json  every package in web/bun.lock
#   image.cdx.json     every apk package in the production image
#
# No package information is invented: each component comes from `go list -m`,
# the lockfile, or `apk info` inside the image. The component lists are
# deterministic; only metadata.timestamp changes between runs unless
# SOURCE_DATE_EPOCH is set.
#
#   ./scripts/sbom.sh [output-dir] [image]
set -euo pipefail

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT="${1:-$DIR/dist/sbom}"
IMAGE="${2:-dockyard/dockyard:local}"
mkdir -p "$OUT"

cd "$DIR"

python3 - "$OUT" "$IMAGE" <<'PY'
import json, os, re, subprocess, sys, hashlib, datetime

out, image = sys.argv[1], sys.argv[2]

def timestamp():
    epoch = os.environ.get("SOURCE_DATE_EPOCH")
    if epoch:
        return datetime.datetime.fromtimestamp(int(epoch), datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    return datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")

def doc(name, components, kind="application"):
    return {
        "bomFormat": "CycloneDX",
        "specVersion": "1.5",
        "version": 1,
        "metadata": {
            "timestamp": timestamp(),
            "tools": [{"vendor": "Dockyard", "name": "scripts/sbom.sh", "version": "1"}],
            "component": {"type": kind, "name": name, "version": os.environ.get("DOCKYARD_VERSION", "dev")},
        },
        "components": components,
    }

def write(path, data):
    with open(path, "w") as f:
        json.dump(data, f, indent=2, sort_keys=True)
        f.write("\n")
    digest = hashlib.sha256(open(path, "rb").read()).hexdigest()
    print(f"{os.path.basename(path)}: {len(data['components'])} components, sha256 {digest}")

# ---- Go modules -------------------------------------------------------------
raw = subprocess.run(["go", "list", "-m", "-json", "all"], capture_output=True, text=True, check=True).stdout
dec = json.JSONDecoder()
mods, i = [], 0
while i < len(raw):
    while i < len(raw) and raw[i].isspace():
        i += 1
    if i >= len(raw):
        break
    obj, end = dec.raw_decode(raw, i)
    mods.append(obj)
    i = end

go_components = []
for m in mods:
    path, version = m.get("Path"), m.get("Version")
    if not path:
        continue
    if m.get("Main"):
        version = version or os.environ.get("DOCKYARD_VERSION", "dev")
    if not version:
        continue
    comp = {
        "type": "library",
        "name": path,
        "version": version,
        "purl": f"pkg:golang/{path}@{version}",
    }
    if m.get("Replace"):
        r = m["Replace"]
        comp["properties"] = [{"name": "dockyard:replaced_by", "value": f"{r.get('Path')}@{r.get('Version','')}"}]
    go_components.append(comp)
write(os.path.join(out, "go.cdx.json"), doc("dockyard-go", go_components))

# ---- Frontend ---------------------------------------------------------------
lock_path = os.path.join("web", "bun.lock")
front_components = []
if os.path.exists(lock_path):
    text = open(lock_path).read()
    # bun.lock is JSON with trailing commas.
    text = re.sub(r",(\s*[}\]])", r"\1", text)
    lock = json.loads(text)
    for name, entry in sorted(lock.get("packages", {}).items()):
        spec = entry[0] if isinstance(entry, list) and entry else ""
        version = spec.rsplit("@", 1)[-1] if "@" in spec else ""
        if not version:
            continue
        front_components.append({
            "type": "library",
            "name": name,
            "version": version,
            "purl": f"pkg:npm/{name}@{version}",
        })
write(os.path.join(out, "frontend.cdx.json"), doc("dockyard-web", front_components))

# ---- Production image -------------------------------------------------------
image_components = []
try:
    res = subprocess.run(
        ["docker", "run", "--rm", "--entrypoint", "/bin/sh", image, "-c", "apk info -v"],
        capture_output=True, text=True, check=True)
    for line in res.stdout.splitlines():
        line = line.strip()
        if not line:
            continue
        m = re.match(r"^(.+)-([0-9][^-]*)-r(\d+)$", line)
        if not m:
            continue
        name, version, rel = m.group(1), m.group(2), m.group(3)
        image_components.append({
            "type": "library",
            "name": name,
            "version": f"{version}-r{rel}",
            "purl": f"pkg:apk/alpine/{name}@{version}-r{rel}",
        })
    image_doc = doc(f"dockyard-image:{image}", image_components, kind="container")
except subprocess.CalledProcessError as e:
    image_doc = doc(f"dockyard-image:{image}", [])
    image_doc["metadata"]["properties"] = [{"name": "dockyard:error", "value": f"apk info failed: {e}"}]
    print("image SBOM: apk info failed; the document records the failure instead of inventing packages", file=sys.stderr)
write(os.path.join(out, "image.cdx.json"), image_doc)
PY

echo "SBOMs written to $OUT"
