# Engineering audit — Dockyard 0.1.0

**Date:** 6 December 2026  
**Scope:** the running Go API, worker, edge proxy, PostgreSQL database and React dashboard on this host.  
**Method:** every displayed value was traced from the rendered page to its API handler, SQL query and writing process, then checked against live database rows and controlled experiments. This report separates **observed** results from **implemented but not exercised** and **not implemented**.

Environment: Go 1.27 toolchain, Docker 29.9.2, PostgreSQL 16.16, Linux; dashboard at `http://127.0.0.1:8090`, edge at `http://127.0.0.1:8080`, applications on `*.localhost:8080`.

---

## 1. Executive summary

| Area | Result |
|---|---|
| Data provenance | **No seeded, fixture or hardcoded records were found.** All deployment, build, metric, drift and security rows are written by the API, worker or edge proxy. |
| Deployment lifecycle | **Verified end to end** with a real Git branch: clone, checkout, BuildKit image, container, health, route, HTTP 200 and persisted history. |
| Failure handling | **8 of 9 requested scenarios passed**; restarting the system Docker daemon was **not performed** (shared daemon, unrelated workloads). |
| Reconciliation | All eight drift kinds are detected and persisted; repaired kinds are now closed. **40 historical reports, 0 open** at the final snapshot. |
| Security checklist | **11 PASS, 1 FAIL (no RLS), 1 NOT TESTED (live GitHub OAuth), 7 NOT APPLICABLE.** |
| Compliance checklist | **14 PASS, 1 NOT TESTED (legal review), 5 NOT APPLICABLE.** |
| GitHub | Implemented but **unconfigured**; live OAuth and webhook delivery were not possible. |
| TLS | **Not implemented**; plain HTTP only, intended to sit behind a TLS terminator. |
| Design | Unchanged charcoal/slate system, typography and muted blue accents. Only accuracy labels and the missing restart-count column were touched. |

### Defects found and fixed during the audit

1. Drift reports for completed repairs stayed open forever, so the Infrastructure page could show conditions that no longer existed.
2. Cancelling a queued deployment left its `build_jobs` row queued, so queue depth never returned to zero.
3. Infrastructure “Restarts” was hardcoded to `0`; it now reads Docker's real `restart_count`.
4. A build that failed before commit metadata was recorded stored an empty SHA; the checked-out commit is now persisted before the build runs.
5. A deliberate rate-limit burst wrote thousands of identical security events; events are now coalesced to one per key/path per 60 s.
6. Unknown `POST` paths were answered `200` with the SPA shell; the fallback is now `GET`/`HEAD` only, so `POST /graphql` is `404`.
7. Deleting a project did not resolve route drift for its deployments.
8. The integration test suite left `itest-%` drift rows behind; cleanup is now complete.

Details and evidence are in §8; the code changes are listed in `CHANGELOG.md` under “Unreleased”.

---

## 2. Data provenance: every displayed number

### 2.1 Metric-to-source map

