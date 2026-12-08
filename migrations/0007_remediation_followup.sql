-- 0007_remediation_followup.sql
--
-- A repair that needs approval never touches the deployment that failed: the
-- operator decision queues a NEW deployment with the repaired configuration.
-- Verification therefore belongs to that follow-on deployment, not to the one
-- the repair was proposed against.
--
-- Without this link a repair approved against deployment N could only ever be
-- settled by N reaching RUNNING, which never happens, so it stayed "applied"
-- forever and the success-rate metrics counted it as unverified. The column
-- records the deployment whose outcome decides the repair.

ALTER TABLE remediations
    ADD COLUMN IF NOT EXISTS resolved_deployment_id uuid REFERENCES deployments(id) ON DELETE SET NULL;

CREATE INDEX IF NOT EXISTS remediations_resolved_idx
    ON remediations (resolved_deployment_id)
    WHERE resolved_deployment_id IS NOT NULL;

-- Rows that were approved before this migration are settled by the config they
-- applied: the follow-on deployment is the project's deployment whose snapshot
-- equals the applied configuration. Anything ambiguous keeps its current status;
-- nothing is marked verified that has not actually run.
UPDATE remediations r
SET resolved_deployment_id = d.id
FROM deployments d
WHERE r.status = 'applied'
  AND r.requires_approval
  AND r.resolved_deployment_id IS NULL
  AND r.applied_config IS NOT NULL
  AND d.build_config = r.applied_config
  AND d.project_id = (SELECT o.project_id FROM deployments o WHERE o.id = r.deployment_id)
  AND d.id <> r.deployment_id
  AND d.state = 'RUNNING';
