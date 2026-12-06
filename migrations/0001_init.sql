-- Dockyard initial schema.
-- Invariants enforced here (rather than only in Go) because the database is the
-- authority for deployment state: every state transition is a conditional
-- UPDATE, so a lost race can never produce two active states.

CREATE TABLE IF NOT EXISTS schema_migrations (
    version     text PRIMARY KEY,
    applied_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS users (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    email          text NOT NULL,
    username       text NOT NULL,
    display_name   text NOT NULL DEFAULT '',
    password_hash  text NOT NULL,
    is_admin       boolean NOT NULL DEFAULT false,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT users_email_shape CHECK (email = lower(email) AND length(email) BETWEEN 3 AND 254),
    CONSTRAINT users_username_length CHECK (length(username) BETWEEN 3 AND 39)
);
-- Case-insensitive uniqueness without requiring the citext extension.
CREATE UNIQUE INDEX IF NOT EXISTS users_email_unique ON users (lower(email));
CREATE UNIQUE INDEX IF NOT EXISTS users_username_unique ON users (lower(username));

CREATE TABLE IF NOT EXISTS sessions (
    id           uuid PRIMARY KEY,
    user_id      uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash   bytea NOT NULL UNIQUE,
    -- CSRF tokens are stored per session, not in a cookie: a sibling
    -- application subdomain can send SameSite=Lax cookies, but it cannot read
    -- the session or guess this token.
    csrf_token   text NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL,
    last_seen_at timestamptz NOT NULL DEFAULT now(),
    ip           text NOT NULL DEFAULT '',
    user_agent   text NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS sessions_user_idx ON sessions (user_id);
CREATE INDEX IF NOT EXISTS sessions_expiry_idx ON sessions (expires_at);

CREATE TABLE IF NOT EXISTS organizations (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name       text NOT NULL,
    slug       text NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS organization_members (
    org_id     uuid NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    user_id    uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    role       text NOT NULL CHECK (role IN ('owner', 'member', 'viewer')),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (org_id, user_id)
);
CREATE INDEX IF NOT EXISTS org_members_user_idx ON organization_members (user_id);

CREATE TABLE IF NOT EXISTS projects (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id        uuid NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    name          text NOT NULL,
    slug          text NOT NULL,
    repo_provider text NOT NULL CHECK (repo_provider IN ('github', 'git')),
    repo_url      text NOT NULL,
    repo_branch   text NOT NULL DEFAULT 'main',
    repo_owner    text NOT NULL DEFAULT '',
    repo_name     text NOT NULL DEFAULT '',
    github_repo_id bigint,
    subdomain     text NOT NULL,
    build_config  jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_by    uuid REFERENCES users(id) ON DELETE SET NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    deleted_at    timestamptz,
    CONSTRAINT projects_slug_shape CHECK (slug ~ '^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])$')
);
CREATE UNIQUE INDEX IF NOT EXISTS projects_org_slug_unique ON projects (org_id, lower(slug)) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS projects_subdomain_unique ON projects (lower(subdomain)) WHERE deleted_at IS NULL;

-- GitHub (or other provider) credentials are stored encrypted (AES-256-GCM).
-- The key lives outside the database.
CREATE TABLE IF NOT EXISTS repository_connections (
    id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id           uuid NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    provider         text NOT NULL CHECK (provider IN ('github')),
    account_login    text NOT NULL,
    provider_user_id bigint NOT NULL,
    token_enc        bytea NOT NULL,
    created_at       timestamptz NOT NULL DEFAULT now(),
    UNIQUE (org_id, provider, provider_user_id)
);

CREATE TABLE IF NOT EXISTS deployments (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id        uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    org_id            uuid NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    number            integer NOT NULL,
    state             text NOT NULL,
    ref               text NOT NULL DEFAULT '',
    commit_sha        text NOT NULL DEFAULT '',
    commit_message    text NOT NULL DEFAULT '',
    commit_author     text NOT NULL DEFAULT '',
    trigger           text NOT NULL DEFAULT 'manual' CHECK (trigger IN ('manual', 'webhook', 'rollback', 'cli')),
    triggered_by      uuid REFERENCES users(id) ON DELETE SET NULL,
    build_config      jsonb NOT NULL DEFAULT '{}'::jsonb,
    detected_language text NOT NULL DEFAULT '',
    dockerfile_path   text NOT NULL DEFAULT '',
    image_tag         text NOT NULL DEFAULT '',
    image_digest      text NOT NULL DEFAULT '',
    image_size_bytes  bigint NOT NULL DEFAULT 0,
    build_started_at  timestamptz,
    build_finished_at timestamptz,
    started_at        timestamptz,
    finished_at       timestamptz,
    failure_reason    text NOT NULL DEFAULT '',
    idempotency_key   text,
    rollback_of       uuid REFERENCES deployments(id) ON DELETE SET NULL,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT deployments_state_check CHECK (state IN (
        'QUEUED','CLONING','BUILDING','IMAGE_READY','STARTING','HEALTH_CHECKING',
        'DEPLOYING','RUNNING','FAILED','ROLLING_BACK','CANCELLED','SUPERSEDED','STOPPED'))
);
CREATE UNIQUE INDEX IF NOT EXISTS deployments_project_number_unique ON deployments (project_id, number);
CREATE UNIQUE INDEX IF NOT EXISTS deployments_idempotency_unique
    ON deployments (project_id, idempotency_key) WHERE idempotency_key IS NOT NULL;
CREATE INDEX IF NOT EXISTS deployments_project_recent_idx ON deployments (project_id, created_at DESC);
CREATE INDEX IF NOT EXISTS deployments_state_idx ON deployments (state);

CREATE TABLE IF NOT EXISTS deployment_events (
    id            bigserial PRIMARY KEY,
    deployment_id uuid NOT NULL REFERENCES deployments(id) ON DELETE CASCADE,
    from_state    text NOT NULL DEFAULT '',
    to_state      text NOT NULL,
    message       text NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS deployment_events_deployment_idx ON deployment_events (deployment_id, id);

CREATE TABLE IF NOT EXISTS build_jobs (
    id              bigserial PRIMARY KEY,
    deployment_id   uuid NOT NULL UNIQUE REFERENCES deployments(id) ON DELETE CASCADE,
    state           text NOT NULL CHECK (state IN ('queued','leased','running','succeeded','failed','cancelled')),
    attempts        integer NOT NULL DEFAULT 0,
    leased_by       text NOT NULL DEFAULT '',
    lease_expires_at timestamptz,
    available_at    timestamptz NOT NULL DEFAULT now(),
    last_error      text NOT NULL DEFAULT '',
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS build_jobs_claim_idx ON build_jobs (state, available_at, id);

CREATE TABLE IF NOT EXISTS build_logs (
    id            bigserial PRIMARY KEY,
    deployment_id uuid NOT NULL REFERENCES deployments(id) ON DELETE CASCADE,
    stream        text NOT NULL DEFAULT 'stdout',
    line          text NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS build_logs_deployment_idx ON build_logs (deployment_id, id);

CREATE TABLE IF NOT EXISTS containers (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    deployment_id uuid NOT NULL REFERENCES deployments(id) ON DELETE CASCADE,
    docker_id     text NOT NULL DEFAULT '',
    name          text NOT NULL UNIQUE,
    host_port     integer NOT NULL DEFAULT 0,
    internal_port integer NOT NULL DEFAULT 8080,
    state         text NOT NULL DEFAULT 'created',
    health        text NOT NULL DEFAULT 'unknown',
    exit_code     integer,
    restart_count integer NOT NULL DEFAULT 0,
    stop_reason   text NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    removed_at    timestamptz
);
CREATE INDEX IF NOT EXISTS containers_deployment_idx ON containers (deployment_id);
CREATE INDEX IF NOT EXISTS containers_live_idx ON containers (removed_at) WHERE removed_at IS NULL;

-- Runtime actions are asynchronous: the API records intent, the worker (the
-- only component allowed to touch containers) executes and reports.
CREATE TABLE IF NOT EXISTS runtime_jobs (
    id            bigserial PRIMARY KEY,
    deployment_id uuid NOT NULL REFERENCES deployments(id) ON DELETE CASCADE,
    action        text NOT NULL CHECK (action IN ('deploy','restart','stop')),
    state         text NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','running','done','failed','cancelled')),
    attempts      integer NOT NULL DEFAULT 0,
    claimed_by    text NOT NULL DEFAULT '',
    claimed_at    timestamptz,
    completed_at  timestamptz,
    error         text NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS runtime_jobs_claim_idx ON runtime_jobs (state, id);

CREATE TABLE IF NOT EXISTS routes (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id    uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    hostname      text NOT NULL UNIQUE,
    deployment_id uuid REFERENCES deployments(id) ON DELETE SET NULL,
    updated_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS domains (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id  uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    hostname    text NOT NULL UNIQUE,
    is_primary  boolean NOT NULL DEFAULT false,
    verified_at timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS env_vars (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    key        text NOT NULL,
    value_enc  bytea NOT NULL,
    is_secret  boolean NOT NULL DEFAULT true,
    created_by uuid REFERENCES users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (project_id, key),
    CONSTRAINT env_key_shape CHECK (key ~ '^[A-Za-z_][A-Za-z0-9_]{0,127}$')
);

CREATE TABLE IF NOT EXISTS deployment_metrics (
    id              bigserial PRIMARY KEY,
    deployment_id   uuid NOT NULL REFERENCES deployments(id) ON DELETE CASCADE,
    container_id    uuid REFERENCES containers(id) ON DELETE SET NULL,
    ts              timestamptz NOT NULL DEFAULT now(),
    cpu_percent     real,
    mem_bytes       bigint,
    mem_limit_bytes bigint,
    net_rx_bytes    bigint,
    net_tx_bytes    bigint,
    pids            integer,
    source          text NOT NULL DEFAULT 'docker-engine:/containers/{id}/stats'
);
CREATE INDEX IF NOT EXISTS deployment_metrics_deployment_idx ON deployment_metrics (deployment_id, ts DESC);

CREATE TABLE IF NOT EXISTS request_metrics (
    id            bigserial PRIMARY KEY,
    project_id    uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    deployment_id uuid REFERENCES deployments(id) ON DELETE SET NULL,
    bucket_start  timestamptz NOT NULL,
    requests      integer NOT NULL DEFAULT 0,
    errors        integer NOT NULL DEFAULT 0,
    latency_ms_sum bigint NOT NULL DEFAULT 0,
    latency_ms_max integer NOT NULL DEFAULT 0,
    UNIQUE (project_id, deployment_id, bucket_start)
);
CREATE INDEX IF NOT EXISTS request_metrics_project_idx ON request_metrics (project_id, bucket_start DESC);

CREATE TABLE IF NOT EXISTS health_checks (
    id            bigserial PRIMARY KEY,
    deployment_id uuid NOT NULL REFERENCES deployments(id) ON DELETE CASCADE,
    checked_at    timestamptz NOT NULL DEFAULT now(),
    ok            boolean NOT NULL,
    status_code   integer NOT NULL DEFAULT 0,
    latency_ms    integer NOT NULL DEFAULT 0,
    error         text NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS health_checks_deployment_idx ON health_checks (deployment_id, checked_at DESC);

CREATE TABLE IF NOT EXISTS runtime_logs (
    id            bigserial PRIMARY KEY,
    deployment_id uuid NOT NULL REFERENCES deployments(id) ON DELETE CASCADE,
    container_id  uuid REFERENCES containers(id) ON DELETE SET NULL,
    ts            timestamptz NOT NULL DEFAULT now(),
    stream        text NOT NULL DEFAULT 'stdout',
    line          text NOT NULL
);
CREATE INDEX IF NOT EXISTS runtime_logs_deployment_idx ON runtime_logs (deployment_id, id);

CREATE TABLE IF NOT EXISTS audit_logs (
    id            bigserial PRIMARY KEY,
    org_id        uuid REFERENCES organizations(id) ON DELETE CASCADE,
    actor_user_id uuid REFERENCES users(id) ON DELETE SET NULL,
    action        text NOT NULL,
    target_type   text NOT NULL DEFAULT '',
    target_id     text NOT NULL DEFAULT '',
    metadata      jsonb NOT NULL DEFAULT '{}'::jsonb,
    ip            text NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS audit_logs_org_idx ON audit_logs (org_id, id DESC);

CREATE TABLE IF NOT EXISTS security_events (
    id         bigserial PRIMARY KEY,
    kind       text NOT NULL,
    severity   text NOT NULL CHECK (severity IN ('info', 'warning', 'critical')),
    user_id    uuid REFERENCES users(id) ON DELETE SET NULL,
    org_id     uuid REFERENCES organizations(id) ON DELETE CASCADE,
    ip         text NOT NULL DEFAULT '',
    detail     jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS security_events_recent_idx ON security_events (id DESC);

-- Replay protection for webhooks: (provider, delivery id) is accepted once.
CREATE TABLE IF NOT EXISTS webhook_deliveries (
    provider    text NOT NULL,
    delivery_id text NOT NULL,
    event       text NOT NULL DEFAULT '',
    project_id  uuid REFERENCES projects(id) ON DELETE SET NULL,
    received_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (provider, delivery_id)
);

CREATE TABLE IF NOT EXISTS drift_reports (
    id          bigserial PRIMARY KEY,
    kind        text NOT NULL,
    detail      jsonb NOT NULL DEFAULT '{}'::jsonb,
    detected_at timestamptz NOT NULL DEFAULT now(),
    resolved_at timestamptz
);
CREATE INDEX IF NOT EXISTS drift_reports_open_idx ON drift_reports (detected_at DESC) WHERE resolved_at IS NULL;
