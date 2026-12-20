# Roadmap

This roadmap is Docker-centric and describes direction, not promised delivery
dates. Priorities are stated as **P0** (needed for safe general use), **P1**
(important for production operators or contributors), and **P2** (valuable but
not blocking). Items move between sections only when evidence exists, in the same
spirit as [IMPLEMENTATION_STATUS.md](IMPLEMENTATION_STATUS.md) and
[CHANGELOG.md](CHANGELOG.md).

Status meanings:

- **Completed** — implemented and backed by tests, integration evidence or a
  live verification recorded in the repository.
- **Planned** — agreed next work with a clear problem statement and expected
  value; not started or not complete.
- **Under consideration** — investigated or listed for future evaluation, with
  open design questions.

## Completed

These capabilities exist and have recorded verification. See
[IMPLEMENTATION_STATUS.md](IMPLEMENTATION_STATUS.md) and the linked documents for
scope, gaps and evidence.

- Email/password authentication, sessions, CSRF, login rate limiting and
  first-run administrator registration.
- Projects from local repositories and HTTPS clone URLs, build detection for
  Dockerfile/Go/Node/Python, BuildKit builds and persisted streamed logs.
- Container lifecycle with CPU, memory and PID limits, HTTP health checks,
  zero-downtime promotion, rollback and runtime restart/stop actions.
- Edge routing on `*.localhost` with health-aware target selection and request
  metrics, plus container CPU/memory/network/PID samples.
- Multi-service applications with dependency graph, per-service views, Compose
  import and verified per-service failure attribution.
- Managed persistent volumes with ownership labels, mount versioning and safe
  backup/restore scripts.
- Deployment intelligence: repository inspection, preflight, structured
  diagnosis with evidence, bounded safe remediation and recovery status.
- Policy-driven reconciliation, drift classification and approved infrastructure
  repair for a missing project network.
- Resource governance: fair, bounded build queue, disk-pressure admission gate
  and measured build-cache inventory and reclamation.
- Versioned secret encryption and master-key rotation with `dockyard-keys`.
- Database backup/restore with checksums, row-count manifests and restore
  verification, plus separate managed-volume backup/restore.
- Production container installation in `deploy/` and a production Compose
  acceptance suite.
- Supply chain checks: `govulncheck`, Trivy image and frontend scans, CycloneDX
  SBOM, Cosign signing and verification, and an end-to-end release gate.
- Bootstrap Go version handling: `scripts/bootstrap.sh` reads the required
  version from `go.mod`, rejects an older `GO_VERSION`, reuses a valid system Go
  or `.toolchain/go`, and otherwise installs Go 1.27.5 into `.toolchain/`.

## Planned

### 1. TLS and custom domains

- **Problem:** Dockyard has no TLS listener and routes only on
  `<project>.<DOCKYARD_PUBLIC_HOST>`; operators must run a separate TLS
  terminator and cannot attach verified custom domains.
- **Objective:** Keep TLS termination outside the core where documented, or add a
  supported integration path, and add custom-domain verification and routing for
  the edge proxy.
- **Value:** A supported, documented HTTPS path for operators and fewer manual
  proxy rules for application domains.
- **Dependencies:** The existing edge proxy routing model; the `domains` table
  (present but unused); a certificate lifecycle decision (external terminator
  vs. ACME); updated threat model and security assessment for the TLS boundary.
- **Priority:** P1.
- **Starting points:** [ARCHITECTURE.md](ARCHITECTURE.md),
  [docs/PRODUCTION_INSTALLATION.md](docs/PRODUCTION_INSTALLATION.md),
  [docs/THREAT_MODEL.md](docs/THREAT_MODEL.md).

### 2. Worker heartbeat and visible liveness

- **Problem:** An idle worker has no heartbeat row, so the settings page cannot
  show that a worker is online without a recent build. Lease state is the only
  liveness signal.
- **Objective:** Add a worker heartbeat row and show lease and worker liveness
  accurately in the dashboard and diagnostics.
