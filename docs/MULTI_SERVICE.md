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
7. Only then is traffic switched (`PromoteDeployment` with the public service),
   and the previous application's containers are retired. Images are never
   deleted.
8. After promotion the application is verified again. If it stopped being
   healthy, one automatic rollback restores the complete previous application
   version (all services, their digests, ports, health paths and dependencies) as
   a new deployment. The failed deployment is preserved, and the rollback is
   recorded as a remediation with the follow-up deployment that must verify it.

## Compose

`internal/compose` parses a conservative YAML subset and rejects, with a reason
per service: privileged mode, host networking, host PID/IPC, capabilities,
devices, unconfined security options, host bind mounts and Docker socket mounts.
Nothing is imported from a rejected file. Variables are imported by name only —
values never leave the file. Unsupported keys warn instead of being silently
dropped.

## API

```
GET    /api/projects/{id}/services
POST   /api/projects/{id}/services
PATCH  /api/services/{id}
DELETE /api/services/{id}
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

## Evidence and limits

`examples/multi-service` is a three-service fixture (static frontend, Python API,
background worker) used for the end-to-end run in `docs/MULTI_SERVICE_EVIDENCE.md`.
