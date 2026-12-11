-- 0013_drift_org_scope.sql
--
-- Drift is tenant data as soon as it names a project, a container or a volume.
-- The reconciliation endpoint is reachable by any authenticated user, so the
-- rows must be scoped to the caller's organization.
--
-- org_id is NULL for installation-level findings (the Docker engine itself, a
-- volume whose project was deleted). Those rows are counted but not listed to a
-- tenant.
--
-- Additive only.

ALTER TABLE drift_reports ADD COLUMN IF NOT EXISTS org_id uuid
    REFERENCES organizations(id) ON DELETE SET NULL;

UPDATE drift_reports d
   SET org_id = p.org_id
  FROM projects p
 WHERE d.org_id IS NULL
   AND d.detail->>'project_id' ~ '^[0-9a-f-]{36}$'
   AND p.id = (d.detail->>'project_id')::uuid;

CREATE INDEX IF NOT EXISTS drift_reports_org_idx
    ON drift_reports (org_id, resolved_at);
