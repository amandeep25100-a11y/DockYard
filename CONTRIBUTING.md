# Contributing to Dockyard

Thank you for considering a contribution. Dockyard is infrastructure software:
changes are judged first on correctness and operational safety, then on security,
and only then on presentation. Small, well-tested changes with clear failure
modes are the easiest to review and merge.

## Before you start

- Read this file, [ARCHITECTURE.md](ARCHITECTURE.md) and
  [IMPLEMENTATION_STATUS.md](IMPLEMENTATION_STATUS.md) enough to understand the
  component you are changing.
- Search the open issues before you open a new one. For a bug, include the
  affected version or commit, what you expected, what happened, and the exact
  reproduction steps or logs.
- For a change larger than a small fix, open or comment on an issue first so the
  approach can be agreed before you write code. See the scoped good-first issues
  in [docs/CONTRIBUTOR_ISSUES.md](docs/CONTRIBUTOR_ISSUES.md).
- Do **not** open a public issue for a suspected security vulnerability. Follow
  [SECURITY.md](SECURITY.md).
- Be respectful and direct. Review comments address the code and its behaviour,
  not the person.

## Development environment

Requirements:

- Linux with Docker Engine (BuildKit) and the Docker Compose v2 plugin.
- `git` and `curl` for local setup.
- Go 1.27.5, matching the `go 1.27.5` directive in `go.mod`.
- Bun 1.1+ (tested with 1.4.2) if you change the dashboard.

`scripts/bootstrap.sh` reads the Go version that `go.mod` requires and uses an
acceptable system Go or `.toolchain/go`. If neither exists, it downloads the
required Go version into `.toolchain/` without sudo. A `GO_VERSION` value older
than `go.mod` requires is rejected.

## Local setup

```bash
git clone https://github.com/amandeep25100-a11y/DockYard.git dockyard
cd dockyard

./scripts/bootstrap.sh
./scripts/dev.sh
```

`bootstrap.sh` prepares the local Go toolchain, PostgreSQL on `127.0.0.1:55432`,
`secrets/encryption.key`, the example repositories and binaries in `bin/`.
`dev.sh` starts the API on `:8090`, the edge proxy on `:8080` and the worker.
Open <http://127.0.0.1:8090> and create the first account to become the operator.

Dashboard changes:

```bash
./scripts/build-web.sh     # bun install, tsc --noEmit, bundle into internal/api/static

# works with a downloaded .toolchain Go or a reused system Go
export PATH="$PWD/.toolchain/go/bin:$PATH"
go build -o bin/dockyard-api ./cmd/dockyard-api
```

Do not commit `.env`, `secrets/`, `.toolchain/`, `bin/`, `web/node_modules/`,
backups, or nested example repositories; they are ignored or generated locally.

## Workflow

1. Fork the repository and create a branch from `release/1.0-cert`.
2. Make one focused change. Do not mix unrelated refactors into a bug fix.
3. Run the checks below and record the commands and observed results, including
   any failures.
4. Update documentation and [CHANGELOG.md](CHANGELOG.md) when behaviour changes.
5. Open a pull request that describes the failure mode being fixed or the
   behaviour being added, the approach, and the verification you ran.

## Before opening a pull request

Run the same basic checks CI runs:

```bash
export PATH="$PWD/.toolchain/go/bin:$PATH"
gofmt -l cmd internal tests benchmarks
go vet ./...
go test ./internal/... -count=1

set -a; . ./.env; set +a
DOCKYARD_TEST_DATABASE_URL="$DATABASE_URL" go test ./tests/integration/... -count=1

(cd web && bun x tsc --noEmit -p .)
bun build web/index.html --outdir /tmp/dockyard-web --minify --target browser
```

The `Makefile` provides shortcuts for some of these: `make fmt`, `make vet`,
`make test`, `make test-integration`, `make web`, `make build` and `make demo`.

Security-relevant CI checks that also run on a pull request:

- `govulncheck ./...`
- production image build with `deploy/Dockerfile`
- CycloneDX SBOM generation with `scripts/sbom.sh`
- Trivy scans of the production image and the `web/` dependency tree at HIGH and
  CRITICAL, failing on findings
