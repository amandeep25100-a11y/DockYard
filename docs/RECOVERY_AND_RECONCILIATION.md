# Recovery and reconciliation

Dockyard keeps its desired state in PostgreSQL and its actual state in Docker.
This page describes how the worker compares them, what it repairs, what it
refuses to touch, and how an interrupted operation is recovered.

## 1. Desired state

| Desired (PostgreSQL) | Actual (Docker) | Owner label |
|---|---|---|
| `deployments` row in a non-terminal state | container named `dockyard-<project>-<n>-<service>` | `dockyard.managed=true`, `dockyard.deployment` |
| `containers` row with `removed_at IS NULL` | running container with that name | `dockyard.managed=true` |
| `routes` row | proxy route table read from the database by the proxy | — |
| `managed_volumes` row, `status='active'` | named volume `dockyard-vol-<project>-<name>` | `dockyard.managed`, `dockyard.instance`, `dockyard.project`, `dockyard.volume`, `dockyard.volume.role` |
| `build_jobs` row with a lease | a worker process renewing it | `leased_by` |

Ownership is proven by labels, never by name. A container or volume whose labels
do not name this installation is not Dockyard's, and reconciliation will not
change it.

## 2. The pass

`Worker.ReconcileOnce` runs every 20 seconds and is also the unit the tests call.
It is built from stages that are separate in the code:

| Stage | Function | May change infrastructure |
|---|---|---|
| Observe | `observeInfrastructure` | no |
| Compare | `compareInfrastructure` | no |
| Classify | `reconcile.Decide` | no |
| Record | `Store.ObserveDrift` | writes a row, changes nothing in Docker |
| Repair | `rebuildRoute`, `retireContainer` | only policy class A |
| Verify | re-read the resource, then `ResolveDriftVerified` | the report, not the resource |
| Summarise | `RecordReconcileRun` | writes a row |

Detection therefore never mutates infrastructure, and a recorded drift is not a
permission to repair it.

### 2.1 Observation must succeed first

If Docker cannot be listed, the pass returns `ok=false`,
`docker_available=false`, records `docker_unavailable`, and **resolves nothing**.
A missing answer is not evidence that every container disappeared. That rule is
what makes a Docker daemon restart safe to recover from.

### 2.2 Drift taxonomy

Every condition has a stable code, a severity, a policy class and a recommended
action. The table is `internal/reconcile/policy.go`; the test
`TestSafeAutomaticSetIsSmall` fails if the automatic set grows without review.

| Area | Codes |
|---|---|
| Container | `container_missing`, `container_orphan`, `container_exited`, `container_unhealthy`, `container_wrong_image`, `container_wrong_network`, `container_duplicate`, `container_retired` |
| Volume | `volume_missing`, `volume_orphan`, `volume_mismatch` |
| Network | `network_missing`, `network_mismatch` |
| Route | `route_unbound`, `route_stale`, `route_unavailable` |
| Deployment and jobs | `deployment_stalled`, `job_lease_expired` |
| Engine | `docker_unavailable`, `disk_pressure`, `healthcheck_failing` |

A code that has no table entry is classified **manual only**. An unknown
condition is never repaired.

### 2.3 Repair policy

| Class | Meaning | Current codes |
|---|---|---|
| A `safe_automatic` | Non-destructive, idempotent, ownership-checked, verified after execution | `route_stale` (rebuild one route pointer), `container_retired` (remove a container whose deployment is finished), `route_unbound` (no record) |
| B `approval_required` | Changes state or traffic, so a person must approve | `container_missing`, `network_missing`, `route_unavailable` |
| C `manual_only` | Could destroy data, or the correct outcome cannot be proven | `volume_missing`, `volume_orphan`, `volume_mismatch`, `network_mismatch`, `container_orphan`, `container_duplicate`, `container_wrong_image`, `container_wrong_network`, `container_exited`, `container_unhealthy`, `deployment_stalled`, `job_lease_expired`, `docker_unavailable`, `disk_pressure`, `healthcheck_failing` |

**Class B mostly has no executor.** `network_missing` is the exception: it has a
verified executor and is recorded as an immutable infrastructure repair proposal
(`recreate_network`). The proposal is only *recorded*; the network is created
only after an operator approves **and** then executes it, and the execution
re-reads the network, rechecks ownership and verifies the result. See
`docs/REPAIR_PROPOSALS.md`.

The other Class B codes (`container_missing`, `route_unavailable`) have no
executor. Such a drift is recorded with status `awaiting_approval` and evidence,
and no proposal is created, because there is nothing an operator could approve
that Dockyard could carry out. The dashboard says so, and this document does not
claim otherwise.

