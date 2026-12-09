# Multi-Service Orchestration

Dockyard deploys an application, not a pile of containers. A project can hold
several services that are built, started and verified independently while one
application lifecycle owns traffic, history and rollback.

## Model

| Table | Meaning |
| --- | --- |
| `deployments` | The **application deployment**. Existing rows keep working; `kind` is `single` or `application` and `network_name` records the isolated network. |
| `services` | The durable definition of each part (`name`, `type`, `image` or build root/Dockerfile, port, health path, `depends_on`, `public`, limits). `source` is `detected`, `configured` or `compose`. |
| `service_deployments` | One row per service per deployment: image tag, immutable digest, state, ports, timings, error. This is what an application version *is*. |
| `configuration_versions` | Promoted configuration history (project or service scope) with rule, evidence, operator and the deployment that verified it. |

Detection never overwrites a `configured` or `compose` row: a user's service
definition always wins. A single-container project has no service rows and needs
no migration of its data.

## Port model

| Concept | Field | Rule |
| --- | --- | --- |
| `container_port` | `services.internal_port`, `service_deployments.internal_port` | The port the process really listens on. A generated static image always uses **80**. A worker has none. |
| `host_port` | `containers.host_port`, `service_deployments.host_port` | Random loopback port, assigned by Docker. Used for health probes and the edge upstream. Never fixed, never public. |
| `host_bind_address` | `HostConfig.PortBindings[].HostIP` | Always `127.0.0.1`. |
| `public_port` | edge proxy port (`8080` by default) | The only port a user reaches. |
| `health_check_port` | same as `host_port` | Probes run from the Dockyard host. |
| `proxy_upstream` | `routes` → deployment → public service container | The edge forwards to `127.0.0.1:<host_port>` of the **public service only**. |

The reverse proxy runs on the host and does not join project networks, so the
loopback binding is the routing path. This keeps one predictable upstream model
instead of mixing host ports and in-network addresses. Only the public service
is registered in `routes`.

## Pipeline

1. The worker clones the repository once and inspects it.
2. If the project has service definitions, or detection finds two or more
   services, the deployment is an application deployment. Otherwise the classic
   single-container path runs unchanged.
3. Services are built in dependency layers; each build gets its own context and
   its own image tag (`dockyard/<slug>:<deployment>-<service>`), and its digest is
   persisted before anything starts.
4. The project network `dockyard-project-<slug>` is created (or reused). Every
   service is attached with a DNS alias equal to its name, so `http://api:8000`
   works. Only the public service is registered on the edge; internal services
   are reachable only inside that network.
5. Containers start layer by layer, in parallel inside a layer. A service with a
   port must answer its health path; a service without one must still be running
   after a 4 s grace period. A dependency is never considered ready because its
   container exists.
6. Docker's own view is checked: every container must be attached with its alias.
7. The deployment moves through `HEALTH_CHECKING` to `DEPLOYING`, and only then is
   traffic switched (`PromoteDeployment` with the public service). The previous
   application's containers are retired. Images are never deleted.
8. After promotion the application is verified again. If it stopped being
   healthy, one automatic rollback restores the complete previous application
   version (all services, their digests, ports, health paths and dependencies) as
   a new deployment. The failed deployment is preserved, and the rollback is
   recorded as a remediation with the follow-up deployment that must verify it.
   The rollback is attempted once per failed deployment, so no loop is possible.

## Generated static image

A static service is served by nginx on container port 80. The stock image cannot
run under Dockyard's policy: with every capability dropped the master cannot
`chown` its cache directories, and with a read-only root filesystem it cannot
create them. The generated image therefore:

- runs as `USER 101`,
- ships its own `/etc/nginx/nginx.conf` that listens on `0.0.0.0:80` and `[::]:80`,
- keeps the pid file and every temp path under `/tmp` (mounted as tmpfs),
- logs to stdout/stderr.

`intel.StaticPort` is the single source of truth for that port.

## Failure attribution

The service that fails is marked `failed` with its own error. Its siblings are
`stopped` with "candidate discarded because <service> failed". The application
deployment is `FAILED` and names the service. A failed candidate removes every
container it created; the active version keeps serving.

## Compose

`internal/compose` parses a conservative YAML subset and rejects, with a reason
per service: privileged mode, host networking, host PID/IPC, capabilities,
devices, unconfined security options, host bind mounts and Docker socket mounts.
Nothing is imported from a rejected file. Variables are imported by name only —
values never leave the file. Unsupported keys warn instead of being silently
dropped.

Import rules:

- a new service is created with source `compose`,
- a re-import updates services whose source is `compose`; a `configured` or
  `detected` definition is never overwritten,
- a Compose `command:` becomes the service's start command and is used by the
  build,
- one service becomes public: a static frontend first, otherwise the first
  backend with a port,
- `ports` are mapped to the container port; host publishing stays Dockyard's.

## API

```
GET    /api/projects/{id}/services
POST   /api/projects/{id}/services
PATCH  /api/services/{id}
DELETE /api/services/{id}
GET    /api/services/{id}
GET    /api/services/{id}/logs
GET    /api/services/{id}/metrics
GET    /api/services/{id}/deployments
GET    /api/deployments/{id}/services
POST   /api/deployments/{id}/rollback        (application-aware)
GET    /api/projects/{id}/configuration-history
POST   /api/projects/{id}/configuration-promotions
POST   /api/projects/{id}/compose/validate
POST   /api/projects/{id}/compose/import
```

Every route resolves the workspace from the session, then checks that the project
or service belongs to it. Paths in a service definition must be repository
relative; `..` and absolute paths are refused.

## UI

- Project → **Services**: application summary, per-service table and dependency
  graph. Data refreshes every 5 s from the API.
- Service detail (`#/services/{id}`): state, image tag and digest, ports, one
  engine metrics snapshot, bounded container logs, health verification,
  configuration and deployment history.
- Project → **Logs**: per-service states of the selected deployment plus the
  persisted event timeline.
- Project → **Configuration**: recorded configuration versions (read-only).

## Evidence and limits

`examples/multi-service` is the three-service fixture. Run
`bash examples/multi-service/versions.sh` to create a temporary git repository
with the `a`–`e` version branches used by the promotion, failure and rollback
tests. Results are in `docs/MULTI_SERVICE_EVIDENCE.md`.
