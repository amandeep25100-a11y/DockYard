# Resource and capacity management

Dockyard bounds what a project can consume and reports what it measured. This
page describes the queue, the limits, the disk gate and where every number comes
from.

## 1. Build queue

Builds are rows in `build_jobs`, not an in-memory queue. A worker claims one with
`ClaimJob`, which uses `FOR UPDATE SKIP LOCKED` so several workers never take the
same job, and the lease is renewed by a heartbeat. A worker restart loses no
queued work.

### Scheduling policy

The claim query is:

1. Count the builds each project currently owns (`leased` or `running`).
2. Skip any project already at `DOCKYARD_PROJECT_BUILD_CONCURRENCY`.
3. Among the rest, take the project with the **fewest active builds**, then the
   **oldest available job**.

The effect is that a project with a long queue cannot occupy every slot: as soon
as it has one build running, a project with none is served first. The policy is
deterministic and testable, and it survives a worker restart because it is
computed from the database on every claim.

### Bounds

| Setting | Default | Meaning |
|---|---|---|
| `DOCKYARD_WORKER_CONCURRENCY` | 2 | Builds one worker runs at once (global limit per worker) |
| `DOCKYARD_PROJECT_BUILD_CONCURRENCY` | 1 | Builds one project may run at once |
| `DOCKYARD_MAX_QUEUE` | 50 | Queued builds accepted before a new deployment is refused |
| `DOCKYARD_BUILD_TIMEOUT` | 15m | Hard limit on one build |

When the queue is full, `POST /api/projects/{id}/deployments` returns
`409 queue_full` with the current depth and the bound. Nothing is queued
silently. Webhook and rollback paths are not admission-checked; they are bounded
by the same worker concurrency and by the per-project limit at claim time.

Queue depth is `GET /api/infrastructure` → `queue_depth` and `build.queued`.

## 2. Build isolation

`docker build` runs with BuildKit. BuildKit **does not enforce** `--memory` or
`--cpu-quota`; passing them produces a warning and no limit. Dockyard therefore
does not claim per-build memory or CPU enforcement. What actually bounds a build:

- the global and per-project concurrency limits,
- the build timeout (`DOCKYARD_BUILD_TIMEOUT`),
- the disk gate below,
- the container limits of the build's own base image, which Dockyard does not
  control.

`DOCKYARD_BUILD_MEMORY_MB` and `DOCKYARD_BUILD_CPUS` are reported in the API for
compatibility and are not applied by BuildKit. This is a documented limitation,
not a hidden one.

## 3. Runtime limits

Every application container is created with:

| Limit | Source | Default |
|---|---|---|
| Memory | `DOCKYARD_CONTAINER_MEMORY_MB` | 512 MB |
| CPU | `DOCKYARD_CONTAINER_CPUS` | 1.0 |
| PIDs | `DOCKYARD_CONTAINER_PIDS` | 256 |

The limits are applied in both the single-service path (`deploy.go`) and the
multi-service path (`application.go`), so a compose-style deployment is bounded
the same way. They are platform-wide: a service definition cannot raise them.
They are re-applied on every deployment, so a redeploy or rollback keeps the same
bounds.

## 4. Disk pressure

The worker reads `statfs` on the build root (`DOCKYARD_BUILD_ROOT`, falling back
to `/`) before every claim.

| Used | State | Behaviour |
|---|---|---|
| below `DOCKYARD_DISK_WARN_PERCENT` (85) | `ok` | builds proceed |
| at or above warn | `warning` | builds proceed; `disk_pressure` drift opened; one log line per state change |
| at or above `DOCKYARD_DISK_CRITICAL_PERCENT` (95) | `critical` | no new build is claimed; queued jobs stay queued; drift stays open |
| measurement failed | `unavailable` | builds proceed; the API reports `unavailable` rather than a guess |

Recovery is automatic: when usage falls below the threshold the next check
resolves the drift and claiming resumes. Nothing is deleted to make space.
Application volumes are never candidates for cleanup.

The API classifies the same measurement with the same thresholds
(`build.disk_pressure`), so the dashboard and the worker cannot disagree.

## 5. Capacity reporting

`GET /api/infrastructure` returns:

