# Changelog

All notable changes to Dockyard. The project is pre-1.0 and follows a
hand-maintained changelog rather than generated release notes.

## [Unreleased] — release hardening

See `docs/BUILD_CACHE.md`, `docs/RELEASE_SIGNING.md`, `docs/DIAGNOSTICS.md` and
`docs/UPGRADING.md` for the procedures and the evidence of each item.

### Added

- Build-cache inventory read from `/system/df` (`GET /api/system/build-cache`),
  with per-record size, last use, in-use/shared flags, unknown values kept
  distinct from zero, and a measured reclamation (`POST
  /api/system/build-cache/reclaim`) that previews the eligible set, keeps an
  operator budget, deletes only records the engine reports as unused and
  reports bytes measured before and after, never the engine's own claim. Cache
  records carry no project ownership, so the action is installation-level and
  admin-only.
- Key-based Cosign signing and verification of a canonical release statement
  (`scripts/release-statement.sh`, `sign-release.sh`, `verify-release.sh`). The
  statement binds the image digest, commit, SBOM checksums and scan results;
  verification checks the signer identity, digest and statement checksum and
  `DOCKYARD_REQUIRE_SIGNATURE=1` makes a production release fail closed.
- Drift detectors for container image mismatch (immutable image id), network
  attachment (network, DNS aliases, unexpected attachments), stalled
  deployments (age with a progressing-state exemption) and expired job leases
  (database clock), plus policy entries. Wrong image and wrong network remain
  manual-only because no verified executor exists.
- `GET /api/system/diagnostics` for administrators: Docker and PostgreSQL
  reachability, queue depth, worker leases, the last reconciliation pass, disk,
  backup age and release evidence, each with an explicit unavailable reason.

### Changed

- `GET /api/system/info` is administrator-only; it no longer exposes host disk,
  memory and pool values to ordinary members.
- The Go module and image builder use Go 1.27.5. Go 1.27.4 had five reachable
  standard-library vulnerabilities (`govulncheck`).
- The release manifest and signed statement now record `build.go_version` and
  `build.platform`, read from the built API binary with `go version -m`. The
  statement check fails when a required identity or build field is empty.

### Fixed

- Infrastructure repair proposals recorded by reconciliation no longer carry a
  deployment id. A `network_missing` finding from a live deployment now appears
  in `GET /api/infrastructure/repair-proposals` and on the Infrastructure page
  instead of being hidden from the list and left out of duplicate detection.

### Verified

- Full signed release gate against this tree, including build-cache inventory
  and diagnostics steps; the production acceptance suite passed on `a368c99`
  before the gap-closing changes.
- Upgrade rehearsal from `2da6501` (schema `0014`) to this tree (schema `0015`):
  login, project, volume association, secret decryption and a new deployment
  survived; the backup restored into a separate database with matching rows.
- Image-to-image upgrade rehearsal in a disposable Docker-in-Docker stack: the
  `2da6501` image swapped to the candidate image, schema `0014` to `0015`,
  login, project, volume and redacted secret survived, a new deployment was
  accepted, the proxy served the application and diagnostics answered. The
  backup restored into a separate database with matching row counts and the
  stored secret decrypted with the same key.
- Disposable Docker daemon restart: readiness reported `degraded` with Docker
  unreachable, `docker_unavailable` was recorded and closed by verified
  re-observation, the managed volume kept the same marker checksum, a running
  deployment failed with its exit reason instead of staying `RUNNING`, and a
  build interrupted by the restart failed with the lease-expired reason while
  its replacement deployment reached `RUNNING`.
- Browser-tested infrastructure repair approve and execute (`network_missing`
  recreated and verified) and build-cache confirmation and measured reclamation
  (80.1 MiB reclaimed, volumes, images and containers intact) against the
  disposable engine.
- Trivy vulnerability database refreshed on 13 December 2026
  (`UpdatedAt 2026-12-13T07:11:10Z`); the manifest records the database
  timestamp used by the scans.

## [Unreleased] — drift inventory closed for this installation

See `docs/RECOVERY_AND_RECONCILIATION.md` §8.1 for the evidence and the exact
commands.

### Changed

- `fe-test`, `fe-test2`, `fe-test3` were removed. They were hand-made, stopped,
  unmounted containers with no `dockyard.project` label and no database row, left
  behind after the deployment they copied a label from had already failed.
- `dockyard-git-lifecycle-two-7-web` and
  `dockyard-vol-git-lifecycle-two-app-data` are kept. The container is running,
  the volume holds data, and no project row exists, so Dockyard cannot prove
  ownership and does not delete either.
- One real reconciliation pass then closed the three reports by verified
  re-observation: 5 open drifts → 2, both `manual_required`.

## [Unreleased] — Docker engine recovery

See [docs/DOCKER_RECOVERY.md](docs/DOCKER_RECOVERY.md). A real daemon restart is
still untested; the document names the gap and the procedure.

### Added

- Bounded retry with exponential backoff and jitter for Docker reads only:
  4 attempts, 100 ms base, 2 s cap, cancelled by the request context. Writes are
  attempted once, so a non-idempotent change is never repeated blindly.
