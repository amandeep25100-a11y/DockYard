# Dockyard architecture

Dockyard separates **intent** (PostgreSQL), **control** (HTTP API) and
**execution** (worker + Docker Engine). The API can be restarted freely; the
worker can be killed mid-build; neither is allowed to leave the database claiming
something that the runtime does not confirm.

## 1. Components

| Component | Binary | Owns | Must never do |
|---|---|---|---|
| Control plane | `dockyard-api` | Auth, projects, deployment records, log queries, metrics queries, dashboard, audit/security events | Build images, start containers, execute user code |
| Execution plane | `dockyard-worker` | Build jobs, image builds, container lifecycle, health probes, metrics sampling, log capture, reconciliation, maintenance | Serve the public API |
| Edge proxy | `dockyard-proxy` | Host-header routing, request metrics, health-aware target selection | Terminate TLS (not implemented), cache responses |
| Database | PostgreSQL 16 | Durable state, leases, idempotency keys, event history, metrics | Store plaintext secrets |
| Build engine | Docker Engine + BuildKit | Image construction | Be trusted with platform credentials |

Three processes, one repository, no service mesh and no message broker. PostgreSQL
is the queue: `SELECT … FOR UPDATE SKIP LOCKED` with expiring leases. Redis was
evaluated and omitted because every coordination primitive needed (claim, lease,
heartbeat renewal, idempotency) is expressible in one transactional store; adding
Redis would add a second consistency domain for no measured benefit. This is a
documented deviation from the stack in the brief.

```mermaid
flowchart LR
  subgraph Browser
    UI[Dashboard React/TS]
  end
  UI -- REST + SSE --> API[dockyard-api]
  GH[GitHub] -. webhook .-> API
  API -- read/write --> DB[(PostgreSQL)]
  API -- read logs/metrics --> DB
  W[dockyard-worker] -- claim jobs / leases --> DB
  W -- docker build --> BK[Docker Engine + BuildKit]
  W -- create/start/stop/inspect/stats/logs --> DK[Docker Engine]
  P[dockyard-proxy] -- routes refresh 1s --> DB
  P -- reverse proxy --> C[Application container]
  U[User] --> P
  W -- health probe --> C
```

### Why these boundaries

- **API vs worker.** A build can take minutes and a container operation can hang.
  Keeping them out of the HTTP process means a slow Docker daemon cannot exhaust
  API request handlers, and the API's blast radius does not include running
  application code.
- **Worker vs database queue.** Leases make worker death recoverable without an
  external orchestrator: another worker claims the job after expiry, and the
  maintenance loop fails the interrupted deployment and queues a bounded
  replacement.
- **Proxy vs API.** Application traffic must not pass through the control plane.
  The proxy reads a small route table and keeps serving even if the API is down.
- **No gRPC.** There is exactly one internal consumer of job state (the worker),
  and it already speaks SQL. A gRPC control channel would duplicate the queue and
  add a protocol without adding isolation. This is documented as a deviation.

## 2. Deployment lifecycle

```mermaid
sequenceDiagram
  autonumber
  participant Dev as Developer
  participant API as Control plane
  participant DB as PostgreSQL
  participant W as Worker
  participant D as Docker/BuildKit
  participant P as Edge proxy

  Dev->>API: POST /projects/{id}/deployments (ref, idempotency key)
  API->>DB: INSERT deployment (QUEUED) + build_job + event (transaction)
  API-->>Dev: 202 deployment
  W->>DB: claim build job (SKIP LOCKED, lease)
  W->>DB: QUEUED → CLONING → BUILDING
  W->>D: clone at commit, detect stack, docker build (BuildKit)
  D-->>W: log stream + image id
  W->>DB: append build_logs, store digest, BUILDING → IMAGE_READY
  W->>D: create container (limits, env, labels), start
  W->>DB: IMAGE_READY → STARTING → HEALTH_CHECKING
  W->>D: HTTP probe until healthy or timeout
  W->>DB: HEALTH_CHECKING → DEPLOYING
  W->>DB: atomic promotion: supersede old RUNNING, new RUNNING, route switch
  W->>D: stop/remove previous container (after commit)
  P->>DB: refresh route table (≤1s)
  Dev->>P: GET / (Host: app.localhost)
  P->>D: proxy to healthy container port
```

