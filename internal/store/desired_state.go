package store

import (
	"context"
	"time"
)

// StalledTarget is a deployment that has stopped changing state. It is a
// desired-state record, not a repair: the caller decides what to do.
type StalledTarget struct {
	ID          string
	ProjectID   string
	OrgID       string
	State       string
	UpdatedAt   time.Time
	IdleSeconds int
}

// StalledDeploymentTargets lists deployments that have not been updated for
// longer than idle, while in a state that should last seconds or minutes.
//
// An active build lease is proof that work continues: the job heartbeat renews
// the lease, so a long build is never classified as stalled. A completed job is
// not a heartbeat, so its deployment can be reported once it is idle.
func (s *Store) StalledDeploymentTargets(ctx context.Context, idle time.Duration) ([]StalledTarget, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT d.id::text, d.project_id::text, d.org_id::text, d.state, d.updated_at,
		       GREATEST(0, EXTRACT(EPOCH FROM (now() - d.updated_at))::int)
		  FROM deployments d
		 WHERE d.state IN ('CLONING','INSPECTING','PREFLIGHT','BUILDING','VERIFYING_IMAGE',
		                   'IMAGE_READY','STARTING','HEALTH_CHECKING','DEPLOYING',
		                   'ROLLING_BACK','DIAGNOSING','REMEDIATION_PLANNED','REMEDIATING')
		   AND d.updated_at < now() - $1::interval
		   AND NOT EXISTS (
		       SELECT 1 FROM build_jobs j
		        WHERE j.deployment_id = d.id
		          AND j.state IN ('leased','running')
		          AND j.lease_expires_at IS NOT NULL
		          AND j.lease_expires_at > now())
		 ORDER BY d.updated_at`, idle.String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []StalledTarget{}
	for rows.Next() {
		var t StalledTarget
		if err := rows.Scan(&t.ID, &t.ProjectID, &t.OrgID, &t.State, &t.UpdatedAt, &t.IdleSeconds); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ExpiredLease is an active build job whose worker stopped renewing the lease.
// Completed jobs have no lease and are never selected.
type ExpiredLease struct {
	JobID        int64
	DeploymentID string
	ProjectID    string
	OrgID        string
	DeployState  string
	JobState     string
	LeasedBy     string
	ExpiredAt    time.Time
}

// ExpiredJobLeases lists active build jobs whose lease has expired, using the
// database clock so worker clocks cannot disagree with it.
func (s *Store) ExpiredJobLeases(ctx context.Context) ([]ExpiredLease, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT j.id, j.deployment_id::text, d.project_id::text, d.org_id::text,
		       d.state, j.state, j.leased_by, j.lease_expires_at
		  FROM build_jobs j JOIN deployments d ON d.id = j.deployment_id
		 WHERE j.state IN ('leased','running')
		   AND j.lease_expires_at IS NOT NULL
		   AND j.lease_expires_at < now()
		 ORDER BY j.lease_expires_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ExpiredLease{}
	for rows.Next() {
		var l ExpiredLease
		if err := rows.Scan(&l.JobID, &l.DeploymentID, &l.ProjectID, &l.OrgID,
			&l.DeployState, &l.JobState, &l.LeasedBy, &l.ExpiredAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}
