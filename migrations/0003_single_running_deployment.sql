-- Invariant: at most one deployment may be RUNNING per project.
--
-- Concurrent deployments previously promoted themselves independently, which
-- could leave two RUNNING rows. Resolve any existing violation (keep the newest
-- number) and then enforce the invariant in the database.
UPDATE deployments d
SET state = 'SUPERSEDED', updated_at = now(),
    finished_at = COALESCE(d.finished_at, now())
WHERE d.state = 'RUNNING'
  AND EXISTS (
      SELECT 1 FROM deployments newer
      WHERE newer.project_id = d.project_id
        AND newer.state = 'RUNNING'
        AND newer.number > d.number
  );

CREATE UNIQUE INDEX IF NOT EXISTS deployments_one_running_per_project
    ON deployments (project_id) WHERE state = 'RUNNING';
