-- 0010_managed_volumes.sql
--
-- Managed persistent application volumes.
--
-- A managed volume is a Docker named volume that Dockyard created and owns. The
-- database row is the identity; the Docker volume name is only a handle. Every
-- Docker volume Dockyard creates carries labels that name the instance, the
-- project and this row, so ownership is proven by inspection, never by name.
--
-- Additive only: no existing table is altered and no existing row is rewritten.
-- Service mounts live in the existing `services.build_config` JSON document, so
-- they are versioned with the service configuration and snapshotted into each
-- deployment. No column change is needed for that.

-- 1. Stable identity of this Dockyard installation. It is generated once and
--    used as the ownership label on every Docker resource Dockyard creates.
CREATE TABLE IF NOT EXISTS platform_settings (
    key        text PRIMARY KEY,
    value      text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- 2. The managed volume record.
CREATE TABLE IF NOT EXISTS managed_volumes (
    id            uuid PRIMARY KEY,
    project_id    uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    -- The service that first declared the volume. It is informational: a volume
    -- can be mounted by more than one service, and removing a service must not
    -- remove the volume.
    service_id    uuid REFERENCES services(id) ON DELETE SET NULL,
    name          text NOT NULL,
    docker_name   text NOT NULL,
    description   text NOT NULL DEFAULT '',
    status        text NOT NULL DEFAULT 'active'
                    CHECK (status IN ('active','deleting','deleted')),
    labels        jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_by    uuid REFERENCES users(id) ON DELETE SET NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    last_attached_at timestamptz,
    last_backup_at   timestamptz,
    CONSTRAINT managed_volumes_name_shape CHECK (name ~ '^[a-z][a-z0-9-]{0,40}$')
);

-- A name is unique per project among live volumes. A deleted volume keeps its
-- row as history, so the index excludes it and the name can be reused.
CREATE UNIQUE INDEX IF NOT EXISTS managed_volumes_project_name_unique
    ON managed_volumes (project_id, lower(name)) WHERE status <> 'deleted';
CREATE UNIQUE INDEX IF NOT EXISTS managed_volumes_docker_name_unique
    ON managed_volumes (docker_name) WHERE status <> 'deleted';
CREATE INDEX IF NOT EXISTS managed_volumes_project_idx
    ON managed_volumes (project_id, created_at DESC);
