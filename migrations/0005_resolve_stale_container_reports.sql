-- A container_missing report can only be resolved by a successful new
-- deployment of the same project. If the affected deployment is already
-- terminal, the report is historical rather than an actionable difference;
-- close it once so it does not accumulate forever.
--
-- Rows are retained with resolved_at set.

UPDATE drift_reports dr
SET resolved_at = COALESCE(dr.resolved_at, dr.detected_at)
WHERE dr.resolved_at IS NULL
  AND dr.kind = 'container_missing'
  AND NOT EXISTS (
      SELECT 1 FROM deployments d
      WHERE d.id::text = dr.detail->>'deployment_id'
        AND d.state = 'RUNNING'
  );
