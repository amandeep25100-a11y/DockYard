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

1. **Containers.** List containers labelled `dockyard.managed=true`, compare with
   `containers` rows.
   - Container with no row → `container_orphan` drift. Reported only.
   - Row whose container is gone → `container_missing` drift, the row is marked
     removed, and a `RUNNING` deployment is failed with a reason.
   - Container of a deployment in `FAILED`, `SUPERSEDED`, `STOPPED` or
     `CANCELLED` → stopped and removed, then `container_retired` is recorded and
     closed. This is the only automatic removal, and the desired state for those
     deployments is unambiguously "not serving".
2. **Volumes.** List volumes labelled `dockyard.managed=true`, compare with
   `managed_volumes` rows.
   - Row with no Docker volume → `volume_missing` drift. **No empty replacement
     is created**: that would hide data loss.
   - Volume whose instance, project or volume label does not match the row →
     `volume_mismatch` drift. It is not mounted and not removed.
   - Labelled volume with no row → `volume_orphan` drift. Reported only.
   - A volume that reappears with correct labels resolves the report.
3. **Routes.** A route pointing at a deployment that is not serving is repaired
   to the project's live deployment, recorded as a remediation, and the drift is
   opened and closed in the same pass.
4. **Record.** The pass writes one `reconcile_runs` row: start, finish, duration,
   ok/error, containers checked, volumes checked, missing/orphan/mismatch
   counts, and the number of open differences.

Every finding is keyed by `(kind, resource)` and `InsertDrift` refuses to open a
second report for a condition that is already open. Running the pass twice
therefore changes nothing the second time; the tests assert exactly that.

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

## 8. Known limitations

- Reconciliation does not verify that a running container actually mounts the
  volume its service declares; it verifies that the volume exists and is owned.
  A container created before a mount change keeps its old mounts until it is
  replaced.
- Docker networks are not reconciled. A missing project network is detected only
  indirectly, as a container that fails to start.
- An idle worker is indistinguishable from a stopped one without a lease.
- Reconciliation never restarts a crashed container. A `RUNNING` deployment whose
  container exits is failed, not resurrected.
- The pass is single-writer per worker. Two workers reconciling at once are safe
  (the operations are idempotent) but the `reconcile_runs` table then has two
  rows per interval.

## 9. Test coverage

| Behaviour | Test |
|---|---|
| Missing volume reported, row kept, no replacement created | `TestReconcileVolumesReportsMissingVolumeAndIsIdempotent` |
| Three passes leave one report and one row | same test |
| Restored volume resolves the report | same test |
| Orphan volume reported and not deleted | `TestReconcileVolumesReportsOrphanAndMismatchWithoutDeleting` |
| Volume labelled by another installation is not touched | same test |
| A pass is recorded with real timings | `TestReconcileRunRecordIsPersisted` |
| Finished job is not treated as a lost lease | production run, worker log free of `build lease lost` |
| Lease reclaim and interrupted-build recovery | `internal/store` + worker paths, exercised in earlier milestones |
