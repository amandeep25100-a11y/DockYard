# Contributing to Dockyard

Dockyard is infrastructure software. Changes are judged first on correctness and
operational safety, then on security, and only then on presentation.

## Development setup

```bash
./scripts/bootstrap.sh     # Go toolchain (local), PostgreSQL, example repos, binaries
./scripts/dev.sh           # API :8090, worker, edge :8080
```

Dashboard changes:

```bash
./scripts/build-web.sh     # bun install, tsc --noEmit, bundle into internal/api/static
go build -o bin/dockyard-api ./cmd/dockyard-api
```

## Before opening a change

Run the same checks CI runs:

```bash
export PATH="$PWD/.toolchain/go/bin:$PATH"
gofmt -l cmd internal tests benchmarks
go vet ./...
go test ./internal/...

set -a; . ./.env; set +a
DOCKYARD_TEST_DATABASE_URL="$DATABASE_URL" go test ./tests/integration/...

(cd web && bun x tsc --noEmit -p .)
```

If you touched deployment state, concurrency or the worker, run `scripts/demo.sh`
against a live stack. A change that alters behaviour must update the relevant
document (`ARCHITECTURE.md`, `docs/API.md`, `docs/DATABASE.md`,
`IMPLEMENTATION_STATUS.md`) and add a `CHANGELOG.md` entry.

## Rules

1. **No fabricated data.** Never seed metrics, deployments, logs or users to make
   the dashboard look alive. If a value is unavailable, render
   “Unavailable — not configured” or “Not yet implemented”.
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
   two direct dependencies. Explain any addition in the change description.
7. **Do not weaken checks to make a test pass.** Fix the cause. If a security
   status changes, update the assessment with evidence.
8. **Scope discipline.** A bug fix does not need a redesign; do not mix unrelated
   refactors into a correctness change.

## Commit and review

- Small, focused commits with an imperative subject (`fix: ...`, `feat: ...`).
- Describe the failure mode being addressed, not just the diff.
- Include the verification you ran in the pull request: commands and observed
  results, including failures.
- Do not commit `.env`, `secrets/`, `.toolchain/`, `bin/`, `web/node_modules/` or
  nested example repositories; they are ignored.

## Reporting security issues

Do not open a public issue. See [SECURITY.md](SECURITY.md).
