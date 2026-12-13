# Dockyard HTTP API

Base URL: `http://127.0.0.1:8090` by default. All responses are JSON except log
downloads, SSE streams and dashboard assets. There is no API version prefix: the
dashboard and API ship in the same binary, and breaking changes are recorded in
[CHANGELOG.md](../CHANGELOG.md). External clients should pin a release.

## Authentication

Sessions are opaque random tokens in an `HttpOnly`, `SameSite=Lax` cookie
(`dockyard_session`), valid for `DOCKYARD_SESSION_TTL` (default 7 days). There is
no bearer-token API; automation logs in like the dashboard does.

```bash
curl -s -c jar -X POST http://127.0.0.1:8090/api/auth/login \
  -H 'Content-Type: application/json' \
  -d '{"email":"aman@dockyard.local","password":"dockyard-demo-password"}'
```

The response contains a `csrf_token` that is also available from
`GET /api/auth/me`. Every state-changing request (`POST`, `PUT`, `PATCH`,
`DELETE`) must send it:

```
X-CSRF-Token: <token>
```

The token is bound to the session row (never placed in a cookie, so a sibling
subdomain cannot read it) and compared in constant time. Requests with a missing
or wrong token get `403 csrf_failed`.

## Errors

```json
{"error":{"code":"project_not_found","message":"project not found"}}
```

| Status | When |
|---|---|
| `400` | Invalid JSON, failed validation, invalid identifier |
| `401` | No session, expired session, bad credentials |
| `403` | CSRF failure, wrong origin, insufficient role |
| `404` | Unknown route or resource not visible to this organization |
| `409` | Illegal state transition, duplicate, nothing to cancel |
| `429` | Rate limit exceeded (`Retry-After` present) |
| `500` | Unexpected failure; details are in the server log, not the response |

Rate limiting applies to `/api/*` per source IP (`DOCKYARD_RATE_LIMIT`, default
240/min). `X-Forwarded-For` is ignored when deriving the client address; see the
security assessment.

## Pagination

List endpoints accept `limit` (default 50, max 200) and, where noted, `offset` or
`before`. Responses include `next_before`/`next_cursor` when more rows exist.
Deployment logs accept `limit` (max 2000), `before` (sequence cursor), `q` (search)
and `stream` (severity filter where available).

## Endpoints

### Public

| Method | Path | Description |
|---|---|---|
| GET | `/api/health` | Liveness of the API process and its dependencies (`ok`/`degraded`) |
| GET | `/api/meta` | Environment, version, GitHub configuration state, local-domain notice |
| POST | `/api/auth/register` | First-run operator registration (disabled afterwards unless `DOCKYARD_ALLOW_REGISTRATION=true`) |
| POST | `/api/auth/login` | Email + password; sets session cookie; returns `csrf_token` |
| POST | `/api/webhooks/github` | HMAC-verified push webhook |
| GET | `/api/auth/github/callback` | GitHub OAuth callback (state cookie validated) |

### Session

| Method | Path | Description |
|---|---|---|
| GET | `/api/auth/me` | Current user, organization, CSRF token |
| POST | `/api/auth/logout` | Revokes the session |
| POST | `/api/auth/password` | Changes password; revokes other sessions |
| POST | `/api/auth/delete` | Deletes the account and owned data; requires the password |
| GET | `/api/auth/github/start` | Starts GitHub OAuth (409 if not configured) |

### Projects

| Method | Path | Description |
|---|---|---|
| GET | `/api/overview` | Counts and recent deployments for the dashboard |
| GET | `/api/projects` | Projects visible to the caller's organization |
| POST | `/api/projects` | Creates a project from a repository |
| GET | `/api/projects/{id}` | Project, live deployment, recent deployments, URL |
| PATCH | `/api/projects/{id}` | Name, branch, build configuration, health path |
| DELETE | `/api/projects/{id}` | Soft-deletes, stops the container, removes the route |
| GET/PUT | `/api/projects/{id}/env` | List (masked) or replace environment variables |
| DELETE | `/api/projects/{id}/env/{key}` | Removes one variable |
| GET | `/api/projects/{id}/deployments` | Deployment history |
| POST | `/api/projects/{id}/deployments` | Queues a deployment (`ref`, optional `idempotency_key`) |
| GET | `/api/projects/{id}/metrics` | Container metric samples (`minutes`, default 60) |
| GET | `/api/projects/{id}/traffic` | Request counts, status classes, latency aggregates |
| GET | `/api/projects/{id}/containers` | Containers and their observed state |

Creating a project:

```bash
curl -s -b jar -H "X-CSRF-Token: $CSRF" -X POST http://127.0.0.1:8090/api/projects \
  -H 'Content-Type: application/json' \
  -d '{"name":"Go API","repo_provider":"git","repo_url":"/home/aman/Dock_Yard/examples/go-api",
       "repo_branch":"master","build_config":{"language":"go","port":8080,"health_path":"/healthz"}}'
```

