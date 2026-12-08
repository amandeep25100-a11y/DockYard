# Deployment Intelligence & Recovery (DIR)

Dockyard used to answer a failed deployment with a state and a log link. DIR
makes it answer with an inspection of the repository, a typed diagnosis built
from real evidence, and — when the evidence is conclusive and the change is
reversible — a repair that is applied, re-verified and audited.

This document is the engineering report for that capability: what was added,
how it is wired into the existing lifecycle, what each rule may and may not
change, what was actually executed, and what is still missing.

Everything below was run against this repository's live Dockyard instance
(PostgreSQL in `dockyard-postgres`, Docker on the local engine, the edge proxy on
`127.0.0.1:8080`). The deployment numbers, image digests, status codes and metric
values quoted here are copied from those runs.

---

## 1. Architecture changes

The audit that preceded the work is in [AUDIT.md](AUDIT.md). DIR extends the
existing control plane instead of adding a parallel one:

| Concern | Before | Now |
|---|---|---|
| Repository understanding | `build.Detect` inspected the repository root only | `internal/intel` walks the tree, detects per-service frameworks and produces a build plan |
| Build definition | `build.DockerfileFor`, generated into the checkout | `internal/intel` renders into the build workspace only; a repository Dockerfile is never overwritten |
| Pre-build checks | none | `internal/preflight` returns structured findings with severities |
| Failure reporting | free-form `failure_reason` string | `internal/diagnose` classifies into a typed code with category, severity, evidence, stage |
| Retry | none | `internal/remediate` proposes at most one bounded repair per attempt |
| Verification | `HEALTH_CHECKING → RUNNING` | same promotion path, plus image verification, candidate re-probe before the switch, and remediation settlement |
| Audit | `deployment_events`, `audit_events` | plus `deployment_inspections`, `deployment_preflight`, `deployment_diagnoses`, `remediations` |
| Dashboard | deployments and logs | deployment intelligence, diagnosis, remediation history, recovery status, phased timeline |

`build.Detect` and `build.DockerfileFor` remain as thin adapters over
`internal/intel`, so existing callers and tests keep working while there is only
one detection engine.

### State machine

New states, all table-driven in `internal/state`:

```
QUEUED → CLONING → INSPECTING → PREFLIGHT → BUILDING → VERIFYING_IMAGE
       → IMAGE_READY → STARTING → HEALTH_CHECKING → DEPLOYING → RUNNING
```

and the failure/recovery branch:

```
BUILDING | PREFLIGHT | HEALTH_CHECKING → DIAGNOSING → REMEDIATION_PLANNED
        → REMEDIATING → BUILDING | STARTING → … → RUNNING (recovered)
```

`FAILED` stays terminal. A failed deployment is never rewritten into a success:
an approved repair queues a **new** deployment with the repaired configuration,
which keeps deployment history immutable.

`state.Phase()` maps every state to the phase the UI shows (inspect, preflight,
build, verify, start, health, route, recover), so the timeline and the state
machine cannot disagree.

### Where DIR hooks into the worker

| Stage | Hook |
|---|---|
| after checkout | `buildWithRemediation` → `intel.Analyze` |
| inspection | `onInspected` persists the report, derives the port/health path the application declares, runs preflight, and proposes a repository-level repair when one exists |
| build | `build.Run` reports typed `diagnose.Failure` values (build definition, context, dependency, compile, timeout) |
| candidate verification | `deployImage` diagnoses a failed candidate from its own log, proposes/authorises a repair, applies it, retries within budget |
| runtime | `observe.go` turns container exits into diagnoses |
| maintenance | `maintenance.go` records lease recovery as a remediation linked to the replacement deployment |

---

## 2. Database migrations

`migrations/0006_deployment_intelligence.sql`

- Widens the `deployments.state` CHECK constraint with the new states.
- `deployment_inspections` — the inspection report per deployment (JSONB payload,
  generator, timestamps).
- `deployment_preflight` — the preflight report per deployment.
- `deployment_diagnoses` — one row per classification: `code`, `stage`,
  `severity`, `summary`, JSONB payload.
