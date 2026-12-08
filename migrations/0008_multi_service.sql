-- 0008_multi_service.sql
--
-- Multi-service orchestration (MSO).
--
-- The existing `deployments` row becomes the *application* deployment: it keeps
-- its number, state machine, events, logs, route and health history, so every
-- existing single-container deployment stays readable and every existing query
-- keeps working. A project with more than one service additionally has rows in
-- `services` and one row per service per deployment in `service_deployments`.
--
-- A single-container project is an application with one implicit service: no
-- rows are required, `deployments.kind` stays 'single' and the container row has
-- an empty `service_name`. Nothing is rewritten for existing projects.

-- 1. Services: the durable, user-editable definition of each part of an
--    application. `source` records who owns the definition: detection may only
--    refresh 'detected' rows, never a user's 'configured' rows.
CREATE TABLE IF NOT EXISTS services (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id     uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    name           text NOT NULL,
    type           text NOT NULL CHECK (type IN
                     ('frontend','backend','worker','database','cache','container')),
    source         text NOT NULL DEFAULT 'configured'
                     CHECK (source IN ('detected','configured','compose')),
    -- A prebuilt image (postgres, redis, …) instead of a build definition.
    image          text NOT NULL DEFAULT '',
    build_root     text NOT NULL DEFAULT '',
    dockerfile     text NOT NULL DEFAULT '',
    build_config   jsonb NOT NULL DEFAULT '{}'::jsonb,
    internal_port  integer NOT NULL DEFAULT 0,
    health_path    text NOT NULL DEFAULT '',
    command        text NOT NULL DEFAULT '',
    depends_on     text[] NOT NULL DEFAULT '{}',
    public         boolean NOT NULL DEFAULT false,
    desired_state  text NOT NULL DEFAULT 'running'
                     CHECK (desired_state IN ('running','stopped')),
    config_version integer NOT NULL DEFAULT 1,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT services_name_shape CHECK (name ~ '^[a-z][a-z0-9-]{0,30}$')
);
CREATE UNIQUE INDEX IF NOT EXISTS services_project_name_unique ON services (project_id, lower(name));

-- 2. Per-deployment, per-service record: image, state, port, error. This is the
--    service-level deployment history and the source of truth for what an
--    application version is made of.
CREATE TABLE IF NOT EXISTS service_deployments (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    deployment_id   uuid NOT NULL REFERENCES deployments(id) ON DELETE CASCADE,
    service_id      uuid REFERENCES services(id) ON DELETE SET NULL,
    service_name    text NOT NULL,
    service_type    text NOT NULL DEFAULT 'container',
    image_tag       text NOT NULL DEFAULT '',
    image_digest    text NOT NULL DEFAULT '',
    image_size_bytes bigint NOT NULL DEFAULT 0,
    state           text NOT NULL DEFAULT 'pending' CHECK (state IN
                      ('pending','building','built','starting','ready','failed','stopped','superseded')),
    internal_port   integer NOT NULL DEFAULT 0,
    host_port       integer NOT NULL DEFAULT 0,
    health_path     text NOT NULL DEFAULT '',
    is_public       boolean NOT NULL DEFAULT false,
    build_config    jsonb NOT NULL DEFAULT '{}'::jsonb,
    error           text NOT NULL DEFAULT '',
    build_started_at  timestamptz,
    build_finished_at timestamptz,
    started_at      timestamptz,
    ready_at        timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (deployment_id, service_name)
);
CREATE INDEX IF NOT EXISTS service_deployments_deployment_idx ON service_deployments (deployment_id);
CREATE INDEX IF NOT EXISTS service_deployments_service_idx ON service_deployments (service_id, created_at DESC);

-- 3. Application deployments are the existing deployment rows. The columns below
--    tell the worker and the UI how to treat them.
ALTER TABLE deployments ADD COLUMN IF NOT EXISTS kind text NOT NULL DEFAULT 'single';
DO $$
BEGIN
    ALTER TABLE deployments ADD CONSTRAINT deployments_kind_check
        CHECK (kind IN ('single','application'));
EXCEPTION WHEN duplicate_object THEN NULL;
END $$;
ALTER TABLE deployments ADD COLUMN IF NOT EXISTS network_name text NOT NULL DEFAULT '';

-- 4. A container belongs to a service (empty for legacy single-container rows).
ALTER TABLE containers ADD COLUMN IF NOT EXISTS service_name text NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS containers_service_idx ON containers (deployment_id, service_name);

-- 5. The edge route points at the one public service of an application. An empty
--    service_name keeps the legacy behaviour (any live container of the
--    deployment can serve traffic).
ALTER TABLE routes ADD COLUMN IF NOT EXISTS service_name text NOT NULL DEFAULT '';

-- 6. Configuration history: every promoted configuration is kept, so a project
--    can be rolled back to a previous verified configuration. DIR repairs stay
--    on deployment snapshots until an operator promotes them here.
CREATE TABLE IF NOT EXISTS configuration_versions (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id     uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    service_id     uuid REFERENCES services(id) ON DELETE SET NULL,
    version        integer NOT NULL,
    scope          text NOT NULL DEFAULT 'project' CHECK (scope IN ('project','service')),
    config         jsonb NOT NULL DEFAULT '{}'::jsonb,
    services       jsonb NOT NULL DEFAULT '[]'::jsonb,
    source         text NOT NULL CHECK (source IN ('manual','repair','promotion','rollback','import')),
    rule           text NOT NULL DEFAULT '',
    evidence       jsonb NOT NULL DEFAULT '[]'::jsonb,
    remediation_id bigint REFERENCES remediations(id) ON DELETE SET NULL,
    deployment_id  uuid REFERENCES deployments(id) ON DELETE SET NULL,
    note           text NOT NULL DEFAULT '',
    created_by     uuid REFERENCES users(id) ON DELETE SET NULL,
    created_at     timestamptz NOT NULL DEFAULT now()
);
-- A unique index (not a table constraint) because the key coalesces the nullable
-- service id: project-wide and service-scoped versions each get their own series.
CREATE UNIQUE INDEX IF NOT EXISTS configuration_versions_unique
    ON configuration_versions (project_id, scope,
        COALESCE(service_id, '00000000-0000-0000-0000-000000000000'::uuid), version);
CREATE INDEX IF NOT EXISTS configuration_versions_project_idx
    ON configuration_versions (project_id, created_at DESC);