| Page / display | Endpoint | Data source and calculation | Runtime origin |
|---|---|---|---|
| Overview — Projects | `GET /api/overview` | `SELECT count(*) FROM projects WHERE org_id=$1 AND deleted_at IS NULL` | Projects created through `POST /api/projects`; soft-deleted rows excluded. |
| Overview — Running deployments | `GET /api/overview` | `count(*)` of deployments joined to non-deleted projects with `state='RUNNING'` | Worker promotion transaction; one RUNNING per project enforced by a partial unique index. |
| Overview — Failed · 24 h | `GET /api/overview` | `count(*)` of `state='FAILED'` with `updated_at > now()-interval '24 hours'` | Worker health/reconcile/build failure paths. |
| Overview — Builds started | `GET /api/overview` | `count(*)` of deployments with `build_started_at > now()-interval '24 hours'` | Set when a worker claims a build and transitions it to `BUILDING`. |
| Overview — Requests · last hour | `GET /api/overview` | `SUM(request_metrics.requests)` for buckets `>= now()-1h`; errors = `SUM(errors)`; average = `SUM(latency_ms_sum)/SUM(requests)`; max = `MAX(latency_ms_max)` | Edge proxy aggregates by project/deployment/minute in memory and flushes every 5 s. A request is counted after proxying (including 502/503); `errors` counts status ≥500 plus 401/403. |
| Overview — “n containers recorded” | `GET /api/overview` | `count(*)` of `containers` with `removed_at IS NULL` for non-deleted projects | Container rows inserted after `docker create`; `removed_at` set on retirement. |
| Overview — recent deployments | `GET /api/overview` | `ListDeployments` for the org, `LIMIT 8`, ordered by `created_at DESC, number DESC` | Every row is created by `POST /api/projects/{id}/deployments`; durations computed in SQL from real timestamps. |
| Projects — cards | `GET /api/projects` | `ListProjects(org)` plus `LiveDeployment` per project | Real project and deployment rows; no static project list. |
| Project detail — deployments | `GET /api/projects/{id}` | `ListDeployments(..., project_id, LIMIT 20)` | Deployment rows. |
| Project detail — live container, health, CPU/memory | `GET /api/projects/{id}` | `LiveDeployment`, `LiveContainerForDeployment`, `LatestMetrics`, `HealthChecks(20)` | Worker health probes and Docker stats samples. |
| Project detail — traffic | `GET /api/projects/{id}` | `RequestSummaryProject` + `TrafficSeries` over `request_metrics` | Edge proxy buckets. |
| Deployments — all rows | `GET /api/deployments` | `ListDeployments(org, filter, LIMIT ≤100)`; build duration = `build_finished_at-build_started_at`; deploy duration = `finished_at-started_at` | Deployment rows and state transitions. |
| Deployments — SHA / message / author | `GET /api/deployments` | `deployments.commit_sha`, `commit_message`, `commit_author` | Read from Git after checkout; failed builds now also persist the checkout SHA. |
| Deployments — image tag/digest | `GET /api/deployments` | `image_tag`, `image_digest`, `image_size_bytes` | BuildKit image inspect after build. |
| Infrastructure — Docker API | `GET /api/infrastructure` | `s.DK.Version()` from the Docker client | Docker Engine `/version`; not a constant. |
| Infrastructure — tracked containers | `GET /api/infrastructure` | `LiveContainers(org)`: `containers WHERE removed_at IS NULL`, joined to non-deleted projects | Reconciled against labelled Docker containers every 20 s. |
| Infrastructure — CPU / memory / PIDs | `GET /api/infrastructure` | `LatestMetrics` from `deployment_metrics` | Worker samples `docker stats` every 10 s; CPU is the delta between consecutive cumulative counters. |
| Infrastructure — Restarts | `GET /api/infrastructure` | `containers.restart_count` | Docker inspect `RestartCount`; **was hardcoded `0` before this audit**. |
| Infrastructure — Queue depth | `GET /api/infrastructure` | `SELECT count(*) FROM build_jobs WHERE state='queued'` | Job rows; cancelled queued jobs are now closed. |
| Infrastructure — Build workers | `GET /api/infrastructure` | `WorkerPresence`: `leased_by`, count, max lease expiry from `build_jobs` | Only workers currently holding a lease; idle workers have no row (documented limitation). |
| Infrastructure — Drift | `GET /api/infrastructure` | `OpenDrifts`: `drift_reports WHERE resolved_at IS NULL LIMIT 50` | Worker reconciliation, health checks and stalled-deployment reaper. |
| Infrastructure — Host / disk | `GET /api/infrastructure` | `runtime.NumCPU`, `runtime.Version`, `syscall.Statfs("/")`, process uptime/goroutines | Host runtime facts, not synthetic. |
| Security — events | `GET /api/security/events?limit=100` | `ListSecurityEvents` (admin, instance scope) or `ListSecurityEventsForOrg` | Written by login, CSRF, rate-limit, webhook, health-degradation and deployment guards. |
| Security — audit log | `GET /api/audit-logs` | `ListAuditLogs(org, 100)` | Written by mutating API handlers. |

No `INSERT` of demo deployment, metric, drift or security rows exists outside tests and the real request paths. `CONTRIBUTING.md` forbids seeded demo data; a repository search for seed/fixture insertion found only test setup and documentation.

### 2.2 Database snapshot at the audit close

| Table / value | Result |
|---|---:|
| Deployments | **56** total: 2 RUNNING, 21 FAILED, 32 SUPERSEDED, 1 CANCELLED |
| Go API project | 45 deployments (unchanged by the audit), 1 RUNNING |
| Audit Git project | 11 deployments (created during this audit), 1 RUNNING |
| Build jobs | 51, queue depth **0** |
| Build log lines | 3,633 |
| Deployment events | 483 |
| Request-metric buckets | 48 |
| Requests recorded (lifetime of current buckets) | 3,341; 19 errors |
| Deployment metric samples | 971 |
| Audit-log entries | 126 |
| Drift reports | 40 historical, **0 open**, across 8 kinds |
| Security events | 3,361 `rate_limit_exceeded`, 50 `login_failed`, 20 `login_rate_limited`, 2 `csrf_rejected`, 1 `healthcheck_failing` |

