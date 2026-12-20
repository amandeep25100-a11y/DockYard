# Contributor issues

These are scoped, good-first issue candidates derived from the current tree.
They are written so a new contributor can start without prior context. Before
opening one in the tracker, check for duplicates. Existing open issues already
cover deployment examples, REST API examples, component/interaction test
coverage and empty/error states; the items below do not duplicate them.

Each item lists the evidence in the repository, the task, acceptance criteria
and the checks to run. Use the "good first issue" label for items marked
**Good first** and "help wanted" for the others.

## Recommended first five

1. Add tests for bootstrap Go version selection (Issue 1).
2. Add shell syntax checks to CI (Issue 3).
3. Add Markdown link and Mermaid validation to CI (Issue 2).
4. Add a `make check` target (Issue 7).
5. Add a troubleshooting guide for diagnosis codes (Issue 11).

---

## Issue 1: Tests for bootstrap Go version selection

**Labels:** good first issue, testing, scripts
**Difficulty:** Good first
**Evidence:** `scripts/bootstrap.sh` reads the required version from `go.mod`,
defaults to `go$REQUIRED_GO`, rejects an older `GO_VERSION`, prefers a valid
`.toolchain/go` or system Go, and otherwise installs Go.
`tests/bootstrap_version_test.sh` covers the version-selection branches with
stubbed commands, but it is not yet wired into `make check` or CI. A regression
would only show up on a fresh host.

**Task:**

- Add a test harness (shell or Go) that runs the version-selection part of the
  script with stubbed `docker`, `go`, `curl` and `tar` commands in a temporary
  directory.
- Cover: a valid `.toolchain/go` is reused, a valid system Go is reused, an
  invalid or missing Go triggers the download path, an explicit `GO_VERSION`
  overrides the default, and `GO_VERSION` older than `go.mod` fails with a clear
  error.
- Do not require a real Docker daemon, a real download or network access.
- Wire the test into `make check` or the CI workflow as a small step.

**Acceptance criteria:**

- Each case above passes locally and fails if the corresponding check is
  removed from the script.
- No network access, Docker daemon or PostgreSQL is needed.
- `bash -n scripts/*.sh` passes and the new check does not weaken existing CI
  jobs.

---

## Issue 2: Validate Markdown links and Mermaid diagrams in CI

**Labels:** good first issue, ci, documentation
**Difficulty:** Good first
**Evidence:** `.github/workflows/ci.yml` has `go`, `web` and `security` jobs but
no documentation check. The repository has Mermaid diagrams in
`ARCHITECTURE.md` and many relative links in `README.md` and `docs/`.

**Task:**

- Add a CI job (or step) that fails on broken relative links and anchors in
  Markdown files.
- Add Mermaid syntax validation for fenced `mermaid` blocks in tracked Markdown
  files.
- Pin any new action or tool version; do not weaken existing jobs.

**Acceptance criteria:**

- The job fails on a deliberately broken relative link and on invalid Mermaid
  syntax when tested locally or in a branch.
- The job passes on the current tree after any real link fixes.
- Workflow changes do not alter permissions, triggers or secrets beyond what the
  new job needs.

---

## Issue 3: Add shell syntax checks to CI

**Labels:** good first issue, ci, scripts
**Difficulty:** Good first
**Evidence:** `scripts/` contains Bash scripts (`bootstrap.sh`, `dev.sh`,
`backup.sh`, `restore.sh`, `volume-backup.sh`, `acceptance.sh` and others), and
`.github/workflows/ci.yml` does not run `bash -n` on them.

**Task:**

- Add a CI step that runs `bash -n` on every tracked shell script under
  `scripts/` (and `tests/` if any shell scripts are added).
- Keep it dependency-free so it runs on the standard GitHub-hosted runner.

**Acceptance criteria:**

- A syntax error in a shell script makes the check fail.
- The current scripts pass `bash -n`.
- No existing CI job is removed or weakened.

---

## Issue 4: Unit tests for the edge proxy

