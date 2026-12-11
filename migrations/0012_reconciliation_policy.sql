-- 0012_reconciliation_policy.sql
--
-- Policy-driven reconciliation.
--
-- drift_reports keeps one row per observed condition. These columns add the
-- stable code, the repair policy class, the lifecycle status and the observation
-- counters. The old `kind` column stays and is kept equal to `code`, so existing
-- queries and rows keep working.
--
-- reconcile_runs gains the counts an operator needs to tell "the pass ran" from
-- "the infrastructure is healthy".
--
-- Additive only: no column is dropped, no row is deleted, and the backfill only
-- fills columns that did not exist before.

ALTER TABLE drift_reports ADD COLUMN IF NOT EXISTS code          text NOT NULL DEFAULT '';
ALTER TABLE drift_reports ADD COLUMN IF NOT EXISTS severity      text NOT NULL DEFAULT 'warning';
ALTER TABLE drift_reports ADD COLUMN IF NOT EXISTS policy_class  text NOT NULL DEFAULT 'manual_only';
ALTER TABLE drift_reports ADD COLUMN IF NOT EXISTS status        text NOT NULL DEFAULT 'open';
ALTER TABLE drift_reports ADD COLUMN IF NOT EXISTS last_observed_at timestamptz NOT NULL DEFAULT now();
ALTER TABLE drift_reports ADD COLUMN IF NOT EXISTS observations  integer NOT NULL DEFAULT 1;
ALTER TABLE drift_reports ADD COLUMN IF NOT EXISTS recommended_action text NOT NULL DEFAULT '';
ALTER TABLE drift_reports ADD COLUMN IF NOT EXISTS manual_reason text NOT NULL DEFAULT '';

UPDATE drift_reports SET code = kind WHERE code = '';
UPDATE drift_reports SET status = 'resolved' WHERE resolved_at IS NOT NULL AND status = 'open';
UPDATE drift_reports SET last_observed_at = detected_at WHERE last_observed_at > detected_at;

-- One open report per condition. Re-observation updates the row instead of
-- creating a duplicate, and the database enforces it even if two workers race.
CREATE UNIQUE INDEX IF NOT EXISTS drift_reports_open_identity_idx
    ON drift_reports (kind, (detail->>'resource'))
    WHERE resolved_at IS NULL;

CREATE INDEX IF NOT EXISTS drift_reports_status_idx
    ON drift_reports (status, severity) WHERE resolved_at IS NULL;

ALTER TABLE reconcile_runs ADD COLUMN IF NOT EXISTS drifts_critical     integer NOT NULL DEFAULT 0;
ALTER TABLE reconcile_runs ADD COLUMN IF NOT EXISTS drifts_approval     integer NOT NULL DEFAULT 0;
ALTER TABLE reconcile_runs ADD COLUMN IF NOT EXISTS drifts_manual       integer NOT NULL DEFAULT 0;
ALTER TABLE reconcile_runs ADD COLUMN IF NOT EXISTS repairs_attempted   integer NOT NULL DEFAULT 0;
ALTER TABLE reconcile_runs ADD COLUMN IF NOT EXISTS repairs_verified    integer NOT NULL DEFAULT 0;
ALTER TABLE reconcile_runs ADD COLUMN IF NOT EXISTS repairs_failed      integer NOT NULL DEFAULT 0;
ALTER TABLE reconcile_runs ADD COLUMN IF NOT EXISTS docker_available    boolean NOT NULL DEFAULT true;

-- One reconciliation pass at a time. The lease is a row, so a crashed worker
-- releases it when it expires instead of blocking every later pass forever.
CREATE TABLE IF NOT EXISTS reconcile_leases (
    name         text PRIMARY KEY,
    owner        text NOT NULL,
    locked_until timestamptz NOT NULL
);