- `remediations` — the audit trail: `rule`, `issue_id`, `status`
  (`proposed|applied|verified|failed|rejected|expired`), `automated`,
  `requires_approval`, `reason`, JSONB `evidence`/`changes`, `verification`,
  `generated_config`, `attempt`, `error`, `decided_by`, timestamps, and
  `applied_config`.
- Widened indices for stalled/interrupted scans.

`migrations/0007_remediation_followup.sql`

- `remediations.resolved_deployment_id` — the deployment whose outcome decides an
  approved repair. Approval queues a new deployment; without this link the repair
  could only be settled by the deployment that failed, so it stayed `applied`
  forever and the metrics counted it as unverified.
- Backfills existing approved rows by matching the applied configuration against
  the project's `RUNNING` deployment; ambiguous rows are left untouched.

Both migrations are additive. Existing projects, deployments, logs, routes and
containers are untouched; the 3 pre-existing live applications kept serving
throughout (verified below).

---

## 3. New modules

| Package | Responsibility |
|---|---|
| `internal/intel` | `Analyze` (files, per-service manifests, frameworks, ports, routes, env needs, secret-adjacent paths, nested Dockerfiles, monorepo layout), `Report.Plan` (single / dockerfile / composed / refuse), `RenderSingle`, `renderComposed`, `SystemPackages` |
| `internal/preflight` | `Assess` → findings with `id`, `rule`, `severity`, `component`, `evidence`, `root cause`, `resolution`, `repair permission`, `verification`; `Blocking()` treats `info`/`warning` as non-blocking |
| `internal/diagnose` | 30 typed failure codes across build/runtime/health/infrastructure/security, `Failure` error type, `Classify` (exit codes, signals, log patterns), `DetectListeningPort`, `AllCodes` |
| `internal/remediate` | `Propose`, `ProposeForRepository`, `Authorize`, `Apply`, the closed rule sets (`automatedRules`, `approvalRules`, `prohibited`), and the limits (`MaxAttempts = 3`, `MaxTransientRetries = 2`, `BackoffBase = 3s`, doubling) |
| `internal/store/intel.go` | Persistence for all five tables, `RuntimeLogTail`, `EnvKeys`, `RemediationBudget`, `SettleRemediations`, `SetRemediationFollowUp`, `IntelligenceMetricsForOrg` |

Supporting edits: `internal/state` (states + `Phase`), `internal/build` (typed
failures, `Dockerfile.dockyard` written into the workspace), `internal/worker`
(`build.go`, `deploy.go`, `observe.go`, `maintenance.go`), `internal/api`
(`intel_handlers.go`), `internal/store` (build-config snapshot updates, container
name lookups).

---

## 4. Detection

`intel.Analyze` reads only what is on disk after checkout:

- Node: `package.json` (dependencies, `scripts.start`/`scripts.build`,
  workspaces), lockfiles (`npm ci` when `package-lock.json` exists), framework
  packages (react, vite, next, express, nestjs).
- Python: `requirements.txt`, `pyproject.toml` (FastAPI, Flask, Django,
  uvicorn/gunicorn start command, port from the command).
- Go: `go.mod` (build + multi-stage static binary).
- Static: top-level `index.html` or a build script producing one.
- Docker: `Dockerfile`, `docker-compose.yml` (nested Dockerfiles are reported with
  paths relative to the checkout).
- Ports and health routes from `EXPOSE`, start commands, framework defaults and
  route decorators found in source.
- Environment variable names from hard `os.environ["X"]`/`process.env.X` reads,
  and secret-looking file paths — **names and paths only, never values**.

Every service carries its evidence strings, so the UI can show why a decision was
made rather than just the decision.

A Node package with no server dependency, no start script and a build script that
produces an `index.html` is classified as a static frontend (built, not run) and
reports no port or health route of its own.

### Monorepo handling

Directories are scanned (bounded depth, ignore rules for `node_modules`,
`.git`, vendor dirs). The outcome is one of:

