# Build-cache inventory and reclamation

This page describes what Dockyard reads from the Docker engine about build cache,
what it will prune, and what it can never prove.

## 1. Where the numbers come from

`GET /api/system/build-cache` calls `GET /system/df` on the Docker Engine API and
reports the `BuildCache` array. Nothing is estimated and nothing is cached: each
response is a new measurement, stamped with `checked_at`.

| Field | Meaning |
|---|---|
| `total_bytes` | Sum of the record sizes the engine reported |
| `reclaimable_bytes` | Sum of the sizes of records the engine reports as not in use |
| `records` | Number of cache records |
| `in_use_records` | Records the engine reports as in use |
| `shared_records` | Records the engine reports as shared |
| `unknown_last_used_records` | Records with no parsable last-used time |
| `oldest_last_used`, `newest_last_used` | Range of the reported times |
| `source` | `docker-engine:/system/df BuildCache` |

If the engine does not answer, `available` is `false`, `error` carries the reason,
and no number is returned. The dashboard shows "unavailable", not zero.

The endpoint is administrator-only. Cache records have no project label, so no
tenant-scoped view can be honest.

## 2. What reclamation does

`POST /api/system/build-cache/reclaim`:

```json
{
  "confirm": "reclaim-build-cache",
  "keep_storage_bytes": 2147483648,
  "max_bytes": 1073741824
}
```

The request is refused unless:

- the caller is an instance administrator,
- the CSRF token is valid,
- `confirm` is exactly `reclaim-build-cache`,
- `keep_storage_bytes` is at least 64 MiB,
- `max_bytes` is positive.

The handler takes the database lease `build-cache-reclaim` for five minutes, so
one reclamation runs at a time. It then:

1. reads `/system/df` and records the attempt in `cache_reclaims`,
2. refuses if no unused record exists,
3. calls `POST /build/prune?keep-storage=<n>` with `all=false`,
4. reads `/system/df` again,
5. compares volume names, container ids and image ids before and after,
6. records the measured difference as `reclaimed_bytes`.

The engine's own `SpaceReclaimed` value is stored separately
(`engine_reported_bytes`) for comparison. It is never used as the outcome.

### Status values

| Status | Meaning |
|---|---|
| `succeeded` | Prune ran, resources verified intact, measured bytes recorded |
| `partial` | Prune ran and more bytes were reclaimed than the requested maximum |
| `verification_failed` | The after-inventory failed, or a volume, container or image changed |
| `failed` | The inventory or the prune failed; nothing is claimed |

## 3. Why there is no per-project prune

BuildKit records cache by content and build step. It does not record the Dockyard
project, organization or deployment that caused a record, and one record can be
shared by builds from several projects. Any "prune project X" button would have
to guess, and a wrong guess would slow down or break another project's builds.

Dockyard therefore:

- reports cache at installation scope only,
- prunes unused records with an operator keep budget,
- never adds a project or tenant claim to cache,
- never uses `docker system prune` or an unfiltered `docker volume prune`.

Protection is by the engine's in-use flag, not by a Dockyard ownership label. The
Docker socket is root-equivalent; an operator who can reach this endpoint can
already run Docker commands on the host. The threat model already states this.

## 4. Procedure on a disposable host

Do not run this against a host whose cache other people share.

```bash
# 1. Measure and preview.
curl -s -b cookies.txt http://127.0.0.1:8090/api/system/build-cache | jq '.inventory, .plan'

# 2. Create a cache record with a real build, then confirm it appears.
docker build -t cache-test:1 .

# 3. Reclaim a bounded amount. Keep at least 2 GiB, remove at most 500 MiB.
curl -s -b cookies.txt -H "X-CSRF-Token: $CSRF" -H 'Content-Type: application/json' \
  -d '{"confirm":"reclaim-build-cache","keep_storage_bytes":2147483648,"max_bytes":524288000}' \
  http://127.0.0.1:8090/api/system/build-cache/reclaim | jq '.result'

# 4. Confirm application volumes and running containers are unchanged.
docker volume ls
docker ps
```

Expected result on a host with unused cache: `status: "succeeded"`,
`reclaimed_bytes > 0`, and `volumes_intact`, `containers_intact`,
`images_intact` all `true`.

## 5. Verified on this checkout

| Check | Result |
|---|---|
| Inventory reads real records | `TestBuildCacheInventoryUsesRealEngineData` passed against Docker 29.9.2 (API 1.56) |
| New build records are counted exactly | same test: inventory delta equals the sum of the new records |
| In-use records are not eligible | same test: plan protects every record the engine reports in use |
| Reclaim record lifecycle | `TestCacheReclaimRecordLifecycle` passed against PostgreSQL |
| Measurement and failure paths | `internal/cache` unit tests pass (fake engine) |
| A destructive prune on this host | **not run**: the host cache belongs to other work. Use section 4 on a disposable host. |

## 6. Limitations

- A cache record can be evicted by the engine at any time; the preview is a
  snapshot, not a reservation.
- A concurrent build can add records during the run, which makes the measured
  difference smaller than the number of bytes the prune removed.
- The engine may remove fewer bytes than `max_bytes` when the keep budget covers
  the eligible records.
- Cache is not a backup. Removing it never removes application data, and it never
  restores disk space used by volumes.