### State machine

```mermaid
stateDiagram-v2
  [*] --> QUEUED
  QUEUED --> CLONING
  QUEUED --> IMAGE_READY: rollback reuses image
  QUEUED --> CANCELLED
  CLONING --> INSPECTING
  CLONING --> BUILDING: root Dockerfile, legacy path
  CLONING --> FAILED
  INSPECTING --> PREFLIGHT
  INSPECTING --> FAILED
  PREFLIGHT --> BUILDING
  PREFLIGHT --> FAILED
  PREFLIGHT --> DIAGNOSING: repair proposed
  BUILDING --> VERIFYING_IMAGE
  BUILDING --> DIAGNOSING
  BUILDING --> FAILED
  VERIFYING_IMAGE --> IMAGE_READY
  VERIFYING_IMAGE --> FAILED
  DIAGNOSING --> REMEDIATION_PLANNED
  DIAGNOSING --> FAILED
  REMEDIATION_PLANNED --> REMEDIATING
  REMEDIATION_PLANNED --> FAILED: approval required
  REMEDIATING --> BUILDING: rebuild with repaired config
  REMEDIATING --> STARTING
  REMEDIATING --> FAILED
  IMAGE_READY --> STARTING
  IMAGE_READY --> STARTING
  IMAGE_READY --> FAILED
  STARTING --> HEALTH_CHECKING
  STARTING --> FAILED
  HEALTH_CHECKING --> DEPLOYING
  HEALTH_CHECKING --> DIAGNOSING: candidate failed verification
  HEALTH_CHECKING --> FAILED
  DEPLOYING --> RUNNING
  DEPLOYING --> FAILED
  DEPLOYING --> SUPERSEDED: newer deployment won promotion
  RUNNING --> SUPERSEDED
  RUNNING --> STOPPED
  RUNNING --> FAILED: container exited
  RUNNING --> ROLLING_BACK
  ROLLING_BACK --> RUNNING
  ROLLING_BACK --> FAILED
  FAILED --> [*]
  CANCELLED --> [*]
  SUPERSEDED --> [*]
  STOPPED --> [*]
```

`INSPECTING`, `PREFLIGHT`, `VERIFYING_IMAGE`, `DIAGNOSING`, `REMEDIATION_PLANNED`
and `REMEDIATING` belong to [Deployment Intelligence & Recovery](docs/DEPLOYMENT_INTELLIGENCE.md):
the repository is inspected before a build, failures are classified before they
are reported, and a permitted repair re-enters the lifecycle instead of rewriting
the failed record. `FAILED` stays terminal; an approved repair queues a new
deployment.

`SUPERSEDED` and `STOPPED` extend the brief's list. Without `SUPERSEDED`, "which
deployment serves traffic?" would be ambiguous after a successful replacement;
without `STOPPED`, a deliberate operator stop would be indistinguishable from a
crash. Every transition is table-driven in `internal/state`, written with
`UPDATE … WHERE state = <expected>` and recorded in `deployment_events`.

### Promotion (the only traffic switch)

`Store.PromoteDeployment` runs one transaction:

1. `SELECT … FOR UPDATE` on the project row (serializes promotion per project).
2. Refuse if a higher-numbered deployment is already `RUNNING`; mark this one
   `SUPERSEDED` and commit that fact.
3. Supersede every other `RUNNING` deployment of the project, with events.
4. Move this deployment `DEPLOYING → RUNNING` (conditional update).
5. Repoint the route (`INSERT … ON CONFLICT (hostname) DO UPDATE`).

A partial unique index, `deployments_one_running_per_project`, makes a second
`RUNNING` row impossible even if two workers race. Old containers are stopped only
*after* the transaction commits, so a crash between promotion and cleanup leaves a
reported orphan rather than an outage.