Overview at the final snapshot: **2 projects, 2 running, 21 failed in 24 h, 50 builds started, 29 requests in the rolling hour, 11 errors, 138.0 ms average, 4,002 ms max**. The 138 ms average and 4 s maximum include requests made while an application was deliberately paused or absent, so they are real measurements of failed traffic, not baseline latency.

### 2.3 The numbers called out in the brief

**45 deployments, 40 builds, 17 failures.** These were the Go API rows present when the audit began. All 45 came from repeated real demo/deployment activity against `examples/go-api`; the 17 failures were produced by the real paths (broken build, killed container, failed health check, interrupted build), not by fixture rows. The audit added 11 Audit Git deployments and 11 build jobs; 4 of those failed in controlled tests (`#6` external stop, `#7` health 500, `#9` worker killed, `#10` container removed), which is why the total is now 21 failed, not 17.

**37 requests in the last hour.** This is a rolling 60-minute sum over `request_metrics`, not a stored counter. It changes every minute as buckets age out and new edge requests arrive. At the final snapshot it was 29. The earlier value was genuine; it is not comparable to a lifetime total.

**Timestamps and commit hashes.** Deployment timestamps are written by the API on creation, by the worker on state transitions, and by BuildKit/health checks for completion. Durations are computed from those same columns, so they cannot drift from the displayed state. SHA `646bc71ff0eef99c5d60b927c24bb5d86b5a926e` on Go API #45 was genuinely checked out at build time, but the demo repository was later recreated and that commit no longer exists in it; it cannot be reproduced today. Every Audit Git SHA (`1013f70…`, `1b8c3c2…`) resolves in `examples/go-api`. Historical failed build #41 stored an empty SHA because commit metadata was only saved after a successful build; that defect is fixed, and failed builds #7 and #9 now have their SHA.

**Reconciliation drift.** The 40 rows are real detections from previous demo runs and this audit. They were not fake UI entries, but repaired conditions were not being marked resolved. Migration `0004_resolve_completed_drift.sql` and the worker changes close historical and future reports; migration `0005_resolve_stale_container_reports.sql` closes stale container reports. No audit history was deleted: the rows remain with `resolved_at` set.

**Security events.** No seeded events. The 3,360 `rate_limit_exceeded` rows were written by a synthetic load probe at 07:56:31, i.e. real writes caused by a test, not production traffic; they were retained as evidence. The final probe added one coalesced event. The 50 `login_failed` rows come from the timing test and normal login attempts. The single `healthcheck_failing` event corresponds to the paused-container test.

**Seeded data check.** The only non-visible project row is the soft-deleted `{{7*7}} ${7*7}` template-injection probe (`deleted_at` set, zero deployments). It is a real test record, not seed data, and it is excluded by every query. The environment otherwise contains only Go API and Audit Git.

