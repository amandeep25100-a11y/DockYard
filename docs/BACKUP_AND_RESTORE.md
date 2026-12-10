# Backup and restore

Dockyard's durable state is PostgreSQL: users, sessions, organizations, projects,
build configurations, deployments, service definitions, encrypted environment
secrets, repair proposals, remediations, audit records and security events.
Application images live in Docker; application data does not exist as a managed
volume yet (see the limitation at the end).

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
- Rotating the key is not implemented yet. Do not generate a new key for an
  existing installation: the stored secrets become unreadable.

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
| Scheduled/retention policy | **not implemented** |
| Off-host storage | **not implemented** — write the output directory to your own remote storage |

## Limitations

- **No application-volume backup.** Dockyard does not manage named volumes yet,
  so there is no volume data to include. Do not describe a database backup as a
  full platform backup until that exists.
- **No retention or scheduling.** Nothing deletes old archives, and nothing
  runs a backup on a timer. Use cron or systemd timers and your own retention
  policy. The scripts never delete the only archive.
- **No encryption of the archive itself.** Restrict permissions (the scripts
  write mode 0600) and encrypt at rest with your storage layer.
- **No point-in-time recovery.** This is a logical dump at one instant.