- `docker.IsUnavailable`: transport errors and `5xx` mean "the engine did not
  answer"; `404` means "the resource does not exist". The two can never both be
  true, so an outage can no longer look like an empty engine.

### Verified

- `TestReadRetriesUntilTheEngineAnswers`, `TestWriteIsNotRetried`,
  `TestUnavailableEngineIsNeverAnEmptyResult`, `TestNotFoundIsNotAnOutage`,
  `TestServerErrorIsRetriedThenReported`, `TestRetryStopsWhenTheContextEnds`.
- `TestReconcileTreatsAnUnreachableEngineAsAnOutage`: a real reconciliation pass
  against a socket that does not exist, with real PostgreSQL. The pass reports
  `ok=false`, `docker_available=false`, attempts no repair, leaves the seeded
  drift open, and records `docker_unavailable` as manual installation drift.

### Not verified

- Docker daemon restart, worker kill during a deployment, and volume survival
  across a daemon restart. These need root on a disposable host. The procedure
  and the expected result are in `docs/DOCKER_RECOVERY.md` §6.

## [Unreleased] — infrastructure repair proposals

The existing immutable proposal is now able to name a resource instead of a
deployment. There is still one approval authority and one proposal table. See
[docs/REPAIR_PROPOSALS.md](docs/REPAIR_PROPOSALS.md).

### Added

- `migrations/0014_infrastructure_proposals.sql`: a proposal may have no
  deployment, and records its subject, tenant scope, observed-state fingerprint,
  preconditions, risk, execution attempts and idempotency identity. The
  immutability trigger now compares nullable columns safely and covers the new
  fields. A partial unique index prevents a duplicate open proposal for one
  subject.
- `internal/repair`: the verified executor for a missing project network. It
  proves ownership labels, refuses a foreign resource, creates nothing if the
  network already exists, and verifies the created network by inspecting it.
- `POST /api/repair-proposals/{id}/execute`: a separate authority from approval.
  It revalidates the workspace, the hash, the expiry and the observed state, then
  claims the execution with a single conditional update. A second or stale
  caller gets `409`.
- `GET /api/infrastructure/repair-proposals`: tenant-scoped list of
  non-deployment proposals.
- A real network detector. `network_missing` and `network_mismatch` were policy
  codes with no detector before; the pass now compares every live application
  deployment's network with the engine and checks its ownership labels.
- Dashboard: an *Infrastructure repairs* card on the Infrastructure page with
  Approve and Execute, showing attempts, status and the last error.

### Fixed

- A legacy raw key file whose random bytes began or ended with whitespace failed
  to load: `LoadKeyring` trimmed the file before checking its length. The raw
  length is now checked first, so a valid 32-byte key is never corrupted.

### Verified

- `TestInfrastructureRepairProposalLifecycle`: real PostgreSQL and real Docker.
  Execution is refused before approval, approval changes nothing, a stale
  fingerprint is refused, a concurrent claim is refused, the network is created
  and its labels verified, the proposal cannot execute twice, and another
  organization cannot resolve the project or list the proposal.
- `TestFailedExecutionIsNotASuccess`: a verification failure sets no verified
  timestamp and keeps its reason.
- `TestLegacyProposalHashIsUnchangedBySubjectFields`: legacy stored proposals
  still verify.
- `TestExecutorCoverage`, `TestNetworkCodesNeedApprovalOrManualReview`: the
  executor set and the network policy are locked by test.

## [Unreleased] — tenant isolation

### Fixed

- `GET /api/reconciliation`, `GET /api/infrastructure` (the `drift` field) and
  `GET /api/drift` returned drift from every organization to any authenticated
  user. Drift rows name projects, containers and volumes. `drift_reports.org_id`
  now scopes them; installation-level rows are counted, never listed to a tenant.
- Verified with `TestDriftIsScopedToTheOrganization` on real PostgreSQL.

### Documented

- `docs/THREAT_MODEL.md`: the audit of tenant-scoped queries, the leak above, and
  a decision not to use PostgreSQL RLS with the reasons (connection pooling,
  cross-tenant worker role, migrations) and the residual risk.

## [Unreleased] — complete image and frontend vulnerability scanning

The release gate now scans the artifact, not only the Go module graph. See
[docs/RELEASE_PROCESS.md](docs/RELEASE_PROCESS.md).

### Added

- Trivy image scan at HIGH and CRITICAL with unfixed findings included, in
  `scripts/release-check.sh` and in CI.
- Trivy filesystem scan of the committed `web/bun.lock`, dev dependencies
  included, in `scripts/release-check.sh` and in CI.
- `image_scan_high_critical`, `frontend_scan_high_critical` and `trivy_version`
  in the release manifest. A scanner that does not run is recorded as `not_run`,
  never as `pass`.
- A stated severity policy: CRITICAL and HIGH block the release, MEDIUM and LOW
  are recorded and reviewed.

### Fixed

- 11 HIGH findings in `golang.org/x/crypto` v0.33.0 in the shipped binaries:
  upgraded to v0.61.0. `govulncheck` had reported them as unreachable, which is a
  different question from "the artifact contains a vulnerable library".