| Plan | When |
|---|---|
| `dockerfile` | a Dockerfile exists at the configured path |
| `single` | exactly one buildable service, at the root or nested (the build root becomes that directory) |
| `composed` | one static frontend + one Python/Node backend, combined in a multi-stage image |
| `invalid` | the configured Dockerfile is missing or the configured start command cannot be derived |
| `unsupported` | two server processes, two static frontends, ambiguous roots, or an unsupported backend language for composition |

`composed` and any generated Dockerfile are gated: the deployment stops with
`preflight_blocked`, a `generated_configuration` proposal is recorded, and nothing
is built until an operator approves it. Approval writes
`build_config.architecture = "generated"` to the project and queues a new
deployment. The generated file lives in the build workspace as
`Dockerfile.dockyard`; the repository is never modified.

---

## 5. Preflight rules

`info` and `warning` findings never block. `recoverable`,
`requires_user_action` and `critical_security` do.

| Rule | Severity | Meaning |
|---|---|---|
| `missing_build_definition` | requires_user_action | no Dockerfile and nothing the generator can use |
| `dockerfile_path_invalid` | recoverable | the configured path does not exist in the checkout |
| `build_context_risk` | warning | the Dockerfile copies paths the build context may not contain |
| `missing_dependency_manifest` | requires_user_action | a service has no manifest/lockfile |
| `missing_lockfile` | warning | installation cannot be reproduced |
| `missing_start_command` | requires_user_action | a server service with no derivable start command |
| `unsupported_framework` | requires_user_action | detected, but no generator exists |
| `port_mismatch` | warning | configured port differs from the image's `EXPOSE` |
| `required_environment_variable` | requires_user_action | the source reads a variable that is not configured (names only) |
| `runtime_version_mismatch` | warning | manifest requires a runtime the base image does not provide |
| `invalid_health_path` | warning | health path is not a route the source declares |
| `health_path_unverified` | warning | no route could be verified; `/` will be probed |
| `multi_service_repository` | requires_user_action | more than one service; a composed plan or a split is required |
| `generated_configuration` | info | the build definition was derived from manifests |
| `secret_like_file` | critical_security | a credential-looking file is present in the checkout (path only) |

---

## 6. Failure taxonomy

30 codes in `internal/diagnose`, each with category, default severity and
evidence requirements:

- **Build** — `build_definition_missing`, `dockerfile_invalid`,
  `build_context_invalid`, `dependency_install_failed`, `dependency_not_found`,
  `compilation_failed`, `missing_source_file`, `unsupported_runtime`,
  `build_timeout`, `build_failed`.
- **Runtime** — `process_exited`, `invalid_start_command`,
  `missing_environment_variable`, `port_not_listening`, `application_crash`,
  `dependency_connection_failed`, `memory_exhausted`, `container_start_failed`.
- **Health** — `health_endpoint_incorrect`, `application_not_ready`,
  `connection_refused`, `health_http_error`, `startup_timeout`.
- **Infrastructure** — `docker_unavailable`, `container_missing`,
  `worker_lease_expired`, `image_unavailable`, `stale_route`,
  `desired_observed_divergence`, `promotion_conflict`, `disk_exhausted`,
  `network_transient`, `git_clone_failed`.
- **Recovery** — `preflight_blocked`, `remediation_exhausted`.
- **Security** — `unsafe_container_configuration`, `secret_exposure`,
  `unauthorized_action`.

Classification uses the exit code, the signal, Docker events and the captured
output, not string matching alone: the listening port is taken from the
container's own log line, an OOM kill from the exit status, a missing module from
the traceback. Every diagnosis persists the stage, the exit code, the signal and
the tail of the log it was derived from.

---

## 7. Remediation rules and limits

