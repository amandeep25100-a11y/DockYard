-- Dockyard Deployment Intelligence & Recovery (DIR).
--
-- Adds the inspection / preflight / diagnosis / remediation record set and the
-- intermediate pipeline states. Nothing here changes existing rows: the state
-- CHECK is widened, not narrowed, and every new table is additive.

-- 1. Pipeline states. INSPECTING and PREFLIGHT run before a build; VERIFYING_IMAGE
--    confirms the built image really exists; DIAGNOSING / REMEDIATION_PLANNED /
--    REMEDIATING model a bounded repair loop. FAILED stays terminal.
ALTER TABLE deployments DROP CONSTRAINT IF EXISTS deployments_state_check;
ALTER TABLE deployments ADD CONSTRAINT deployments_state_check CHECK (state IN (
    'QUEUED','CLONING','INSPECTING','PREFLIGHT','BUILDING','VERIFYING_IMAGE',
    'IMAGE_READY','STARTING','HEALTH_CHECKING','DEPLOYING','RUNNING','FAILED',
    'ROLLING_BACK','CANCELLED','SUPERSEDED','STOPPED',
    'DIAGNOSING','REMEDIATION_PLANNED','REMEDIATING'));

-- 2. Repository inspection report. The payload column holds the complete
--    structured report exactly as the engine produced it, so the provenance of
--    a generated configuration is never lost. A few fields are promoted for
--    filtering and metrics.
CREATE TABLE IF NOT EXISTS deployment_inspections (
    deployment_id   uuid PRIMARY KEY REFERENCES deployments(id) ON DELETE CASCADE,
    mode            text NOT NULL DEFAULT '',
    monorepo        boolean NOT NULL DEFAULT false,
    build_root      text NOT NULL DEFAULT '',
    frameworks      text[] NOT NULL DEFAULT '{}',
    payload         jsonb NOT NULL DEFAULT '{}'::jsonb,
    generated_by    text NOT NULL DEFAULT '',
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS deployment_inspections_monorepo_idx
    ON deployment_inspections (monorepo) WHERE monorepo;

-- 3. Preflight report. Stored separately from the inspection because it is
--    re-evaluated on every attempt and its verdict is what gates the build.
CREATE TABLE IF NOT EXISTS preflight_reports (
    deployment_id   uuid PRIMARY KEY REFERENCES deployments(id) ON DELETE CASCADE,
    build_ready     boolean NOT NULL DEFAULT false,
    blocked         boolean NOT NULL DEFAULT false,
    finding_count   integer NOT NULL DEFAULT 0,
    payload         jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);

-- 4. Failure diagnoses. Promoted columns carry the taxonomy so failure metrics
--    are a real GROUP BY rather than a log scan.
CREATE TABLE IF NOT EXISTS deployment_diagnoses (
    id            bigserial PRIMARY KEY,
    deployment_id uuid NOT NULL REFERENCES deployments(id) ON DELETE CASCADE,
    stage         text NOT NULL DEFAULT '',
    code          text NOT NULL,
    category      text NOT NULL,
    severity      text NOT NULL,
    summary       text NOT NULL DEFAULT '',
    retryable     boolean NOT NULL DEFAULT false,
    payload       jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS deployment_diagnoses_deployment_idx
    ON deployment_diagnoses (deployment_id, id DESC);
CREATE INDEX IF NOT EXISTS deployment_diagnoses_code_idx
    ON deployment_diagnoses (category, code, created_at DESC);

-- 5. Remediation audit trail. One row per decision: proposed, applied,
--    verified, failed or rejected. `automated` and `requires_approval` are
--    recorded so the audit shows which policy decision was taken.
CREATE TABLE IF NOT EXISTS remediations (
    id                bigserial PRIMARY KEY,
    deployment_id     uuid NOT NULL REFERENCES deployments(id) ON DELETE CASCADE,
    rule              text NOT NULL,
    issue_id          text NOT NULL DEFAULT '',
    status            text NOT NULL CHECK (status IN
                        ('proposed','applied','verified','failed','rejected','expired')),
    automated         boolean NOT NULL DEFAULT false,
    requires_approval boolean NOT NULL DEFAULT false,
    reason            text NOT NULL DEFAULT '',
    evidence          jsonb NOT NULL DEFAULT '[]'::jsonb,
    changes           jsonb NOT NULL DEFAULT '[]'::jsonb,
    verification      text NOT NULL DEFAULT '',
    generated_config  text NOT NULL DEFAULT '',
    attempt           integer NOT NULL DEFAULT 1,
    error             text NOT NULL DEFAULT '',
    created_at        timestamptz NOT NULL DEFAULT now(),
    applied_at        timestamptz,
    verified_at       timestamptz,
    decided_by        uuid REFERENCES users(id) ON DELETE SET NULL
);
CREATE INDEX IF NOT EXISTS remediations_deployment_idx ON remediations (deployment_id, id);
CREATE INDEX IF NOT EXISTS remediations_status_idx ON remediations (status, created_at DESC);

-- 6. A deployment's build configuration is a snapshot taken when it was queued.
--    A verified automatic repair updates that snapshot so the next attempt and
--    the audit trail agree on what was actually built.
ALTER TABLE remediations ADD COLUMN IF NOT EXISTS applied_config jsonb;