- **Value:** Operators can distinguish a quiet worker from a dead one, and
  maintenance and capacity views become easier to trust.
- **Dependencies:** Worker maintenance loop, `platform_settings` or a new worker
  liveness table, lease handling and diagnostics output.
- **Priority:** P1.
- **Starting points:** `internal/worker`, `internal/store`, `internal/api/diagnostics.go`.

### 3. Scheduled backup examples, retention and volume metadata

- **Problem:** Backup scripts work, but there is no timer example, no retention
  policy and no database record of volume backup manifests. Operators must wire
  cron or systemd themselves.
- **Objective:** Document a verified cron/systemd timer example, add safe
  retention for old archives, and decide whether volume backup manifests should
  update `last_backup_at` in the database.
- **Value:** Reduced risk of missing or silently failing backups, and an
  operator-visible backup age in the Storage tab.
- **Dependencies:** `scripts/backup.sh`, `scripts/restore.sh`,
  `scripts/volume-backup.sh`; backup manifest format; diagnostics backup-age
  check already reads the backup directory.
- **Priority:** P1.
- **Starting points:** [docs/BACKUP_AND_RESTORE.md](docs/BACKUP_AND_RESTORE.md),
  [docs/DIAGNOSTICS.md](docs/DIAGNOSTICS.md).

### 4. Repository access without SSH deploy keys

- **Problem:** SSH repository URLs are unsupported; only local paths and HTTPS
  clone URLs work. Private repositories require credentials embedded elsewhere.
- **Objective:** Add SSH deploy keys and/or GitHub App installation tokens with
  scoped storage, safe key handling and clear failure diagnostics.
- **Value:** Private repositories can be deployed without putting long-lived
  credentials in URLs.
- **Dependencies:** Credential storage using the existing secrets envelope;
  repository connection UI/API; build workspace cloning; clone-failure diagnosis
  codes; security assessment update.
- **Priority:** P1.
- **Starting points:** `internal/github`, `internal/worker` clone path,
  [docs/SECURITY_ASSESSMENT.md](docs/SECURITY_ASSESSMENT.md).

### 5. Troubleshooting guide for diagnosis codes

- **Problem:** The diagnosis engine emits stable codes with evidence, but there
  is no operator-facing index that maps each code to meaning, next action and
  relevant configuration.
- **Objective:** Add a troubleshooting guide for all diagnosis codes and link it
  from README and deployment-intelligence docs, without claiming fixes that do
  not exist.
- **Value:** Faster operator recovery and fewer support questions.
- **Dependencies:** Code constants and evidence fields in `internal/diagnose`;
  existing docs for deployment intelligence, preflight and DIR v2.
- **Priority:** P2.
- **Starting points:** `internal/diagnose/diagnose.go`,
  [docs/DEPLOYMENT_INTELLIGENCE.md](docs/DEPLOYMENT_INTELLIGENCE.md),
  [docs/CONTRIBUTOR_ISSUES.md](docs/CONTRIBUTOR_ISSUES.md).

### 6. CI coverage and contributor checks

- **Problem:** The workflow does not yet check Markdown links or Mermaid syntax,
  shell script syntax, or cover routers, handlers and admin endpoints with tests.
- **Objective:** Add lightweight docs and shell checks to CI, and add tests for
  routers, handlers and admin endpoints.
- **Value:** Fewer broken docs and regressions, and clearer feedback for
  contributors.
- **Dependencies:** GitHub Actions workflow; existing docs and scripts; Go test
  patterns.
- **Priority:** P2.
- **Starting points:** [docs/CONTRIBUTOR_ISSUES.md](docs/CONTRIBUTOR_ISSUES.md),
  `.github/workflows/ci.yml`.

## Under consideration

### PostgreSQL row-level security and external security review

- **Problem:** Tenant isolation is application-enforced; the security assessment
  records RLS as FAIL (an accepted residual risk), and there has been no
  independent security review.
