#!/usr/bin/env bash
# Tests for Go version selection in scripts/bootstrap.sh.
# Uses stubbed commands only: no Docker daemon, network, or real Go is needed.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SCRIPT="$ROOT/scripts/bootstrap.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

pass=0
fail=0
ok() { pass=$((pass + 1)); printf 'PASS: %s\n' "$1"; }
bad() { fail=$((fail + 1)); printf 'FAIL: %s\n' "$1" >&2; }

# Only these real system commands are visible to the script under test, so a
# real `go` on the host cannot affect the result.
SYSBIN="$WORK/sysbin"
mkdir -p "$SYSBIN"
for c in bash env dirname awk sed sort head seq sleep uname mkdir rm chmod cp cat tr base64 grep; do
  p="$(command -v "$c" || true)"
  if [ -n "$p" ]; then ln -sf "$p" "$SYSBIN/$c"; fi
done

new_case() {
  CASE_DIR="$WORK/$1"
  mkdir -p "$CASE_DIR/bin" "$CASE_DIR/scripts"
  cp "$SCRIPT" "$CASE_DIR/scripts/bootstrap.sh"
  chmod +x "$CASE_DIR/scripts/bootstrap.sh"
  printf '#!/usr/bin/env bash\nexit 0\n' > "$CASE_DIR/scripts/make-examples.sh"
  chmod +x "$CASE_DIR/scripts/make-examples.sh"
  : > "$CASE_DIR/.env"
  : > "$CASE_DIR/out"
  STUB_LOG="$CASE_DIR/stub.log"
  : > "$STUB_LOG"
  export STUB_LOG

  cat > "$CASE_DIR/bin/docker" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
  cat > "$CASE_DIR/bin/git" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
  cat > "$CASE_DIR/bin/curl" <<'EOF'
#!/usr/bin/env bash
out=""
url=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    -o) out="$2"; shift 2 ;;
    http*) url="$1"; shift ;;
    *) shift ;;
  esac
done
echo "curl $url" >> "$STUB_LOG"
ver="$(printf '%s' "$url" | sed -E 's#.*/dl/([^/]+)\.linux-.*#\1#')"
if [ "${STUB_BAD_DOWNLOAD:-}" = "1" ]; then ver="go0.0.0"; fi
printf '%s\n' "$ver" > "$out"
EOF
  cat > "$CASE_DIR/bin/tar" <<'EOF'
#!/usr/bin/env bash
dest=""
archive=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    -C) dest="$2"; shift 2 ;;
    -xzf) archive="$2"; shift 2 ;;
    *) shift ;;
  esac
done
ver="$(cat "$archive")"
echo "tar $ver" >> "$STUB_LOG"
mkdir -p "$dest/go/bin"
cat > "$dest/go/bin/go" <<GOEOF
#!/usr/bin/env bash
if [ "\${1:-}" = "version" ]; then
  echo "go version $ver linux/amd64"
fi
exit 0
GOEOF
chmod +x "$dest/go/bin/go"
EOF
  chmod +x "$CASE_DIR/bin/docker" "$CASE_DIR/bin/git" "$CASE_DIR/bin/curl" "$CASE_DIR/bin/tar"
}

install_system_go() {
  cat > "$CASE_DIR/bin/go" <<EOF
#!/usr/bin/env bash
if [ "\${1:-}" = "version" ]; then
  echo "go version $1 linux/amd64"
fi
exit 0
EOF
  chmod +x "$CASE_DIR/bin/go"
}

install_toolchain_go() {
  mkdir -p "$CASE_DIR/.toolchain/go/bin"
  cat > "$CASE_DIR/.toolchain/go/bin/go" <<EOF
#!/usr/bin/env bash
if [ "\${1:-}" = "version" ]; then
  echo "go version $1 linux/amd64"
fi
exit 0
EOF
  chmod +x "$CASE_DIR/.toolchain/go/bin/go"
}

run_bootstrap() {
  local override="${1:-}"
  local args=("PATH=$CASE_DIR/bin:$SYSBIN" "STUB_BAD_DOWNLOAD=${STUB_BAD_DOWNLOAD:-}")
  if [ -n "$override" ]; then args+=("GO_VERSION=$override"); fi
  set +e
  (cd "$CASE_DIR" && env -u GO_VERSION "${args[@]}" bash scripts/bootstrap.sh) >"$CASE_DIR/out" 2>&1
  STATUS=$?
  set -e
}

