# Backup and restore

Dockyard's durable state is PostgreSQL: users, sessions, organizations, projects,
build configurations, deployments, service definitions, encrypted environment
secrets, repair proposals, remediations, audit records and security events.
Application images live in Docker; application data can live in managed volumes,
which are backed up separately (see [Application volumes](#application-volumes)).

## Commands

```bash
# Back up (writes archive, checksum and manifest)
DOCKYARD_ENV_FILE=deploy/.env ./scripts/backup.sh /var/backups/dockyard

# Restore into a NEW, isolated database
DOCKYARD_ENV_FILE=deploy/.env ./scripts/restore.sh \
  --backup /var/backups/dockyard/dockyard-20261210T010726Z.dump \
  --target-db dockyard_restored --yes
```

Both scripts read `DOCKYARD_DB_CONTAINER`, `POSTGRES_USER`, `POSTGRES_PASSWORD`
and `POSTGRES_DB` from `deploy/.env`. Their default output directory is
`./backups`, which is git-ignored.

## What a backup contains

| Item | Included |
|---|---|
| Database schema and all table rows | yes |
| Encrypted environment secrets (ciphertext) | yes |
| Encryption master key | **no** — store it separately |
| Docker images | no — rebuild or keep the registry tags |
| Container writable layers | no — they are not durable state |
| `.env` configuration | no — back it up with your host configuration |

The archive is a custom-format `pg_dump` streamed from the database container to
disk. It is never loaded into memory whole. Next to it the script writes:

- `<archive>.sha256` — checked by `restore.sh` before it touches anything.
- `<archive>.json` — creation time, size, row counts and
  `"master_key_included": false`.

The dump is verified with `pg_restore --list` at backup time, so an unreadable
archive is reported immediately and deleted.

## Restore safety

`restore.sh` refuses to run unless:

- `--yes` is passed.
- The archive and its checksum exist and match.
- The target database does not already exist. It never drops a database.
- The target is not the configured production database unless `--in-place` is
  also passed, and that is an explicit overwrite.

The restore runs in a single transaction (`--single-transaction`,
`--exit-on-error`). A failure leaves a partial database in place for inspection
and does not touch the source. The script then prints the restored row counts
and the number of applied migrations.

`--in-place` restores over the live database. Any writes after the backup are
lost. Take a fresh backup first and stop the API and worker during the overwrite.

## The master key

Encrypted values in the restored database are only readable with the same
32-byte key that encrypted them. The key is not in the archive, on purpose: a
stolen backup must not also hand over the decryption key.

- Back the key up separately, in a different location from the backups.
- Restoring with a different key does not corrupt data, but every secret fails
  to decrypt, and deployment preflight that reads those secrets fails.
- Key rotation is implemented with the versioned keyring and `dockyard-keys`
  (`add`, `rewrite`, `verify`, `retire`); see
  [docs/SECRETS_MANAGEMENT.md](SECRETS_MANAGEMENT.md). Rotation does not remove
  the need to back up every key version still needed to decrypt old rows. Do
  not generate a fresh single key for an existing installation: the stored
  secrets become unreadable.

## Verified on 10 December 2026

Against the running PostgreSQL container on this host:

| Check | Result |
|---|---|
| Backup of the live database | **verified** — archive, checksum and manifest written; `pg_restore --list` accepted it |
| Restore into a new database `dockyard_restore_selftest` | **verified** |
| Row counts match the source | **verified** — users 1, organizations 1, projects 14, deployments 114, env_vars 1, repair_proposals 4, audit_logs 258 |
| Applied migrations present | **verified** — 9 |
| Encrypted secret ciphertext byte-identical after restore | **verified** — identical 48-byte values |
| Restored secret decrypts with the original key | **verified** — `TestRestoredSecretsDecrypt` read the row and decrypted the expected plaintext |
| Restored secret fails with a different key | **verified** — `secrets: ciphertext could not be authenticated` |
| Interrupted backup leaves no archive | **not exercised** — the script deletes an empty or failed archive, but a killed process was not tested |
| Interrupted restore | **not exercised** — single-transaction restore should roll back; the partial database remains |
| Scheduled/retention policy | **not implemented** — use cron or systemd timers; see the example in [CONTRIBUTOR_ISSUES.md](CONTRIBUTOR_ISSUES.md) Issue 12 as a starting point |
| Off-host storage | **not implemented** — write the output directory to your own remote storage |

## Application volumes

A managed volume is backed up separately from the database, because its data
lives in Docker, not in PostgreSQL.

```bash
# Copy a volume while the application runs (crash-consistent, not app-consistent)
./scripts/volume-backup.sh --volume dockyard-vol-my-app-data --output /var/backups/dockyard

# Stop one container for the copy, then start it again
./scripts/volume-backup.sh --volume dockyard-vol-my-app-data \
  --output /var/backups/dockyard --pause-container my-app-3-api

# Restore into a NEW managed volume (create it first in the Storage tab)
./scripts/volume-restore.sh --backup /var/backups/dockyard/volume-....tar.gz \
  --target dockyard-vol-my-app-data-restored
```

Each backup writes three files: the `.tar.gz` archive, a `.json` manifest (backup
id, volume, labels, format version, checksum, size, entry count, consistency
mode) and the archive's `.sha256`. The archive is written to a `.partial` name
and renamed only after the checksum is computed, so an interrupted run never
leaves a file that looks complete.

### Consistency

An ordinary copy of a live filesystem is **crash-consistent, not
application-consistent**: a database or an application writing during the copy
can leave a torn file. The manifest records `consistency: live` for that case.
`--pause-container` stops one container for the duration of the copy and records
`consistency: paused`; that is the strongest guarantee the tool offers. It does
not coordinate several services, and it does not flush application buffers.

### Restore safety

- The checksum is verified before the archive is read.
- Every entry is listed first. Absolute paths and `..` segments are refused.
- Symlinks are inspected: a link to an absolute path or one that escapes the
  volume is refused.
- The archive is extracted to a host temporary directory, so a bad archive cannot
  write into the volume.
- The target must be a Dockyard-managed volume (ownership label present).
- A non-empty target is refused unless `--overwrite` is passed.
- The source volume is never modified. Restore into a new volume by default.

### Verified on 11 December 2026

| Check | Result |
|---|---|
| Back up a volume with nested files, a symlink and mode 640 | **verified** — archive, manifest and checksum written |
| Restore into a new managed volume | **verified** — contents, mode `640` and the relative symlink match |
| Original volume unchanged | **verified** |
| Restore into a non-empty volume without `--overwrite` | **verified** — refused |
| Corrupt archive | **verified** — refused by checksum |
| Archive with a `../` entry | **verified** — refused, nothing written |
| Archive with a symlink to `/etc/passwd` | **verified** — refused, nothing written |
| Interrupted backup | **not exercised** — the `.partial` rename is the guard |
| Interrupted restore | **not exercised** — the target may be partially filled; the script exits non-zero |
| Backup with `--pause-container` | **not exercised** |

## Limitations

- **Two separate backups.** The database and each application volume are backed
  up by different commands. A full platform backup is both, plus the master key.
- **No scheduling or retention for volumes.** Nothing deletes old volume
  archives.
- **No volume backup metadata in the database.** The manifest file is the record;
  the Storage tab shows `last_backup_at` only when a backup tool sets it, which
  the current scripts do not.
- **No retention or scheduling.** Nothing deletes old archives, and nothing
  runs a backup on a timer. Use cron or systemd timers and your own retention
  policy. The scripts never delete the only archive.
- **No encryption of the archive itself.** Restrict permissions (the scripts
  write mode 0600) and encrypt at rest with your storage layer.
- **No point-in-time recovery.** This is a logical dump at one instant.