**Labels:** good first issue, testing, proxy
**Difficulty:** Good first
**Evidence:** `internal/proxy/` contains only `proxy.go`; there is no
`internal/proxy/*_test.go`. The proxy handles host routing, health-aware target
selection, `X-Forwarded-For`/`X-Forwarded-Host`/`X-Forwarded-Proto`
overwriting, and request metrics.

**Task:**

- Add table-driven unit tests for host routing, including unknown host and a
  missing route.
- Add tests that client-supplied `X-Forwarded-*` headers are overwritten with
  observed values, not appended.
- Add tests that a failed or unhealthy target returns `503` after the route
  cache refreshes, and that request metrics are recorded for the observed host,
  status and latency where the design allows.
- Extract small seams if needed; do not change production routing behavior
  without a documented reason.

**Acceptance criteria:**

- `go test ./internal/proxy/... -count=1` covers the cases above.
- Tests do not require Docker or PostgreSQL.
- `go vet ./...` and `gofmt -l cmd internal tests benchmarks` pass.

---

## Issue 5: Handler tests for CSRF, session cookies and rate limiting

**Labels:** good first issue, testing, security
**Difficulty:** Good first
**Evidence:** `internal/api/` has only `intel_handlers_test.go`. There are no
tests for CSRF rejection on mutating requests, session cookie attributes
(`HttpOnly`, `SameSite=Lax`, `Secure` when `DOCKYARD_COOKIE_SECURE=true`), or
the API rate limiter and stricter login limiter. The security assessment records
these controls as verified by probes, not by unit tests.

**Task:**

- Add `httptest`-based tests for missing or wrong `X-CSRF-Token` returning `403`
  on a mutating route.
- Add tests for cookie attributes with `DOCKYARD_COOKIE_SECURE` false and true.
- Add tests for exceeding `DOCKYARD_RATE_LIMIT` on `/api/*` and for the login
  limiter, using a small configured limit.
- Avoid real passwords, keys or network calls; use test fixtures.

**Acceptance criteria:**

- Tests fail if CSRF enforcement, cookie flags or the limiter are disabled.
- Tests use only in-memory or local handler dependencies where possible.
- `go test ./internal/api/... -count=1` passes.

---

## Issue 6: Tests for admin-only diagnostics and redaction

**Labels:** good first issue, testing, security
**Difficulty:** Good first
**Evidence:** `GET /api/system/diagnostics` is implemented in
`internal/api/diagnostics.go` and is administrator-only. There are no tests for
its authorization, unavailable-reason handling, or for accidental disclosure of
secrets, DSNs, tokens or host paths. `docs/DIAGNOSTICS.md` describes the
contract.

**Task:**

- Add handler tests showing a non-admin user gets `403` and an admin gets the
  diagnostics payload.
- Add tests for unavailable components (for example Docker or PostgreSQL
  unreachable) returning an explicit unavailable reason rather than a false
  zero or success.
- Add a test or assertion that sensitive configuration values and secrets do
  not appear in the JSON response.

**Acceptance criteria:**

- `go test ./internal/api/... -count=1` covers the cases above.
- No production response shape changes unless the test exposes a real bug, in
  which case explain and document the fix.
- No real secrets or host-specific values in fixtures.

---

## Issue 7: Add a `make check` target

**Labels:** good first issue, developer-experience
**Difficulty:** Good first
**Evidence:** `Makefile` has `build`, `test`, `test-integration`, `web`, `fmt`,
`vet`, `run`, `demo` and `clean`, but no single target that runs the basic
checks from `CONTRIBUTING.md` and CI.

**Task:**

- Add a `make check` target that runs formatting check, `go vet`, unit tests,
  dashboard typecheck and the project bundle check using the existing `GO`
  variable.
- Integrate the integration test run in a way that fails clearly when
  `DOCKYARD_TEST_DATABASE_URL` is unset, matching `make test-integration`.
- Update the `help` target and CONTRIBUTING.md/README.md command lists.

**Acceptance criteria:**

- `make check` succeeds on a configured development host.
- `make help` lists the new target.
- Docs do not claim `make check` runs integration tests or security scans if it
  does not.