`container_wrong_network`, `deployment_stalled` and `job_lease_expired` are
manual-only. A wrong attachment or alias can only be fixed by redeploying the
service; an uncertain stall is not repaired automatically (the maintenance loop
fails an idle deployment and records the reason separately); an expired lease is
normally requeued by recovery before an operator sees it.

### 2.4 Drift lifecycle

`open` → `awaiting_approval` or `manual_required` → `resolved`, or
`verification_failed` when an executed repair did not verify.

- The database enforces one open row per `(kind, resource)` with a partial unique
  index. A repeated observation updates `last_observed_at`, increments
  `observations`, updates the evidence, and keeps a status that a person or a
  repair already set.
- A resolved row is never deleted and never reopened: if the condition comes
  back, a new occurrence is created and the earlier repair history stays.
- `ResolveDriftVerified` is only called when the pass re-observed the resource
  and the condition is gone, or when `retireContainer` inspected the container
  after removal and got "not found".

### 2.5 Concurrency

`reconcile_leases` holds one row per pass name. `TryAcquireReconcileLease` is a
single statement: a second worker gets no lease and records nothing, so two
passes cannot run destructively at once. The lease expires after two minutes, so
a crashed worker does not block reconciliation forever. `TestReconcileLease
ExcludesConcurrentWorkers` covers exclusion, renewal and release.

### 2.6 What the pass repairs automatically

1. **A stale route.** It reads the project's `RUNNING` deployment, changes one
   pointer, re-reads `routes`, and only then closes the drift. If the route does
   not resolve to a `RUNNING` deployment with a live container, the drift is set
   to `verification_failed` and the remediation row records the failure.
2. **A container of a finished deployment.** It proves ownership from the
   database row and the deployment id, stops and removes the container, inspects
   it to confirm it is gone, then closes the drift.

It creates no network, no container and no volume. It never mounts a volume
whose labels do not match, and it never rewrites a label. A missing project
network produces an infrastructure proposal instead: the pass records what could
be done, and a person decides.

Network detection covers the isolated network of every project that has a live
application deployment. The network must exist and carry
`dockyard.managed=true` with `dockyard.project=<slug>`. A network whose labels do
not prove ownership is `network_mismatch`, manual only: Dockyard will not attach
containers to a network it cannot prove it owns, and it will not relabel one.

### 2.7 Health semantics

`GET /api/reconciliation` reports two different facts:

- `last.ok` and `last.docker_available`: did the pass inspect everything?
- `state` and `counts`: is the installation healthy?

| State | Meaning |
|---|---|
| `healthy` | The last pass inspected everything and no drift is open |
| `degraded` | The pass worked, but drift is open; `reason` names the class |
| `failed` | The last pass could not inspect the infrastructure |
| `unknown` | No pass has completed |

`open_drift` is a count of open rows, not a health verdict. A pass that runs
successfully and finds critical drift is `degraded`, not healthy.

## 3. Interrupted operations

| Interrupted at | What remains | Recovery |
|---|---|---|
| Repository clone | deployment `QUEUED`/`CLONING`, job leased | Lease expires; `recoverInterrupted` fails the deployment and queues one replacement with idempotency key `recover:<id>` |
| BuildKit build | job `running`, image may or may not exist | Same path. The replacement rebuilds; a partial image is never promoted |
| Image created, container not started | deployment `IMAGE_READY` | `reapStalled` fails it after 5 minutes without progress and retires any container |
| Container started, readiness not confirmed | deployment `DEPLOYING` | `reapStalled` fails it; the container is retired by the next pass. The previous deployment keeps serving |
| Traffic promotion | route may still point at the old deployment | Route reconciliation repairs it to the live deployment |
| Rollback | a `rollback` deployment in a non-terminal state | Same as a normal deployment; the interrupted rollback is failed, never silently retried |
| Volume attachment | container creation fails with a clear error | Deployment fails; the volume row and data are untouched |
| Volume backup or restore | `.partial` archive on disk | The scripts rename only after the checksum exists; a partial archive is never a valid backup |
| Key rotation | some rows on the old version, some on the new | Both are readable with the full keyring; `dockyard-keys rewrite` resumes |

Rules the recovery code follows:

- A retry is only queued when the previous attempt cannot have produced a
  serving deployment. The replacement is a new deployment row, so the old one
  keeps its history.
- A container is never promoted because it exists. Promotion requires the
  readiness check to pass in the same deployment.
- The previous healthy deployment is only replaced after the new one is
  verified, and its container is retired by reconciliation afterwards.
- Nothing deletes a volume.

## 4. Leases and stale locks

- `build_jobs.lease_expires_at` is renewed every 20 seconds by the owning worker.
  A finished job cannot be renewed; that is not a lost lease, and the heartbeat
  returns quietly (`Store.JobState`).