- `scripts/release-signing-selftest.sh` (disposable keys only; no release
  credentials are needed for pull requests)

Run the release gate locally when your change touches dependencies, the image,
scanning or release scripts:

```bash
./scripts/release-check.sh
```

`scripts/acceptance.sh` runs the production Compose stack end to end in isolation.
Do not run it against the production Compose project name. `scripts/demo.sh`
mutates `examples/go-api` by design, so use it only on your local development
stack.

## Pull request requirements

- The change builds, is formatted, passes `go vet`, relevant unit tests and
  relevant integration tests, and the dashboard typecheck/bundle if `web/`
  changed.
- Behaviour changes have tests that exercise the real code path. A bug fix should
  include a test that failed before the fix when practical.
- Any change to deployment state, concurrency, the worker or reconciliation has
  been exercised against a live stack or the acceptance suite, and the result is
  described in the pull request.
- Documentation is updated when behaviour, configuration, commands, API shapes or
  limits change: at least one of `ARCHITECTURE.md`, `docs/API.md`,
  `docs/DATABASE.md`, `IMPLEMENTATION_STATUS.md` or the relevant `docs/` guide,
  plus a `CHANGELOG.md` entry under `[Unreleased]`.
- New configuration is added to both `.env.example` and, when relevant,
  `deploy/.env.production.example` and documented in the README or a linked doc.
- Screenshots or images are only added when they come from the real running
  application, with disposable test data and no real credentials, personal data
  or secrets.
- No generated artifacts, binaries, `.env` files, keys, backups or dependency
  directories are committed.
- No secrets, tokens or real host identifiers appear in code, tests, logs, docs or
  screenshots.

## Code quality rules

1. **No fabricated data.** Never seed metrics, deployments, logs or users to make
   the dashboard look alive. If a value is unavailable, render
   "Unavailable — not configured" or "Not yet implemented".
2. **No state lies.** Every deployment transition goes through
   `internal/state` and a conditional `UPDATE ... WHERE state = expected`. Do not
   write deployment states directly from handlers.
3. **Preserve the invariants.** One `RUNNING` deployment per project; the partial
   unique index must stay; route changes and promotion happen in one transaction.
4. **Secrets stay out of logs, responses and tests.** Use the `secrets` package;
   the key file is never committed.
5. **Migrations are forward-only** and embedded. Add a new numbered file; never
   edit an applied one. Migrations must be safe to run on every boot.
6. **No new runtime dependency without a reason.** The Go side intentionally has
   two direct dependencies (`pgx` and `x/crypto`). Explain any addition in the
   change description and update [docs/DEPENDENCIES.md](docs/DEPENDENCIES.md).
7. **Do not weaken checks to make a test pass.** Fix the cause. If a security
   status changes, update the assessment with evidence.
8. **Scope discipline.** A bug fix does not need a redesign. Keep the change
   reviewable.
9. **Errors fail closed where state or ownership is uncertain.** Missing volumes,
   missing keys, unknown drift codes and unowned resources must not be silently
   treated as healthy or deleted.

## Documentation style

- State what was observed and what was not. Use "verified", "not verified",
  "implemented, not exercised" and "not implemented" in the same sense as
  [IMPLEMENTATION_STATUS.md](IMPLEMENTATION_STATUS.md).
- Link to the document that holds the evidence instead of repeating claims.
- Keep licence references consistent with [LICENSE](LICENSE) (MIT).
- Do not claim hosted CI is passing unless you link the passing run. Local
  command output is not hosted CI evidence.

## Commit and review

- Use small, focused commits with an imperative subject (`fix: ...`,
  `feat: ...`, `docs: ...`).
- Describe the failure mode being addressed, not just the diff.
- Include the verification you ran in the pull request: commands and observed
  results, including failures.
- Reviewers may ask for narrower scope, a missing test, or measured evidence for a
  performance or reliability claim.
- Maintainers merge after required checks pass and the change has been reviewed.
  Dependency and security changes need explicit maintainer verification of the
  scan and release-gate output.

## Reporting security issues

Do not open a public issue. See [SECURITY.md](SECURITY.md).
