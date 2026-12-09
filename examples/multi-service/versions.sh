#!/usr/bin/env bash
# Creates a temporary git repository from this fixture with one branch per
# application version used by the multi-service evidence document.
#
#   a  baseline                                    (equivalent to main)
#   b  different version strings                    (traffic promotion)
#   c  /health returns 503                          (pre-promotion failure)
#   d  /health succeeds a few times, then fails     (post-promotion failure)
#   e  /health succeeds once, then fails            (automatic rollback)
#
# Usage: bash examples/multi-service/versions.sh [target-dir]
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
target="${1:-/tmp/mso-fixtures/multi-service}"

rm -rf "$target"
mkdir -p "$(dirname "$target")"
cp -r "$here" "$target"
rm -f "$target/versions.sh"
cd "$target"
git init -q -b main
git add -A
git -c user.email=dev@dockyard.local -c user.name=Dockyard commit -qm "multi-service fixture: version a"

branch() { git checkout -q -B "$1" main; }

branch b
sed -i 's/version-a/version-b/' frontend/index.html
sed -i 's/"APP_VERSION", "a"/"APP_VERSION", "b"/' api/app.py
git add -A && git -c user.email=dev@dockyard.local -c user.name=Dockyard commit -qm "version b"

branch c
sed -i 's/version-a/version-c/' frontend/index.html
python3 - <<'PY'
path = "api/app.py"
src = open(path).read()
src = src.replace(
    'elif self.path == "/health":\n            payload = {"service": "api", "status": "ok"}',
    'elif self.path == "/health":\n            body = b"unhealthy"\n'
    '            self.send_response(503)\n            self.send_header("Content-Length", str(len(body)))\n'
    '            self.end_headers()\n            self.wfile.write(body)\n            return')
open(path, "w").write(src)
PY
git add -A && git -c user.email=dev@dockyard.local -c user.name=Dockyard commit -qm "version c: api health fails"

for spec in "d:3" "e:1"; do
  name="${spec%%:*}"
  budget="${spec##*:}"
  branch "$name"
  sed -i "s/version-a/version-$name/" frontend/index.html
  python3 - "$name" "$budget" <<'PY'
import sys
name, budget = sys.argv[1], sys.argv[2]
path = "api/app.py"
src = open(path).read()
src = src.replace('VERSION = os.environ.get("APP_VERSION", "a")',
                  f'VERSION = os.environ.get("APP_VERSION", "{name}")\nHEALTH_BUDGET = {budget}')
src = src.replace(
    'elif self.path == "/health":\n            payload = {"service": "api", "status": "ok"}',
    'elif self.path == "/health":\n            global HEALTH_BUDGET\n'
    '            if HEALTH_BUDGET <= 0:\n                body = b"unhealthy"\n'
    '                self.send_response(503)\n                self.send_header("Content-Length", str(len(body)))\n'
    '                self.end_headers()\n                self.wfile.write(body)\n                return\n'
    '            HEALTH_BUDGET -= 1\n            payload = {"service": "api", "status": "ok"}')
open(path, "w").write(src)
PY
  git add -A && git -c user.email=dev@dockyard.local -c user.name=Dockyard commit -qm "version $name"
done

git checkout -q main
echo "repository ready at $target (branches: $(git branch --format='%(refname:short)' | tr '\n' ' '))"
