# Dockyard

**Ship applications. Own your infrastructure.**

Dockyard is a self-hosted deployment platform. It takes a Git repository, builds a
Docker image with BuildKit, starts a container with real resource limits, puts it
behind a health-aware edge proxy, and records what actually happened: build logs,
state transitions, request metrics, CPU and memory samples, and health checks.

It is a control plane and an execution plane, not a dashboard wrapped around the
Docker CLI. The API never executes application code; a separate worker owns builds
and containers; PostgreSQL is the durable source of intent.

```
git push ──► webhook ──► deployment row ──► build worker ──► BuildKit image
                                                              │
        browser ──► edge proxy ──► container ◄── deploy worker ┘
                        │
                        └── request metrics, health checks, runtime logs
```

## What is implemented

| Capability | Status | Notes |
|---|---|---|
| Email/password auth, sessions, CSRF | Implemented | Argon2id, opaque tokens, per-session CSRF token |
| Projects from local Git repositories | Implemented | `repo_url` may be a filesystem path or an `https://` clone URL |
| GitHub OAuth, repository/branch listing | Implemented, **not exercised** | Requires `GITHUB_CLIENT_ID`/`SECRET`; without them the UI reports "not configured" |
| GitHub webhooks with HMAC + replay protection | Implemented, **not exercised end-to-end** | Signature and delivery-id handling covered by unit tests |
| Build detection (Dockerfile, Go, Node, Python) | Implemented | Ambiguous detection fails with an explicit error instead of guessing |
| BuildKit builds with streamed logs | Implemented | `docker build` with BuildKit; log lines persisted per deployment |
| Container lifecycle, limits, health checks | Implemented | 1 CPU / 512 MiB / 256 PIDs by default, `restart=no` |
| Zero-downtime traffic switch | Implemented | New container healthy → atomic promotion → old container retired |
| Rollback | Implemented | New deployment reuses an earlier image digest; no rebuild |
| Edge routing on `*.localhost` | Implemented | Health-aware; no public DNS or TLS is claimed |
| Build/runtime logs, SSE streaming, download | Implemented | Real stdout/stderr and build output |
| Metrics: CPU, memory, network, PIDs, request latency | Implemented | Sampled from the Docker Engine and the proxy |
| Reconciliation and drift reporting | Implemented | Repairs routes; retires containers of finished deployments |
| Schema migrations | Implemented | Forward-only SQL embedded in the binary, applied at boot |
| Multi-tenancy (organizations, members) | Partial | Schema and scoping exist; single-operator use is the documented model |
| TLS termination | **Not implemented** | Run behind a TLS terminator; documented in `docs/SECURITY_ASSESSMENT.md` |
| Autoscaling, multi-node scheduling | **Not implemented** | Single host, one worker pool |
| Billing, email, SSO/SAML, 2FA | **Not implemented** | No endpoints pretend otherwise |

The full, evidence-based status is in [IMPLEMENTATION_STATUS.md](IMPLEMENTATION_STATUS.md).

## Quick start

Requirements: Linux with Docker Engine, `git`, `curl`, and either Go 1.24+ or the
ability to download it (the bootstrap script installs Go into `.toolchain/` without
sudo). Bun 1.1+ is only needed if you rebuild the dashboard.

```bash
git clone <this repository> dockyard && cd dockyard
./scripts/bootstrap.sh      # Go toolchain, encryption key, PostgreSQL, example repos, binaries
./scripts/dev.sh            # API :8090, edge :8080, worker
```

Open <http://127.0.0.1:8090>, create the first account (it becomes the operator),
then create a project with repository `/absolute/path/to/dockyard/examples/go-api`,
branch `master`, port `8080`, health path `/healthz`, and press **Deploy**.

The application is served at <http://go-api.localhost:8080>. `*.localhost` resolves
to loopback in modern browsers; this is a local development strategy, not a claim
about public DNS.

Rebuild the dashboard after changing `web/`:

```bash
./scripts/build-web.sh     # bun install + tsc --noEmit + bundle into internal/api/static
go build -o bin/dockyard-api ./cmd/dockyard-api
```

## Demonstration

`scripts/demo.sh` runs the six documented scenarios against a live instance and
asserts on real observations: a successful deploy, an upgrade, a compiler failure
that leaves the previous deployment serving, a killed container that is detected,
a rollback that changes the served version, three concurrent deployments that end
with exactly one `RUNNING` deployment, and CPU measured under a controlled
workload. The captured output of the last run is in
[docs/demo-output.txt](docs/demo-output.txt); the interpretation is in
[docs/DEMO.md](docs/DEMO.md).

```bash
./scripts/demo.sh
```

## Configuration

All three processes read the same environment (`.env`). Defaults are local-first.