| Field | Source | Unit |
|---|---|---|
| `disk.used_percent`, `free_bytes`, `total_bytes` | `statfs("/")` in the API process | percent, bytes |
| `build.queued` | `build_jobs` where the deployment is `QUEUED` | count |
| `build.active` | `build_jobs` in `leased` or `running` | count |
| `build.worker_concurrency`, `per_project_limit`, `max_queue` | configuration | count |
| `build.disk_pressure` | the same `statfs` reading, classified | state |
| `containers[].cpu_percent`, `memory_bytes`, `pids` | Docker stats per container | measured |
| `workers[]` | active leases in PostgreSQL | count |

Every field is a measurement or a configured value. When `statfs` fails the disk
block says `available: false` with a reason, and the pressure state is
`unavailable`. Host-wide usage is labelled as host-wide: Dockyard does not claim
to know how much of the disk belongs to it.

## 6. Build cache

`GET /api/system/build-cache` reports the engine's own accounting from
`/system/df`: total record bytes, unused (reclaimable) bytes, record count,
in-use and shared counts, oldest and newest last use, and the time of the
measurement. An administrator only: cache records carry no project ownership, so
this is installation-level information.

The response says so in `plan.ownership`. Dockyard does not claim that cache is
project-isolated, because BuildKit does not record which project produced a
record, and records are shared between builds.

`POST /api/system/build-cache/reclaim` prunes unused cache after an explicit
request. It requires all of:

- an administrator,
- `{"confirm":"reclaim-build-cache"}`,
- `keep_storage_bytes` of at least 64 MiB, passed to the engine as its keep
  budget,
- `max_bytes`, the bounded amount the operator asks to remove.

The engine prunes with `all=false`, so it keeps every record that is in use. A
volume, a container or an image is never a prune candidate. The call takes a
database lease so two operators cannot run at once; a second call gets
`409 reclaim_in_progress`.

The result is measured, not claimed:

1. `/system/df` is read before the prune.
2. The engine prunes unused cache.
3. `/system/df` is read again.
4. `reclaimed_bytes` is the difference between the two cache totals.
5. Every volume name, every container id and every image id seen before must
   still exist. If not, the run is recorded as `verification_failed`, not as a
   success.
6. If the second inventory fails, the run is recorded as
   `verification_failed`: unmeasured is not the same as zero.

The run is written to `cache_reclaims` before the engine is touched and
completed afterwards, and an audit record is written. `docker system prune` and
unfiltered `docker volume prune` are never used.

### Limitations

- Cache records can share layers, so the record-size sum can exceed the
  de-duplicated figure `docker system df` prints. The API labels the field
  `total_bytes` as a record sum.
- A concurrent build can change the eligible set between the preview and the
  run. The measurement after the run is the authoritative number.
- `keep_storage_bytes` is a lower bound the engine keeps of the most recently
  used cache; it is not a project or image boundary.
- `max_bytes` is a request, not a hard cap enforced by the engine. If the engine
  removes more, the run is recorded as `partial` with the measured bytes.

## 6.1 Other cleanup

What Dockyard cleans up automatically is limited to containers of finished
deployments (see `docs/RECOVERY_AND_RECONCILIATION.md`). It never removes a
volume, an image in use, or a container whose ownership labels do not match.

## 7. Tests

| Behaviour | Test | Environment |
|---|---|---|
| Threshold classification, including the boundary values | `TestPressureClassification` | unit |
| A failed measurement does not block builds | `TestUnavailableMeasurementIsNotCritical` | unit |
| Real `statfs` numbers are plausible | `TestReadDiskReportsRealNumbers` | unit, real filesystem |
| Per-project limit and fairness across two projects | `TestBuildQueueIsFairAndPerProjectBounded` | integration, real PostgreSQL |
| Queue depth and active count | same test | integration |
| Capacity block with real measurements | `GET /api/infrastructure` against a running API | runtime |
| Cache inventory matches a real build's new records, in-use records are protected | `TestBuildCacheInventoryUsesRealEngineData` | integration, real Docker |
| Reclaim record lifecycle (running → measured result) | `TestCacheReclaimRecordLifecycle` | integration, real PostgreSQL |
| Measurement, eligibility, no-eligible refusal, verification failure, engine outage | `internal/cache/cache_test.go` | unit, fake engine |

Not verified on the development host: a destructive prune. The host cache is
shared with other work, so a real prune is exercised by the unit tests with a
fake engine and by the procedure in `docs/BUILD_CACHE.md` on a disposable host.

Not verified: a real disk-exhaustion event. Inducing one on this machine would
put the host at risk, so the thresholds are unit-tested and the gate is
code-reviewed, not exercised against a full filesystem.