---

## Issue 8: Tests for `dockyard-keys` command behavior

**Labels:** good first issue, testing, secrets
**Difficulty:** Help wanted
**Evidence:** `cmd/dockyard-keys` implements `status`, `verify`, `add`,
`rewrite` and `retire`. Keyring and encryption behavior has tests in
`internal/secrets/secrets_test.go` and `tests/integration/keyrotate_test.go`,
but the command's argument validation and safety guards have no tests.

**Task:**

- Add tests for invalid version input (`0`, negative, above `65535`), missing
  `--version` on `retire`, refusing to retire the active version, and refusing
  to add a version that already exists.
- Use temporary directories and disposable keyrings; do not require a live
  database for pure argument/keyring checks.
- Extract testable functions from `main` only as much as needed; keep output
  messages stable or update docs if they change.

**Acceptance criteria:**

- `go test ./cmd/dockyard-keys/... -count=1` (or the chosen package path) covers
  the guards.
- No key material or plaintext is logged in test output or command output.
- `go vet ./...` passes.

---

## Issue 9: Add `--version` to API, worker and proxy binaries

**Labels:** good first issue, cli, operations
**Difficulty:** Good first
**Evidence:** `cmd/dockyard-api`, `cmd/dockyard-worker` and `cmd/dockyard-proxy`
do not parse a `--version` flag. Operators must run `go version -m` on the binary
to identify a build, although the dashboard footer and diagnostics already show
a build/version value.

**Task:**

- Add a `--version` flag to each of the three binaries that prints the version
  and exits `0` without reading configuration, connecting to PostgreSQL, or
  touching Docker.
- Derive the value from Go build info (`debug.ReadBuildInfo`) with a sensible
  fallback when build info is unavailable.
- Document the flag in the README or operations docs.

**Acceptance criteria:**

- `bin/dockyard-api --version`, `bin/dockyard-worker --version` and
  `bin/dockyard-proxy --version` print a non-empty identifier and exit `0` with
  no `.env` or Docker daemon present.
- `--help` or an unknown flag fails clearly, or matches existing CLI behavior
  if flags are added consistently.
- Tests cover the formatting helper.

---

## Issue 10: Copy filtered log output

**Labels:** good first issue, dashboard, usability
**Difficulty:** Good first
**Evidence:** `web/src/LogView.tsx` filters log lines with the "Filter lines"
input and offers Download, but there is no way to copy the currently filtered
lines. `web/src/ui.tsx` already contains a clipboard `Copy` helper used
elsewhere.

**Task:**

- Add a "Copy" control to `LogView` that copies the currently filtered lines as
  displayed.
- Show a clear copied/failed state and keep the existing Download behavior.
- Give the button an accessible name and keyboard focus, and make sure the
  control works in the light and dark themes.
- Do not copy unfiltered lines when a filter is active; handle an empty result
  without copying "undefined" or crashing when the clipboard API is unavailable.

**Acceptance criteria:**

- With a filter active, Copy uses only matching lines; with no filter, it copies
  all loaded lines.
- Clipboard failure shows a visible error or falls back without breaking the
  view.
- `cd web && bun x tsc --noEmit -p .` and the bundle command pass.

---

## Issue 11: Troubleshooting guide for diagnosis codes

**Labels:** good first issue, documentation
**Difficulty:** Good first
**Evidence:** `internal/diagnose/diagnose.go` defines stable diagnosis codes
(`build_definition_missing`, `port_not_listening`,
`missing_environment_variable`, `health_endpoint_incorrect`,
`docker_unavailable`, `worker_lease_expired`, and others). The codes appear in
the dashboard and API, but there is no single operator-facing index that
explains each code, its evidence and the recommended next action. No
`docs/TROUBLESHOOTING.md` exists.

**Task:**

- Create `docs/TROUBLESHOOTING.md` with a table or sections for every current
  diagnosis code: what it means, typical evidence in the panel, safe next
  actions, and whether Dockyard can repair it automatically, requires approval,
  or is manual only.