| Variable | Default | Purpose |
|---|---|---|
| `DOCKYARD_API_ADDR` | `127.0.0.1:8090` | Control-plane bind address |
| `DOCKYARD_PROXY_ADDR` | `127.0.0.1:8080` | Edge proxy bind address |
| `DOCKYARD_PUBLIC_HOST` | `localhost` | Base domain for `<project>.<host>` URLs |
| `DOCKYARD_PROXY_PORT` | `8080` | Port used when generating application URLs |
| `DATABASE_URL` | local `dockyard` database on port 55432 | PostgreSQL DSN |
| `DOCKYARD_ENCRYPTION_KEY_FILE` | `./secrets/encryption.key` | 32-byte key for AES-256-GCM env secrets |
| `DOCKYARD_COOKIE_SECURE` | `false` | Set `true` when the API is served over TLS |
| `DOCKER_HOST` | `unix:///var/run/docker.sock` | Docker Engine socket |
| `DOCKYARD_WORKER_CONCURRENCY` | `2` | Concurrent build slots |
| `DOCKYARD_CONTAINER_MEMORY_MB` | `512` | Default per-container memory limit |
| `DOCKYARD_CONTAINER_CPUS` | `1` | Default per-container CPU limit |
| `DOCKYARD_CONTAINER_PIDS` | `256` | Default PID limit |
| `DOCKYARD_RATE_LIMIT` | `240` | Requests/minute per source IP for `/api/*` |
| `GITHUB_CLIENT_ID`, `GITHUB_CLIENT_SECRET`, `GITHUB_WEBHOOK_SECRET` | empty | Optional GitHub integration |

See [.env.example](.env.example) for the complete list, including build timeouts,
health-check intervals, lease duration and retention.

## API

The REST API is documented in [docs/API.md](docs/API.md). Every authenticated
request needs the session cookie; mutating requests also need the
`X-CSRF-Token` header returned by login/registration and by `GET /api/auth/me`.

```bash
curl -s -c jar -X POST http://127.0.0.1:8090/api/auth/login \
  -H 'Content-Type: application/json' \
  -d '{"email":"you@example.com","password":"…"}'
curl -s -b jar http://127.0.0.1:8090/api/projects
```

## Security

Dockyard is scoped to a **trusted single-operator environment**. Containers share
the host kernel; Docker alone is not a hostile multi-tenant boundary, and this
project does not claim otherwise. There is no TLS listener, so deploy it behind a
TLS terminator or on a private network; set `DOCKYARD_COOKIE_SECURE=true` in that
case.

The security assessment (20 checklist items with evidence and PASS/FAIL/NOT
TESTED/NOT APPLICABLE), threat model and known gaps are in
[docs/SECURITY_ASSESSMENT.md](docs/SECURITY_ASSESSMENT.md) and
[docs/THREAT_MODEL.md](docs/THREAT_MODEL.md). To report a vulnerability, read
[SECURITY.md](SECURITY.md).

## Development

```bash
export PATH="$PWD/.toolchain/go/bin:$PATH"
go build ./... && go vet ./... && go test ./internal/...
DOCKYARD_TEST_DATABASE_URL="$DATABASE_URL" go test ./tests/integration/...
```

- [ARCHITECTURE.md](ARCHITECTURE.md) — components, state machine, concurrency and
  failure recovery, database ER diagram, key decisions and deviations.
- [docs/API.md](docs/API.md) — endpoints, errors, pagination, SSE.
- [docs/DEPLOYMENT_INTELLIGENCE.md](docs/DEPLOYMENT_INTELLIGENCE.md) — repository
  inspection, preflight, failure diagnosis, safe remediation and recovery, with
  the measurements from real deployments.
- [docs/DATABASE.md](docs/DATABASE.md) — schema and access patterns.
- [docs/BENCHMARKS.md](docs/BENCHMARKS.md) — measured latency and durations, with
  hardware and methodology.
- [CONTRIBUTING.md](CONTRIBUTING.md) — development workflow and review rules.
- [IMPLEMENTATION_STATUS.md](IMPLEMENTATION_STATUS.md) — feature-by-feature status.
- [CHANGELOG.md](CHANGELOG.md) — what changed and when.
- [COMPLIANCE.md](COMPLIANCE.md), [docs/PRIVACY.md](docs/PRIVACY.md),
  [docs/COOKIES.md](docs/COOKIES.md) — privacy, legal and accessibility review.

## Known limitations

- Single host; no scheduler across nodes, no autoscaling, no rolling deploy of the
  platform itself.
- Builds check out a repository at a commit; the build itself is trusted code
  execution inside BuildKit, not a security sandbox for untrusted contributors.
- A worker that is idle is invisible in the settings page: liveness is derived from
  build-job leases, not a separate heartbeat row.
- SSH repository URLs are not supported (Dockyard does not manage deploy keys);
  use a local path or HTTPS.
- GitHub OAuth and live webhook delivery are implemented but not exercised here
  because no GitHub credentials were configured. They are marked NOT TESTED.
- No TLS, no email delivery, no password reset by email, no billing, no SSO.

## License

MIT. See [LICENSE](LICENSE).