- **Objective:** Evaluate RLS with per-request database roles and an external
  review, or document why application scoping remains the chosen boundary.
- **Value:** Stronger defense in depth for organizations that need more than the
  trusted single-operator model.
- **Open questions:** Connection pooling, the cross-tenant worker role,
  migrations, and the compatibility impact on existing queries.
- **Priority:** P2.
- **References:** [docs/THREAT_MODEL.md](docs/THREAT_MODEL.md),
  [docs/SECURITY_ASSESSMENT.md](docs/SECURITY_ASSESSMENT.md).

### Quotas and a distributed rate limiter

- **Problem:** Rate limiting is in-memory and per process, and there are no
  per-user or per-organization quotas.
- **Objective:** Add bounded quotas and a rate limiter that survives restarts or
  shared API processes.
- **Value:** Predictable resource use on shared or busier instances.
- **Open questions:** Whether PostgreSQL is sufficient or a separate store is
  justified; quota units (builds, storage, requests).
- **Priority:** P2.
- **References:** `internal/api`, [docs/RESOURCE_MANAGEMENT.md](docs/RESOURCE_MANAGEMENT.md).

### Prometheus exposition and OpenTelemetry traces

- **Problem:** Metrics and audit data are in PostgreSQL and queryable through the
  API, but there is no `/metrics` endpoint and no distributed tracing.
- **Objective:** Add optional Prometheus exposition and OpenTelemetry tracing
  without adding mandatory runtime dependencies to the default deployment.
- **Value:** Operators can integrate Dockyard with existing monitoring.
- **Open questions:** Cardinality limits, metric naming, privacy of labels, and
  whether an exporter sidecar is preferable to in-process exposition.
- **Priority:** P2.
- **References:** [ARCHITECTURE.md](ARCHITECTURE.md), `docs/API.md`.

### Multi-node scheduling and microVM isolation

- **Problem:** Dockyard is single-host, and Docker containers share the host
  kernel, so it is not a hostile multi-tenant boundary.
- **Objective:** Explore scheduling across nodes and an isolation option
  (microVM or dedicated nodes) for untrusted tenants.
- **Value:** Scale beyond one host and support stronger isolation where needed.
- **Open questions:** Networking and storage across nodes, build placement,
  route propagation, operational complexity and threat model changes.
- **Priority:** P2 (large architectural change; not started).
- **References:** [ARCHITECTURE.md](ARCHITECTURE.md),
  [IMPLEMENTATION_STATUS.md](IMPLEMENTATION_STATUS.md).

### Email delivery, password reset, 2FA and SSO

- **Problem:** No email delivery, self-service password reset, 2FA or SSO/SAML.
- **Objective:** If needed by operators, add an optional email provider and
  account recovery, then evaluate 2FA and SSO.
- **Value:** Safer account recovery and authentication options beyond a single
  operator password.
- **Open questions:** Provider integration, secrets handling, recovery flows and
  the impact on the supported deployment model.
- **Priority:** P2.
- **References:** [IMPLEMENTATION_STATUS.md](IMPLEMENTATION_STATUS.md),
  [docs/SECURITY_ASSESSMENT.md](docs/SECURITY_ASSESSMENT.md).

### GitHub integration end-to-end verification

- **Problem:** GitHub OAuth, repository/branch listing and live webhooks are
  implemented but not exercised end to end because no credentials were
  configured. They are marked NOT TESTED.
- **Objective:** Verify OAuth, branch listing and webhook delivery against a test
  GitHub App or OAuth app, including signature and replay checks, and record the
  evidence.
- **Value:** Removes an unverified integration path from the release.
- **Dependencies:** A disposable GitHub OAuth app and webhook secret supplied by
  a maintainer; no real credentials committed.
- **Priority:** P1 when credentials are available.
- **References:** [IMPLEMENTATION_STATUS.md](IMPLEMENTATION_STATUS.md),
  [docs/DEPLOYMENT_INTELLIGENCE.md](docs/DEPLOYMENT_INTELLIGENCE.md).