assert_downloaded() {
  local name="$1" ver="$2"
  if grep -Eq "^curl https://go\.dev/dl/${ver//./\\.}\.linux-(amd64|arm64)\.tar\.gz$" "$STUB_LOG"; then
    ok "$name"
  else
    bad "$name (log: $(tr '\n' ';' < "$STUB_LOG"))"
  fi
}

assert_no_download() {
  if grep -q '^curl ' "$STUB_LOG"; then
    bad "$1 (unexpected download: $(tr '\n' ';' < "$STUB_LOG"))"
  else
    ok "$1"
  fi
}

assert_ok() {
  if [ "$STATUS" -eq 0 ]; then ok "$1"; else bad "$1 (exit $STATUS: $(tr '\n' ' ' < "$CASE_DIR/out"))"; fi
}

assert_fails() {
  if [ "$STATUS" -ne 0 ]; then ok "$1"; else bad "$1 (expected failure, got exit 0)"; fi
}

assert_output_has() {
  if grep -q "$2" "$CASE_DIR/out"; then ok "$1"; else bad "$1 (output: $(tr '\n' ' ' < "$CASE_DIR/out"))"; fi
}

# 1. Default download follows the go.mod directive.
new_case default-1.27.4
printf 'module example.com/dockyard\n\ngo 1.27.4\n' > "$CASE_DIR/go.mod"
run_bootstrap
assert_ok "default uses go.mod 1.27.4 (exit 0)"
assert_downloaded "default downloads go1.27.4" "go1.27.4"

# 2. Changing only go.mod changes the default download version.
new_case default-1.28.0
printf 'module example.com/dockyard\n\ngo 1.28.0\n' > "$CASE_DIR/go.mod"
run_bootstrap
assert_ok "default uses go.mod 1.28.0 (exit 0)"
assert_downloaded "default follows changed go.mod to go1.28.0" "go1.28.0"
if grep -q 'go1\.27\.5' "$STUB_LOG"; then
  bad "hardcoded go1.27.5 is gone"
else
  ok "hardcoded go1.27.5 is gone"
fi

# 3. Explicit GO_VERSION override is preserved.
new_case override
printf 'module example.com/dockyard\n\ngo 1.27.4\n' > "$CASE_DIR/go.mod"
run_bootstrap go1.28.1
assert_ok "explicit GO_VERSION override runs (exit 0)"
assert_downloaded "explicit GO_VERSION downloads go1.28.1" "go1.28.1"

# 4. Explicit GO_VERSION older than go.mod is rejected.
new_case older-override
printf 'module example.com/dockyard\n\ngo 1.27.4\n' > "$CASE_DIR/go.mod"
run_bootstrap go1.27.0
assert_fails "GO_VERSION older than go.mod is rejected"
assert_output_has "older override reports the cause" "older than"

# 5. A valid system Go is reused without a download.
new_case system-go
printf 'module example.com/dockyard\n\ngo 1.27.4\n' > "$CASE_DIR/go.mod"
install_system_go go1.27.5
run_bootstrap
assert_ok "valid system Go runs (exit 0)"
assert_no_download "valid system Go is reused"

# 6. An old system Go triggers the download path.
new_case old-system-go
printf 'module example.com/dockyard\n\ngo 1.27.4\n' > "$CASE_DIR/go.mod"
install_system_go go1.24.6
run_bootstrap
assert_ok "old system Go downloads required version (exit 0)"
assert_downloaded "old system Go downloads go1.27.4" "go1.27.4"

# 7. A valid .toolchain Go is reused without a download.
new_case toolchain-go
printf 'module example.com/dockyard\n\ngo 1.27.4\n' > "$CASE_DIR/go.mod"
install_toolchain_go go1.27.10
run_bootstrap
assert_ok "valid .toolchain Go runs (exit 0)"
assert_no_download "valid .toolchain Go is reused"

# 8. Missing go directive fails before any download.
new_case missing-go-directive
printf 'module example.com/dockyard\n' > "$CASE_DIR/go.mod"
run_bootstrap
assert_fails "missing go directive is rejected"
assert_output_has "missing directive reports the cause" "could not read"
assert_no_download "missing directive does not download"

# 9. Downloaded toolchain version is verified.
new_case bad-download
printf 'module example.com/dockyard\n\ngo 1.27.4\n' > "$CASE_DIR/go.mod"
STUB_BAD_DOWNLOAD=1 run_bootstrap
assert_fails "downloaded version mismatch is rejected"
assert_output_has "version mismatch reports the cause" "does not satisfy"

printf '\n%d passed, %d failed\n' "$pass" "$fail"
[ "$fail" -eq 0 ]