## 3. Reliability model

| Failure | Detection | Recovery |
|---|---|---|
| Worker dies mid-build | Build lease expires (`DOCKYARD_LEASE_DURATION`, renewed by heartbeat) | Maintenance fails the deployment, retires its container, queues one replacement keyed `recover:<deployment>` |
| Worker dies mid-deploy | Deployment stuck in a post-build state >5 min | `reapStalled` fails it with a reason and retires the container |
| Runtime job abandoned | `runtime_jobs` claim expires | `ReclaimRuntimeJobs` requeues it |
| Container crashes | 10s stats inspection sees `Running=false` | Deployment `RUNNING → FAILED` with exit code (and OOM flag), route reports 503, event + drift row |
| Container disappears | Inspect returns 404 or reconcile cannot see it | Marked removed; deployment failed if it was `RUNNING` |
| Duplicate deployment request | Unique `idempotency_key` per project | Second request returns the existing deployment |
| Duplicate webhook delivery | `webhook_deliveries.delivery_id` unique | Replay is acknowledged and ignored |
| Route points at a dead deployment | Reconcile every 20s | Route repaired to current live deployment; drift recorded |
| Two concurrent promotions | Project row lock + unique index | One wins; the loser is `SUPERSEDED` and its container retired |

Reconciliation deliberately does **not** delete containers it cannot attribute to
a database row; it records `container_orphan` drift for an operator decision. It
does retire containers whose deployment is already terminal, because their desired
state is unambiguous. `POST /api/system/cleanup` is the explicit cleanup action.

## 4. Data model

```mermaid
erDiagram
  users ||--o{ sessions : has
  users ||--o{ organization_members : joins
  organizations ||--o{ organization_members : contains
  organizations ||--o{ projects : owns
  organizations ||--o{ repository_connections : connects
  projects ||--o{ deployments : deploys
  projects ||--o{ routes : routed_by
  projects ||--o{ env_vars : configures
  deployments ||--o{ deployment_events : records
  deployments ||--o{ build_logs : emits
  deployments ||--o{ containers : runs
  deployments ||--o{ deployment_metrics : samples
  deployments ||--o{ health_checks : probes
  deployments ||--o{ runtime_logs : emits
  deployments ||--o{ runtime_jobs : actions
  build_jobs ||--|| deployments : builds
  projects ||--o{ webhook_deliveries : receives
```

Tables: `users`, `sessions`, `organizations`, `organization_members`, `projects`,
`repository_connections`, `deployments`, `deployment_events`, `build_jobs`,
`build_logs`, `containers`, `runtime_jobs`, `routes`, `env_vars`, `domains`,
`deployment_metrics`, `health_checks`, `runtime_logs`, `request_metrics`,
`audit_logs`, `security_events`, `webhook_deliveries`, `drift_reports`.

Design choices and indexes are in [docs/DATABASE.md](docs/DATABASE.md).

## 5. Networking

- Applications are addressed by `<project-slug>.<DOCKYARD_PUBLIC_HOST>` plus
  `DOCKYARD_PROXY_PORT` when it is not 80.
- The proxy reads `routes` joined to the deployment's newest container, caches the
  table for at most one second, and chooses the target only when the deployment is
  `RUNNING`/`DEPLOYING` and the container is running and not unhealthy.
- Unhealthy or failed deployments return `503`, not a proxy error, once the cache
  expires. A request that races the cache can see `502` for up to one second; this
  is documented rather than hidden.
- `X-Forwarded-For`, `X-Forwarded-Host` and `X-Forwarded-Proto` are **overwritten**
  with the observed peer, never appended, so an application cannot be tricked by a
  client-supplied forwarding header.
- TLS is not implemented. Terminate TLS in front of the proxy and set
  `DOCKYARD_COOKIE_SECURE=true` for the API. No public DNS or certificate is
  claimed by this repository.

## 6. Observability