- The runtime base image moved from end-of-life `alpine:3.20` to `alpine:3.22`,
  and the runtime stage runs `apk upgrade --no-cache` to take the current patch
  level. This removed 7 HIGH OS findings in busybox, libcrypto3 and libssl3.

### Verified

- `scripts/release-check.sh` with Trivy 0.77.0: image
  `sha256:6c388652312b4d43da34d667efe844e2a5413d2942fc63c9ed6ae49483f60678`, 0
  HIGH/CRITICAL in the image, 0 in 9 lockfile packages, `govulncheck` 0 reachable,
  exit 0.
- The gate was exercised in both directions: `alpine:3.20` exits 1 with HIGH
  findings, the current image exits 0.

## [Unreleased] — policy-driven reconciliation

Reconciliation now separates detection from repair and classifies every drift
with a repair policy. See
[docs/RECOVERY_AND_RECONCILIATION.md](docs/RECOVERY_AND_RECONCILIATION.md).

### Added

- `internal/reconcile`: the drift taxonomy (stable codes, severity, policy class,
  recommended action) and the decision function. An unknown code is manual only.
- `migrations/0012`: drift code, class, status, observation counter and manual
  reason; one open row per condition enforced by a partial unique index; per-pass
  drift and repair counts; `reconcile_leases` for one pass at a time.
- Staged pass: observe, compare, classify, record, repair, verify, summarise.
  Detection no longer changes infrastructure.
- Drift lifecycle: `open`, `awaiting_approval`, `manual_required`, `resolved`,
  `verification_failed`. A resolved row is never reopened; a returning condition
  is a new occurrence and keeps the earlier history.
- `docs/RECOVERY_AND_RECONCILIATION.md`: taxonomy, policy, lifecycle, concurrency
  and the December drift audit.

### Fixed

- A route with no target (`deployment_id IS NULL`) was reported as
  `route_unavailable`, which marked three healthy projects as outages. It is the
  normal state before a first deployment; the detector no longer reports it.
- The pass treated a Docker list error as "every container is gone". An
  unavailable engine now resolves nothing and records `docker_unavailable`.
- `GET /api/reconciliation` reports `state` (`healthy`, `degraded`, `failed`,
  `unknown`), the reason, and counts by class, separately from `last.ok`.

### Verified

- `TestDriftLifecycleIsDeduplicatedAndClassified` and
  `TestReconcileLeaseExcludesConcurrentWorkers` pass on real PostgreSQL; the
  policy unit tests pass.
- Runtime, development database with real Docker: 8 open drifts → 5; the 3 route
  false positives are gone; the 5 remaining are orphan containers and an orphan
  volume held for manual action. `GET /api/reconciliation` returned
  `state=degraded`, `counts.manual_required=5`, `last.docker_available=true`.

### Not done

- Approval-required repairs have no executor: they are recorded as
  `awaiting_approval` and change nothing.
- Network, wrong-image, stalled-deployment and job-lease detectors are classified
  but not implemented.

## [Unreleased] — complete production acceptance suite

`scripts/acceptance.sh` runs the production Compose stack end to end and fails on
the first wrong result. See the run log in the milestone report.

### Added

- `scripts/acceptance.sh`: clean install and health checks; first administrator
  and closed registration; a real Git repository over HTTP; a project, a managed
  volume and a service; deploy v1, redeploy v2 and rollback with the volume
  marker intact and exactly one container running; a secret written and read
  back while the stored ciphertext stays encrypted and the listing stays masked;
  master-key rotation with the ciphertext moving from version 1 to version 2 and
  the value still readable; a worker restart in the middle of a deployment; a
  reconciliation pass; a database backup, restore into an isolated database and
  decryption of the restored rows; a volume backup and restore into a new managed
  volume with the source unchanged; then teardown, including the application
  containers and managed volumes that Compose does not own.
- The run restores the operator keyring it rotated and refuses to run under the
  production Compose project name.

## [Unreleased] — SBOM and release vulnerability scanning

Every release now produces a CycloneDX SBOM for the Go modules, the dashboard
packages and the production image, and a reachable-vulnerability scan gates the
build. See [docs/RELEASE_PROCESS.md](docs/RELEASE_PROCESS.md) and the re-audit in
[docs/THREAT_MODEL.md](docs/THREAT_MODEL.md).

### Added

- `scripts/sbom.sh`: three CycloneDX 1.5 documents from `go list -m`, the
  dashboard lockfile and `apk info` inside the image. No component is invented.
- `scripts/release-check.sh`: formatting, build, vet, unit tests, dashboard,
  compose config, image build, SBOM, `govulncheck`, checksums and a manifest with
  the image id and digest.
- A `security` CI job: `govulncheck`, image build, SBOM, Trivy scan at HIGH and
  CRITICAL, SBOM artifact upload.
- `docs/RELEASE_PROCESS.md` and a dated re-audit section in
  `docs/THREAT_MODEL.md` with evidence per threat and the accepted risks.

### Fixed