| Rule | Permission | Change | Evidence required |
|---|---|---|---|
| `dockerfile_path_resolved` | automatic | `build_config.dockerfile` → the nested Dockerfile found in the checkout | the configured file is absent, exactly one nested Dockerfile exists |
| `nested_service_configuration` | automatic | `build_config.build_root`/manifest → the single nested service | the root has no manifest, one nested manifest exists |
| `port_corrected` | automatic | `build_config.port` → the port the process reported | the container log states the listen address and it differs from the probe |
| `health_path_corrected` | automatic | `build_config.health_path` → a route the source declares | the probe returned 404/405 **and** the route exists in source |
| `transient_retry` | automatic | none (re-probe/re-build) | `network_transient`, `docker_unavailable`, `startup_timeout`; at most 2, 3s then 6s |
| `generated_configuration` | **approval** | the project's build configuration (architecture) | no Dockerfile + a repository it can compose or generate for |
| `worker_lease_recovery` | automatic | fails the interrupted deployment, queues one replacement | an expired build lease |

Prohibited classes (`internal/remediate.prohibited`) are refused before any rule
runs: compilation failures, unknown dependencies, exposed secrets, missing
environment variables, memory/disk exhaustion, unsafe container configuration,
authorisation failures, dependency outages and dependency-install failures. For
those the deployment fails with the evidence and asks for intervention; Dockyard
never touches application source, never invents a variable value, never disables a
health check or a security control, and never restarts or removes an unrelated
container.

Limits:

- 3 automatic repairs per deployment, counted from the `remediations` table, so a
  worker restart cannot refresh the budget.
- The same rule is never proposed twice: proposals are skipped when
  `RuleAttempts[rule] > 0`.
- Exponential backoff between attempts (`3s`, doubling).
- Every attempt is a row with reason, evidence, change, verification and outcome.
- A repair inside a deployment is settled by that deployment reaching `RUNNING`;
  an approved repair is settled by the deployment it queued (`0007`). Nothing is
  reported as verified before it runs.

Repairs applied automatically are recorded on the deployment's build-config
snapshot (the record of what was actually built), not written back to the project,
so the next deployment re-derives them from the repository. Only an approved
repair changes the project configuration, and the approval is audited.

---

## 8. Recovery and last-known-good protection

- **Worker crash / lease expiry** — `InterruptedDeployments` finds active
  deployments whose build job lease expired. The maintenance loop fails the
  deployment, records `worker_lease_recovery` and queues exactly one replacement
  (`IdempotencyKey: recover:<deployment>`). The repair is verified only when the
  replacement reaches `RUNNING`.
- **Stalled deployments** — `StalledDeployments` fails a deployment that has not
  progressed for 5 minutes after its build, retires its container and resolves the
  drift report.
- **Candidate failure** — the previous `RUNNING` deployment is never stopped until
  promotion commits. A failed candidate is discarded (`MarkContainerRemoved`) and
  the old route stays. Before the traffic switch the candidate is probed again; if
  it regressed, the switch does not happen.
- **Traffic switch** — `PromoteDeployment` supersedes the old deployment, marks the
  new one `RUNNING` and repoints the route in one transaction, guarded by the
  `deployments_one_running_per_project` unique index.
- **Rollback** — unchanged and still operator-triggered: it reuses an immutable
  image digest, refuses `409 already_live`, and records the reason in the new
  deployment. DIR does not roll back automatically, because a failed candidate has
  not replaced anything yet.

---

## 9. APIs

| Method | Path | Purpose |
|---|---|---|
| GET | `/api/deployments/{id}/intelligence` | One response with the deployment, inspection report, preflight report, diagnoses, remediations and a derived recovery status |
| POST | `/api/deployments/{id}/remediations/{rid}/approve` | Applies a proposed repair to the project configuration, records the decision and queues a new deployment |
| POST | `/api/deployments/{id}/remediations/{rid}/reject` | Records the refusal; the deployment stays failed and nothing is applied |
| GET | `/api/intelligence/metrics?window=24h\|7d\|30d\|all` | DIR metrics with an explicit window and provenance |

Both mutation routes require a session with write permission, a CSRF token and the
usual same-origin rules; the audit log records `deployment.remediation_approved`
and `deployment.remediation_rejected`. A read-only role gets `403
forbidden`.

The recovery status is derived, never optimistic: `diagnosing`, `awaiting
approval`, `repairing`, `rebuilding`, `verifying`, `recovered`,
`manual_intervention`, `healthy`. `recovered` requires `RUNNING` **and** a
verified repair.

