# Database design

PostgreSQL 16. Migrations are embedded into the API binary and applied at startup,
in order, inside `schema_migrations` bookkeeping. They are forward-only; there are
no destructive down-migrations. The database is bound to `127.0.0.1:55432` by
`docker-compose.yml`.

## Principles

- **Intent and observation are separate.** `deployments`, `routes` and `env_vars`
  are intent; `containers`, `deployment_metrics`, `health_checks` and
  `request_metrics` are observations.
- **State changes are conditional.** Every transition is
  `UPDATE deployments SET state=$new WHERE id=$id AND state=$expected`; a lost race
  affects zero rows and is surfaced as a conflict, not silently overwritten.
- **Secrets are ciphertext.** Values in `env_vars` are AES-256-GCM ciphertext with
  a per-value nonce; the key lives outside the database in
  `DOCKYARD_ENCRYPTION_KEY_FILE`. The API never returns a value, only a masked
  preview and the key name.
- **History is append-only** for events, logs, metrics, health checks, audit and
  security events. Retention is enforced by a scheduled prune, not by rewriting
  rows.

## Tables

| Table | Purpose | Key constraints |
|---|---|---|
| `users` | Operators | `lower(email)` unique, `username` unique, Argon2id hash, `is_admin` |
| `sessions` | Opaque sessions | `token_hash` unique (SHA-256), per-session `csrf_token` hash, `expires_at` |
| `organizations` | Tenant boundary | `slug` unique |
| `organization_members` | Membership and role | PK `(organization_id, user_id)` |
| `projects` | Deployment target | `(organization_id, slug)` unique, soft delete via `deleted_at` |
| `repository_connections` | GitHub account per org | `(organization_id, provider)` unique, opaque token ciphertext |
| `deployments` | Immutable deployment records | `(project_id, number)` unique, `idempotency_key` unique per project, partial unique index: one `RUNNING` per project |
| `deployment_events` | State transitions | `deployment_id`, `from_state`, `to_state`, `message`, `created_at` |
| `build_jobs` | Durable queue | `state`, `lease_expires_at`, `attempts`, `worker_id`, `deployment_id` unique |
| `build_logs` | Build output | `(deployment_id, seq)` unique, `stream`, `line`, `ts` |
| `containers` | Observed runtime | `docker_id` unique per live row, `host_port`, `state`, `health`, `removed_at` |
| `runtime_jobs` | Async deploy/restart/stop | `state`, `lease_expires_at`, `deployment_id`, `action` |
| `routes` | Hostname → deployment | `hostname` unique, `project_id`, `deployment_id` |
| `env_vars` | Project configuration | `(project_id, key)` unique, ciphertext + nonce, `is_secret` |
| `deployment_metrics` | Container samples | `deployment_id`, `container_id`, `ts`; nullable CPU/memory |
| `health_checks` | Probe history | `deployment_id`, `checked_at`, `ok`, `status_code`, `latency_ms` |
| `runtime_logs` | Application output | `(deployment_id, seq)` unique, `stream`, `line`, `ts` |
| `request_metrics` | Edge request log | `ts`, `hostname`, `project_id`, `status`, `latency_ms` |
| `audit_logs` | Mutating actions | `actor_id`, `organization_id`, `action`, `target`, `created_at` |
| `security_events` | Auth and abuse signals | `kind`, `severity`, `actor`, `ip`, `detail` |
| `webhook_deliveries` | Replay protection and history | `delivery_id` unique, `event`, `status`, `received_at` |
| `drift_reports` | Reconciliation findings | `kind`, `resource`, `detail`, `detected_at`, `resolved_at` |

`schema_migrations` records applied filenames and checksums.

## Indexes and access patterns

The dashboard and worker have a small number of hot queries; indexes follow them:

- deployments by project, newest first: `(project_id, number DESC)`.
- deployment list by organization and state (overview counts): `(organization_id, state)`.
- live container lookup: partial index on `containers(deployment_id) WHERE removed_at IS NULL`.
- application routing: `routes(hostname)` unique; join to newest container by
  `(deployment_id, created_at DESC)`.
- metrics windows: `deployment_metrics(deployment_id, ts DESC)`, and
  `request_metrics(project_id, ts DESC)`.
- log pagination: `build_logs(deployment_id, seq)`, `runtime_logs(deployment_id, seq)`.
- queue claim: `build_jobs(state, lease_expires_at)` for `SKIP LOCKED` scans.

## Concurrency

- **Job claiming** uses `SELECT … FOR UPDATE SKIP LOCKED` inside a transaction,
  then sets `state='claimed'`, `worker_id` and a lease deadline. Two workers cannot
  claim the same job.
- **Leases** are renewed by a heartbeat while a build runs. Expiry makes the job
  claimable again; the maintenance loop fails the interrupted deployment and
  queues exactly one replacement (`recover:<deployment-id>` idempotency key).
- **Promotion** locks the project row, supersedes other `RUNNING` deployments,
  marks the new one `RUNNING` and repoints the route in one transaction. The
  partial unique index is the invariant of record.
- **Deployment numbering** is allocated inside the same transaction that inserts
  the deployment, using the project row lock, so numbers are dense and unique.
- **Idempotency**: `(project_id, idempotency_key)` unique; a duplicate insert
  returns the existing row. Webhook deliveries are unique by GitHub delivery id.

## Tenant isolation

Every query that returns project data filters by the caller's organization id; the
API derives it from the session, never from a request field. The tests in
`tests/integration` create two organizations and assert that the second cannot read
or mutate the first's projects, deployments or logs.

**Row-Level Security is not enabled.** This is a deliberate, documented gap: the
application is scoped to a single operator, and RLS would give a false sense of
safety without per-request database roles. The security assessment marks the RLS
checklist item FAIL for that reason, and the integration tests verify application
scoping rather than database-enforced isolation.

## Retention

`Store.Prune` runs hourly from the worker:

- build and runtime logs older than 7 days,
- request metrics older than 7 days,
- metrics/health samples older than 30 days.

Deployments, events and audit rows are not pruned automatically; deleting a
project soft-deletes it and removes its route and container.

## Backups

There is no built-in backup scheduler. For a production deployment use
`pg_dump`/WAL archiving and back up the encryption key separately — ciphertext
without the key is unusable, and the key is intentionally not in the database.
