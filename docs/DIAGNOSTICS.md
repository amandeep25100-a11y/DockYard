# Operator diagnostics

`GET /api/system/diagnostics` is one administrator-only read of the
installation. It never contains a secret, a token, a decrypted environment
value or a backup's contents.

## 1. What it reports

| Section | Source | Failure behaviour |
|---|---|---|
| `docker` | A real `Ping` with a 3-second bound, plus the negotiated API version | `reachable: false` with the error |
| `database` | `Ping` with a 3-second bound, plus pool counters | `reachable: false` with the error |
| `queue_depth` | `build_jobs` in `queued` | `available: false` |
| `workers` | Active build leases with their expiry | `available: false` |
| `last_reconciliation` | The newest `reconcile_runs` row | `available: false` |
| `disk` | `statfs("/")` in the API process | `available: false` |
| `backups` | Newest `*.dump` and `*.tar.gz` in `DOCKYARD_BACKUP_DIR` | `available: false` with the reason |
| `release` | `manifest.json` and `signing.json` in `DOCKYARD_RELEASE_DIR` | `available: false` with the reason |

`generated_at` is the time the measurements were taken. A consumer must treat a
value with `available: false` as unknown, never as zero.

## 2. Configuration

| Variable | Default | Meaning |
|---|---|---|
| `DOCKYARD_BACKUP_DIR` | `./backups` | Directory the backup scripts write to. The API only reads it. |
| `DOCKYARD_RELEASE_DIR` | empty | Directory with the release manifest, statement and signature. Empty means "not mounted"; the API then reports release evidence as unavailable. |

The API never creates a backup and never deletes one. Mount the backup directory
read-only when the API does not need to write it.

## 3. What it does not prove

- A backup file's age is not proof that it restores. Only a restore rehearsal
  proves that; see `docs/BACKUP_AND_RESTORE.md` and the acceptance run.
- A release directory that is absent reports `available: false`. That is not the
  same as an unsigned release; it means there is no evidence on this host.
- `workers` is derived from build leases. An idle worker is invisible by design;
  use the process supervisor for process liveness.
- The endpoint does not query Docker twice for build cache. Use
  `GET /api/system/build-cache` for that measurement.

## 4. Logs and correlation

Every API request logs `request_id`, method, path, status, bytes, duration, peer
address and user id. The worker logs `deployment_id` and `job_id` when it claims
or finishes work, and reconciliation logs each repair with the resource it
touched. No log line contains a secret value, a session token, a password or a
private key: the secret store encrypts values before they reach a row, and the
API redacts them in every response.

A request id is returned in the `X-Request-ID` response header. Use it to find
the matching `http_request` log line.