- `govulncheck` found 8 reachable vulnerabilities. `github.com/jackc/pgx/v5`
  moved from v5.7.2 to v5.13.0 and `golang.org/x/text` from v0.22.0 to v0.45.0.
  The build image moved to `golang:1.27-alpine` for the standard-library fixes.
  The re-scan with Go 1.27.5 reports 0 reachable vulnerabilities.

### Verified

- `scripts/release-check.sh` completed: image
  `sha256:a43500532e6a6026e5f2a5ffc7815a1c319ab24460c8cf8123dc54f4f09000b6`,
  SBOMs with 20 Go modules, 9 frontend packages and 30 apk packages, checksums
  and a manifest.
- The image CVE scan was not run locally (Trivy is not installed); the CI job is
  configured and was not executed from this environment.

## [Unreleased] — resource governance and capacity reporting

Builds are scheduled fairly, the queue is bounded, and a full disk stops new
builds instead of failing them halfway. See
[docs/RESOURCE_MANAGEMENT.md](docs/RESOURCE_MANAGEMENT.md).

### Added

- Fair, bounded build scheduling in `Store.ClaimJob`: a project at its
  per-project limit is skipped, and the project with the fewest active builds is
  served first.
- `DOCKYARD_PROJECT_BUILD_CONCURRENCY` (default 1), `DOCKYARD_MAX_QUEUE`
  (default 50), `DOCKYARD_DISK_WARN_PERCENT` (85) and
  `DOCKYARD_DISK_CRITICAL_PERCENT` (95).
- Admission control: a full queue returns `409 queue_full` with the depth and
  the bound instead of growing without limit.
- Disk gate in the worker: a real `statfs` reading on the build root; at the
  critical threshold no new build is claimed and `disk_pressure` is reported.
- `build` block in `GET /api/infrastructure` and a Build capacity card on the
  Infrastructure page, with measured disk values and the configured bounds.
- `docs/RESOURCE_MANAGEMENT.md`, including the honest note that BuildKit does
  not enforce per-build memory or CPU limits.

### Verified

- `TestBuildQueueIsFairAndPerProjectBounded` (real PostgreSQL): with two queued
  builds for one project and one for another, the first two claims come from
  different projects, a third claim finds nothing while both are at their limit,
  and releasing a lease makes the queue claimable again.
- `GET /api/infrastructure` against a running API returned the configured bounds
  and a real disk reading (22.2% used, 782 GB free of 1.0 TB).

## [Unreleased] — control-plane recovery and reconciliation

Reconciliation now compares managed volumes as well as containers and routes,
records every pass, and reports the result through the API and the dashboard.
See [docs/RECOVERY_AND_RECONCILIATION.md](docs/RECOVERY_AND_RECONCILIATION.md).

### Added

- Migration `0011`: `reconcile_runs`, one row per pass with duration, result,
  what was checked and how many differences are open.
- `Worker.ReconcileOnce`: containers and routes (existing pass) plus managed
  volumes, then a recorded result. A missing volume is reported and never
  replaced with an empty one; an orphan or mislabelled volume is reported and
  never removed.
- `GET /api/reconciliation` and a Reconciliation card on the Infrastructure page.
- `docs/RECOVERY_AND_RECONCILIATION.md`.

### Fixed

- `docker.ListVolumes` sent label keys as volume filters, which the engine
  rejects with `invalid filter 'dockyard.managed'`. Labels now go in the `label`
  filter as `k=v` pairs.

### Verified

- With a worker running against a real database and the real engine, two passes
  20 seconds apart were recorded (46 ms and 54 ms, both ok) and the open
  difference count stayed at 21, so a repeated pass created nothing new.
- Integration tests with real Docker and PostgreSQL: a deleted volume is
  reported, its row survives, no replacement is created, three passes leave one
  report, restoring the volume closes it; an orphan volume and a volume labelled
  by another installation are reported and left in place.

## [Unreleased] — versioned encryption and master-key rotation

Secrets can now be re-encrypted under a new master key without downtime, and a
missing key fails closed instead of leaving data unreadable or exposed. See
[docs/SECRETS_MANAGEMENT.md](docs/SECRETS_MANAGEMENT.md).

### Added

- Ciphertext envelope `\x89DKY | format | key version | nonce | ciphertext`.
  The key version travels with the record, so it survives a backup and restore.
  Records written before this change (`nonce||ciphertext`) still decrypt as key
  version 1; there is no plaintext fallback.
- `internal/secrets/keyring.go`: a keyring with one active key and any number of
  older keys. The original single-key file loads as version 1, so existing
  installations keep working.
- `internal/store/keys.go`: version counts, a bounded compare-and-set
  re-encryption pass, and a full decrypt verification.
- `cmd/dockyard-keys`: `status`, `verify`, `add`, `rewrite`, `retire`. Rotation
  progress is recorded in `platform_settings`; no key material or plaintext is
  logged.
- `docs/SECRETS_MANAGEMENT.md`.

### Verified

- With a running API, a secret was written as version 1, rotated to version 2
  with the service restarted on the new keyring, read back unchanged, and a new
  secret was written as version 2. With only the old key the API returned a
  generic 500 and left the rows intact. Rotating back to version 1 restored the
  original single-key file as the only requirement.

