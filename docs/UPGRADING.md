# Upgrading Dockyard

## How schema changes are applied

The API and the worker both call `store.Migrate` at startup. Migrations are
embedded in the binary, sorted by filename, and recorded in
`schema_migrations`. A migration runs in one transaction with its version row,
so a failure leaves the previous schema in place. All migrations so far are
additive.

There is no automatic schema rollback. Application images can be rolled back;
a database migration cannot. Treat a release as a forward-only change.

## Procedure

1. Take a database backup with the documented script and note the current image
   tag or digest. Keep the master key separately: the archive never contains it.

   ```bash
   ./scripts/backup.sh ./backups
   ```

   The script writes a custom-format dump, a `.sha256` checksum and a JSON
   manifest of the row counts to compare after the upgrade. Restore it into a
   separate database with `./scripts/restore.sh --backup <file> --target-db
   dockyard_restored --yes` if the upgrade has to be abandoned.
2. Read `CHANGELOG.md` for the target release and any migration notes.
3. Pull the new image:

   ```bash
   cd deploy
   docker compose -f compose.production.yml pull
   ```

   Or, for a build from source, set `DOCKYARD_VERSION` and run
   `docker compose -f compose.production.yml up -d --build`.
4. Recreate the services. The API applies pending migrations before it serves:

   ```bash
   docker compose -f compose.production.yml up -d
   docker compose -f compose.production.yml ps
   ```

5. Verify:

   ```bash
   curl -fsS https://dockyard.example.com/api/health/live
   curl -fsS https://dockyard.example.com/api/health/ready
   ```

## Rollback

- **Application code:** start the previous image tag or digest. Migrations that
  already ran are not undone; a schema that is still compatible with the old
  binary is required. Additive migrations usually are.
- **Database:** restore the backup only with explicit operator approval. It
  discards everything written since the backup, including deployments and audit
  records.

## Compatibility

The API reports its version from build metadata (`GET /api/meta`, `/api/system/info`).
A `local` build reports `dev` or `dev+<commit>`. Pin a release tag or an
immutable image digest in production; `local` is for building from a checkout.

## Rehearsed upgrade (13 December 2026)

An upgrade from commit `2da6501` (schema `0014`, Go 1.26 image) to the current
tree (schema `0015`) was performed on this host against a disposable database:

1. Built the previous API binary from the `2da6501` worktree.
2. Started it on an empty database and let it apply migrations through `0014`.
3. Created an administrator, a Git-backed project, one secret, one managed
   volume and one deployment row.
4. Took a backup with `scripts/backup.sh`; the manifest recorded 1 user, 1
   organization, 1 project, 1 deployment, 1 environment variable and 4 audit
   log rows.
5. Stopped the old binary and started the current binary on the same database.
   It applied `0015_cache_reclaims.sql` at startup.

Verified after the swap: password login succeeded with the pre-upgrade account,
the project and its managed volume were still associated, the secret was still
listed and remained redacted, a new deployment request was accepted (`202
QUEUED`), and the new `GET /api/system/diagnostics` endpoint answered.

The same backup was then restored into a separate database: all row counts
matched, the 14 migrations were recorded, and
`TestRestoredSecretsDecrypt` decrypted the stored secret with the same key to
the original plaintext.

Limitations of this rehearsal: it swapped binaries, not container images. The
previous release image could not be rebuilt in this environment because the Go
module proxy was unreachable from the image build, so the Compose/image swap in
step 3 above remains untested as an image-to-image operation. The schema,
configuration and data path are identical to the image swap because the image
runs the same binaries with the same `DATABASE_URL` and key file.
