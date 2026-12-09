# Multi-service evidence

Recorded on the local stack (API `127.0.0.1:8090`, worker, edge `127.0.0.1:8080`)
against the three-service fixture: a static nginx `frontend/`, a Python `api/`
on port 8000 and a portless `worker/`. Projects: `mso-demo`, `mso-two` and
`mso-compose`.

Every command below was run against real containers. Where a value is shown, it
came from the API, the database or the Docker engine.

## Status in one table

| Area | Implemented | Unit-tested | Integration-tested | Runtime-verified |
| --- | --- | --- | --- | --- |
| Static frontend on port 80 behind a read-only / no-capability policy | yes | yes | — | yes |
| Public URL serving HTML, JS and CSS | yes | — | — | yes |
| Per-service builds and immutable digests | yes | — | — | yes |
| Dependency-ordered startup, parallel inside a layer | yes | yes (`internal/graph`) | — | yes |
| Application promotion with real HTTP verification | yes | — | — | yes |
| Pre-promotion failure leaves the old version serving | yes | — | — | yes |
| Post-promotion failure triggers one bounded rollback | yes | — | — | yes |
| Manual application rollback restores every service digest | yes | — | yes | yes |
| Cross-project network isolation | yes | — | — | yes |
| Compose validate / reject / import / deploy | yes | yes | — | yes |
| Service logs and metrics from the engine | yes | — | — | yes |
| Multi-service UI (services, detail, logs, metrics, history) | yes | typecheck | — | yes (screenshot) |
| Resource limits enforced at container creation | yes | — | — | yes |
| DIR diagnosis rules specific to multi-service failures | partial | — | — | partial |
| Automatic resource adjustment | no (documented as future work) | — | — | — |

## Root cause of the frontend refusal

The reported symptom was `dial tcp 127.0.0.1:<port>: connect: connection
refused` while the API sibling was healthy. The port mapping was correct. The
container was dead:

```
$ docker run --rm --cap-drop ALL --security-opt no-new-privileges:true --read-only \
    --tmpfs /tmp:rw,noexec,nosuid,size=64m -p 127.0.0.1:18080:80 <frontend image>
/docker-entrypoint.sh: Configuration complete; ready for start up
[emerg] mkdir() "/var/cache/nginx/client_temp" failed (30: Read-only file system)
$ curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:18080/   # 000
```

With the image's own root filesystem the same image also failed on `chown`, because
the nginx master needs `CAP_CHOWN` to hand its cache directories to the worker
user, and Dockyard drops every capability:

```
[emerg] chown("/var/cache/nginx/client_temp", 101) failed (1: Operation not permitted)
```

So the defect was the generated image, not the port model: the stock nginx image
cannot start under Dockyard's container policy.

### Fix

`intel.RenderSingle` now generates a static image that runs as UID 101 with its
own `/etc/nginx/nginx.conf`:

- `listen 80;` and `listen [::]:80;` on all interfaces,
- `pid /tmp/nginx.pid;`, all `*_temp_path` under `/tmp`,
- `error_log /dev/stderr`, `access_log /dev/stdout`,
- `USER 101`, `EXPOSE 80`.

`/tmp` is already a tmpfs in every Dockyard container, so no other writable path
is needed. `intel.StaticPort = 80` is now the single source of truth for the
container port of a static service, and `Report.Plan` forces it even when a
project build config asks for another port.

Verified with the same restrictions as production:

```
$ docker run -d --cap-drop ALL --security-opt no-new-privileges:true --read-only \
    --tmpfs /tmp:rw,noexec,nosuid,size=64m -p 127.0.0.1:18083:80 <new image>
$ curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:18083/   # 200
```

Regression tests: `internal/intel/render_static_test.go`
(`TestStaticImageServesAsUnprivilegedNginx`, `TestStaticPlanUsesContainerPort80`),
`internal/worker/ports_test.go` (internal→published port mapping).

## Public routing

`RouteTargets` resolved a route to the newest container of the deployment instead
of the public service; the lateral join referenced an alias that did not exist, so
the edge rejected every SQL refresh with `missing FROM-clause entry for table "c"`
and served 404. The join now selects `containers` aliased `sc` and filters on
`r.service_name`. Covered by `TestRouteTargetsSelectsThePublicService` against the
real database.

```
$ curl -s -D- -o /tmp/fe.html -H 'Host: mso-demo.localhost' http://127.0.0.1:8080/
HTTP/1.1 200 OK
Content-Type: text/html
$ grep -o 'MSO frontend\|version-b' /tmp/fe.html
MSO frontend
version-b
$ curl -o /dev/null -w '%{http_code} %{content_type}\n' -H 'Host: mso-demo.localhost' http://127.0.0.1:8080/app.js
200 application/javascript
$ curl -o /dev/null -w '%{http_code} %{content_type}\n' -H 'Host: mso-demo.localhost' http://127.0.0.1:8080/styles.css
200 text/css
```

The API is not public: the same request for `/version` returns the frontend's
`index.html`, and the API answers only inside the project network:

```
$ docker run --rm --network dockyard-project-mso-demo curlimages/curl -s http://api:8000/version
{"service": "api", "version": "b"}
```

## Application lifecycle

- Builds: one clone per deployment, one build per service, tag
  `dockyard/<slug>:<deployment>-<service>`, digest persisted before start.
- Portless services: a worker's generated image now has no `EXPOSE` and no
  `HEALTHCHECK` (`build.stripPortContract`); readiness is "still running after the
  4 s grace period". Before this fix the worker was probed on a port it never
  opened and every deployment failed.
- State machine: the application deployment follows the same states as a single
  container (`STARTING → HEALTH_CHECKING → DEPLOYING → RUNNING`). A missing
  `HEALTH_CHECKING` step used to fail promotion with
  `invalid deployment state transition: STARTING → DEPLOYING`.
