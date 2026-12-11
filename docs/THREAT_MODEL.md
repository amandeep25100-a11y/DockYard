# Threat model

Scope: a single Dockyard instance (API, worker, edge proxy, PostgreSQL, Docker
Engine) operated by one trusted administrator on one host. Multi-tenant hostile
isolation is **out of scope** and stated as such.

## Assets

| Asset | Why it matters |
|---|---|
| Operator credentials and sessions | Full control of projects, deployments and environment secrets |
| Environment-variable secrets | Database URLs, API keys used by deployed applications |
| Repository content and build output | May contain proprietary source code |
| Deployment integrity | Serving the wrong image or an attacker's code is the worst outcome |
| Host and Docker socket | Root-equivalent control of every container and the host |
| Audit and deployment history | Needed to explain what happened |

## Actors

- **Operator** — trusted, authenticated, may configure projects and secrets.
- **Application user** — anonymous HTTP client of a deployed app; untrusted.
- **Repository author** — can change build inputs; semi-trusted (builds execute
  code by design).
- **Network attacker** — can send arbitrary requests to the edge/API; untrusted.
- **Malicious insider with database access** — out of scope for confidentiality of
  env secrets (the key is outside the database, but host access is game over).

## Trust boundaries

```mermaid
flowchart TD
  Internet -->|untrusted| Edge[Edge proxy :8080]
  Internet -->|untrusted| API[API :8090]
  OperatorBrowser --> Edge
  OperatorBrowser --> API
  API -->|session auth| DB[(PostgreSQL)]
  Worker -->|SQL, Docker socket| DB
  Worker -->|root-equivalent| Docker[Docker Engine]
  Edge -->|HTTP loopback| App[Application container]
  Build[BuildKit] -->|network + repo| Internet
```

1. **Browser ↔ API/edge.** All input is untrusted: Host header, cookies, JSON,
   query strings, log search terms.
2. **API/worker ↔ PostgreSQL.** Trusted, same host, loopback only.
3. **Worker ↔ Docker socket.** Full privilege; the API never gets this access.
4. **Edge ↔ application.** The app is untrusted from the platform's perspective
   (it can return hostile headers); the platform is untrusted from the app's
   perspective (but the app must be able to trust `X-Forwarded-*`).
5. **Build ↔ network.** Builds can fetch dependencies; this is code execution with
   network egress and is why only trusted repositories should be built.

## Threats and mitigations

| Threat | Vector | Mitigation | Residual risk |
|---|---|---|---|
| Account takeover | Credential stuffing, timing oracle | Argon2id, per-IP+email login limit, dummy-hash timing equalization, generic errors, HttpOnly session | No 2FA; password reuse |
| Session theft | XSS, CSRF, cookie theft | CSP without inline scripts, no `dangerouslySetInnerHTML`, HttpOnly + SameSite=Lax, per-session CSRF header, Origin check | A compromised browser is out of scope |
| Secret disclosure | API responses, logs, database dump | AES-256-GCM with external key, masked listing, no env values in logs, `no-store` | Host/root access can read the key file |
| Arbitrary code via templates | Project names, build config | No server templates, fixed Dockerfile generation, JSON only | Dockerfile builds are code execution by design |
| Command injection | Repo URL/branch, build args | Arguments passed as argv, not a shell string; repo path validated | A malicious Dockerfile is still code |
| Cross-tenant data access | IDOR on project/deployment/log endpoints | Every query scoped by session organization; integration test with two orgs | No RLS (item 12); a query bug could leak |
| Request smuggling | CL/TE disagreement | Go servers on both ends; edge re-frames requests; explicit rejection at API | Front TLS proxy must be assessed separately |
| Cache poisoning | Forged forwarding headers, shared cache | No cache; Host-only routing; `SetXForwarded` overwrites | None in this architecture |
| Log/SSE cross-user access | Guessing deployment IDs | Auth + org check before streaming; UUIDs | None known |
| Webhook forgery/replay | Forged push, replayed delivery | HMAC-SHA256 over raw body, constant-time compare, unique delivery id, project resolution by repo id and branch | Secret rotation is manual |
| Build resource exhaustion | Huge repo, long build, fork bomb | Build timeout, memory/CPU limits on build container, BuildKit; runtime 1 CPU/512 MiB/256 PIDs | No per-user quota |
| Container escape | Hostile app image | Docker defaults, dropped capabilities where configured, no privileged mode, non-root where image allows | **Shared kernel: not a hostile-tenant boundary** |
| Serving a broken image | Failed deploy replacing healthy one | Atomic promotion after health checks; failed build/deploy preserves previous deployment | Race window ≤1 s in edge route cache |
| Database compromise | SQL injection | Parameterized queries throughout; no string-built SQL with user values | Direct DB access is trusted |
| Availability | Request flood, giant bodies | Rate limit 240/min/IP, 1 MiB JSON cap, 5 MiB webhook cap, timeouts | Single process, in-memory limiter |
| Supply chain | Malicious dependency | Two direct Go dependencies (pgx, x/crypto), pinned web deps, no postinstall scripts | No automated CVE scanning in CI yet |

