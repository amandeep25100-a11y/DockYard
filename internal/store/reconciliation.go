package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ReconcileRun is one completed reconciliation pass. It records what was
// checked and how much is still open, so recovery is observable rather than
// inferred from log lines.
type ReconcileRun struct {
	ID                int64     `json:"id"`
	StartedAt         time.Time `json:"started_at"`
	FinishedAt        time.Time `json:"finished_at"`
	DurationMS        int       `json:"duration_ms"`
	OK                bool      `json:"ok"`
	Error             string    `json:"error,omitempty"`
	ContainersChecked int       `json:"containers_checked"`
	VolumesChecked    int       `json:"volumes_checked"`
	VolumesMissing    int       `json:"volumes_missing"`
	VolumesOrphan     int       `json:"volumes_orphan"`
	VolumesMismatch   int       `json:"volumes_mismatch"`
	DriftsOpen        int       `json:"drifts_open"`
	DriftsCritical    int       `json:"drifts_critical"`
	DriftsApproval    int       `json:"drifts_approval"`
	DriftsManual      int       `json:"drifts_manual"`
	RepairsAttempted  int       `json:"repairs_attempted"`
	RepairsVerified   int       `json:"repairs_verified"`
	RepairsFailed     int       `json:"repairs_failed"`
	DockerAvailable   bool      `json:"docker_available"`
}

// RecordReconcileRun persists one pass.
func (s *Store) RecordReconcileRun(ctx context.Context, r ReconcileRun) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO reconcile_runs (started_at, finished_at, duration_ms, ok, error,
			containers_checked, volumes_checked, volumes_missing, volumes_orphan,
			volumes_mismatch, drifts_open, drifts_critical, drifts_approval, drifts_manual,
			repairs_attempted, repairs_verified, repairs_failed, docker_available)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)`,
		r.StartedAt, r.FinishedAt, r.DurationMS, r.OK, truncate(r.Error, 1000),
		r.ContainersChecked, r.VolumesChecked, r.VolumesMissing, r.VolumesOrphan,
		r.VolumesMismatch, r.DriftsOpen, r.DriftsCritical, r.DriftsApproval, r.DriftsManual,
		r.RepairsAttempted, r.RepairsVerified, r.RepairsFailed, r.DockerAvailable)
	return err
}

const reconcileColumns = `id, started_at, finished_at, duration_ms, ok, error,
	containers_checked, volumes_checked, volumes_missing, volumes_orphan,
	volumes_mismatch, drifts_open, drifts_critical, drifts_approval, drifts_manual,
	repairs_attempted, repairs_verified, repairs_failed, docker_available`

func scanReconcileRun(row pgx.Row) (ReconcileRun, error) {
	var r ReconcileRun
	err := row.Scan(&r.ID, &r.StartedAt, &r.FinishedAt, &r.DurationMS, &r.OK, &r.Error,
		&r.ContainersChecked, &r.VolumesChecked, &r.VolumesMissing, &r.VolumesOrphan,
		&r.VolumesMismatch, &r.DriftsOpen, &r.DriftsCritical, &r.DriftsApproval,
		&r.DriftsManual, &r.RepairsAttempted, &r.RepairsVerified, &r.RepairsFailed,
		&r.DockerAvailable)
	if err == pgx.ErrNoRows {
		return r, ErrNotFound
	}
	return r, err
}

// LastReconcileRun returns the most recent pass, or ErrNotFound when the worker
// has not completed one yet.
func (s *Store) LastReconcileRun(ctx context.Context) (ReconcileRun, error) {
	return scanReconcileRun(s.pool.QueryRow(ctx,
		`SELECT `+reconcileColumns+` FROM reconcile_runs ORDER BY started_at DESC LIMIT 1`))
}

// ReconcileRuns returns the most recent passes, newest first.
func (s *Store) ReconcileRuns(ctx context.Context, limit int) ([]ReconcileRun, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+reconcileColumns+` FROM reconcile_runs ORDER BY started_at DESC LIMIT $1`,
		clamp(limit, 1, 100))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ReconcileRun{}
	for rows.Next() {
		r, err := scanReconcileRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// PruneReconcileRuns keeps the newest `keep` passes.
func (s *Store) PruneReconcileRuns(ctx context.Context, keep int) error {
	return s.exec(ctx, `DELETE FROM reconcile_runs WHERE id NOT IN
		(SELECT id FROM reconcile_runs ORDER BY started_at DESC LIMIT $1)`, clamp(keep, 10, 10000))
}

// OpenDriftCount is the number of unresolved differences.
func (s *Store) OpenDriftCount(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM drift_reports WHERE resolved_at IS NULL`).Scan(&n)
	return n, err
}

// AllManagedVolumes lists every live managed volume of every project. It is the
// desired-state side of volume reconciliation.
func (s *Store) AllManagedVolumes(ctx context.Context) ([]ManagedVolume, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+volumeColumns+`
		FROM managed_volumes v WHERE v.status <> 'deleted' ORDER BY v.created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ManagedVolume{}
	for rows.Next() {
		v, err := scanVolume(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ProjectNetwork is the network a project's current application deployment
// expects. It is the desired-state side of network reconciliation.
type ProjectNetwork struct {
	ProjectID    string
	OrgID        string
	Slug         string
	Network      string
	DeploymentID string
}

// ExpectedProjectNetworks lists the isolated network of every project that has
// a live application deployment. A terminal deployment no longer expects one,
// so its network is not reported missing after a finished application stops.
func (s *Store) ExpectedProjectNetworks(ctx context.Context) ([]ProjectNetwork, error) {
	rows, err := s.pool.Query(ctx, `
		WITH latest AS (
			SELECT DISTINCT ON (d.project_id) d.project_id, d.id, d.network_name
			  FROM deployments d
			 WHERE d.kind = 'application'
			   AND COALESCE(d.network_name,'') <> ''
			   AND d.state NOT IN ('FAILED','CANCELLED','STOPPED','SUPERSEDED')
			 ORDER BY d.project_id, d.number DESC
		)
		SELECT l.project_id::text, p.org_id::text, p.slug, l.network_name, l.id::text
		  FROM latest l JOIN projects p ON p.id = l.project_id
		 WHERE p.deleted_at IS NULL
		 ORDER BY p.slug`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ProjectNetwork{}
	for rows.Next() {
		var n ProjectNetwork
		if err := rows.Scan(&n.ProjectID, &n.OrgID, &n.Slug, &n.Network, &n.DeploymentID); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// TryAcquireReconcileLease claims the right to run one pass. A second worker
// gets false instead of running a concurrent, possibly destructive pass. The
// lease expires, so a crashed owner does not block reconciliation forever.
func (s *Store) TryAcquireReconcileLease(ctx context.Context, name, owner string, ttl time.Duration) (bool, error) {
	var got string
	err := s.pool.QueryRow(ctx, `
		INSERT INTO reconcile_leases (name, owner, locked_until)
		VALUES ($1,$2,now()+$3::interval)
		ON CONFLICT (name) DO UPDATE SET owner=EXCLUDED.owner, locked_until=EXCLUDED.locked_until
		WHERE reconcile_leases.locked_until < now() OR reconcile_leases.owner = EXCLUDED.owner
		RETURNING owner`, name, owner, ttl.String()).Scan(&got)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// ReleaseReconcileLease frees the lease only if this owner still holds it.
func (s *Store) ReleaseReconcileLease(ctx context.Context, name, owner string) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE reconcile_leases SET locked_until=now() WHERE name=$1 AND owner=$2`, name, owner)
	return err
}