---

## 10. UI

Existing charcoal/slate language, same sidebar, same tables. Added:

- **Overview → Deployment intelligence · last 24 h** card: success rate, average
  build, repairs verified/attempted, average recovery, worker recoveries, pending
  approvals, top failure category, provenance line, and a window switch
  (24 h / 7 d / 30 d / all).
- **Project → Intelligence** tab: recovery status, failure diagnosis with evidence
  and log lines, inspection result (mode, monorepo, services with frameworks,
  manifests, commands, port, health route), generated configuration with its
  provenance, preflight findings with repair permission, remediation history
  (detected problem, change, reason, timestamps, verification, approval), and the
  phased timeline from inspection to routing.

The screenshot below is the panel of the real `Monorepo Split #2` deployment:
composed plan, both services, the generated `Dockerfile.dockyard`, the info
finding, and the state timeline.

![Deployment intelligence panel](dir-intelligence-panel.png)

No placeholder rows: empty states say so explicitly.

---

## 11. Security

- Repository content is untrusted input. Detection reads files; it never executes
  repository scripts, and a generated Dockerfile is data, not an instruction to the
  control plane.
- Builds keep the existing sandboxing: no Docker socket, no host bind mounts,
  resource limits, build timeout, per-deployment temp workspace removed afterwards.
- Containers keep `no-new-privileges`, `CapDrop: ALL`, pids/memory/cpu limits and
  read-only root filesystem when configured.
- Generated images run as a non-root user (uid 10001) where the base image allows
  it, and never `USER root`.
- Secrets: only variable **names** and credential-looking **paths** are recorded;
  values are never read, logged or displayed.
- Path traversal: declared Dockerfile/build roots are resolved inside the checkout
  and rejected if they escape it.
- Approval requires a write role, CSRF and same-origin; every decision is audited.
- No LLM participates in the decision path; repairs are authorised by
  deterministic rule checks only.

---

## 12. Tests executed and actual results

### Unit tests (`go test -count=1 ./internal/...`)

```
ok  github.com/dockyard/dockyard/internal/auth        0.777s
ok  github.com/dockyard/dockyard/internal/build       0.006s
ok  github.com/dockyard/dockyard/internal/diagnose    0.004s
ok  github.com/dockyard/dockyard/internal/github      0.003s
ok  github.com/dockyard/dockyard/internal/intel       0.005s
ok  github.com/dockyard/dockyard/internal/preflight   0.003s
ok  github.com/dockyard/dockyard/internal/remediate   0.003s
ok  github.com/dockyard/dockyard/internal/secrets     0.004s
ok  github.com/dockyard/dockyard/internal/state       0.003s
```

Coverage worth naming (`internal/intel`): monorepo fixture, nested single
service, root Dockerfile, recoverable bad Dockerfile path, two-server refusal,
ambiguous root, secrets/required env, static site, python 3.11 selection, and the
two historical defects:

- `TestHistoricalDefectsAreDetected` — a nested `backend/` layout is planned from
  `backend/`, and a Dockerfile at `deploy/Dockerfile` is reported and resolved
  *inside* the checkout (the original bug invoked Docker from the workspace
  directory).
- `TestCommittedMonorepoFixtureIsDetected` — the committed fixture in
  `examples/monorepo-split` must keep producing a composed plan with
  `npm ci`, port 8000 and `/api/health`.

`preflight`, `diagnose` and `remediate` have their own tests for severities,
blocking policy, every failure code's classification, rule authorisation,
refusals, budget and backoff.

`go build ./...` and `go vet ./...` are clean; `gofmt -l` reports nothing.

### Live scenarios (real Docker, real PostgreSQL, real proxy)

**A. Nested frontend/backend with no root build definition** —
`examples/monorepo-split`, deployed from a real git repository.