- Failure attribution: only the service that failed is marked `failed`; its
  siblings are `stopped` with "candidate discarded because <service> failed".

Pre-promotion failure (branch `c`: `/health` returns 503):

```
state=STARTING serving=version-b  ... state=FAILED serving=version-b
failure_reason: service "api" is not ready: status 503 (after 61 attempts over 1m0s)
services: api failed | frontend stopped | worker stopped
containers left for the failed candidate: 0
```

## Traffic promotion

Branch `b` changes the version string. During build and startup the old version
kept serving, and only the promoted candidate answered afterwards:

```
1 state=QUEUED   serving=version-a
2 state=BUILDING serving=version-a
3 state=BUILDING serving=version-a
4 state=BUILDING serving=version-a
5 state=STARTING serving=version-a
6 state=STARTING serving=version-a
7 state=RUNNING  serving=version-b
```

## Rollback

Automatic, after promotion (branch `e`: `/health` answers 200 once, then 503):

```
cand=STARTING serving=version-b
cand=RUNNING  serving=version-e        # promoted
application failed after promotion: post-promotion verification failed: api (status 503)
17:RUNNING(rb) | 16:FAILED serving=version-b
$ curl -H 'Host: mso-demo.localhost' http://127.0.0.1:8080/   # version-b
```

The rollback is recorded as remediation `application_rollback` with the failed and
restored deployment numbers, and it is attempted once per failed deployment.

Manual, through `POST /api/deployments/{id}/rollback`: deployment #15 restored the
three digests of #13 exactly and served `version-b`:

```
api|sha256:975e77ee…  frontend|sha256:1ce56cc4…  worker|sha256:bcdcd24c…
```

Fixes needed for that path: `CreateDeployment` no longer demands a
deployment-level image for an application rollback (the images are per service),
and the rollback handler no longer rejects application targets without one.

## Project isolation

Two projects deployed at the same time (`mso-demo`, `mso-two`), each with `api`
and `frontend`:

```
$ docker network ls --filter name=dockyard-project
dockyard-project-mso-demo
dockyard-project-mso-two
$ docker inspect <container> --format '{{range $k,$v := .NetworkSettings.Networks}}{{$k}}{{end}}'
dockyard-mso-two-1-api: dockyard-project-mso-two
dockyard-mso-demo-17-api: dockyard-project-mso-demo
$ docker run --rm --network dockyard-project-mso-demo curlimages/curl -s http://api:8000/version
{"service": "api", "version": "b"}          # project A's own API
$ docker run --rm --network dockyard-project-mso-two curlimages/curl -s http://api:8000/version
{"service": "api", "version": "b"}          # project B's own API
$ docker run --rm --network dockyard-project-mso-demo curlimages/curl -s http://dockyard-mso-two-1-api:8000/version
http 000                                     # no name resolution across projects
$ docker run --rm --network dockyard-project-mso-demo curlimages/curl -s http://172.22.0.2:8000/version
http 000                                     # no route across projects
```

Both public routes resolved to their own project (`mso-demo.localhost` →
`version-b`, `mso-two.localhost` → `version-b`) and deploying one project did not
interrupt the other.

## Compose import

Safe file (frontend, api, worker, dependencies, internal ports, health check):

```
POST /api/projects/{id}/compose/validate  → valid=true rejected=false
  api      build_root=api      port=8000 depends_on=[]
  frontend build_root=frontend port=80   depends_on=["api"]
  worker   build_root=worker   port=0    depends_on=["api"]
```

Unsafe file (`privileged: true`) is refused and written nothing:

```
POST /api/projects/{id}/compose/import → HTTP 422
diagnostics: rejected/privileged: service "app" requests privileged mode
```

Import then deploy:

```
import → 201; services api=private, frontend=public, worker=private
deployment → RUNNING
$ curl -H 'Host: mso-compose.localhost' http://127.0.0.1:8080/   # MSO frontend, version-b
$ docker run --rm --network dockyard-project-mso-compose curlimages/curl -s http://api:8000/version
{"service": "api", "version": "b"}
```

A re-import updates services whose source is `compose` and never overwrites an
operator-owned definition. A Compose `command:` is now used as the start command
of the built image.

## Resource limits

Containers are created with the configured limits, enforced by the engine:

```
$ docker inspect <api container> --format '...'
memory=536870912 nanocpus=1000000000 pids=256 caps_dropped=[ALL]
security=[no-new-privileges:true] restart=no
$ docker inspect <frontend container> ...
user=101
```

## UI

- Services tab on the project page: counts, per-service state/health/port/
  restarts/digest/dependencies and the dependency graph.
- Service detail page: state, image and digest, ports, metrics snapshot, real
  container logs, health verification, configuration, deployment history.
- Deployment view: per-service states for the selected deployment and the
  persisted event timeline.
- Configuration tab: recorded configuration versions (read-only; promotion is a
  verified backend action).

Screenshots: `docs/evidence-mso-services-tab.png`,
`docs/evidence-mso-service-detail.png`.

Checks: `bun x tsc --noEmit -p .` (clean) and `scripts/build-web.sh` (bundle built).

## Known limitations

- DIR has no new failure codes for multi-service-specific faults; existing codes
  classify them (`health`, `build`, `startup_timeout`).
- Automatic resource adjustment is not implemented and is not claimed.
- Compose support is still the documented safe subset; named volumes and
  networks are not modelled.
- UI was checked in one desktop viewport; narrow-width tables were seen cramped.
- The version A–E branches used for promotion tests live in a temporary git repo
  created by `examples/multi-service/versions.sh`; the application itself is in
  the repository.
