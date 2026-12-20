# Dockyard

**Ship applications. Own your infrastructure.**

[![CI](https://github.com/amandeep25100-a11y/DockYard/actions/workflows/ci.yml/badge.svg?branch=release%2F1.0-cert)](https://github.com/amandeep25100-a11y/DockYard/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
![Go 1.27.5](https://img.shields.io/badge/Go-1.27.5-00ADD8)
![Status: pre-1.0](https://img.shields.io/badge/status-pre--1.0-orange)

Dockyard is a self-hosted deployment platform. It takes a Git repository, builds a
Docker image with BuildKit, starts a container with real resource limits, puts it
behind a health-aware edge proxy, and records what actually happened: build logs,
state transitions, request metrics, CPU and memory samples, health checks, and
failure diagnoses with evidence.

It is a control plane and an execution plane, not a dashboard wrapped around the
Docker CLI. The API never executes application code; a separate worker owns builds
and containers; PostgreSQL is the durable source of intent.

## Project status

Dockyard is **pre-1.0** software on the default branch `release/1.0-cert`. It is
under active development and has **not** received production certification or an
independent security review.

What is verified and what is not:

- Core flows are covered by Go unit tests, PostgreSQL integration tests, the
  end-to-end scenarios in `scripts/demo.sh`, the production Compose acceptance
  suite in `scripts/acceptance.sh`, and the signed release gate. Evidence and
  dates are recorded in [CHANGELOG.md](CHANGELOG.md),
  [docs/AUDIT.md](docs/AUDIT.md), [docs/SECURITY_ASSESSMENT.md](docs/SECURITY_ASSESSMENT.md),
  and [IMPLEMENTATION_STATUS.md](IMPLEMENTATION_STATUS.md).
- The GitHub Actions workflow is configured for CI, but **no hosted CI run was
  observed on GitHub when this README was prepared**. The badge above reports
  the real status once a run exists. Do not treat the badge as proof until it
  links to a passing run.
- GitHub OAuth and live webhook delivery are implemented but were **not
  exercised end to end**, because no GitHub OAuth credentials were configured.
- Known limitations are listed below and in
  [IMPLEMENTATION_STATUS.md](IMPLEMENTATION_STATUS.md). TLS termination,
  multi-node scheduling, autoscaling, email delivery, SSO/2FA and billing are
  not implemented. No UI or endpoint pretends otherwise.

## Screenshots

All screenshots below were captured on 19 December 2026 from a disposable local
stack running the current tree, with disposable test data, a 1440x1000 viewport,
and the built-in dark theme. They show real API responses, not mock-ups.

![Overview dashboard](docs/assets/screenshots/overview.png)
*Overview: projects, deployment state, recent builds and health at a glance.*

![Project overview](docs/assets/screenshots/project-overview.png)
*Project page: deployments, service summary and controls for one project.*

![Deployment intelligence and failure diagnosis](docs/assets/screenshots/deployment-intelligence.png)
*Recovery status and failure diagnosis with measured port evidence for a failed
health check that was automatically repaired.*

![Multi-service application](docs/assets/screenshots/multi-service-services.png)
*Multi-service application: services, dependency graph and per-service state.*

![Managed volumes](docs/assets/screenshots/managed-volumes.png)
*Managed persistent volumes with attachment state and mount configuration.*

![Infrastructure reconciliation](docs/assets/screenshots/infrastructure-reconciliation.png)
*Infrastructure reconciliation on a disposable stack that held only
Dockyard-owned containers and volumes: the pass reports no open drift and no
installation-level items.*

More screenshots in [docs/assets/screenshots](docs/assets/screenshots):
[Projects](docs/assets/screenshots/projects.png),
[Deployment history](docs/assets/screenshots/deployment-history.png),
[Deployment logs](docs/assets/screenshots/deployment-logs.png),
[Deployment diagnosis](docs/assets/screenshots/deployment-diagnosis.png),
[Multi-service detail](docs/assets/screenshots/multi-service-detail.png),
[Infrastructure](docs/assets/screenshots/infrastructure.png),
[Security audit](docs/assets/screenshots/security-audit.png),
[Settings](docs/assets/screenshots/settings.png).

The earlier evidence images in `docs/` (`dir-intelligence-panel.png`,
`evidence-mso-service-detail.png`, `evidence-mso-services-tab.png`) are kept
because documents in `docs/` reference them.

## Features

| Capability | Status | Notes |
|---|---|---|
| Email/password auth, sessions, CSRF | Implemented and verified | Argon2id, opaque session tokens, per-session CSRF token, login rate limit |
| Projects from local Git repositories | Implemented and verified | `repo_url` may be a filesystem path or an `https://` clone URL; SSH URLs are not supported |
| GitHub OAuth, repository and branch listing | Implemented, not exercised | Needs `GITHUB_CLIENT_ID` and `GITHUB_CLIENT_SECRET`; without them the UI reports "not configured" |
| GitHub webhooks with HMAC and replay protection | Implemented, not exercised end to end | Signature and delivery-id handling are covered by unit tests; no live delivery was tested |
| Build detection (Dockerfile, Go, Node, Python) | Implemented and verified | Ambiguous detection fails with an explicit error instead of guessing |
| BuildKit builds with streamed, persisted logs | Implemented and verified | Build output is stored per deployment and streamed to the dashboard over SSE |
| Multi-service applications | Implemented and verified | Services, dependency graph, per-service detail, logs, health and metrics; Compose import of a documented subset (see note below) |
| Container lifecycle, limits, health checks | Implemented and verified | 1 CPU / 512 MiB / 256 PIDs by default, `restart=no`; crashes are reported, not restarted |
| Zero-downtime traffic switch | Implemented and verified | New container healthy, then atomic promotion; old container retired after commit |
| Rollback | Implemented and verified | A new deployment reuses an earlier image digest; no rebuild |
| Managed persistent volumes | Implemented and verified | Ownership labels, attach/detach, mounts versioned with service configuration, no automatic replacement of a missing volume |
| Environment secrets and key rotation | Implemented and verified | AES-256-GCM with versioned ciphertext; `dockyard-keys` supports add, rewrite, verify and retire |
| Deployment intelligence, diagnosis and recovery | Implemented and verified | Repository inspection, preflight, structured diagnosis with evidence, safe remediation and recovery status |
| Policy-driven reconciliation and approved repairs | Implemented and verified | Detects and classifies drift; repairs only what policy allows; missing project network has a verified executor |
| Resource governance and build cache inventory | Implemented and verified | Fair bounded build queue, disk admission gate, measured build-cache reclaim |
| Backup and restore | Implemented and verified | Database dump/restore with checksum and row counts; managed volume backup/restore with traversal and symlink guards |
| Production container installation | Implemented and verified | `deploy/compose.production.yml` with API, worker, proxy and PostgreSQL; TLS terminator required in front |
| Supply chain checks | Implemented and verified locally | `govulncheck`, Trivy image and frontend scans, CycloneDX SBOM, Cosign release signing and verification; see [docs/RELEASE_PROCESS.md](docs/RELEASE_PROCESS.md) |
| Multi-tenancy (organizations, members) | Partial | Schema and org scoping exist; invitations and role management UI are absent; the documented model is single-operator |
| TLS termination, custom domains | Not implemented | Run behind a TLS terminator; set `DOCKYARD_COOKIE_SECURE=true` |
| Autoscaling, multi-node scheduling, HA control plane | Not implemented | Single host, one worker pool |
| Billing, email delivery, SSO/SAML, 2FA | Not implemented | No endpoints or UI pretend otherwise |

Compose import accepts a conservative YAML subset only. It rejects, with a
reason per service: privileged mode, host networking, host PID/IPC,
capabilities, devices, unconfined security options, host bind mounts and Docker
socket mounts. A rejected file imports nothing. Unsupported keys produce a
warning, and variables are imported by name only. See
[docs/MULTI_SERVICE.md](docs/MULTI_SERVICE.md) for the rules.

The evidence-based feature and gap list is in
[IMPLEMENTATION_STATUS.md](IMPLEMENTATION_STATUS.md).

## Architecture

```mermaid
flowchart LR
  subgraph Browser
    UI[Dashboard React/TypeScript]
  end
  UI -- REST + SSE --> API[dockyard-api]
  GH[GitHub] -. optional webhook .-> API
  API -- read/write --> DB[(PostgreSQL 16)]
  W[dockyard-worker] -- claim jobs / leases --> DB
  W -- docker build --> BK[Docker Engine + BuildKit]
  W -- create/start/stop/inspect/stats/logs --> DK[Docker Engine]
  P[dockyard-proxy] -- routes refresh every 1s --> DB
  P -- reverse proxy --> C[Application container]
  U[User] --> P
  W -- health probe --> C
```

Three processes, one repository, no message broker and no Redis. PostgreSQL is
also the job queue (`SELECT ... FOR UPDATE SKIP LOCKED` with expiring leases).

- `dockyard-api` serves auth, projects, deployment records, the dashboard, and
  queries for logs and metrics. It never builds images or runs application code.
- `dockyard-worker` owns builds, container lifecycle, health probes, metrics
  sampling, reconciliation, backup-adjacent maintenance and recovery.
- `dockyard-proxy` routes `<project>.<DOCKYARD_PUBLIC_HOST>` to the healthy
  container and records request metrics. It does not terminate TLS.

### Stack

| Layer | Technology |
|---|---|
| Control plane, worker, proxy | Go 1.27.5 |
| Dashboard | React 19, TypeScript 5.7, TanStack Query 5; bundled with Bun |
| Database | PostgreSQL 16 (`postgres:16-alpine`) |
| Builds and runtime | Docker Engine with BuildKit |
| Go dependencies | `github.com/jackc/pgx/v5` v5.13.0, `golang.org/x/crypto` v0.61.0 |
| Supply chain tooling | `govulncheck`, Trivy, CycloneDX SBOM, Cosign |

See [ARCHITECTURE.md](ARCHITECTURE.md) for the state machine, promotion
transaction, reliability model, data model and design deviations.

## Requirements

For local development:

- Linux with Docker Engine (BuildKit enabled) and the Docker Compose v2 plugin.
- `git` and `curl`.
- Go 1.27.5, matching `go.mod`. The bootstrap script installs Go into
  `.toolchain/` without sudo when no suitable Go is present.
- Bun 1.1+ (tested with 1.4.2) only if you rebuild the dashboard.

For the container installation in `deploy/`, the host needs only Docker Engine
and Compose v2; Go and Bun are not required on the host.

## Installation

### Local development

```bash
git clone https://github.com/amandeep25100-a11y/DockYard.git dockyard
cd dockyard

./scripts/bootstrap.sh

# API :8090, edge proxy :8080, worker (run in a separate terminal)
./scripts/dev.sh
```

`bootstrap.sh` checks the Go version that `go.mod` requires (1.27.5). It uses an
acceptable system Go or `.toolchain/go`; if neither exists it downloads the
required Go version into `.toolchain/` without sudo. It also starts PostgreSQL on
`127.0.0.1:55432`, generates `secrets/encryption.key`, creates the example
repositories, and builds `bin/dockyard-api`, `bin/dockyard-worker` and
`bin/dockyard-proxy`.

Open <http://127.0.0.1:8090> and create the first account; it becomes the
operator. Then create a project with:

- repository `/absolute/path/to/dockyard/examples/go-api`
- branch `master`
- port `8080`
- health path `/healthz`

Press **Deploy**. The application is served at
<http://go-api.localhost:8080>. `*.localhost` resolves to loopback in modern
browsers; this is a local development strategy, not a claim about public DNS.

To rebuild the dashboard after changing `web/`:

```bash
./scripts/build-web.sh     # bun install, tsc --noEmit, bundle into internal/api/static

# works with a downloaded .toolchain Go or a reused system Go
export PATH="$PWD/.toolchain/go/bin:$PATH"
go build -o bin/dockyard-api ./cmd/dockyard-api
```

Set `GO_VERSION` to choose the Go release that the script downloads when no
suitable Go is already installed. The script rejects a version older than
`go.mod` requires:

```bash
GO_VERSION=go1.28.0 ./scripts/bootstrap.sh
```

### Production container installation

The production Compose stack is in `deploy/`. It runs the API, worker, edge proxy
and PostgreSQL as containers. Dockyard does not terminate TLS; put a TLS
terminator on the host in front of the API and proxy, set
`DOCKYARD_COOKIE_SECURE=true`, and use a real domain in `.env`.

```bash
git clone https://github.com/amandeep25100-a11y/DockYard.git dockyard
cd dockyard/deploy

cp .env.production.example .env
$EDITOR .env                 # replace every CHANGE_ME value and the domain
./generate-secrets.sh        # writes secrets/encryption.key, mode 0600

docker compose -f compose.production.yml up -d --build
```

Read [docs/PRODUCTION_INSTALLATION.md](docs/PRODUCTION_INSTALLATION.md) before
exposing an instance. It covers first-run registration, health probes, TLS and
host headers, the Docker socket security boundary, operations and backup.

## Configuration

All three processes read the same environment (`.env` for development, `deploy/.env`
for production). Defaults are local-first.

| Variable | Default | Purpose |
|---|---|---|
| `DOCKYARD_API_ADDR` | `127.0.0.1:8090` | Control-plane bind address |
| `DOCKYARD_API_BASE_URL` | `http://127.0.0.1:8090` | Externally reachable API origin |
| `DOCKYARD_PROXY_ADDR` | `127.0.0.1:8080` | Edge proxy bind address |
| `DOCKYARD_PUBLIC_HOST` | `localhost` | Base domain for `<project>.<host>` URLs |
| `DOCKYARD_PROXY_PORT` | `8080` | Port used when generating application URLs |
| `DATABASE_URL` | `postgres://dockyard:dockyard@127.0.0.1:55432/dockyard?sslmode=disable` | PostgreSQL DSN |
| `DOCKYARD_ENCRYPTION_KEY_FILE` | `./secrets/encryption.key` | 32-byte key for AES-256-GCM secrets; never commit it |
| `DOCKYARD_COOKIE_SECURE` | `false` | Set `true` when the API is served over TLS |
| `DOCKER_HOST` | `unix:///var/run/docker.sock` | Docker Engine socket |
| `DOCKYARD_WORKER_CONCURRENCY` | `2` | Concurrent build slots |
| `DOCKYARD_CONTAINER_MEMORY_MB` | `512` | Default per-container memory limit |
| `DOCKYARD_CONTAINER_CPUS` | `1` | Default per-container CPU limit |
| `DOCKYARD_CONTAINER_PIDS` | `256` | Default PID limit |
| `DOCKYARD_RATE_LIMIT` | `240` | Requests/minute per source IP for `/api/*` |
| `GITHUB_CLIENT_ID`, `GITHUB_CLIENT_SECRET`, `GITHUB_WEBHOOK_SECRET` | empty | Optional GitHub integration |

See [.env.example](.env.example) and
[deploy/.env.production.example](deploy/.env.production.example) for the complete
lists, including build timeouts, health-check intervals, lease duration,
retention and resource-governance limits.

## Demonstration and walkthrough

`scripts/demo.sh` runs six scenarios against a live local instance and asserts on
real observations: a successful deploy, an upgrade, a compiler failure that
leaves the previous deployment serving, a killed container that is detected, a
rollback that changes the served version, three concurrent deployments that end
with exactly one `RUNNING` deployment, and CPU measured under a controlled
workload. The captured output of the last recorded run is in
[docs/demo-output.txt](docs/demo-output.txt); interpretation is in
[docs/DEMO.md](docs/DEMO.md).

```bash
./scripts/dev.sh            # in one terminal, after bootstrap
./scripts/demo.sh           # in another terminal
```

`demo.sh` **modifies `examples/go-api`** (it creates a 2.0.0 commit and a
`broken-build` branch) because the scenarios must use real commits.

For a short, screen-by-screen walkthrough (2–4 minutes) with setup,
narration, expected results and a verification checklist, see
[docs/DEMO_WALKTHROUGH.md](docs/DEMO_WALKTHROUGH.md). No demo video is included
in this repository.

## Documentation

- [ARCHITECTURE.md](ARCHITECTURE.md) — components, state machine, concurrency,
  failure recovery, database diagram and design decisions.
- [IMPLEMENTATION_STATUS.md](IMPLEMENTATION_STATUS.md) — feature-by-feature
  status, evidence and gaps.
- [docs/API.md](docs/API.md) — REST endpoints, errors, pagination and SSE.
- [docs/PRODUCTION_INSTALLATION.md](docs/PRODUCTION_INSTALLATION.md) — container
  install, TLS, health probes and operations.
- [docs/DEPLOYMENT_INTELLIGENCE.md](docs/DEPLOYMENT_INTELLIGENCE.md) and
  [docs/DIR_V2.md](docs/DIR_V2.md) — repository inspection, preflight, failure
  diagnosis, remediation and recovery.
- [docs/MULTI_SERVICE.md](docs/MULTI_SERVICE.md) and
  [docs/MULTI_SERVICE_EVIDENCE.md](docs/MULTI_SERVICE_EVIDENCE.md) —
  multi-service orchestration and its evidence.
- [docs/PERSISTENT_STORAGE.md](docs/PERSISTENT_STORAGE.md) — managed volumes and
  mount rules.
- [docs/RECOVERY_AND_RECONCILIATION.md](docs/RECOVERY_AND_RECONCILIATION.md),
  [docs/REPAIR_PROPOSALS.md](docs/REPAIR_PROPOSALS.md) and
  [docs/RESOURCE_MANAGEMENT.md](docs/RESOURCE_MANAGEMENT.md) — reconciliation,
  approved repairs and resource governance.
- [docs/BACKUP_AND_RESTORE.md](docs/BACKUP_AND_RESTORE.md) and
  [docs/SECRETS_MANAGEMENT.md](docs/SECRETS_MANAGEMENT.md) — backup, restore and
  master-key rotation.
- [docs/BENCHMARKS.md](docs/BENCHMARKS.md) — measured latency and durations with
  hardware and methodology.
- [docs/DATABASE.md](docs/DATABASE.md) — schema and access patterns.
- [docs/DEPENDENCIES.md](docs/DEPENDENCIES.md) — dependency inventory and data
  flows.
- [docs/DEMO_WALKTHROUGH.md](docs/DEMO_WALKTHROUGH.md) — short demo script and
  checklist.
- [docs/CONTRIBUTOR_ISSUES.md](docs/CONTRIBUTOR_ISSUES.md) — scoped good-first
  issues.
- [docs/SECURITY_ASSESSMENT.md](docs/SECURITY_ASSESSMENT.md),
  [docs/THREAT_MODEL.md](docs/THREAT_MODEL.md) and
  [SECURITY.md](SECURITY.md) — security evidence, residual risk and reporting.
- [docs/RELEASE_PROCESS.md](docs/RELEASE_PROCESS.md),
  [docs/RELEASE_SIGNING.md](docs/RELEASE_SIGNING.md) and
  [docs/UPGRADING.md](docs/UPGRADING.md) — release checks, signing and upgrades.
- [CHANGELOG.md](CHANGELOG.md) — what changed and the evidence for each change.
- [COMPLIANCE.md](COMPLIANCE.md), [docs/PRIVACY.md](docs/PRIVACY.md),
  [docs/COOKIES.md](docs/COOKIES.md) and [docs/TERMS.md](docs/TERMS.md) —
  compliance, privacy, cookie and terms review.

## Roadmap

The roadmap is in [ROADMAP.md](ROADMAP.md). It separates completed,
evidence-backed work from planned and under-consideration items. There are no
promised delivery dates. All work stays Docker-centric.

Near-term planned items include TLS and custom domains, worker heartbeat and
visible liveness, scheduled backup examples and retention, SSH deploy keys and
GitHub App tokens, and a troubleshooting guide for diagnosis codes. Larger
items such as PostgreSQL row-level security, quotas, Prometheus/OpenTelemetry
and multi-node scheduling with a microVM isolation option are listed as planned
or under consideration with their dependencies.

## Contributing

Contributions are welcome. Read [CONTRIBUTING.md](CONTRIBUTING.md) first. It
covers the development setup, the checks CI runs, documentation and changelog
requirements, and the project's correctness and safety rules.

- Good-first issues are listed in
  [docs/CONTRIBUTOR_ISSUES.md](docs/CONTRIBUTOR_ISSUES.md). Existing open issues
  in the tracker cover deployment examples, REST API examples, component and
  interaction test coverage, and empty/error states.
- Bug fixes and features should keep changes small and focused, preserve the
  single-`RUNNING`-deployment invariant, and add or update tests and docs.
- Do not open a public issue for a security vulnerability. Follow
  [SECURITY.md](SECURITY.md).

Run the same basic checks as CI before opening a pull request:

```bash
export PATH="$PWD/.toolchain/go/bin:$PATH"
gofmt -l cmd internal tests benchmarks
go vet ./...
go test ./internal/... -count=1

set -a; . ./.env; set +a
DOCKYARD_TEST_DATABASE_URL="$DATABASE_URL" go test ./tests/integration/... -count=1

(cd web && bun x tsc --noEmit -p .)
```

## Security

Dockyard is scoped to a **trusted single-operator environment**. Containers share
the host kernel; Docker alone is not a hostile multi-tenant boundary, and this
project does not claim otherwise. There is no TLS listener, so deploy behind a
TLS terminator or on a private network and set `DOCKYARD_COOKIE_SECURE=true`.

The worker mounts the Docker socket, which is root-equivalent on the host. Do not
expose the API to untrusted operators, and only build repositories you trust: a
build executes repository code inside BuildKit with network access.

The evidence-based security assessment (20 checklist items with PASS/FAIL/NOT
TESTED/NOT APPLICABLE statuses), threat model, residual risks and known gaps are
in [docs/SECURITY_ASSESSMENT.md](docs/SECURITY_ASSESSMENT.md) and
[docs/THREAT_MODEL.md](docs/THREAT_MODEL.md). Items marked NOT TESTED or FAIL are
known limitations, not claims of security. To report a vulnerability, read
[SECURITY.md](SECURITY.md).

## Known limitations

- Single host; no scheduler across nodes, no autoscaling, no rolling deploy of the
  platform itself, no HA control plane.
- Builds check out a repository at a commit; the build itself is trusted code
  execution inside BuildKit, not a security sandbox for untrusted contributors.
- A worker that is idle is invisible in the settings page: liveness is derived from
  build-job leases, not a separate heartbeat row.
- SSH repository URLs are not supported; use a local path or an HTTPS URL.
- GitHub OAuth and live webhook delivery are implemented but not exercised end to
  end without GitHub credentials. They are marked NOT TESTED.
- TLS termination, custom domains, email delivery, password reset by email,
  billing, SSO/SAML and 2FA are not implemented.
- Tenant isolation is application-enforced; PostgreSQL row-level security is not
  used (see [docs/THREAT_MODEL.md](docs/THREAT_MODEL.md)).
- The rate limiter is in-memory and per process; counters reset on restart.
- An edge route cache refresh can return `502` instead of `503` for up to one
  second after a deployment becomes unhealthy; this is documented in
  [ARCHITECTURE.md](ARCHITECTURE.md).
- Container CPU metrics are 10-second interval averages, not instantaneous peaks.
- Backups have no built-in scheduler or retention; use cron or systemd timers and
  keep the encryption master key in a separate location.

## License

Dockyard is released under the [MIT License](LICENSE).

Copyright (c) 2026 Dockyard contributors.

## Acknowledgements

Dockyard builds on open-source software and standards: Go,
[pgx](https://github.com/jackc/pgx), Go `x/crypto`, React, TanStack Query,
TypeScript, Bun, PostgreSQL, Docker Engine and BuildKit, Trivy, CycloneDX and
Sigstore Cosign. The release checks also use `govulncheck` from the Go project.
No external analytics, fonts, icons, charting libraries or UI kits are bundled.