| Step | Observed |
|---|---|
| Deploy #1 | `INSPECTING` → `inspected 7 files: generated multi-service configuration`; `PREFLIGHT` → `1 info`; diagnosis `preflight_blocked` |
| Inspection | `mode=composed`, `monorepo=true`, 2 services: `backend/` python FastAPI start `uvicorn app.main:app --host 0.0.0.0 --port $PORT` port 8000 health `/api/health`; `frontend/` node static, build `npm run build`, output `dist` |
| Proposal | remediation `generated_configuration`, `requires_approval=true`, evidence "no Dockerfile and more than one service" |
| Approve | `POST …/remediations/10/approve` → deployment #2 queued |
| Deploy #2 | `BUILDING` → `IMAGE_READY image sha256:6084140594d2 built in 1.4s` → `HEALTH_CHECKING` → `RUNNING` |
| Result | `GET /` → 200 HTML; `GET /assets/app.css` → 200 `text/css`; `GET /api/health` → `{"status":"ok"}`; `GET /api/greet?name=dockyard` → `{"message":"hello dockyard","service":"backend"}` |
| Audit | remediation `10` = `verified`, `resolved_deployment_id` = #2 |

The generated Dockerfile (visible in the panel and in the build log) uses
`node:22-alpine` to run `npm ci && npm run build`, copies `dist` into the Python
stage, adds a non-root user, `EXPOSE 8000`, a Python `HEALTHCHECK` against
`/api/health`, and `CMD ["sh","-c","uvicorn app.main:app --host 0.0.0.0 --port $PORT"]`.

**B. Dockerfile path resolution** — `examples/dockerfile-nested` with
`build_config.dockerfile = "Dockerfile"`.

| Step | Observed |
|---|---|
| Diagnosis | `dockerfile_invalid` (medium), evidence: `configured Dockerfile "Dockerfile" was not found in the repository checkout`, `found nested build definitions: deploy/Dockerfile` |
| Repair | `dockerfile_path_resolved`, automatic, applied |
| Retry | build succeeded, `RUNNING`, `build_config = {"dockerfile":"deploy/Dockerfile","port":8000}` |
| Result | `GET /` with `Host: dockerfile-nested.localhost` → 200 |
| Audit | remediation `verified` |

**C. Port mismatch repaired from the application's own log** —
`examples/port-mismatch` (image declares `EXPOSE 8000`, uvicorn binds 8080).

```
HEALTH_CHECKING | diagnosis port_not_listening: the application listens on a different port than the deployment publishes
HEALTH_CHECKING | repair applied: port_corrected — the application reported that it listens on port 8080, while the deployment published 8000
DIAGNOSING      | diagnosing: port_mismatch:container
REMEDIATION_PLANNED | repair planned: port_corrected
REMEDIATING     | applying repair: port_corrected
STARTING        | creating container
HEALTH_CHECKING | container started on 127.0.0.1:32823
DEPLOYING       | switching traffic to new deployment
RUNNING         | live at port-mismatch
```

Evidence recorded: `application log: listening on 8080`. Change:
`build_config.port 8000 → 8080`. The removed candidate
(`dockyard-port-mismatch-2`) and the serving container
(`dockyard-port-mismatch-r1-2`, `32823 → 8080`) are both in the record.
`GET /api/health` through the proxy → 200. Recovery status: `Recovered`.

**D. Worker lease recovery (fault injected in PostgreSQL)** — a deployment was
queued with the worker stopped, then moved to `BUILDING` with a `build_jobs` row
leased by `dead-worker` and expired two minutes earlier.

| Step | Observed |
|---|---|
| Maintenance | `queued replacement deployment for interrupted build` |
| Failed deployment #4 | `build worker lease expired; the build was interrupted` |
| Replacement | #5 `RUNNING` with the same configuration; exactly one replacement was created |
| Audit | `worker_lease_recovery` = `verified`, linked to #5 |

**E. Regression: existing deployments** (unchanged before/after)

```
signifi.localhost      -> 200
audit-git.localhost    -> 200
go-api.localhost       -> 200
monorepo-split.localhost -> 200
dockerfile-nested.localhost -> 200
```

The three pre-DIR applications were never redeployed and kept serving; SigniFi
still runs `dockyard-signifi-4` (2 days old) with health `healthy`.

### Metrics (all-time, from the API, at the time of writing)

