-- 0011_reconcile_runs.sql
--
-- One row per reconciliation pass: when it ran, how long it took, what it
-- checked and how many differences it found still open. The dashboard reads the
-- latest row so an operator can see that recovery is happening and what it saw.
--
-- Additive only. Nothing here changes an existing table.

CREATE TABLE IF NOT EXISTS reconcile_runs (
    id                  bigserial PRIMARY KEY,
    started_at          timestamptz NOT NULL,
    finished_at         timestamptz NOT NULL,
    duration_ms         integer NOT NULL,
    ok                  boolean NOT NULL,
    error               text NOT NULL DEFAULT '',
    containers_checked  integer NOT NULL DEFAULT 0,
    volumes_checked     integer NOT NULL DEFAULT 0,
    volumes_missing     integer NOT NULL DEFAULT 0,
    volumes_orphan      integer NOT NULL DEFAULT 0,
    volumes_mismatch    integer NOT NULL DEFAULT 0,
    drifts_open         integer NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS reconcile_runs_started_idx
    ON reconcile_runs (started_at DESC);