## [Unreleased] — production git deployment lifecycle

A real Git repository was deployed, redeployed and rolled back through the
production Compose stack, with a managed volume attached throughout. The run
found and fixed two production defects.

### Fixed

- The production image installed `docker-cli` without `docker-cli-buildx`, so
  every BuildKit build failed with "BuildKit is enabled but the buildx component
  is missing or broken". `deploy/Dockerfile` now installs the plugin.
- The build heartbeat treated a job that had already finished as a lost lease
  and cancelled the deployment context. `Store.JobState` now distinguishes a
  completed job from a job owned by another worker, and the heartbeat returns
  quietly in the first case.

### Verified

- `v1` deployed from `http://…/app.git`, served `v1` through the proxy, wrote a
  marker into its managed volume. `v2` deployed, served `v2`, and the marker
  written by `v1` was still present. Rolling back to the `v1` deployment served
  `v1` again with the same marker and the same single Docker volume.

## [Unreleased] — application volume backup and restore

### Added

- `scripts/volume-backup.sh`: copies a managed volume through a read-only helper
  container, writes a `.tar.gz`, a `.json` manifest and a `.sha256`, and records
  whether the copy was `live` or `paused`. The archive is renamed from
  `.partial` only after the checksum exists.
- `scripts/volume-restore.sh`: verifies the checksum, lists every entry, refuses
  absolute paths, `..` segments and escaping symlinks, extracts to a host
  temporary directory, and refuses a non-empty target without `--overwrite`.
- Integration tests run both scripts against real Docker volumes: contents,
  file mode and symlink survive a restore, the source is unchanged, and corrupt,
  traversal and symlink-escape archives are refused with nothing written.
- [docs/BACKUP_AND_RESTORE.md](docs/BACKUP_AND_RESTORE.md) documents the
  consistency guarantee honestly: a live copy is crash-consistent, not
  application-consistent.

## [Unreleased] — managed persistent volumes

Applications can now keep data across redeployment, rollback and restarts.
See [docs/PERSISTENT_STORAGE.md](docs/PERSISTENT_STORAGE.md).

### Added

- Migration `0010`: `managed_volumes` and `platform_settings` (the stable
  installation identity used as an ownership label).
- `internal/storage`: volume name and mount-path rules, Docker name generation,
  and the ownership label names. The API and the worker share these rules.
- Docker client volume operations: create, inspect, remove and list by label.
- `GET/POST /api/projects/{id}/volumes`, `GET/DELETE /api/volumes/{id}`,
  `POST /api/volumes/{id}/attach` and `/detach`. Deletion needs the volume name
  as confirmation and is refused while a service mounts it.
- Volume mounts in `BuildConfig`, so they are versioned with the service and
  snapshotted into every deployment (a rollback reconnects the same volume).
- The worker resolves mounts before container creation and refuses a volume whose
  Docker labels do not name this installation, project and row. A missing volume
  fails the deployment instead of creating an empty one.
- A **Storage** tab on the project page: volumes, mounts, attachment state,
  create, attach, detach and confirmed delete. No fabricated size.

### Safety

- A second read-write mount of one volume is refused; read-only sharing is
  allowed.
- Host bind mounts, traversal paths and reserved paths are refused.
- Deleting a project keeps its volumes.

## [Unreleased] — backup and restore

### Added

- `scripts/backup.sh`: streams a custom-format `pg_dump` from the database
  container, verifies it with `pg_restore --list`, and writes a checksum and a
  manifest with row counts. The master key is deliberately not included.
- `scripts/restore.sh`: verifies the checksum, refuses an existing target and
  the live database unless `--in-place` is explicit, restores in one
  transaction, then prints the restored row counts.
- `TestRestoredSecretsDecrypt` (integration, opt-in) proves that ciphertext in a
  restored database decrypts with the operator's key and fails with another key.
- [docs/BACKUP_AND_RESTORE.md](docs/BACKUP_AND_RESTORE.md) with the verified
  results and the limitations (no volume backup, no scheduling or retention).

## [Unreleased] — production installation

Dockyard can now be installed as containers, without a Go or Bun toolchain on
the host. See [docs/PRODUCTION_INSTALLATION.md](docs/PRODUCTION_INSTALLATION.md).

### Added

- `deploy/compose.production.yml`: API, worker, edge proxy and PostgreSQL in one
  separate Compose project. Restart policies, health checks, bounded JSON logs,
  memory limits, loopback-only database, named `pgdata` and `build` volumes.
- `deploy/Dockerfile`: one image with the three Go binaries and the embedded
  dashboard. The dashboard is built with Bun in its own stage.
- `deploy/.env.production.example` and `deploy/generate-secrets.sh`, so an
  install has no default password and no implicit key.
- `GET /api/health/live` reports liveness only; `GET /api/health/ready` is the
  readiness alias that also checks PostgreSQL and Docker. `/api/health` is
  unchanged.
- `.dockerignore`, so host secrets and the local `.env` never enter a build
  context.