`repo_url` accepts a filesystem path or an HTTPS clone URL. SSH URLs are rejected
because Dockyard does not manage deploy keys. The response is the project object
shown by `GET /api/projects/{id}` (fields include `id`, `slug`, `subdomain`,
`url`, `build_config`).

### Deployments

| Method | Path | Description |
|---|---|---|
| GET | `/api/deployments` | All deployments in the organization (`project_id`, `state`, `limit`) |
| GET | `/api/deployments/{id}` | Deployment, build config, durations, image digest, failure reason |
| POST | `/api/deployments/{id}/cancel` | Cancels an active deployment through the state machine |
| POST | `/api/deployments/{id}/rollback` | New deployment reusing this deployment's image |
| POST | `/api/deployments/{id}/restart` | Restarts the container (runtime job) |
| POST | `/api/deployments/{id}/stop` | Stops the deployment (runtime job) |
| GET | `/api/deployments/{id}/events` | Ordered state transitions with messages |
| GET | `/api/deployments/{id}/logs` | Build/runtime/platform logs (`type`, `q`, `limit`, `before`) |
| GET | `/api/deployments/{id}/logs/stream` | SSE stream of new log lines (`type`) |
| GET | `/api/deployments/{id}/metrics` | Metric samples for this deployment |
| GET | `/api/deployments/{id}/health` | Health-check history with status codes and latency |
| GET | `/api/deployments/{id}/intelligence` | Inspection, preflight findings, diagnoses, remediations and derived recovery status in one response |
| POST | `/api/deployments/{id}/remediations/{rid}/approve` | Applies a proposed repair to the project configuration and queues a new deployment |
| POST | `/api/deployments/{id}/remediations/{rid}/reject` | Records the refusal; the deployment stays failed and nothing is applied |
| GET | `/api/intelligence/metrics` | Deployment-intelligence metrics (`window=24h\|7d\|30d\|all`) with provenance |

Deployment creation is idempotent per project: repeating a request with the same
`idempotency_key` returns the existing deployment instead of queueing another.
Rollback to the currently live deployment returns `409 already_live`.

### Log streaming

```bash
curl -N -b jar "http://127.0.0.1:8090/api/deployments/$ID/logs/stream?type=build"
```

Events are `text/event-stream` with JSON data lines:

```
data: {"seq":128,"ts":"2026-12-06T07:39:04Z","type":"build","stream":"stdout","line":"#12 exporting layers"}
```

`type` is `build`, `runtime` or `platform`. The stream ends when the deployment
reaches a terminal state; clients reconnect and pass `?after=<seq>` to resume.
Streams require a valid session; an unauthenticated request gets `401` before any
event is written.

### Runtime

| Method | Path | Description |
|---|---|---|
| GET | `/api/projects/{id}/containers` | Container name, docker id, state, port, health, restart count |
| POST | `/api/deployments/{id}/restart` | Graceful stop + start, with a persisted runtime job |
| POST | `/api/deployments/{id}/stop` | Stops and marks the deployment `STOPPED` |

Runtime actions are asynchronous: the API writes a `runtime_jobs` row and returns
`202`; only the worker executes it. Poll the deployment or its events.

### Observability and security

| Method | Path | Description |
|---|---|---|
| GET | `/api/infrastructure` | Containers, host capacity, drift reports, worker state |
| GET | `/api/drift` | Open reconciliation findings |
| GET | `/api/reconciliation` | Last reconciliation pass, recent passes, open difference count |
| GET | `/api/system/info` | Versions, configuration flags, build/run limits |
| POST | `/api/system/cleanup` | Removes containers of terminal deployments and orphaned build dirs |
| GET | `/api/system/diagnostics` | Docker, database, queue, workers, backups, release evidence (administrator only) |
| GET | `/api/system/build-cache` | Build-cache inventory from the engine (administrator only) |
| POST | `/api/system/build-cache/reclaim` | Bounded, measured prune of unused build cache (administrator only) |
| GET | `/api/security/events` | Authentication and security events (`limit`, `before`) |
| GET | `/api/audit-logs` | Mutating actions with actor, target and timestamp |
| GET | `/api/github/repos` | Repositories for the connected GitHub account |
| GET | `/api/github/repos/{owner}/{repo}/branches` | Branches of one repository |

## SSE and caching

`/api/*` responses carry `Cache-Control: no-store`. The dashboard is served with a
strict Content-Security-Policy (`script-src 'self'`, object-src none, frame-ancestors
none) and no inline scripts. Only the embedded bundle is served; there is no
arbitrary file serving.

## Not exposed

There is intentionally no endpoint for raw Docker socket access, container exec,
image pushes, arbitrary commands or host filesystem operations.