- `ReclaimExpiredLeases` returns expired jobs to `queued` up to a bounded number
  of attempts, so a crash loop cannot spin forever.
- `ReclaimRuntimeJobs` requeues runtime actions whose worker stopped reporting
  for five minutes.
- `InterruptedDeployments` fails a deployment whose lease expired and queues one
  replacement, bounded by the idempotency key.
- All of this is database-backed. There is no in-memory lock that a restart
  could lose.

## 5. Restarts

| Component restarted | Expected behaviour |
|---|---|
| API | No deployment is affected; the worker owns execution. Sessions survive in PostgreSQL |
| Worker during a build | Lease expires, deployment fails with a reason, one replacement is queued |
| Worker during container start | `reapStalled` fails the deployment after 5 minutes; reconciliation retires the container |
| PostgreSQL | API and worker reconnect; in-flight jobs lose their lease and are recovered as above |
| Docker daemon | Containers restart if they have a restart policy; reconciliation re-reads state. A volume is a named volume and is not recreated |
| Proxy | Routes are read from PostgreSQL; the proxy reconnects and serves the same targets |
| Host | Same as all of the above at once |

## 6. Observability

- `GET /api/reconciliation` returns the last pass, the ten most recent passes and
  the number of open differences.
- `GET /api/infrastructure` returns containers, host capacity, worker leases and
  open drift reports.
- The Infrastructure page shows a Reconciliation card with the last pass time,
  duration, result, what was checked and what is still open.
- Nothing on these pages is estimated. If a measurement is unavailable it says
  so.

## 7. Operator procedures

**A `volume_missing` report.** Do not delete the row. Check the engine
(`docker volume ls`), restore the volume from a backup with
`scripts/volume-restore.sh --target <docker name>`, or accept the loss
explicitly. The report closes on the next pass once the volume is back with its
labels.

**A `volume_orphan` report.** Inspect the labels. If it is a leftover from a
deleted project, remove it by hand after confirming it holds nothing needed.
Dockyard will not remove it for you.

**A `volume_mismatch` report.** The labels name another installation or another
row. Do not relabel it to silence the report; find out where it came from.

**A `container_orphan` report.** An administrator can remove it from the
Infrastructure page. The action is audited and idempotent.

**A deployment stuck in a non-terminal state.** Wait for the 5-minute reaper. If
it stays, check the worker log for the lease and the failure reason.

## 8. Drift audit — December 2026

The development installation held **8 open drifts** before this milestone. Each
was read from `drift_reports`, compared with Docker and with the project rows,
and classified. Nothing was resolved to lower the count.

| Code | Resource | Finding | Classification | Action |
|---|---|---|---|---|
| `route_unavailable` | `skillproof` | Route exists, `deployment_id` is empty; the project exists and has no deployment | **False positive.** A route with no target is the normal state before a first successful deployment | Detector fixed (`route_unbound`); the report closed by the next pass |
| `route_unavailable` | `dir-mso-e2e` | Same | False positive | Same |
| `route_unavailable` | `stellar-skill-proof` | Same | False positive | Same |
| `container_orphan` | `fe-test`, `fe-test2`, `fe-test3` | Exited containers labelled `dockyard.managed=true`, no live row; left by an earlier test run | Genuine orphan, harmless | Manual only. Not removed |
| `container_orphan` | `dockyard-git-lifecycle-two-7-web` | Running container; its project and deployment were deleted | Genuine orphan with running workload | Manual only. Not removed |
| `volume_orphan` | `dockyard-vol-git-lifecycle-two-app-data` | Labelled volume; its project was deleted, so no row owns it | Genuine orphan holding data | Manual only. Back up before any removal |

Result: **8 open → 5 open.** The 3 false positives were fixed in the detector and
disappear naturally on the next pass (`observations` shows them re-observed
before closure). The 5 remaining are real and need a person; two of them
(`dockyard-git-lifecycle-two-7-web`, `dockyard-vol-git-lifecycle-two-app-data`)
are the leftover of a deleted test project.

The false positive had a real cost: it reported three healthy projects as
unavailable, and `ok: true` made the summary look clean while the count was
wrong. That is why "the pass ran" and "the infrastructure is healthy" are now
separate fields.

### 8.1 Second audit — 12 December 2026

Every one of the five remaining resources was inspected again: name, creation
time, state, image, labels, networks, mounts, volume users, and the matching
`projects`, `deployments`, `containers` and `managed_volumes` rows.

