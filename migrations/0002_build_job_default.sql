-- A build job is queued unless stated otherwise. The initial schema omitted the
-- default, so an insert without an explicit state failed. Kept as a separate
-- migration so existing installations converge without a manual step.
ALTER TABLE build_jobs ALTER COLUMN state SET DEFAULT 'queued';
