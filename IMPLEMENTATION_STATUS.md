# Implementation status

Last verified: 6 December 2026, against the running stack described in
[docs/BENCHMARKS.md](docs/BENCHMARKS.md) (Go 1.27.4, Docker 29.9.2, PostgreSQL
16.16, Linux).

Legend: **Implemented** (works and was exercised), **Partial** (exists with a
documented gap), **Not implemented** (no code, no pretend UI), **Not tested**
(code exists but the flow could not be exercised here).

## Core features

| Feature | Status | Evidence | Gap |
|---|---|---|---|
| Email/password auth, sessions, CSRF | Implemented | Login + dashboard session, CSRF rejection probe (403) | No password reset by email, no 2FA |
| First-run operator registration | Implemented | Demo account created | Additional accounts require `DOCKYARD_ALLOW_REGISTRATION=true` |
| Organizations and roles | Partial | Schema, membership, org-scoped queries | Invitations and role management UI absent |
| Projects from local Git repos | Implemented | `go-api` project deployed end to end | SSH URLs unsupported |
| GitHub OAuth + repo/branch listing | Not tested | Code and unit tests for state/identity | No `GITHUB_CLIENT_ID`/`SECRET` available |
| GitHub webhooks (HMAC, replay) | Not tested (end to end) | `TestVerifySignature`, delivery-id uniqueness, handler review | No live GitHub delivery |
| Build detection: Dockerfile, Go, Node, Python | Implemented | Go example built; broken example failed with real compiler error | Ambiguous detection fails rather than guessing |
| BuildKit builds + streamed logs | Implemented | 125+ real build log lines, 27 builds recorded | Builds execute repo code with network access |
| Container lifecycle and limits | Implemented | Container `dockyard-go-api-31`, 1 CPU/512 MiB/256 PIDs | `restart=no`: crashes are reported, not restarted |
| Zero-downtime switch | Implemented | Atomic promotion; old container retired after commit | ≤1 s edge route cache window (502 possible) |
| Health checks | Implemented | 110 probes persisted, 0.65 ms average | HTTP only; no TCP/exec probes |
| Rollback | Implemented | Served version changed 2.0.0 → 1.0.0, `rollback_of` recorded | Rollback reuses the image; no rebuild |
| Runtime actions (restart/stop) | Implemented | `runtime_jobs` executed by worker | Asynchronous only |
| Environment variables | Implemented | AES-GCM storage, masked listing, injected at start | No per-deployment override |
| Edge routing on `*.localhost` | Implemented | `http://go-api.localhost:8080` served 200 | No TLS, no custom domains, no DNS automation |
| Build/runtime/platform logs | Implemented | Persisted, searchable, downloadable, SSE | No log export to external sink |
| Request metrics | Implemented | 3,341 requests across 48 one-minute buckets, status/latency aggregates | Per-process, in-memory aggregation flushed to DB |
| Container metrics | Implemented | CPU/memory/network/PID samples every 10 s | Interval average, not a peak sample |
| Deployment state machine | Implemented | Table-driven, invalid transitions rejected, events persisted | Two extensions: `SUPERSEDED`, `STOPPED` |
| Job leases and recovery | Implemented | Lease expiry recovery, stalled reaper | Idle worker liveness not shown |
| Idempotency | Implemented | `(project, idempotency_key)` unique; integration test | — |
| Single-RUNNING invariant | Implemented | Partial unique index + promotion test | — |
| Reconciliation / drift | Implemented | Repairs routes, retires terminal containers, reports orphans; audited live to 0 open reports across 8 kinds | Orphans are reported, not auto-deleted; `deployment_stalled` reaper exercised historically, not re-triggered in the audit |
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
| Dependency/vulnerability scanning in CI | Not implemented; run `govulncheck` and `npm audit` before production |
| Kubernetes/Helm deployment | Not implemented |

## Verification summary

| Check | Command | Result |
|---|---|---|
| Build | `go build ./...` | Pass |
| Vet | `go vet ./...` | Pass |
| Unit tests | `go test ./internal/...` | Pass (state, auth, secrets, build, github) |
| Integration tests | `DOCKYARD_TEST_DATABASE_URL=… go test ./tests/integration/` | Pass (tenant isolation, idempotency, exclusive claim, promotion race, DB username constraint) |
| Dashboard typecheck | `bun x tsc --noEmit` | Pass |
| Demo scenarios A–F | `./scripts/demo.sh` | All assertions pass; see [docs/demo-output.txt](docs/demo-output.txt) |
| Security probes | `docs/security-probes.txt` | Headers, CSRF, 401s, h2 refusal, smuggling, prototype, timing |
| Contrast audit | Dashboard token computation | All pairs ≥ AA after two token fixes |
| End-to-end audit | [docs/AUDIT.md](docs/AUDIT.md) | Lifecycle, failure recovery, reconciliation, security probes; defects fixed and re-verified |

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

- TLS/custom domains with certificate automation.
- Per-user quotas and a distributed rate limiter.
- Worker heartbeat and visible liveness.
- RLS with per-request database roles; external security review.
- Prometheus exposition and traces.
- SSH deploy keys and GitHub App installation tokens.
- Multi-node scheduler with a microVM isolation option for untrusted tenants.