**`fe-test`, `fe-test2`, `fe-test3` — removed.** They were created on 8 December
at 21:19–21:21, after the containers of deployment #5 had already been removed
(21:08) and that deployment had failed. They carried only
`dockyard.deployment=9d7a061a…`; they had no `dockyard.project`, no
`dockyard.service` and no `dockyard.role`, which every Dockyard-created container
has. They ran on the default `bridge` network, not the project network, held no
mounts and no volumes, and had no `containers` row. They were made by hand during
frontend verification, with two labels copied. Removal used exact names, after a
guard that required `state=exited`, `mounts=0` and an empty project label:

```sh
docker rm fe-test fe-test2 fe-test3
```

**`dockyard-git-lifecycle-two-7-web` — kept.** It is running, holds
`dockyard-vol-git-lifecycle-two-app-data` at `/data`, and its labels name project
slug `git-lifecycle-two`. No `projects` row with that slug (or with the UUID in
the volume labels) exists in this database, and no `containers` or
`managed_volumes` row refers to it. Dockyard cannot prove which tenant it
belonged to, so it is preserved. Removing the container would leave the volume
orphaned anyway, and removing the volume could destroy data.

**`dockyard-vol-git-lifecycle-two-app-data` — kept.** Same reasoning: it holds
data, its project row is gone, and no backup of it exists. A person must decide.

After the three removals, one real reconciliation pass ran against the live
engine (17 containers checked) and closed the three reports by verified
re-observation: **5 open → 2 open**. The two that remain are `manual_required`
and are exactly the two resources above.

Manual decision required for the pair:

1. `docker run --rm -v dockyard-vol-git-lifecycle-two-app-data:/data alpine tar czf - -C /data . > /tmp/git-lifecycle-two-data.tgz`
   (or any backup of your choice) and check the archive is readable.
2. Confirm the data is not needed by any current project.
3. `docker rm -f dockyard-git-lifecycle-two-7-web`, then
   `docker volume rm dockyard-vol-git-lifecycle-two-app-data`.
4. The two reports close on the next pass, because the resources are gone.

## 9. Known limitations

- **Class B repairs mostly have no executor.** A missing network has a verified
executor and runs only from an approved, executed infrastructure proposal. A
missing container, an unavailable route, a stalled deployment and an expired
job lease are recorded as `awaiting_approval` with no proposal, because there is
nothing to approve that Dockyard could carry out.
- Reconciliation does not verify that a running container actually mounts the
  volume its service declares; it verifies that the volume exists and is owned.
- A single-container deployment has no project network, so network attachment is
  verified only for application deployments (`deployments.network_name`).
- The image comparison uses the immutable image id from `docker inspect` and the
  digest recorded for the deployment or service. A deployment whose recorded
  digest is empty (an old row) is not compared, because there is nothing to
  compare against.
- `deployment_stalled` uses a 5-minute idle threshold and excludes deployments
  with a renewed build lease. A step that takes longer than 5 minutes without any
  deployment state change and without a heartbeat can still be reported; the
  evidence includes the idle seconds and the state so an operator can judge it.
- Reconciliation never restarts a crashed container. A `RUNNING` deployment whose
  container exits is failed, not resurrected.
- A Docker daemon restart has not been executed on an isolated host. Read retry,
  availability classification and outage safety are tested; a real restart
  during a deployment is not. See `docs/DOCKER_RECOVERY.md` §6 for the procedure.
- The pass writes one `reconcile_runs` row per completed pass; a skipped pass
  (lease held elsewhere) writes none, so the newest row can be older than 20
  seconds without anything being wrong.

## 10. Test coverage

| Behaviour | Test | Kind |
|---|---|---|
| Policy table is consistent; every automatic claim has an executor | `TestPolicyTableIsConsistent`, `TestAutomaticCodesHaveExecutors` | unit |
| Unknown codes are never repaired | `TestUnknownCodeIsNeverRepaired` | unit |
| Destructive codes stay manual | `TestDestructiveCodesAreManualOnly` | unit |
| The automatic set does not grow silently | `TestSafeAutomaticSetIsSmall` | unit |
| One open row per condition; re-observation increments; approval/manual status; verified resolution; new occurrence after return | `TestDriftLifecycleIsDeduplicatedAndClassified` | integration, PostgreSQL |
| One pass at a time; lease expiry; owner renewal; release | `TestReconcileLeaseExcludesConcurrentWorkers` | integration, PostgreSQL |
| Missing volume reported, row kept, no replacement created | `TestReconcileVolumesReportsMissingVolumeAndIsIdempotent` | integration, Docker |
| Orphan volume reported and not deleted | `TestReconcileVolumesReportsOrphanAndMismatchWithoutDeleting` | integration, Docker |
| A pass is recorded with real timings | `TestReconcileRunRecordIsPersisted` | integration, Docker |
| Real installation: 8 open drifts → 5, three false positives gone, 5 manual | `GET /api/reconciliation` against the development database | runtime |
