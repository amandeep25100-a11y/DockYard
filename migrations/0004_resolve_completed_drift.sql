-- Drift reports used to describe completed repairs as open differences. A
-- container retirement, a route repair or a stalled-deployment failure is an
-- action that already happened, and a report about a deleted project or a
-- removed container can never be resolved by reconciliation. Close those rows
-- once so the Infrastructure page only lists conditions that still exist.
--
-- The rows are retained with resolved_at set; this is a state correction, not
-- a deletion of audit history.

UPDATE drift_reports dr
SET resolved_at = COALESCE(dr.resolved_at, dr.detected_at)
WHERE dr.resolved_at IS NULL
  AND (
    dr.kind IN ('container_retired', 'deployment_stalled', 'route_stale')
    OR (dr.kind = 'container_exited' AND NOT EXISTS (
          SELECT 1 FROM containers c
          WHERE c.name = dr.detail->>'resource' AND c.removed_at IS NULL))
    OR (dr.kind = 'container_missing' AND NOT EXISTS (
          SELECT 1 FROM containers c
          WHERE c.name = dr.detail->>'resource' AND c.removed_at IS NULL))
    OR (dr.kind = 'route_unavailable' AND NOT EXISTS (
          SELECT 1 FROM routes r WHERE r.hostname = dr.detail->>'resource'))
  );
