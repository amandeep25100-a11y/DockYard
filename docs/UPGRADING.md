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

1. Take a database backup and note the current image tag or digest. A backup is
   not verified by this repository yet; use `pg_dump` or a volume snapshot of
   the `pgdata` volume, and keep the master key separately.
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

## Not verified

No second release exists yet, so an upgrade from release N to N+1 has not been
performed. The procedure above is the intended one, not a tested one.
