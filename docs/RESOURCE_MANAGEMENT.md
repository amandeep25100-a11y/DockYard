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

## 6. Cleanup

Not implemented in this milestone: there is no automatic build-cache prune and no
admin endpoint for one. BuildKit cache is shared with any other Docker user on
the host, so pruning it is a host decision, not a Dockyard one. The safe manual
procedure is `docker builder prune` on the host, which removes only cache, never
images in use and never volumes.

What Dockyard does clean up automatically is limited to containers of finished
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

Not verified: a real disk-exhaustion event. Inducing one on this machine would
put the host at risk, so the thresholds are unit-tested and the gate is
code-reviewed, not exercised against a full filesystem.