**Stale dashboard observation.** A background browser tab showed an old React Query snapshot (1 project, #38) until it was reloaded. TanStack Query pauses polling in background tabs; the API was already returning 2 projects. After reload the same tab showed #11/#45, 21 failures, 50 builds and 2 containers. This is client-side cache staleness, not stored fake data; the dashboard refreshes on focus/reload.

---

## 3. Deployment lifecycle: observed trace

Project **Audit Git**, branch **audit**, commit **1013f70febf55e3cc4c9afd02ccdb922d7f8847f** (“chore: audit release 2.1.0”), deployment **#1**.

| Step | Observed evidence |
|---|---|
| 1. Clone | Build log line 2916: `cloning /home/aman/Dock_Yard/examples/go-api (ref audit)` |
| 2. Checkout | Line 2917: `checked out 1013f70febf5 by Dockyard` |
| 3. Language / Dockerfile | `detected language: go, internal port: 8080`; generated multi-stage `golang:1.23-alpine` / `alpine:3.20` Dockerfile |
| 4. Build + logs | BuildKit completed in **12.65 s**; **72** build log lines persisted; `#14 naming to docker.io/dockyard/audit-git:c880658b1e33 done` |
| 5. Image | Tag `dockyard/audit-git:c880658b1e33`; digest `sha256:8759660983de69a84880ce828b78d586d3ab6b6cb14c471aa000dea3c3d7eb98` |
| 6. Container | `939f958f0cce9d8d39a4c901a8bb46a8ff22dbc83cef96aa0760be62334ceb40`, host port 32806 → 8080 |
| 7. Health | `/healthz` returned 200; container recorded healthy |
| 8. Route | Edge route for `audit-git.localhost` pointed at the new deployment; the proxy cache TTL is 1 s, so the first immediate request still saw “no application registered” and the next returned the app |
| 9. HTTP response | `curl http://audit-git.localhost:8080/version` → `2.1.0`; `/healthz` → 200 |
| 10. History | Deployment #1 persisted with 10 state events, image digest, container link, build logs and timestamps; later superseded by #2–#4 and finally #11, not deleted |

Deployment #1 took **0.23 s** from container start to promotion. Subsequent concurrent attempts produced numbers **2, 3, 4**; exactly one finished `RUNNING` (#4), the other two `SUPERSEDED`, and the route ended on #4.

At the final snapshot the serving Audit Git deployment is **#11**: SHA `1013f70…`, tag `dockyard/audit-git:9631533babac`, digest `sha256:5995076db1e076b4800d09aaedb28c8e550f6373f00b176aaa07aa7c090ec526`, container `ab2891864d1de5f3b82fb0269946f290ce9fee6207b5ae9ff3624fe27e87a4f8`, port 32814, healthy, restart count 0.

---

## 4. Failure and recovery tests

| Test | Action | Observed result | Database / app consistency |
|---|---|---|---|
| Stop a running container | `docker stop` container of #6 | Worker detected exit 143, #6 → `FAILED` with `container exited with code 143`; edge returned 503; new deployment #8 → RUNNING; edge 200 | `container_exited` and `container_retired` reports closed; #6 and #8 histories intact |
| Kill a worker during a build | `SIGKILL` worker while #9 was `BUILDING` | After lease expiry #9 → `FAILED` with `build worker lease expired; the build was interrupted`; SHA preserved; exactly one replacement #10 auto-queued and reached RUNNING; edge 200 | Job #9 `failed`, #10 `succeeded`; no duplicate replacement |
| Interrupt / cancel a build | Cancel queued #5 | #5 → `CANCELLED`; build job closed as `cancelled`; queue depth returned to 0 | No orphan job left in `queued` |
| Restart the API | Stop and restart `dockyard-api` process | Session cookie remained valid (200), overview data intact, edge 200; worker continued | No state loss; PostgreSQL is the durable queue |
| Restart Docker Engine | **NOT PERFORMED** | — | Blocked: this host's Docker daemon also runs unrelated containers (greenbone, juice-shop); restarting it needs administrator rights and would disrupt them. See §9. |
| Failed health check | Branch `audit-health` with `/healthz` returning 500 | #7 failed after **61 attempts over 60 s** with `health check failed: status 500`; SHA recorded; container removed; previous #6 stayed RUNNING and served 200 | State and failure reason persisted; no promotion |
| Duplicate submission | Repeat deploy with the same idempotency key | Same deployment #1 returned; deployment count unchanged | Unique `(project, idempotency_key)` constraint |
| Concurrent deployments | Submit 3 at once | Numbers 2, 3, 4; exactly one RUNNING (#4), two SUPERSEDED; queue 0; edge served 2.1.0 | Partial unique index and promotion transaction held |
| Container disappears | `docker rm -f` container of #10 | #10 → `FAILED` with `container disappeared from the Docker engine`; `container_missing` drift; edge 503; #11 recovered to RUNNING; edge 200 | Drift resolved; no resurrected container |
| Orphan container | Create labelled `dy-audit-orphan` | Detected as `container_orphan`; explicit admin cleanup removed 1; second cleanup removed 0; drift 0 | Cleanup is admin-only, audited, idempotent |
| Route sabotage | Point route at old #3 | Reconcile repaired to #10; `route_stale` closed; edge 200 | Repair idempotent; route table converged |
| Health degradation while running | `docker pause` container #11 | After ~70 s: unhealthy, edge 503, `healthcheck_failing` drift + security event; after unpause: healthy, edge 200, drift resolved within 30 s | Drift lifecycle works in both directions |
| Project deletion / route cleanup | Covered by store logic and migration | Route drift for a deleted project is resolved; **not repeated live in this run** | Code + unit path, marked not re-tested |

No test produced a second RUNNING deployment for one project, a queued job that could never run, or a drift row that stayed open after recovery.

---

## 5. Reconciliation

The worker compares three states every 20 s: PostgreSQL (desired), labelled Docker containers (observed) and the route table. Repairs are conservative: routes are pointers and can be repaired; containers are only retired when their deployment is already terminal; containers with no database owner are reported, never deleted automatically.

| Kind | Detection | Persisted | Repair / resolution | Idempotency and safety | This run |
|---|---|---|---|---|---|
| `container_retired` | Terminal deployment still has a live container | Yes | Worker removes the container; report resolved immediately | `removed_at` guard; only named, labelled containers owned by the deployment | Observed and closed |
| `container_exited` | Inspect shows not running / exit code | Yes | Deployment failed; report resolved when the container is retired | One open report per kind/resource; no duplicate | Tested (#6) |
| `container_missing` | Inspect returns not found | Yes | Deployment failed; report resolved on promotion of a replacement | Does not recreate or delete anything | Tested (#10) |
| `container_orphan` | Labelled container not present in `containers` | Yes | **Never automatic**; admin `POST /api/infrastructure/orphans/cleanup` removes and audits | Explicit admin action; second run returns 0 | Tested |
| `route_stale` | Route does not point at the live deployment | Yes | Reconcile rewrites the route to the live deployment | Route write is a compare-and-set; repeated passes converge | Tested by sabotage |
| `route_unavailable` | Live deployment has no usable route | Yes | Route is created/restored for the live deployment | Same route table, unique host | Historical rows closed; live path converged |
| `deployment_stalled` | `DEPLOYING` longer than 5 minutes | Yes | Reaper fails the deployment and retires its container | Terminal state prevents a second failure | Historical row, not re-triggered this run |
| `healthcheck_failing` | Repeated failed health probes on a RUNNING deployment | Yes | Drift + security event while unhealthy; resolved after healthy probes | Resolution is conditional on observed health | Tested (pause/unpause) |

**Before the audit** repaired reports remained open: 24 open at the start, some for deployments that had been superseded hours earlier. The fixes close reports at the moment the observed condition disappears, on retirement, on promotion (`ResolveProjectDrifts`), on project deletion, and on orphan cleanup. Migrations 0004/0005 closed the historical rows. Final state: **40 total, 0 open**.

**Destructive cleanup protection.** The only automatic deletion is retirement of a container whose deployment is already terminal and whose name/label belongs to that deployment. Orphans require an explicit admin request. No volume, image or database row is deleted by reconciliation; retention pruning only removes old logs/metrics by age.

---

## 6. Security assessment

The raw evidence is in `docs/security-probes.txt`; this run re-executed the probes that do not need external credentials. Test commands: `go test ./...`, `bun x tsc --noEmit`, plus the HTTP probes below.

### 6.1 Twenty-item security checklist

| # | Item | Status | Implementation / files | Test result this run | Remaining risk |
|---:|---|---|---|---|---|
| 1 | HTTP/2 Rapid Reset | NOT APPLICABLE | No TLS/h2 listener; Go `net/http` HTTP/1.1 only | `curl --http2-prior-knowledge` → `000`; HTTP/1.1 works | A TLS terminator in front must be assessed separately |
| 2 | 52-character username | PASS | `internal/auth/auth.go`, DB CHECK 3–39 + unique lower(username) | Unit and integration boundary tests pass | Policy intentionally narrower than 52 |
| 3 | SAML bypass | NOT APPLICABLE | No SAML code or route | `grep -ri saml` empty | None in scope |
| 4 | nOAuth / email spoofing | NOT TESTED | `internal/api/github_handlers.go`, `internal/github` | Unit tests for state/stable ID pass; no live OAuth credentials | Live callback unexercised; not a PASS |
| 5 | GraphQL aliases | NOT APPLICABLE | REST only, no GraphQL dependency | `POST /graphql` now `404` (was SPA 200) | None |
| 6 | 2FA replay | NOT APPLICABLE | No MFA endpoints or UI | None to test | Account security rests on password + session |
| 7 | ReDoS regex | PASS | RE2 patterns, bounded inputs, parameterized SQL | `TestRegexesLinearOnAdversarialInput` ~0.03 s | No user-supplied regex |
| 8 | JWT algorithm confusion | NOT APPLICABLE | Opaque 32-byte sessions, SHA-256 at rest | No JWT library | None |
| 9 | HTTP request smuggling | PASS | Go re-framing at the edge; proxy rejects CL+TE | API CL+TE probe → **401**, no second request executed; edge re-serializes | Third-party TLS terminator must be assessed |
| 10 | Cache poisoning | PASS | No shared cache; `no-store` on API; host-only routing | Header probe; code review of `SetXForwarded` | None |
| 11 | Spoofed IP headers | PASS | `clientIP` uses `RemoteAddr` only; proxy overwrites forwarding headers | **260 requests with unique `X-Forwarded-For` → 240×200 then 20×429**, one coalesced event; same limiter bucket | Trusted-proxy deployments need an explicit trust list (none exists) |
| 12 | Views bypassing RLS | **FAIL** | No views/definer functions; app-layer org filters; **RLS not enabled** | `TestTenantIsolation` passes at application layer | A compromised query or DB role can read all rows |
| 13 | Math.random tokens | PASS | `crypto/rand` in `auth`/`secrets`; CSRF 32 bytes | Entropy/uniqueness unit tests | None |
| 14 | Timing attacks | PASS | Dummy Argon2id verify for unknown accounts; constant-time token compare | 8 interleaved logins: known-wrong avg 71.1 ms/median 66.9; unknown avg 69.4/median 55.1; identical responses | Noisy sample, not a formal constant-time proof |
| 15 | Padding oracle | PASS | AES-256-GCM, random nonce, context as AAD, generic error | Tamper/replay/round-trip tests | None |
| 16 | Prototype pollution | PASS | Strict JSON decode; no recursive merge; React text rendering | `__proto__` body → 400; no `dangerouslySetInnerHTML`/`eval` | None |
| 17 | Template injection | PASS | No server template engine; project name is data | Project `{{7*7}} ${7*7}` stored literally, slug `7-7-7-7`; now soft-deleted | None |
| 18 | XXE file read | NOT APPLICABLE | JSON only; no `encoding/xml` | `grep` empty | None |
| 19 | WebSocket hijacking | NOT APPLICABLE | No WebSocket; SSE is authenticated and org-scoped | Unauthenticated SSE → 401 | SSE still depends on cookie/CSRF model |
| 20 | Unicode confusables | PASS | ASCII usernames, lowercased, reserved names; Unicode display names | Confusable/zero-width tests pass; project display name accepted | Display names are intentionally permissive |

**Counts:** 11 PASS, 1 FAIL (RLS), 1 NOT TESTED (live GitHub OAuth), 7 NOT APPLICABLE.

### 6.2 Twenty-item compliance checklist

Full detail remains in [COMPLIANCE.md](../COMPLIANCE.md); statuses were re-read against the current UI and docs on 6 December 2026.

| # | Item | Status | Current evidence / gap |
|---:|---|---|---|
| 1 | Privacy policy | PASS | `docs/PRIVACY.md` lists fields, purpose, retention and rights |
| 2 | Terms of service | NOT TESTED | Draft exists, no legal review |
| 3 | Refund policy | NOT APPLICABLE | No billing |
| 4 | Cookie policy | PASS | Session + OAuth state + theme documented |
| 5 | Consent banner | NOT APPLICABLE | Essential cookies only |
| 6 | Form consent | PASS | Required fields; no marketing opt-in |
| 7 | Data minimization | PASS | No analytics; env values masked; logs pruned |
| 8 | Third-party SDK audit | PASS | `docs/DEPENDENCIES.md`; no data transfer |
| 9 | Dark patterns | PASS | No paywall/upgrade flow; deletion is normal |
| 10 | Hidden fees | NOT APPLICABLE | No pricing |
| 11 | Fake reviews | PASS | No testimonials or invented counts |
| 12 | Unsupported claims | PASS | Audit keeps FAIL/NOT TESTED statuses |
| 13 | Accessibility alt text | PASS | 0 unlabelled images/controls in DOM audit; icons `aria-hidden` |
| 14 | Colour contrast | PASS | Tokens measured ≥ AA; two tokens previously corrected |
| 15 | Keyboard navigation | PASS | Skip link, focus ring, focus-trapped modal; no full AT test |
| 16 | Business details | PASS | No invented operator identity |
| 17 | Children's data | NOT APPLICABLE | Developer infrastructure |
| 18 | Email unsubscribe | NOT APPLICABLE | No email sent |
| 19 | Font/image licensing | PASS | System fonts, inline SVG, no stock assets |
| 20 | Data deletion | PASS | Password + `DELETE`; live cascade verified earlier |

**Counts:** 14 PASS, 1 NOT TESTED, 5 NOT APPLICABLE. This is not a legal opinion or a WCAG conformance audit.

### 6.3 Additional probes

- Unauthenticated `/api/overview` → **401**; SSE log stream → **401**; missing CSRF on a mutation → **403**.
- CSP, `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, `Referrer-Policy`, `Permissions-Policy` present.
- Session cookie: `HttpOnly`, `SameSite=Lax`; **no `Secure`** because the instance is plain HTTP. Set `DOCKYARD_COOKIE_SECURE=true` behind TLS.
- SQL-injection path probe → 404 (route not found, no query execution); `__proto__` body → 400.
- HTTP/2 prior knowledge → connection failure (000).
- CL+TE request: API returned 401 after parsing the chunked body as credentials; the edge returned the application's 200 for its re-framed request. No smuggled request was observed. The older `400` claim in `SECURITY_ASSESSMENT.md` was corrected to this reproducible result.
- Login timing sample is noisy; it supports the dummy-verify design but does not prove indistinguishability.
- Argon2id hashes use `$argon2id$` (length 97); no plaintext password storage.

---

## 7. Integrations

| Integration | State | Evidence | What is missing |
|---|---|---|---|
| GitHub OAuth | **Implemented, unconfigured** | `/api/meta` → `github_configured: false`; `/api/auth/github/start` → 503 `github_not_configured`; state/identity unit tests pass; `repo_connections` = 0 | `GITHUB_CLIENT_ID` / `GITHUB_CLIENT_SECRET`; live callback and repo listing untested |
| GitHub webhooks | **Implemented, unconfigured** | `/api/webhooks/github` → 503 `webhook_not_configured`; HMAC and delivery-id tests pass | `GITHUB_WEBHOOK_SECRET`; no live delivery from GitHub |
| TLS / ACME / custom domains | **Not implemented** | `/api/meta` → `tls: false`; HTTPS to 8090 fails (000); only `*.localhost` edge routes | A TLS terminator, certificates, public DNS and Secure cookie configuration |
| Email | Not implemented | No mail dependency or endpoint | Password reset/verification are out of scope |

The GitHub UI does not pretend to be connected: the repository picker is unavailable until credentials exist, and the API returns an explicit 503.

---

## 8. Reliability and data-integrity findings

### Fixed in this audit

| Finding | Fix | Verification |
|---|---|---|
| Repaired drift stayed open | Resolve on retirement/promotion/project deletion/orphan cleanup; migrations 0004/0005 | Open drift 24 → **0**; all eight kinds present in history |
| Cancelled queued job kept queue depth >0 | `CancelBuildJob` from the cancel handler | #5 CANCELLED; queue **0** |
| Restart count always 0 | `restart_count` read from Docker and persisted; UI column | Infrastructure shows real 0 for healthy containers |
| Failed build had no SHA | `build.Request.OnCommit` persists checkout SHA before build | #7/#9 have SHA; #41 remains historical empty |
| Rate-limit event flood | Coalesce one event per key/path per 60 s | 300 requests → **1** new event; 429; recovery after 60 s |
| `POST /graphql` returned SPA HTML | Fallback only GET/HEAD | `POST /graphql` → **404** |
| Project deletion left route drift | Resolve route drift in `DeleteProject` | Code path; not repeated live |
| Integration tests left drift debris | Delete `itest-%` rows | 5/5 integration tests pass in throwaway DB, zero leftovers |

### Open reliability issues

1. **No TLS and no `Secure` cookie by default.** Must run behind a TLS terminator.
2. **No database RLS.** Isolation is application-enforced (security item 12 FAIL).
3. **Rate limiting is in-memory and per process.** An API restart resets counters.
4. **Application containers use `restart=no`.** A crash is reported, not restarted; promotion of a new deployment is the recovery path.
5. **Idle worker has no heartbeat row.** Infrastructure shows workers only while they hold a lease.
6. **Edge route cache is 1 s.** The first request immediately after promotion can see the old/no route.
7. **Metric averages can be dominated by deliberate failures** (e.g. 4 s max from a paused app). This is accurate, but the dashboard does not separate failed-request latency from successful-request latency.
8. **Background tabs pause polling.** The dashboard may show a stale snapshot until focus/reload; this was observed and is a client-cache behavior, not a data source.
9. **Builds execute repository code with network access.** Dockyard is a trusted-operator platform; do not build untrusted repositories.
10. **No Docker Engine restart test.** See limitations.

---

## 9. Limitations and untested items

| Item | Why it is not claimed |
|---|---|
| Docker Engine restart | The daemon is host-wide and also runs unrelated containers (greenbone, juice-shop). Restarting it needs administrator rights and would interrupt those workloads, so it was not performed. A runbook should test it on a dedicated host. |
| Live GitHub OAuth / webhook | No client credentials or webhook secret configured; only unit tests and explicit 503 responses were observed. |
| TLS, HSTS, public DNS, custom domains | Not implemented; only plain HTTP on `*.localhost`. |
| `deployment_stalled` re-trigger | The historical row and code path exist; this run did not manufacture a five-minute stall. |
| Project-deletion route cleanup | Implemented and unit-covered; not repeated live to avoid deleting real projects. |
| RLS | Not implemented; application-layer tenant isolation tested only. |
| Long soak / high concurrency / multi-node | Not run; this is a single-host, single-worker instance. |
| Formal timing-attack proof | Sample averages only; no statistical test under load. |
| External penetration test / WCAG audit | Not performed. |
| Docker image digest reproducibility | Audit builds used the local repo and BuildKit; digests are recorded per build, not promised reproducible across machines. |

---

## 10. Prioritized remediation

### P0 — before exposing to a network

1. **TLS terminator + Secure cookies + HSTS.** Keep the app on loopback; terminate TLS in front; set `DOCKYARD_COOKIE_SECURE=true`; re-run HTTP/2 and smuggling probes against the terminator.
2. **Database-enforced isolation.** Add RLS (or per-request roles) if more than one operator/tenant will ever share the database; today item 12 is FAIL.
3. **Do not build untrusted repositories.** Builds have network access and execute repository code; document it as a trust boundary, or isolate builders (microVM/rootless, no network by default).

### P1 — reliability

4. **Docker Engine restart runbook and test** on a dedicated host, including container restart policy, worker reconnect and route convergence.
5. **Distributed rate limiter** (or persist counters) if the API is replicated; document the reset-on-restart behavior until then.
6. **Worker heartbeat** so an idle worker is visible, not inferred from leases.
7. **Route switch latency** below the 1 s cache TTL, or an explicit route invalidation signal.
8. **Split successful and failed latency** in metrics so a deliberate outage does not look like baseline latency.

### P2 — integration and operations

9. **Configure GitHub** in a staging environment and exercise OAuth callback, repo listing, webhook HMAC, replay rejection and branch filtering with real deliveries.
10. **CI:** run `go test ./...`, the integration suite against a throwaway database, `bun x tsc --noEmit`, `govulncheck` and `npm audit`.
11. **Security-event retention/grouping:** keep coalescing, add a retention policy and a per-kind summary so old probe bursts do not dominate the page.
12. **Add peak/percentile metrics** for CPU and latency; the current values are interval averages/last sample.

### P3 — documentation and compliance

13. Legal review of `docs/TERMS.md`; operator identity and privacy contact before a public launch.
14. Re-run the security checklist against the TLS terminator and any new ingress.
15. Add a deployment/scheduler test for stalled deployments and project deletion to the integration suite.

---

## Appendix A — evidence commands

```bash
# Deployment #1 build metadata and lifecycle
docker exec dockyard-postgres psql -U dockyard -d dockyard -c \
 "select number, build_finished_at-build_started_at build, finished_at-started_at deploy
  from deployments where number=1 and project_id=(select id from projects where slug='audit-git');"

# Real image digest, container ID, port and health
docker exec dockyard-postgres psql -U dockyard -d dockyard -c \
 "select d.number,d.image_digest,c.docker_id,c.host_port,c.health,c.restart_count
  from deployments d join containers c on c.deployment_id=d.id and c.removed_at is null
  where d.state='RUNNING';"

# Provenance and drift state
docker exec dockyard-postgres psql -U dockyard -d dockyard -c \
 "select kind,count(*),count(*) filter (where resolved_at is null) open from drift_reports group by 1;"

# Spoofed forwarding header test (must still hit one limiter bucket)
seq 1 260 | xargs -P 20 -I{} sh -c \
 'curl -s -o /dev/null -w "%{http_code}\n" -H "X-Forwarded-For: 10.0.{}.9" http://127.0.0.1:8090/api/health' \
 | sort | uniq -c
# observed: 240×200, 20×429; one coalesced rate_limit_exceeded event

# Dashboard API snapshot
curl -s -b /tmp/dy-cookies2.txt http://127.0.0.1:8090/api/overview | jq
```

**Artifacts:** [security-probes.txt](security-probes.txt) (older raw probes), [demo-output.txt](demo-output.txt) (demo scenarios), [SECURITY_ASSESSMENT.md](SECURITY_ASSESSMENT.md), [COMPLIANCE.md](../COMPLIANCE.md), [IMPLEMENTATION_STATUS.md](../IMPLEMENTATION_STATUS.md).