## Explicit non-goals

- Protecting against a malicious host administrator or Docker daemon compromise.
- Running mutually hostile tenants on one kernel.
- Guaranteeing availability; there is no SLA and no HA control plane.
- Hiding infrastructure details from the operator (system endpoints are
  authenticated and org-scoped, but the operator is trusted).
- Legal compliance certification; see [COMPLIANCE.md](../COMPLIANCE.md).

## Re-audit — December 2026

This section records the review done for the encryption, recovery, resource and
release milestone. Each row names the evidence that exists today. A mitigation
without evidence is marked as unverified rather than assumed.

| # | Asset | Attacker capability | Attack path | Impact | Mitigation | Remaining risk | Evidence |
|---|---|---|---|---|---|---|---|
| 1 | Stored secrets | Read access to a database backup | Restore the dump elsewhere and read `value_enc` | Secret disclosure | AES-256-GCM, key outside the database, key version inside the ciphertext, context as additional data | A stolen key plus a dump is still readable | `TestLegacyCiphertextDecrypts`, `TestContextBindingRejectsReplay`, `TestCiphertextFromAnotherKeyringFailsSafely` |
| 2 | Stored secrets | Read access to the keyring file | Decrypt everything | Full disclosure | File mode 0600, directory 0700, atomic write, never in the database or a backup | Host root can read it; documented | `TestKeyringFileRoundTrip`; `scripts/backup.sh` excludes the key |
| 3 | Stored secrets | Ability to write one ciphertext row | Swap a ciphertext between rows | Wrong secret injected into an app | Context binding rejects the swap | None known | `TestContextBindingRejectsReplay` |
| 4 | Stored secrets | Ability to corrupt a row | Flip bytes | Silent wrong value | GCM tag verification, `ErrDecrypt`, no plaintext fallback | Availability of that one record | `TestTamperDetected`, `TestMalformedCiphertextRejected` |
| 5 | Stored secrets | Missing key version after a restore | Start the API with the wrong keyring | Data unreadable | Startup fails; `dockyard-keys verify` names the version and the record ids; API returns a generic 500 | Operator must find the right key | Runtime: API with only the old key returned 500 and left rows intact |
| 6 | Stored secrets | Rotation interrupted | Kill the process mid-pass | Mixed versions | Both versions readable; compare-and-set prevents overwriting a concurrent write; rerun resumes | None known | `TestKeyRotationMigratesRecordsAndIsResumable`, `TestRotationPreservesConcurrentUpdate` |
| 7 | Application data | Ability to delete a Docker volume | Remove the volume out of band | Data loss | Reconciliation reports `volume_missing` and never creates an empty replacement; the row survives | Data is gone unless a backup exists | `TestReconcileVolumesReportsMissingVolumeAndIsIdempotent` |
| 8 | Application data | A volume with forged labels | Mount or delete another installation's volume | Cross-installation access | Ownership requires instance, project and row labels; mismatch is reported and the volume is left alone | A root attacker can relabel anything | `TestReconcileVolumesReportsOrphanAndMismatchWithoutDeleting`, `volumeBinds` guard |
| 9 | Host | A malicious application image | Container escape | Host compromise | Docker defaults, no privileged mode, memory/CPU/PID limits | Shared kernel: not a hostile-tenant boundary | Unchanged; limits verified in `deploy.go` and `application.go` |
| 10 | Host | Build resource exhaustion | Huge build, many builds | Denial of service | Global and per-project concurrency, bounded queue, build timeout, disk gate | BuildKit does not enforce per-build memory or CPU | `TestBuildQueueIsFairAndPerProjectBounded`, `TestPressureClassification` |
| 11 | Host | Disk exhaustion | Fill the disk with builds | Failed builds, degraded host | `statfs` gate stops new builds at the critical threshold; nothing is deleted automatically | Other software can still fill the disk | Unit tests; a real full disk was not induced |
| 12 | Backup archive | Malicious archive | Path traversal, symlink escape | Write outside the target | Entry validation, absolute and `..` rejection, escaping symlink rejection, checksum first | None known | `volume_backup_test.go` (real Docker) |
| 13 | Release artifact | Compromised dependency | Vulnerable module in the binary | Varies | `govulncheck` in CI and in `scripts/release-check.sh`; SBOM per release | No image CVE scan locally; CI runs Trivy | 8 reachable findings were fixed by upgrading pgx and x/text; re-scan reports 0 |
| 14 | Release artifact | Tampered artifact | Swap a binary or SBOM | Supply-chain compromise | SHA-256 per artifact, image id and digest in the manifest | No signature (cosign) yet | `dist/release/manifest.json` |
| 15 | Tenant isolation | Authenticated user of another org | Guess a project or deployment id | Cross-tenant read | Every query scoped by organization; integration test with two orgs | No row-level security | `TestTenantIsolation` |
| 16 | Control plane | Stale lease after a crash | Duplicate deployment | Two containers for one project | Lease expiry, bounded retries, idempotency keys, reconciliation retires only terminal deployments | A duplicate container can exist briefly | `TestBuildQueueIsFairAndPerProjectBounded`, recovery paths in `maintenance.go` |

