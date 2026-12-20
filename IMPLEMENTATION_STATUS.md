# Implementation status

Last verified: 6 December 2026 for the core stack described in
[docs/BENCHMARKS.md](docs/BENCHMARKS.md) (Go 1.27.4 at that time, Docker 29.9.2,
PostgreSQL 16.16, Linux). Capabilities added after that date carry their own dated
evidence in [CHANGELOG.md](CHANGELOG.md) and the linked documents. The current
`go.mod` requires Go 1.27.5. The README screenshots were captured from the current
tree on 19 December 2026.

Legend: **Implemented** (works and was exercised), **Partial** (exists with a
documented gap), **Not implemented** (no code, no pretend UI), **Not tested**
(code exists but the flow could not be exercised here).

## Core features

| Feature | Status | Evidence | Gap |
|---|---|---|---|
| Email/password auth, sessions, CSRF | Implemented | Login + dashboard session, CSRF rejection probe (403) | No password reset by email, no 2FA |
| First-run operator registration | Implemented | Demo account created | Additional accounts require `DOCKYARD_ALLOW_REGISTRATION=true` |
| Organizations and roles | Partial | Schema, membership, org-scoped queries | Invitations and role management UI absent |
| Projects from local Git repos and HTTPS clone URLs | Implemented | `go-api` project deployed end to end; production lifecycle fixture | SSH URLs unsupported |
| GitHub OAuth + repo/branch listing | Not tested | Code and unit tests for state/identity | No `GITHUB_CLIENT_ID`/`SECRET` available |
| GitHub webhooks (HMAC, replay) | Not tested (end to end) | `TestVerifySignature`, delivery-id uniqueness, handler review | No live GitHub delivery |
| Build detection: Dockerfile, Go, Node, Python | Implemented | Go example built; broken example failed with real compiler error | Ambiguous detection fails rather than guessing |
| BuildKit builds + streamed logs | Implemented | 125+ real build log lines, 27 builds recorded | Builds execute repo code with network access |
| Container lifecycle and limits | Implemented | Container `dockyard-go-api-31`, 1 CPU/512 MiB/256 PIDs | `restart=no`: crashes are reported, not restarted |
| Zero-downtime switch | Implemented | Atomic promotion; old container retired after commit | ≤1 s edge route cache window (502 possible) |
| Health checks | Implemented | 110 probes persisted, 0.65 ms average | HTTP only; no TCP/exec probes |
| Rollback | Implemented | Served version changed 2.0.0 → 1.0.0, `rollback_of` recorded; production Compose lifecycle | Rollback reuses the image; no rebuild |
| Runtime actions (restart/stop) | Implemented | `runtime_jobs` executed by worker | Asynchronous only |
| Environment variables and secrets | Implemented | AES-GCM storage, masked listing, injected at start; versioned envelope and master-key rotation with `dockyard-keys` (`tests/integration/keyrotate_test.go`, `docs/SECRETS_MANAGEMENT.md`) | No per-deployment override |
| Edge routing on `*.localhost` | Implemented | `http://go-api.localhost:8080` served 200 | No TLS, no custom domains, no DNS automation |
| Build/runtime/platform logs | Implemented | Persisted, searchable, downloadable, SSE | No log export to external sink |
| Request metrics | Implemented | 3,341 requests across 48 one-minute buckets, status/latency aggregates | Per-process, in-memory aggregation flushed to DB |
| Container metrics | Implemented | CPU/memory/network/PID samples every 10 s | Interval average, not a peak sample |
| Deployment state machine | Implemented | Table-driven, invalid transitions rejected, events persisted | Two extensions: `SUPERSEDED`, `STOPPED` |
| Job leases and recovery | Implemented | Lease expiry recovery, stalled reaper; Docker outage retry and lease recovery tests in `tests/integration` | Idle worker liveness not shown |
| Idempotency | Implemented | `(project, idempotency_key)` unique; integration test | — |
| Single-RUNNING invariant | Implemented | Partial unique index + promotion test | — |
| Multi-service applications | Implemented | Services tab, dependency graph, service detail, Compose import, real HTTP verification; `docs/MULTI_SERVICE_EVIDENCE.md` | Single-host, per-service resource limits are not individually tunable in every flow |
| Managed persistent volumes | Implemented | Ownership labels, attach/detach, mount versioning, backup/restore scripts; `tests/integration/volume_*_test.go`, `docs/PERSISTENT_STORAGE.md` | No host bind mounts, no automatic replacement of a missing volume |
| Deployment intelligence and recovery | Implemented | Repository inspection, preflight, structured diagnosis, bounded remediation, recovery status; real fixtures and deployments in `docs/DEPLOYMENT_INTELLIGENCE.md` and `docs/DIR_V2.md` | Diagnostics cover the implemented codes; no external log sink |
| Reconciliation, drift and repairs | Implemented | Policy-driven classification, staged pass, lifecycle, orphan handling, verified network repair executor; `docs/RECOVERY_AND_RECONCILIATION.md`, `docs/REPAIR_PROPOSALS.md` | Wrong-image and wrong-network drift are manual-only; orphan cleanup requires the explicit action |
| Resource governance and build cache | Implemented | Fair bounded build queue, disk gate, capacity reporting, build-cache inventory and measured reclaim; `docs/RESOURCE_MANAGEMENT.md`, `docs/BUILD_CACHE.md` | BuildKit does not enforce per-build CPU/memory limits |
| Backup and restore | Implemented | Database dump/restore with checksum and manifests; volume backup/restore with traversal and symlink guards; `docs/BACKUP_AND_RESTORE.md` | No scheduling/retention; off-host storage is the operator's responsibility |
| Production container installation | Implemented | `deploy/compose.production.yml`, production acceptance suite (`scripts/acceptance.sh`), upgrade rehearsal and image-to-image rehearsal in `CHANGELOG.md` | Host needs a separate TLS terminator and public DNS |
| Supply chain and release checks | Implemented | `govulncheck`, Trivy image and frontend scans (HIGH/CRITICAL fail), CycloneDX SBOM, Cosign signing and verification, release gate; `docs/RELEASE_PROCESS.md`, `docs/RELEASE_SIGNING.md` | No hosted CI run observed on GitHub at the time of this update; see `.github/workflows/ci.yml` |
| Diagnostics | Implemented | Admin-only `GET /api/system/diagnostics` with explicit unavailable reasons; `docs/DIAGNOSTICS.md` | Read-only; no `/metrics` endpoint |
| Audit and security events | Implemented | Login, CSRF, rate limit, mutations, health degradation | No SIEM export |

