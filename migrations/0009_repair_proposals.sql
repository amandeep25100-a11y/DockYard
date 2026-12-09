-- 0009_repair_proposals.sql
--
-- Immutable deployment repair proposals.
--
-- A remediation row records what Dockyard decided. A repair proposal records a
-- specific change to a specific configuration version, and is the object an
-- operator approves. Once created, the evidence, the proposed change, the
-- target configuration version and the proposal hash never change: a database
-- trigger rejects any update to them. A new diagnosis or a different change
-- produces a new proposal, so an approval can never be applied to something the
-- operator did not see.
--
-- Additive only: no existing table is altered and no existing row is rewritten.

CREATE TABLE IF NOT EXISTS repair_proposals (
    id                    uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id            uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    deployment_id         uuid NOT NULL REFERENCES deployments(id) ON DELETE CASCADE,
    service_id            uuid REFERENCES services(id) ON DELETE SET NULL,
    failure_id            bigint REFERENCES deployment_diagnoses(id) ON DELETE SET NULL,
    remediation_id        bigint REFERENCES remediations(id) ON DELETE SET NULL,

    symptom_code          text NOT NULL DEFAULT '',
    root_cause_code       text NOT NULL DEFAULT '',
    -- The evidence exactly as it was when the proposal was made.
    evidence_snapshot     jsonb NOT NULL DEFAULT '{}'::jsonb,
    -- The field-level change the operator is asked to approve.
    proposed_change       jsonb NOT NULL DEFAULT '[]'::jsonb,

    scope                 text NOT NULL DEFAULT 'project'
                            CHECK (scope IN ('project','service','build_workspace')),
    permission            text NOT NULL DEFAULT 'approval'
                            CHECK (permission IN ('automatic','approval','manual')),

    status                text NOT NULL DEFAULT 'pending_approval'
                            CHECK (status IN ('pending_approval','approved','rejected',
                                              'expired','queued','executing','succeeded',
                                              'failed','verification_failed','superseded')),
    approval_required     boolean NOT NULL DEFAULT true,

    -- Hash of the project build configuration the change was computed against.
    -- Approval is refused when the current configuration no longer matches.
    configuration_version text NOT NULL DEFAULT '',
    -- Stable identity of this proposal's content.
    proposal_hash         text NOT NULL,

    created_at            timestamptz NOT NULL DEFAULT now(),
    expires_at            timestamptz,
    approved_at           timestamptz,
    approved_by           uuid REFERENCES users(id) ON DELETE SET NULL,
    rejected_at           timestamptz,
    rejected_by           uuid REFERENCES users(id) ON DELETE SET NULL,
    executed_at           timestamptz,
    verified_at           timestamptz,
    result                jsonb NOT NULL DEFAULT '{}'::jsonb,
    resolved_deployment_id uuid REFERENCES deployments(id) ON DELETE SET NULL
);

CREATE INDEX IF NOT EXISTS repair_proposals_project_idx
    ON repair_proposals (project_id, created_at DESC);
CREATE INDEX IF NOT EXISTS repair_proposals_deployment_idx
    ON repair_proposals (deployment_id, created_at DESC);
CREATE INDEX IF NOT EXISTS repair_proposals_status_idx
    ON repair_proposals (status, created_at DESC);
-- One open proposal per deployment and issue: a retry must not create a second
-- approval request for the same change.
CREATE UNIQUE INDEX IF NOT EXISTS repair_proposals_open_unique
    ON repair_proposals (deployment_id, proposal_hash)
    WHERE status IN ('pending_approval','approved','queued','executing');

-- Immutability: the columns that define what was proposed cannot be updated.
CREATE OR REPLACE FUNCTION repair_proposals_immutable() RETURNS trigger AS $$
BEGIN
    IF NEW.project_id <> OLD.project_id
       OR NEW.deployment_id <> OLD.deployment_id
       OR NEW.service_id IS DISTINCT FROM OLD.service_id
       OR NEW.failure_id IS DISTINCT FROM OLD.failure_id
       OR NEW.symptom_code <> OLD.symptom_code
       OR NEW.root_cause_code <> OLD.root_cause_code
       OR NEW.evidence_snapshot <> OLD.evidence_snapshot
       OR NEW.proposed_change <> OLD.proposed_change
       OR NEW.scope <> OLD.scope
       OR NEW.permission <> OLD.permission
       OR NEW.approval_required <> OLD.approval_required
       OR NEW.configuration_version <> OLD.configuration_version
       OR NEW.proposal_hash <> OLD.proposal_hash
       OR NEW.created_at <> OLD.created_at
    THEN
        RAISE EXCEPTION 'repair proposal % is immutable', OLD.id;
    END IF;
    RETURN NEW;
END $$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS repair_proposals_immutable_trg ON repair_proposals;
CREATE TRIGGER repair_proposals_immutable_trg
    BEFORE UPDATE ON repair_proposals
    FOR EACH ROW EXECUTE FUNCTION repair_proposals_immutable();