- [docs/UPGRADING.md](docs/UPGRADING.md).

### Verified

- The image builds, the four services become healthy, first-run registration
  creates an administrator and closes registration, secrets are stored as
  ciphertext and are not returned by the API, and a deployment runs through the
  containerised worker. Details and the unverified items are in
  [docs/PRODUCTION_INSTALLATION.md](docs/PRODUCTION_INSTALLATION.md).

## [Unreleased] — immutable repair proposals

An approval now names exactly one change, made against exactly one configuration
version. See [docs/REPAIR_PROPOSALS.md](docs/REPAIR_PROPOSALS.md).

### Added

- `repair_proposals` (migration `0009`): the evidence, the proposed change, the
  target configuration version and a hash of all of them. A trigger rejects any
  update to those columns, so a proposal cannot be rewritten after the operator
  has seen it.
- `internal/proposals`: the proposal hash, the configuration-version hash, and a
  state machine (`pending_approval` → `approved`/`rejected`/`expired`/`superseded`
  → `queued` → `executing` → `succeeded`/`failed`/`verification_failed`).
- `GET /api/projects/{id}/repair-proposals`, `GET /api/repair-proposals/{id}`,
  `POST /api/repair-proposals/{id}/approve`, `POST /api/repair-proposals/{id}/reject`.
- The repair proposal workspace in the deployment intelligence view, with the
  change, the short hash, the expiry, and Approve/Reject. The remediation table
  is now history only, so there is one decision surface.
- Proposals expire through the worker's maintenance loop.

### Changed

- **Repair proposals are the only approval authority.** The legacy
  `POST /api/deployments/{id}/remediations/{rid}/approve|reject` routes are
  adapters: they resolve the remediation to its proposal and delegate, and they
  answer `409 proposal_required` when no proposal is linked. They no longer
  apply a change, update a remediation row or queue a deployment themselves.
- **Expiry is enforced by the database clock.** `DecideProposal` requires
  `expires_at > now()`, so an overdue proposal cannot become approved even if
  the sweep has not run yet. The sweep is idempotent, writes an audit row per
  expiry and mirrors `expired` onto the remediation history.
- The intelligence payload no longer marks a remediation as approvable; the
  proposal is the decision surface.

### Fixed

- **A negative proposal TTL was silently ignored**, so an overdue proposal could
  be created without an expiry. Any non-zero TTL now sets `expires_at`.
- **A verified repair still said "manual intervention required"** on the failed
  deployment. The remediation now exposes the follow-up deployment that verified
  it, and a verified follow-up is reported as recovered.
- **A multi-service build recorded two diagnoses** (a log-only one and the
  investigated one) and reported "exit status 1". Only the investigated diagnosis
  is kept, and the message carries its root cause.
- **The dashboard crashed on an empty inspection report**: a stored report with
  `null` arrays blanked the page. The inspection panel now treats missing arrays
  as empty.
- **The page scrolled horizontally on narrow windows**: the visually hidden table
  caption escaped its scroll container, and the tab bar did not scroll.

## [Unreleased] — repository-aware build diagnosis

DIR now investigates the repository before it blames it. A build failure is
parsed, measured against the checkout, classified as a root cause with a
confidence level, and repaired only when the evidence proves the repair is safe.
See [docs/DIR_V2.md](docs/DIR_V2.md).

### Fixed

- **Generated Dockerfile repeated the service directory.** For a repository
  whose only application lived in `frontend/`, the generated Dockerfile copied
  `frontend/package.json` while the build context was already `frontend/`, so
  Docker reported `missing_source_file` and no repair existed. The renderer now
  emits context-relative paths, and that cause is classified as
  `generated_dockerfile_invalid` with an automatic regeneration.
- **Generated Dockerfiles were written into the checkout.** Both build paths now
  write them to the build workspace.

### Added

- `internal/buildlog`: BuildKit parser (steps, instructions, paths, stages, exit
  codes, error classes) with real captured output as test data.
- `internal/investigate`: context resolution, path measurement (file, directory,
  symlink, broken symlink, case mismatch, traversal), `.dockerignore`
  evaluation measured against Docker, and root-cause classification with
  confidence, evidence, alternatives and next action.
- Repairs: automatic `generated_paths_regenerated` and `build_root_corrected`,
  approval-required `dockerignore_exception` applied to the build workspace.
- `tests/fixtures/dir/`: twelve fixtures, each built with real Docker, with the
  expected diagnosis asserted by unit and integration tests.
- The failure card in the UI shows symptom, root cause, phase, service,
  confidence, repair policy, measured paths and a next-action panel.

## [Unreleased] — multi-service verification

Multi-Service Orchestration is now verified with real containers and real HTTP
requests. See [docs/MULTI_SERVICE_EVIDENCE.md](docs/MULTI_SERVICE_EVIDENCE.md).

### Fixed

- **Static frontend refused connections.** The stock nginx image cannot start
  with every capability dropped and a read-only root filesystem: its master
  cannot create or chown `/var/cache/nginx`. The generated image now runs as UID
  101 with its own config, listens on `0.0.0.0:80` and keeps every writable path
  under `/tmp`.
