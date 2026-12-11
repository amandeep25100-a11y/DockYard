package store

import (
	"context"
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
}

// RecordReconcileRun persists one pass.
func (s *Store) RecordReconcileRun(ctx context.Context, r ReconcileRun) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO reconcile_runs (started_at, finished_at, duration_ms, ok, error,
			containers_checked, volumes_checked, volumes_missing, volumes_orphan,
			volumes_mismatch, drifts_open)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		r.StartedAt, r.FinishedAt, r.DurationMS, r.OK, truncate(r.Error, 1000),
		r.ContainersChecked, r.VolumesChecked, r.VolumesMissing, r.VolumesOrphan,
		r.VolumesMismatch, r.DriftsOpen)
	return err
}

const reconcileColumns = `id, started_at, finished_at, duration_ms, ok, error,
	containers_checked, volumes_checked, volumes_missing, volumes_orphan,
	volumes_mismatch, drifts_open`

func scanReconcileRun(row pgx.Row) (ReconcileRun, error) {
	var r ReconcileRun
	err := row.Scan(&r.ID, &r.StartedAt, &r.FinishedAt, &r.DurationMS, &r.OK, &r.Error,
		&r.ContainersChecked, &r.VolumesChecked, &r.VolumesMissing, &r.VolumesOrphan,
		&r.VolumesMismatch, &r.DriftsOpen)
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