## Explicitly not implemented

| Area | State |
|---|---|
| TLS termination, ACME, custom domains | Not implemented; run behind a TLS terminator |
| Autoscaling, multi-node scheduling, HA control plane | Not implemented |
| Billing, plans, refunds | Not implemented (no UI, no endpoints) |
| Email (notifications, password reset, verification) | Not implemented |
| SSO/SAML, 2FA, WebAuthn | Not implemented |
| Prometheus `/metrics`, OpenTelemetry tracing | Not implemented; data is queryable through the API |
| gRPC internal transport | Not implemented (PostgreSQL queue instead) |
| Redis | Not used (documented deviation) |
| Custom domain verification | Not implemented; `domains` table exists for future use |
| Kubernetes/Helm deployment | Not implemented |
| Built-in backup scheduling/retention | Not implemented; use cron or systemd timers and your own retention |

## Verification summary

| Check | Command | Result |
|---|---|---|
| Build | `go build ./...` | Pass |
| Vet | `go vet ./...` | Pass |
| Go formatting | `gofmt -l cmd internal tests benchmarks` | Pass (empty output) |
| Unit tests | `go test ./internal/...` | Pass (state, auth, secrets, build, github, diagnose, intel, preflight, proposals, reconcile, remediation, storage and others; `internal/proxy` has no unit tests yet, see `docs/CONTRIBUTOR_ISSUES.md`) |
| Integration tests | `DOCKYARD_TEST_DATABASE_URL=… go test ./tests/integration/...` | Pass (tenant isolation, idempotency, exclusive claim, promotion race, DB username constraint, drift lifecycle, repair proposals, key rotation, volume backup/restore, Docker outage and restore checks) |
| Dashboard typecheck | `bun x tsc --noEmit -p .` | Pass |
| Demo scenarios A–F | `./scripts/demo.sh` | All assertions pass; see [docs/demo-output.txt](docs/demo-output.txt) |
| Security probes | [docs/security-probes.txt](docs/security-probes.txt) | Headers, CSRF, 401s, h2 refusal, smuggling, prototype, timing |
| Contrast audit | Dashboard token computation | All pairs ≥ AA after two token fixes |
| End-to-end audit | [docs/AUDIT.md](docs/AUDIT.md) | Lifecycle, failure recovery, reconciliation, security probes; defects fixed and re-verified |
| Production acceptance | `scripts/acceptance.sh` | Passed on `a368c99` before the gap-closing changes, per [CHANGELOG.md](CHANGELOG.md) |
| Signed release gate | `scripts/release-check.sh`, `scripts/verify-release.sh` | Recorded as passed against the release-hardening tree in [CHANGELOG.md](CHANGELOG.md) |
| Hosted GitHub Actions | GitHub Actions page | **Not observed** — no hosted run existed when this file was updated; cannot be claimed as passing |

## Known defects and limitations

1. **Edge route cache race:** an unhealthy deployment can receive traffic for up
   to one second after failure, returning 502 instead of 503. Documented in the
   demo.
2. **Worker liveness:** an idle worker has no heartbeat row, so the settings page
   cannot show "worker online" without a recent build. Lease state is visible.
3. **Rate limiter is in-memory and per process:** a restart clears counters.
4. **No RLS:** tenant isolation is application-enforced (security item 12 = FAIL).
5. **CPU metric is an interval average**, which understates short bursts.
6. **Demo script mutates `examples/go-api`** (2.0.0 commit + `broken-build`
   branch); this is intentional so the scenarios use real commits.
7. **Build logs are capped** (bounded retrieval) and pruned after 7 days; very
   large builds lose old lines by design.

## Roadmap

See [ROADMAP.md](ROADMAP.md) for completed, planned and under-consideration
items with objectives, value, dependencies and priorities. Planned highlights
include TLS/custom domains, worker heartbeat and visible liveness, scheduled
backup examples and retention, SSH deploy keys/GitHub App tokens, and a
troubleshooting guide for diagnosis codes. Larger items include RLS with an
external security review, quotas and a distributed rate limiter,
Prometheus/OpenTelemetry, and multi-node scheduling with a microVM isolation
option.
