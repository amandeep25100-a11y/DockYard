# Persistent application storage

Dockyard can give a service a Docker named volume that it creates, labels and
tracks. The data lives in Docker, not in the container, so it survives
redeployment, rollback and container replacement.

Status labels: **verified** means it was run against real Docker and PostgreSQL
on this host; **not verified** means the code exists but was not exercised.

## Model

| Field | Meaning |
|---|---|
| `id` | The volume identity. It is also a label on the Docker volume |
| `project_id` | The owning project. Cross-project access is refused in SQL |
| `service_id` | The service that first declared it (informational) |
| `name` | Operator-facing name, unique per project, `^[a-z][a-z0-9-]{0,40}$` |
| `docker_name` | `dockyard-vol-<project-slug>-<name>` |
| `status` | `active`, `deleting` or `deleted` (history row) |
| `labels` | The labels written to Docker, kept for audit |
| `created_at`, `last_attached_at`, `last_backup_at` | Timestamps |

Migration `0010_managed_volumes.sql` adds `managed_volumes` and
`platform_settings`. The installation identity in `platform_settings` is created
once and never changes; it is the `dockyard.instance` label.

## Ownership

A Docker volume is Dockyard's only when all of these labels match the database
row and the running installation:

```
dockyard.managed=true
dockyard.instance=<installation id>
dockyard.project=<project uuid>
dockyard.volume=<volume uuid>
dockyard.volume.role=application-data
```

The worker inspects the volume before every container start and refuses to mount
it when a label is missing or different. A volume name alone is never accepted as
proof of ownership. Dockyard never adopts an existing Docker volume: creating a
volume whose Docker name already exists is a conflict.

## Mounts

A mount is part of the service build configuration:

```json
{"volume_id": "...", "mount_path": "/data", "read_only": false}
```

Because it is in `build_config`, it is versioned with the service, snapshotted
into every deployment, and restored by a rollback. The rules:

- The path must be absolute and clean, with no `..` and no `//`.
- `/`, `/proc`, `/sys`, `/dev`, `/tmp`, `/run`, `/etc/dockyard` and the Docker
  socket path are reserved.
- Duplicate and nested destinations in one service are refused.
- At most 10 mounts per service.
- A volume can be mounted read-only by any number of services. A second
  read-write mount is refused: two services writing to one filesystem is not a
  supported sharing mode.
- Host bind mounts are not available through this interface. The only paths a
  container receives are managed volumes and its own tmpfs.

## Lifecycle

| Event | Effect on the volume |
|---|---|
| Redeploy | Same volume is mounted again; data stays |
| Rollback | The previous deployment's snapshot names the same volume; data stays |
| Container removed | Volume is untouched |
| Deployment fails or candidate is discarded | Volume is untouched |
| Service removed | Volume is untouched; the mount disappears with the service |
| Project deleted (soft delete) | Volume row and Docker volume stay; data is preserved |
| Docker restart | Volume persists; the worker re-inspects labels before the next start |
| Dockyard restart | Metadata is in PostgreSQL; nothing is recreated |
| Volume deleted | Only when unattached, with the name as confirmation, after label check |

A missing Docker volume is an error at deploy time. Dockyard does not create an
empty replacement, because that would present an empty directory where the
application expects its data.

Orphaned volumes are reported through the volume list (a row whose Docker volume
is gone) and are never removed automatically.

## API

| Method | Path | Notes |
|---|---|---|
| `GET` | `/api/projects/{id}/volumes` | List with derived attachments |
| `POST` | `/api/projects/{id}/volumes` | `{name, description}`; creates the Docker volume |
| `GET` | `/api/volumes/{id}` | One volume, scoped to the caller's workspace |
| `POST` | `/api/volumes/{id}/attach` | `{service_id, mount_path, read_only}`; bumps the service version |
| `POST` | `/api/volumes/{id}/detach` | `{service_id}`; removes the mount, keeps the data |
| `DELETE` | `/api/volumes/{id}?confirm=<name>` | Refused while attached; verifies labels |

All mutations require a writer role and CSRF. Every create, attach, detach and
delete writes an audit event.

## Frontend

The project page has a **Storage** tab: volume name, Docker name, mount
destinations, attachment state (`live` or `next deploy`), creation time, last
recorded backup, and create/attach/detach/delete actions. Delete asks for
confirmation and is refused while the volume is attached.

The panel does not show a size. Docker does not report the size of a volume, so
the UI says so instead of inventing a number.

## Verified on 11 December 2026

| Check | Result |
|---|---|
| Create a labelled Docker volume and its row | **verified** |
| Write a file, replace the container, read the file | **verified** — `persistent-value`, mode `640` preserved |
| Read-only mount refuses a write | **verified** |
| Cross-project volume lookup | **verified** — `ErrNotFound` |
| Attach to a service marks the volume in use | **verified** |
| Detach, then remove the Docker volume | **verified** |
| Unlabelled volume with a Dockyard-looking name | **verified** — not treated as owned |
| Row whose Docker volume is missing | **verified** — inspect fails, row stays |
| Two read-write mounts of one volume | **verified by code path** — refused by `VolumeReadWriters` check; not exercised through HTTP |
| Full deployment with a volume, then rollback | **not verified** — needs the production Git deployment test |
| Docker daemon restart with a mounted volume | **not verified** |

## Limitations

- No usage or size reporting (Docker does not provide it).
- No automatic orphan deletion.
- No per-volume quota or filesystem-level limit.
- Deleting a project keeps its volumes, so an operator must remove them
  explicitly. This is deliberate: deleting a project must not delete data.
- Volume backup is a separate tool; see [BACKUP_AND_RESTORE.md](BACKUP_AND_RESTORE.md).