```json
{"window":"all","deployments":76,"finished":75,"succeeded":44,"failed":31,
 "success_rate":0.5867,"avg_build_ms":8601,"avg_recovery_ms":4558,
 "recovered_deployments":4,"remediation_attempts":10,"remediation_verified":6,
 "remediation_failed":3,"remediation_success_rate":0.667,
 "pending_approval":0,"rollbacks":6,"worker_recoveries":2,
 "remediation_rules":[
   {"rule":"dockerfile_path_resolved","total":3,"verified":3,"failed":0},
   {"rule":"generated_configuration","total":3,"verified":1,"failed":1},
   {"rule":"port_corrected","total":2,"verified":1,"failed":1},
   {"rule":"worker_lease_recovery","total":2,"verified":1,"failed":1}],
 "failure_categories":[{"category":"infrastructure","count":5},
   {"category":"build","count":3},{"category":"health_check","count":2}],
 "provenance":"postgres: deployments, deployment_diagnoses, remediations, containers"}
```

The `failed` rows are the honest record of the defects listed in §13 (runs that
hit a Dockyard bug before the fix); they were not deleted or rewritten.

---

## 13. Defects the live scenarios exposed (all fixed)

1. **Container name collision** — a retry or a recreated project reused
   `dockyard-<slug>-<n>`, which the `containers.name` unique constraint rejects.
   Retries now use `-r<attempt>` and a name already in the record gets the
   deployment-id prefix. (`internal/worker/deploy.go`.)
2. **Approved repairs never verified** — settlement only looked at the failed
   deployment. `remediations.resolved_deployment_id` (migration `0007`) links the
   repair to the deployment that decides it.
3. **Recovery recorded as failed by its own failure** — `recoverInterrupted`
   inserted the remediation before failing the deployment, so the failure sweep
   marked it `failed`. The order is now: fail, then record.
4. **Duplicate diagnosis** — the preflight diagnosis was persisted twice. The
   inspection-time diagnosis is reused instead of re-classifying.
5. **Platform probed `/` instead of the declared route** — the port and health
   route the application declares are now adopted into the deployment snapshot
   before verification, with a note recording the derivation.
6. **A static frontend claimed a port** — non-server services reported `8080` and
   `/`; they now report neither.

---

## 14. Known limitations

- **Composition is deliberately narrow**: one static frontend plus one Python or
  Node backend. Two backends, two frontends, Go/other backends combined with a
  frontend, and ambiguous roots are refused with a reason and a recommendation to
  split the project. A per-service (multi-deployment) model is not implemented.
- **Generated configuration is not committed** to the repository and is not shown
  as a downloadable file; it is stored in the remediation record and the build
  workspace.
- **Automatic repairs are not written back to the project** (only the deployment
  snapshot), so a repository that stays broken re-derives the same repair on every
  deployment — bounded by the 3-attempt budget, but repeated across deployments.
- **No automatic rollback**: a failed candidate never replaces the live deployment,
  so rollback stays an operator action. There is no automatic rollback when a
  `RUNNING` deployment later crashes.
- **Health path repair needs a source-declared route**; a route built dynamically
  is not discovered, and the deployment asks for intervention instead.
- **Container recovery is bounded by the existing reconciler** (restart action,
  drift reports); automatic restart loops are not introduced.
- **No LLM diagnosis.** All decisions come from rules and evidence.
- **Failure codes are matched from exit status, signals and log patterns**; an
  application that prints nothing recognisable is classified as `startup_timeout`
  or `build_failed` with the raw tail as evidence.
- **`remediation_attempts` counts rows**, so an approved repair and the deployment
  it queues count once each in different counters; the UI labels both.

---

## 15. Not implemented

- Multi-service projects deployed as separate containers with a router.
- Docker Compose service graphs (Compose files are detected, not executed).
- Automatic dependency pinning, system-package installation or start-command
  rewriting (all require approval at minimum, and are currently refused).
- Per-project repair policy overrides.
- Metrics are aggregated on read from PostgreSQL; there is no rollup table or
  time-series store for long histories.
