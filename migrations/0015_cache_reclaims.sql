-- 0015_cache_reclaims.sql
--
-- One row per build-cache reclamation attempt. This is the audit record an
-- operator needs after the fact: what was requested, what the engine reported
-- before and after, and whether the resources Dockyard must protect were still
-- intact.
--
-- Additive only.

CREATE TABLE IF NOT EXISTS cache_reclaims (
    id                   bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    org_id               uuid REFERENCES organizations(id) ON DELETE SET NULL,
    actor_id             uuid,
    actor_email          text NOT NULL DEFAULT '',
    keep_storage_bytes   bigint NOT NULL,
    requested_max_bytes  bigint NOT NULL,
    before_bytes         bigint NOT NULL DEFAULT 0,
    after_bytes          bigint,
    reclaimed_bytes      bigint,
    eligible_records     integer NOT NULL DEFAULT 0,
    eligible_bytes       bigint NOT NULL DEFAULT 0,
    protected_records    integer NOT NULL DEFAULT 0,
    status               text NOT NULL DEFAULT 'running',
    error                text NOT NULL DEFAULT '',
    detail               jsonb NOT NULL DEFAULT '{}'::jsonb,
    started_at           timestamptz NOT NULL DEFAULT now(),
    finished_at          timestamptz
);

CREATE INDEX IF NOT EXISTS cache_reclaims_started_idx
    ON cache_reclaims (started_at DESC);

-- A reclaim either completes with a measured result or records why it did not.
ALTER TABLE cache_reclaims DROP CONSTRAINT IF EXISTS cache_reclaims_status_check;
ALTER TABLE cache_reclaims ADD CONSTRAINT cache_reclaims_status_check
    CHECK (status IN ('running','succeeded','partial','verification_failed','failed'));