- **Edge route never resolved.** `RouteTargets` selected containers through an
  alias that did not exist, so every refresh failed and the edge answered 404.
  It now resolves the public service of the deployment.
- **Portless workers were probed on a port.** A worker image no longer exposes a
  port or an HTTP health check; readiness is liveness after the grace period.
- **Promotion could not start.** Application deployments now pass through
  `HEALTH_CHECKING` before `DEPLOYING`.
- **Automatic rollback could not be queued** for an application: a rollback no
  longer requires a deployment-level image when every service pins its digest.
  Manual application rollback had the same restriction removed.
- **Failure attribution** marks only the failing service `failed`; its siblings
  are `stopped` with the reason.
- **Compose re-import** updates compose-sourced services, uses `command:` as the
  start command, and picks the public service (static frontend first).
- **Legacy `build.sh` assumption** in the fixture documentation is gone; the
  version branches are reproducible with `examples/multi-service/versions.sh`.

### Added

- Services tab, service detail page (logs, metrics, health, configuration,
  history), per-service states in the deployment view, and configuration history
  in the dashboard.
- Regression tests: unprivileged static image, static port model, published-port
  mapping, and route resolution against the real database.

## [Unreleased] — 2026-12-09

Deployment Intelligence & Recovery. See
[docs/DEPLOYMENT_INTELLIGENCE.md](docs/DEPLOYMENT_INTELLIGENCE.md) for the report
and the evidence from real deployments.

### Added

- **Repository inspection** (`internal/intel`): per-service framework, manifest,
  lockfile, port, start command and health-route detection, nested-directory and
  monorepo analysis, and build plans for single services, existing Dockerfiles and
  a generated multi-stage frontend+backend image.
- **Preflight** (`internal/preflight`): structured findings with severity,
  evidence, root cause, proposed resolution, repair permission and verification;
  informational findings never block.
- **Structured diagnosis** (`internal/diagnose`): 30 build, runtime, health,
  infrastructure and security codes with persisted evidence, exit codes and
  signals.
- **Safe remediation** (`internal/remediate`): automatic repairs for Dockerfile
  path, nested service layout, port and health path, plus bounded transient
  retries; generated configuration requires approval; prohibited classes are
  refused; 3 attempts per deployment with exponential backoff and no repeated rule.
- **Recovery**: candidate verification before traffic switch, lease recovery that
  queues exactly one replacement, and remediation records linked to the deployment
  whose outcome verifies them.
- **APIs**: `GET /api/deployments/{id}/intelligence`, approve/reject remediation,
  `GET /api/intelligence/metrics`.
- **UI**: deployment-intelligence panel, diagnosis with evidence, remediation
  history, derived recovery status and a phased deployment timeline; an
  intelligence card with a window switch on the overview.
- Migrations `0006_deployment_intelligence.sql` and
  `0007_remediation_followup.sql`; fixtures in `examples/monorepo-split`,
  `examples/dockerfile-nested` and `examples/port-mismatch`.

### Fixed

- Dockerfile paths now resolve inside the repository checkout, and generated
  Dockerfiles are written to the build workspace instead of the checkout.
- Repaired retries and recreated projects no longer collide on the
  `containers.name` unique constraint.
- An approved repair is verified by the deployment it queues, and a worker-lease
  recovery is no longer marked failed by the failure that triggered it.

## [Unreleased] — 2026-12-06

End-to-end implementation and data-integrity audit; see [docs/AUDIT.md](docs/AUDIT.md)
for the measured evidence and remaining limitations.

### Added

- Infrastructure shows the container's real Docker restart count and exit code.
- Audit report with per-metric provenance, lifecycle trace, failure matrix,
  reconciliation mechanics, security/compliance status and remediation plan.

### Fixed

- **Drift lifecycle:** repaired `container_retired`, `route_stale`,
  `route_unavailable`, `container_exited`, `container_missing` and
  `container_orphan` reports were left open. They are now resolved when the
  observed condition disappears, on retirement, on successful promotion and on
  project deletion. Migrations `0004`/`0005` close the historical rows without
  deleting audit history.
- **Cancelled queue entries:** cancelling a queued deployment now closes its
  `build_jobs` row, so queue depth returns to zero instead of counting a job that
  can never run.
- **Failed-build provenance:** the checked-out commit SHA is persisted before the
  build starts, so failed and interrupted builds retain their SHA.
- **Rate-limit event flooding:** security events are coalesced to one per key and
  path per 60 seconds; a burst no longer writes thousands of identical rows.
- **SPA fallback:** unknown `POST` paths return 404 instead of 200 with the
  dashboard HTML (`POST /graphql` previously looked like a valid endpoint).
- **Repository Dockerfiles:** a Dockerfile shipped by the repository (or named
  in `build_config.dockerfile`) was passed to `docker build` as a relative path
  while the command runs in the workspace directory, so BuildKit reported
  `open Dockerfile: no such file or directory`. The path is now resolved inside
  the checkout, and a regression test covers relative, nested and absolute
  names.
