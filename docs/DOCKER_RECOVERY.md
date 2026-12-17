# Docker engine recovery

Docker is a hard dependency of Dockyard. The worker creates containers, the
reconciler reads them, and a deployment cannot finish without the engine. This
document states what Dockyard does when the engine stops answering, what it
deliberately does not do, and which scenarios are actually tested.

## 1. Two different failures

| Error | Meaning | Consequence |
|---|---|---|
| Transport error (refused, reset, EOF, timeout) | The engine did not answer. Dockyard knows nothing about the resources. | A pass is incomplete. Nothing is repaired and nothing is resolved. |
| `404` from the API | The engine answered: the resource does not exist. | A real observation. It may prove a missing container or volume. |
| `5xx` from the API | The engine answered but cannot serve the request now. | Treated like unavailability for a read: retried, then reported as an outage. |
| `4xx` other than 404 | The engine answered and rejected the request. | Reported as an error; not retried. |

`docker.IsUnavailable(err)` is the single classifier. `docker.IsNotFound(err)` is
the opposite question, and the two can never both be true.

## 2. Retry policy

Reads (HTTP `GET`) are retried. Every other method is attempted exactly once.

| Parameter | Value | Constant |
|---|---|---|
| Attempts | 4, including the first | `docker.DefaultRetry` |
| Base delay | 100 ms, doubling per attempt | `DefaultRetry.Base` |
| Cap per delay | 2 s | `DefaultRetry.Max` |
| Jitter | ±50% of the delay | `backoff()` |
| Bound | The request context | `wait()` |

Why reads only: a `POST /containers/create` that may have reached the engine
before the connection broke cannot be repeated blindly. The caller must first
find out what happened. Which operations are safe to repeat is recorded here:

| Operation | Safe to repeat? | Why |
|---|---|---|
| `ListContainers`, `ListVolumes`, `ListNetworks`, `Inspect*`, `Ping`, `/version` | Yes | Read-only. Retried inside the client. |
| `CreateNetwork` | Yes | A duplicate name returns `409`, which the client turns into an inspect of the existing network. |
| `CreateVolume` | No automatic retry | A name collision is an error by design: Dockyard never adopts a volume it did not label. The caller inspects first. |
| `StartContainer`, `StopContainer`, `RemoveContainer`, `RemoveVolume` | Effectively yes | Each treats `404`/`304` as "already in the intended state". |
| `RestartContainer` | No automatic retry | A restart that may have happened must not happen twice. |
| `CreateContainer` | No | The caller inspects by name before creating. |

A retried read that still fails returns the transport error. It never returns an
empty list, so a caller cannot mistake an outage for "the resources are gone".

## 3. Reconciliation during an outage

`ReconcileOnce` observes before it compares:

1. `observeInfrastructure` reads containers, volumes, networks, live container
   rows, managed volumes, expected networks and routes.
2. Any Docker read error aborts the pass **before** the comparison stage. No
   finding is produced, so no drift is resolved and no repair runs.
3. The pass records one installation-level `docker_unavailable` drift with the
   error, sets `ok=false` and `docker_available=false`, and records the run.
4. When the engine answers again, the next pass reads the real state, closes the
   `docker_unavailable` row by verified re-observation, and resumes normal work.

Health semantics stay distinct: `GET /api/reconciliation` reports
`state=failed` with the engine error, not `degraded`, and it does not claim the
infrastructure is healthy because no drift was recorded.

## 4. Worker and control-plane restart

| Event | Behaviour |
|---|---|
| Worker process dies mid-build | The build job lease expires after `LeaseDuration`; the maintenance loop fails the interrupted deployment and queues a replacement, bounded by attempts. |
| Worker restarts | Loops start immediately. The reconciliation lease is a row with a 2-minute TTL, so a crashed pass does not block the next one. |
| Reconciliation pass crashes | The lease expires and the next worker runs a fresh pass. The pass is idempotent: it records observations, and it resolves only what it re-observed. |
| Control plane restarts | The API is stateless. `docker.NewLazy` starts without contacting the engine, so the API serves and reports the engine as unreachable instead of failing to boot. |
| Engine restarts | No Dockyard state is rewritten. Containers with a restart policy are restarted by Docker; the next reconciliation observes the real state and reports the difference. |