- Do not invent remediation that the code does not implement. Link to
  `docs/DEPLOYMENT_INTELLIGENCE.md`, `docs/DIR_V2.md`,
  `docs/RECOVERY_AND_RECONCILIATION.md` and `docs/DIAGNOSTICS.md` for detail.
- Link the guide from README and relevant docs.

**Acceptance criteria:**

- Every code constant in `internal/diagnose/diagnose.go` is covered.
- Each entry distinguishes automatic, approval-required and manual-only actions
  according to the actual policy and remediation code.
- All relative links resolve, and no unsupported fix is promised.

---

## Issue 12: Add a systemd timer / cron example for scheduled backups

**Labels:** good first issue, documentation, operations
**Difficulty:** Good first
**Evidence:** `docs/BACKUP_AND_RESTORE.md` says scheduling is not implemented and
tells operators to use cron or systemd timers, but gives no working example. The
backup scripts write mode `0600` archives with checksums and manifests; the
master key must stay separate.

**Task:**

- Add a documented, optional example for a systemd service plus timer (and/or a
  cron entry) that runs `scripts/backup.sh` with `DOCKYARD_ENV_FILE`.
- Include a simple retention example that keeps a stated number of newest
  archives and never deletes the only archive or the master key.
- Include a restore verification step, file ownership/permission notes, and a
  warning that off-host storage and encryption are the operator's responsibility.
- Label the example as not exercised on every host if it has not been run.

**Acceptance criteria:**

- The example commands use real script flags and paths from the repository.
- It keeps the master key separate from the backup archive.
- The doc remains consistent with the limitations section and does not claim
  scheduling is built into Dockyard.

---

## Issue 13: Add GitHub issue templates

**Labels:** good first issue, github, documentation
**Difficulty:** Good first
**Evidence:** The repository has no `.github/ISSUE_TEMPLATE/` files. Incoming
bug reports need version/commit, reproduction steps, environment and logs, and
users must be directed to private reporting for vulnerabilities.

**Task:**

- Add bug report and feature request templates that ask for the minimum useful
  information: affected commit/version, deployment method, steps to reproduce,
  expected and actual result, relevant redacted logs, and verification steps.
- Add a configuration file that disables blank issues or links support/security
  guidance, and make clear that vulnerabilities must **not** be reported in a
  public issue and must use [SECURITY.md](../SECURITY.md) instead.
- Do not add a pull request template unless it reflects the real checks in
  `CONTRIBUTING.md`.

**Acceptance criteria:**

- Templates render in GitHub's issue chooser and contain no fields for secrets,
  real tokens or personal data.
- The security warning matches `SECURITY.md`.
- No repository settings are changed by the contribution.

---

## Issue 14: Document a full backup and restore run for a multi-service app

**Labels:** good first issue, documentation, storage
**Difficulty:** Good first
**Evidence:** `docs/BACKUP_AND_RESTORE.md` covers the database and single managed
volumes. `docs/MULTI_SERVICE.md` describes multi-service projects with multiple
services. There is no worked example that shows the order of operations to back
up and restore a multi-service project with its database and multiple managed
volumes, and how the service configuration reconnects volumes after restore.

**Task:**

- Add a worked example using the existing `examples/multi-service` fixture and
  managed volumes: stop or pause guidance, database backup, volume backups for
  each mounted volume, restore into a new database and new managed volumes, then
  reattach/redeploy and verify data.
- Clearly state consistency limits: the separate backups are not one atomic
  snapshot, a live volume copy is crash-consistent, and `--pause-container`
  pauses only one container.
- Reference the real scripts and flags (`backup.sh`, `restore.sh`,
  `volume-backup.sh`, `volume-restore.sh`) and mark any step not exercised as
  not exercised.

**Acceptance criteria:**

- Commands use existing script flags and volume naming conventions.
- The example does not claim ABI/application-level consistency across services.
- Links to `docs/MULTI_SERVICE.md`, `docs/PERSISTENT_STORAGE.md` and
  `docs/BACKUP_AND_RESTORE.md` are consistent.