- **Request metrics:** the proxy records one row per request with host, project,
  status, latency and bytes. The dashboard reads aggregates; nothing is seeded.
- **Container metrics:** every 10s the worker inspects each live container and
  stores CPU (measured over the sampling interval from the cumulative Docker
  counter), memory working set and limit, network RX/TX and PID count. Memory and
  CPU are nullable; an absent sample displays as "Unavailable" instead of zero.
- **Health checks:** persisted every 30s, with status code, latency and error.
- **Logs:** build output is appended line-by-line as BuildKit emits it; runtime
  logs are demultiplexed Docker streams. Both are searchable, paginated, bounded,
  downloadable, and streamed to the dashboard with SSE.
- **Platform logs:** each process writes structured JSON (`log/slog`) to stdout.
- **Audit and security events:** authentication events, account deletion, secret
  changes, webhook failures and health degradation are persisted.
- OpenTelemetry and Prometheus exposition are **not implemented**; the data is in
  PostgreSQL and available through the API, but no `/metrics` endpoint is claimed.

## 7. Build detection

Order of precedence:

1. `Dockerfile` at the repository root (or the configured `dockerfile` path).
2. Explicit `build_config.language` from the project.
3. Detection from manifests: `go.mod`, `package.json`, `requirements.txt` /
   `pyproject.toml`, `main.py` / `app.py`.
4. Otherwise fail with `could not detect a build configuration; set
   build_config.language or add a Dockerfile` — no silent guessing.

Generated Dockerfiles are deterministic templates (Go multi-stage, Node with
`npm ci` fallback, Python with pip). Build args include the commit SHA so the
running application can report it. Builds run with a separate build context and a
timeout; BuildKit cache is reused across builds on the host.

## 8. Decisions and deviations

| Decision | Reason |
|---|---|
| Go edge proxy instead of Caddy/Traefik | Caddy was not available in the environment; the product needs health-aware switching and per-request metrics, and a ~400-line Go proxy keeps the routing decision inside the state model. TLS is consequently absent, and that is documented rather than simulated. |
| No Redis | PostgreSQL leases and `SKIP LOCKED` cover queueing, recovery and idempotency; one fewer stateful dependency. |
| SSE instead of WebSockets | Log streaming is one-directional; SSE reconnects with `Last-Event-ID` semantics, works through the same auth and avoids a second protocol. |
| Bun + hand-written CSS tokens instead of Vite + Tailwind | No Node.js was installed; Bun bundles the same React/TypeScript source. The token system is explicit CSS custom properties, which makes light/dark parity auditable. |
| `docker build` CLI instead of direct BuildKit gRPC | Canonical BuildKit progress output is exactly what a build log should contain; a thin Engine API client still performs every runtime operation. |
| Single-operator scope | Docker containers share the host kernel; multi-tenant hostile isolation needs a stronger boundary (microVM or dedicated nodes) that this project does not claim. |

## 9. Repository layout

```
cmd/dockyard-api        control plane entrypoint
cmd/dockyard-worker     execution plane entrypoint
cmd/dockyard-proxy      edge proxy entrypoint
internal/api            HTTP handlers, middleware, SSE, embedded dashboard
internal/worker         build/deploy/observe/reconcile/maintenance/logs
internal/store          PostgreSQL access, transactions, leases
internal/state          deployment state machine
internal/build          stack detection and Dockerfile generation
internal/docker         minimal Docker Engine API client (Unix socket)
internal/auth           Argon2id, tokens, identifier policy
internal/secrets        AES-256-GCM envelope for environment variables
internal/github         OAuth, repository listing, webhook HMAC
internal/proxy          routing, health-aware selection, request metrics
migrations              forward-only SQL, embedded into the API
web                     React + TypeScript dashboard (bundled into internal/api/static)
examples                real local Git repositories used by the demo
scripts                 bootstrap, dev, build-web, demo, stop
tests/integration       PostgreSQL, concurrency and tenant-isolation tests
docs                    API, database, security assessment, threat model, benchmarks
```
