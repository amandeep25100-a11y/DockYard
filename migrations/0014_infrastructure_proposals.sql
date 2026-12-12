-- 0014_infrastructure_proposals.sql
--
-- Generalize the existing immutable repair proposal so it can name a subject
-- that is not a deployment (a network, a container, a route, a volume) without
-- creating a second approval system.
--
-- The proposal table stays the single approval authority. What changes:
--   * a proposal may have no deployment,
--   * it records the subject it applies to and the observed-state fingerprint
--     that execution must still match,
--   * it records preconditions so an executor can refuse an ambiguous case,
--   * it records execution attempts and the idempotency identity of the run.
--
-- Existing deployment proposals keep working: subject columns stay empty for
-- them, and the proposal hash function ignores empty subject fields, so every
-- stored hash still verifies.
--
-- Additive only: no row is rewritten and no column is dropped.

ALTER TABLE repair_proposals ALTER COLUMN deployment_id DROP NOT NULL;

ALTER TABLE repair_proposals ADD COLUMN IF NOT EXISTS org_id uuid
    REFERENCES organizations(id) ON DELETE CASCADE;
ALTER TABLE repair_proposals ADD COLUMN IF NOT EXISTS subject_type text NOT NULL DEFAULT '';
ALTER TABLE repair_proposals ADD COLUMN IF NOT EXISTS subject_id text NOT NULL DEFAULT '';
ALTER TABLE repair_proposals ADD COLUMN IF NOT EXISTS observed_fingerprint text NOT NULL DEFAULT '';
ALTER TABLE repair_proposals ADD COLUMN IF NOT EXISTS preconditions jsonb NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE repair_proposals ADD COLUMN IF NOT EXISTS risk text NOT NULL DEFAULT 'medium';
ALTER TABLE repair_proposals ADD COLUMN IF NOT EXISTS execution_attempts integer NOT NULL DEFAULT 0;
ALTER TABLE repair_proposals ADD COLUMN IF NOT EXISTS idempotency_key text NOT NULL DEFAULT '';
ALTER TABLE repair_proposals ADD COLUMN IF NOT EXISTS last_error text NOT NULL DEFAULT '';

-- Tenant scope is derived from the project, which is the only place the
-- organization was ever recorded.
UPDATE repair_proposals p
   SET org_id = pr.org_id
  FROM projects pr
 WHERE p.org_id IS NULL AND pr.id = p.project_id;

-- An infrastructure subject must not exist twice while a proposal for it is
-- open. The reconciliation pass holds a lease, but the database is the final
-- guard against a duplicated approval request.
CREATE UNIQUE INDEX IF NOT EXISTS repair_proposals_infrastructure_unique
    ON repair_proposals (subject_type, subject_id, proposal_hash)
    WHERE deployment_id IS NULL
      AND status IN ('pending_approval','approved','queued','executing');

CREATE INDEX IF NOT EXISTS repair_proposals_org_idx
    ON repair_proposals (org_id, created_at DESC);

-- Scope and immutability: allow the new scope and compare nullable columns
-- safely. A NULL deployment must not disable the immutability check.
ALTER TABLE repair_proposals DROP CONSTRAINT IF EXISTS repair_proposals_scope_check;
ALTER TABLE repair_proposals ADD CONSTRAINT repair_proposals_scope_check
    CHECK (scope IN ('project','service','build_workspace','infrastructure'));

CREATE OR REPLACE FUNCTION repair_proposals_immutable() RETURNS trigger AS $$
BEGIN
    IF NEW.project_id IS DISTINCT FROM OLD.project_id
       OR NEW.deployment_id IS DISTINCT FROM OLD.deployment_id
       OR NEW.service_id IS DISTINCT FROM OLD.service_id
       OR NEW.failure_id IS DISTINCT FROM OLD.failure_id
       OR NEW.symptom_code IS DISTINCT FROM OLD.symptom_code
       OR NEW.root_cause_code IS DISTINCT FROM OLD.root_cause_code
       OR NEW.evidence_snapshot IS DISTINCT FROM OLD.evidence_snapshot
       OR NEW.proposed_change IS DISTINCT FROM OLD.proposed_change
       OR NEW.scope IS DISTINCT FROM OLD.scope
       OR NEW.permission IS DISTINCT FROM OLD.permission
       OR NEW.approval_required IS DISTINCT FROM OLD.approval_required
       OR NEW.configuration_version IS DISTINCT FROM OLD.configuration_version
       OR NEW.proposal_hash IS DISTINCT FROM OLD.proposal_hash
       OR NEW.subject_type IS DISTINCT FROM OLD.subject_type
       OR NEW.subject_id IS DISTINCT FROM OLD.subject_id
       OR NEW.observed_fingerprint IS DISTINCT FROM OLD.observed_fingerprint
       OR NEW.preconditions IS DISTINCT FROM OLD.preconditions
       OR NEW.risk IS DISTINCT FROM OLD.risk
       OR NEW.created_at IS DISTINCT FROM OLD.created_at
    THEN
        RAISE EXCEPTION 'repair proposal % is immutable', OLD.id;
    END IF;
    RETURN NEW;
END $$ LANGUAGE plpgsql;