- **Integration-test debris:** the suite removes its `itest-%` drift rows.

### Changed

- Security assessment item 9 records the reproducible CL/TE result (401 at the
  API, no second request) rather than the older 400 claim; item 11 now cites the
  dynamic spoofed-header test.

## [0.1.0] — 2026-12-06

First working vertical slice: build, deploy, route, observe, roll back.

### Added

- Go control plane (`dockyard-api`), execution plane (`dockyard-worker`) and edge
  proxy (`dockyard-proxy`), with PostgreSQL as the durable queue and state store.
- Email/password authentication with Argon2id, opaque sessions, per-session CSRF
  tokens, login and API rate limiting, audit and security events.
- Projects from local Git repositories; optional GitHub OAuth/webhook integration
  (not exercised without credentials).
- Build detection for Dockerfiles, Go, Node and Python; BuildKit image builds with
  persisted logs, commit metadata and image digests.
- Container lifecycle with CPU/memory/PID limits, health checks, runtime logs,
  restart and stop actions through durable runtime jobs.
- Deployment state machine with persisted transitions, events, cancellation and
  rollback by image reuse.
- Zero-downtime promotion: atomic traffic switch, one `RUNNING` deployment per
  project enforced by a partial unique index.
- Health-aware edge routing on `*.localhost`, per-request metrics and 503 for
  unavailable applications.
- Reconciliation (routes repaired, terminal containers retired, orphans reported),
  lease-based build recovery, stalled-deployment reaper and retention pruning.
- Dashboard (React/TypeScript, bundled with Bun): project list and detail,
  deployments, logs with SSE streaming and download, infrastructure, security,
  settings, about. Design-token system with dark and light themes.
- Six reproducible demo scenarios with assertions (`scripts/demo.sh`) and captured
  output in `docs/demo-output.txt`.
- Integration tests for tenant isolation, deployment idempotency, exclusive job
  claiming, promotion races and the database username constraint.
- Documentation: architecture, API, database, threat model, 20-item security
  assessment, 20-item compliance review, benchmarks, implementation status,
  privacy/cookie/terms templates, dependency inventory.

### Changed

- Replaced the planned Caddy/Traefik edge with a Go proxy so health-aware routing
  and request metrics are part of the product; TLS is consequently not implemented
  and is documented as such.
- Omitted Redis: PostgreSQL `SKIP LOCKED` leases cover queueing, recovery and
  idempotency.
- Used Server-Sent Events instead of WebSockets for one-directional log streaming.
- Dashboard built with Bun and hand-written CSS tokens instead of Vite + Tailwind,
  because no Node.js toolchain was installed and token parity is easier to audit.
- Raised `--faint` and `--border-strong` contrast tokens after a WCAG audit
  (captions 4.06→4.99 dark / 3.84→4.81 light; borders 1.6→3.32 / 1.67→3.17).
- CPU percentage is now measured between consecutive samples of the cumulative
  Docker counter instead of using `precpu_stats`, which one-shot stats can leave
  empty and which produced meaningless near-zero values.

### Fixed

- **Crash detection:** `state.Active` omitted `RUNNING`, so a killed container was
  noted repeatedly but the deployment never moved to `FAILED`. RUNNING is now
  active and `RUNNING → FAILED` is covered by a test.
- **Concurrent promotion:** two deployments could both end `RUNNING` because each
  promoted itself. Promotion is now a single transaction (project row lock,
  supersede, conditional RUNNING update, route switch) guarded by a partial unique
  index; losers are `SUPERSEDED`, and their containers are retired after commit.
- **Supersede rollback:** returning the "superseded" sentinel from inside the
  transaction rolled back the state change. The stale path now commits and reports
  afterwards.
- **Stalled deployments:** a worker death between container start and route switch
  left a deployment in `DEPLOYING` forever; a 5-minute reaper now fails it with a
  reason and retires its container.
- **Rollback SQL:** the rollback event used `+` for string concatenation, which
  PostgreSQL rejected as an ambiguous operator; corrected to `||` with a cast.
- **Route availability:** a route pointing at a failed deployment now returns 503
  instead of 404, and the edge cache expires within one second.
- **Rollback to the live deployment** is rejected with `409 already_live` and the
  action is no longer offered in the table for the currently serving deployment.
- **Container cleanup:** containers belonging to terminal deployments are retired
  during reconciliation, with an auditable drift record.

### Security

- Webhook HMAC verification, delivery-id replay protection and project resolution
  by repository id + branch.
- AES-256-GCM for environment values with context binding and an external key file.
- Strict CSP, `no-store` on API responses, HttpOnly/SameSite cookies, CSRF origin
  check, constant-time token comparison, dummy-hash login timing equalization.
- Ambiguous request framing is rejected at the API; the edge re-frames requests.
- Account deletion re-authenticates and cascades user-owned data; verified live.

### Known issues

See [IMPLEMENTATION_STATUS.md](IMPLEMENTATION_STATUS.md#known-defects-and-limitations)
and [docs/SECURITY_ASSESSMENT.md](docs/SECURITY_ASSESSMENT.md#residual-risks).