### Changes made in this re-audit

- `github.com/jackc/pgx/v5` v5.7.2 → v5.13.0 and `golang.org/x/text` v0.22.0 →
  v0.45.0, removing 8 reachable vulnerabilities (including a SQL-injection
  advisory in pgx's sanitizer path).
- The build image moved to `golang:1.27-alpine`; the five remaining findings were
  standard-library issues fixed in Go 1.27.5, and the scan is clean with that
  toolchain.
- `govulncheck`, SBOM generation and an image scan now run in CI.

### Accepted risks

| Risk | Reason | Compensating control | Review |
|---|---|---|---|
| No row-level security | Single-tenant-per-deployment model; every query is org-scoped | Integration test with two organizations | Revisit if Dockyard becomes multi-tenant SaaS |
| Shared kernel between applications | Docker is not a hostile-tenant boundary | Documented; operator is trusted | Permanent for this architecture |
| No 2FA | Not requested; adds an enrolment flow | Argon2id, rate limiting, CSRF | Revisit before exposing to the internet |
| No artifact signing | cosign is not part of the toolchain | Checksums and image digest in the manifest | Add when a registry is used |
| Image CVE scan only in CI | Trivy is not installed on the development host | CI job fails on HIGH or CRITICAL | Run locally before a release |

## Tenant isolation review — December 2026

### What was audited

Every store method and every authenticated handler that returns or changes
tenant-owned data: projects, deployments, services, containers, managed volumes,
secret environment variables, logs, build jobs, repair proposals, reconciliation
runs and drift, audit logs and administrative endpoints.

### A real leak, found and fixed

`GET /api/reconciliation`, `GET /api/infrastructure` (the `drift` field) and
`GET /api/drift` listed drift rows from **every** organization, and any
authenticated user can call them. Drift rows name projects, container names and
volume names.

- **Severity:** low data exposure, high embarrassment: the resource names of
  another tenant were readable, but no value, secret or file.
- **Fix:** `drift_reports.org_id` (migration `0013`), filled from the project at
  observation time. The three endpoints filter by the caller's organization.
  Installation-level rows (the Docker engine, a resource whose project was
  deleted) have `org_id IS NULL`, are counted as `counts.installation`, and are
  never listed to a tenant.
- **Verification:** `TestDriftIsScopedToTheOrganization` on real PostgreSQL: a
  drift created for organization A is absent from B's list and B's count, an
  installation-level row is listed to neither, and A still sees its own row.

### Queries reviewed and their enforcement

| Area | Enforcement | Test |
|---|---|---|
| Projects, deployments, services | `ProjectForOrg`, `DeploymentForOrg`, `ListProjects(orgID)` | `TestTenantIsolation` |
| Containers and metrics | `LiveContainers(orgID)`, `LatestMetrics` on org-scoped ids | `TestTenantIsolation` (indirect) |
| Secret environment variables | Only reachable through a project resolved by `ProjectForOrg`; values are decrypted per record | Runtime: acceptance script reads the secret through the API |
| Managed volumes | `ManagedVolumeForProject(projectID, id)`; the project is resolved first | `TestReconcileVolumesReportsOrphanAndMismatchWithoutDeleting` |
| Build jobs and worker paths | Deliberately installation-wide (a worker serves every tenant); they expose no tenant data over HTTP | worker tests |
| Repair proposals | `ProposalsForProject(projectID)`; the project is resolved first | proposal tests |
| Reconciliation and drift | `drift_reports.org_id`, filtered in every endpoint | `TestDriftIsScopedToTheOrganization` |
| Audit logs | `ListAuditLogs(orgID)` | `TestTenantIsolation` (indirect) |
| Backups | Scripts, operator-only, not reachable through the API | `volume_backup_test.go` |

### Row-level security: evaluated, not implemented

**Decision: no RLS in this milestone.** The reasons are concrete:

1. **Connection pooling.** `pgxpool` reuses connections. RLS needs a tenant
   context per transaction (`SET LOCAL`) and a guaranteed reset. A `SET` that
   leaks into the next borrower silently grants one tenant another's rows, which
   is worse than the current failure mode (a missing filter, caught by tests).
2. **One role for API and worker.** The worker legitimately reads and writes
   across all organizations. It would need a bypass role, and a bypass role is
   exactly what a compromised API process would try to reach.
3. **Administrative and migration paths** run as the table owner, which bypasses
   RLS unless `FORCE ROW LEVEL SECURITY` is used; enabling that breaks migrations.
4. **Partial coverage is misleading.** Policies on some tables and not others
   give the appearance of a boundary without the guarantee.

A correct implementation needs a dedicated database role per mode, a transaction
wrapper on every query, and a test that a missing context is denied. That is a
separate project, and it is listed as remaining work.

### Residual risk

A new query that forgets the organization filter exposes tenant data. The
controls are: the review above, the integration tests, and the rule that handlers
resolve the project or organization first and pass the id to the store. This is
mitigation, not a proven boundary.
