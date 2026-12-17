# Production installation

This document describes the container install that exists in `deploy/`. It is a
separate Compose file from the development `docker-compose.yml`; the development
setup is unchanged.

Status of each part is labelled: **verified** means it was run on this host,
**not verified** means the code exists but was not exercised.

## Prerequisites

- Linux host with Docker Engine and the Compose v2 plugin.
- A domain name if the platform is reachable from the internet.
- A TLS terminator in front of the API and the edge proxy. Dockyard does not
  speak TLS itself.

## Files

| File | Purpose |
|---|---|
| `deploy/compose.production.yml` | API, worker, proxy, PostgreSQL, volumes, health checks, limits |
| `deploy/Dockerfile` | One image with all three binaries and the embedded dashboard |
| `deploy/.env.production.example` | Every setting, with no real credential |
| `deploy/generate-secrets.sh` | Writes `deploy/secrets/encryption.key` |

## Install

```bash
git clone <dockyard-repository> dockyard
cd dockyard/deploy

cp .env.production.example .env
$EDITOR .env                 # every CHANGE_ME, the domain, and POSTGRES_PASSWORD
./generate-secrets.sh        # 32 random bytes, mode 0600

docker compose -f compose.production.yml up -d --build
```

`POSTGRES_PASSWORD` in `.env` and the password inside `DATABASE_URL` must be the
same value. Compose refuses to start PostgreSQL when `POSTGRES_PASSWORD` is
unset, so there is no silent default.

PostgreSQL is published only on `127.0.0.1:${POSTGRES_PORT}`. The API, worker and
proxy use host networking because the edge proxy dials each application
container on `127.0.0.1`; a bridge network would make `127.0.0.1` the container
itself. The database is therefore reachable on the host loopback and nowhere
else.

## First run

There is no default account. The first registration creates the platform
administrator and an organization. After that, registration is closed unless
`DOCKYARD_ALLOW_REGISTRATION=true`.

```bash
curl -sS -c jar -X POST https://dockyard.example.com/api/auth/register \
  -H 'Content-Type: application/json' \
  -d '{"email":"you@example.com","username":"operator","password":"a long passphrase"}'
```

`GET /api/meta` reports `first_run` before setup and `registration_open: false`
after it. The setup route is the ordinary registration route, so it cannot be
called a second time on an initialised instance with a public account.

If the administrator password is lost, reset it on the host with a one-off
database update is **not** supported: passwords are Argon2id hashes. Use a
database restore from before the loss, or create a new account while
`DOCKYARD_ALLOW_REGISTRATION=true` is temporarily enabled, then turn it off.

## Health

| Probe | Meaning |
|---|---|
| `GET /api/health/live` | The API process answers. It does not check dependencies |
| `GET /api/health` / `/api/health/ready` | PostgreSQL and Docker are reachable too; `503` when a critical dependency is down |
| `docker compose ps` | `postgres`, `api`, `worker` and `proxy` health states |

The API container's health check uses `/api/health/live` on purpose: a Docker
daemon hiccup must not restart a healthy API. Monitor readiness separately.

## TLS and host headers

Terminate TLS on the host and forward to the loopback addresses in `.env`:

```caddy
dockyard.example.com {
    reverse_proxy 127.0.0.1:8090
}
*.apps.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

Set `DOCKYARD_COOKIE_SECURE=true` and `DOCKYARD_API_BASE_URL` to the public HTTPS
origin. With `DOCKYARD_COOKIE_SECURE=true` over plain HTTP the browser will not
store the session cookie; that is deliberate.

Dockyard does not honour `X-Forwarded-For` from clients. The API records the
socket peer as the client address. Put the terminator on the same host and keep
the API on loopback.

## Security boundary

The worker mounts `/var/run/docker.sock`. That is root-equivalent on the host:
anyone who can reach the worker's configuration can run a privileged container.
Consequences:

- Do not expose the API to untrusted users.
- Keep the Docker socket off any TCP endpoint.
- The container runs as root because the socket requires it. This is documented
  instead of being hidden.
- Only deploy repositories you trust. A build executes repository code in
  BuildKit with network access.

The master key is mounted read-only at
`/run/dockyard/secrets/encryption.key`. It is not in PostgreSQL and not in the
image (`/deploy/secrets/` and `/deploy/.env` are excluded by `.dockerignore`).
Back it up separately. Without it, stored secrets cannot be decrypted.

## Operations

```bash
# logs
docker compose -f compose.production.yml logs -f api worker

# restart one component
docker compose -f compose.production.yml restart worker

# stop everything, keep data
docker compose -f compose.production.yml down

# stop everything and delete the database and build volumes (destructive)
docker compose -f compose.production.yml down -v

# back up the database (custom-format dump, checksum, row-count manifest)
./scripts/backup.sh ./backups

# restore into a new, separate database and verify row counts
./scripts/restore.sh --backup ./backups/dockyard-<stamp>.dump --target-db dockyard_restored --yes
```

Data lives in the named volumes `pgdata` and `build`, prefixed with the Compose
project name. Application containers and images are not removed by `down`.

## What was verified

On 10 December 2026, on this host, with Docker 27 and Compose v2, using a
throwaway Compose project (`dockyard-selftest`) on ports 18090/18080/15543. Rows dated 17 December 2026 were added from rehearsals in a disposable Docker-in-Docker stack:

| Check | Result |
|---|---|
| Image build from `deploy/Dockerfile` | **verified** — dashboard typecheck and bundle, three Go binaries, one image |
| `docker compose config` | **verified** — file is valid and interpolates |
| PostgreSQL starts with a real password and a health check | **verified** |
| API, worker and proxy become `healthy` | **verified** |
| `GET /api/health/live` | **verified** — `200` |
| `GET /api/health` (readiness) | **verified** — `database: ok`, `docker: ok` |
| First registration creates an administrator | **verified** — `is_admin: true` |
| Second registration is refused | **verified** — `403 registration_closed` |
| Login and CSRF-protected write | **verified** — project created through the API |
| Project creation runs a real `git ls-remote` | **verified** — an unreachable path was refused |
| Secret is encrypted at rest | **verified** — 40-byte ciphertext, plaintext absent from the column |
| Secret is not returned by the API | **verified** — `revealed: false`, no value in the payload |
| Deployment runs inside the container install | **verified** — worker rebuilt and deployed a real application, readiness passed, routing answered |
| Clean teardown of the test project | **verified** — containers and both test volumes removed |
| A deployment that reaches `RUNNING` in this container install | **verified** — `scripts/acceptance.sh` deploys, redeploys and rolls back a Git-backed application |
| Host reboot recovery | **not verified** — a host reboot was not tested; a Docker daemon restart was rehearsed in a disposable stack — see [DOCKER_RECOVERY.md](DOCKER_RECOVERY.md) |
| Backup and restore | **verified** — `scripts/backup.sh` / `scripts/restore.sh`, restored into a separate database and a new volume, checksums and row counts compared |
| Upgrade from one release to the next | **verified** — binary and schema rehearsal from `2da6501` (schema `0014`) to the current tree (schema `0015`), plus an image-to-image swap in a disposable Docker-in-Docker stack; a host Compose upgrade was not run — see [UPGRADING.md](UPGRADING.md) |
| TLS and certificate provisioning | **not tested here** — the terminator is external |