## 5. What is tested

| Scenario | How | Result |
|---|---|---|
| A read after a transient failure succeeds | `TestReadRetriesUntilTheEngineAnswers` (fake transport, 2 failures then success) | 3 attempts, success |
| A write is not retried | `TestWriteIsNotRetried` | 1 attempt, error reported |
| An absent engine is never an empty result | `TestUnavailableEngineIsNeverAnEmptyResult` | bounded attempts, error, classified unavailable |
| A `404` is not an outage | `TestNotFoundIsNotAnOutage` | 1 attempt, `IsNotFound`, not `IsUnavailable` |
| A `5xx` is retried then reported | `TestServerErrorIsRetriedThenReported` | 3 attempts, classified unavailable |
| A cancelled context stops the retry | `TestRetryStopsWhenTheContextEnds` | loop ends with the deadline |
| A real pass against an unreachable socket | `TestReconcileTreatsAnUnreachableEngineAsAnOutage` (real PostgreSQL, socket path that does not exist) | `ok=false`, `docker_available=false`, 0 repairs, the seeded drift stays open, `docker_unavailable` recorded as manual |

The outage test uses a socket path that does not exist. It does not stop, start
or restart the engine on the host, and it does not interrupt the user's
containers. That is a real outage from the client's point of view, but it is not
the same as a daemon restart.

## 6. Disposable daemon rehearsal and what is still NOT tested

On 17 December 2026 the scenarios below were exercised against a real Docker
daemon in a disposable Docker-in-Docker container. The host daemon, its cache
and its containers were not touched.

| Scenario | Result |
|---|---|
| Docker daemon restart during a deployment | **verified** — the engine was stopped while a deployment was `BUILDING`; the deployment failed with `build worker lease expired; the build was interrupted` and a replacement deployment was queued and reached `RUNNING` with its container on the restarted engine. No deployment stayed `RUNNING` without a container. |
| Volume survives a daemon restart | **verified** — a marker written to a managed volume had the same sha256 before and after the restart. |
| Routing and health recover after restart | **verified** — readiness returned to `200`, the next reconciliation pass reported `ok=true, docker_available=true`, the `docker_unavailable` drift closed with a resolved timestamp, a new deployment reached `RUNNING` and the proxy served it. |
| API behavior during the outage | **verified** — `GET /api/health/live` stayed `200`; `GET /api/health` returned `503` with `docker: unreachable`, `status: degraded`; a normal deployment on the engine failed with its exit code (143) once the engine stopped. |

The following still require a real host and are not claimed as verified:

| Scenario | Procedure |
|---|---|
| Host reboot or `systemctl restart docker` | On a disposable host: reboot or restart the host daemon and repeat the checks above against the host installation. A Docker-in-Docker daemon restart is not a host reboot. |
| Worker killed mid-deployment | `kill -9` the worker during `BUILDING`. Expected: the lease expires, the deployment is failed with a reason, and a replacement is queued within the attempt bound. The lease-expiry path after an engine restart was exercised; a direct worker kill was not. |

Until the host-level scenario is run on an isolated host,
`docs/RECOVERY_AND_RECONCILIATION.md` describes the design, and this document
states the remaining gap.

## 7. Operator procedure

1. `GET /api/health` returns `degraded` with `docker` unreachable. Read
   `GET /api/reconciliation`: `state=failed` and `reason` name the engine error.
2. Check the engine: `docker version` and `systemctl status docker` on the host.
3. Do not delete containers or volumes to "fix" the state. Nothing was resolved
   during the outage, so the records still describe the last real observation.
4. When the engine answers again, wait for one reconciliation pass (20 seconds).
   `docker_unavailable` closes only when a pass actually re-observed the engine.
5. If a deployment was interrupted, inspect its events. The maintenance loop
   fails it with a reason and queues a replacement; a deployment that is still
   `BUILDING` after the lease expired is a bug, not expected behaviour.
