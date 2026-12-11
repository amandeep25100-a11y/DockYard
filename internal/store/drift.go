package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dockyard/dockyard/internal/reconcile"
)

// Finding is one observed difference between desired and actual state. It is
// produced by the comparison stage and carries no permission to repair anything:
// the policy decides that.
type Finding struct {
	Code         reconcile.Code
	Resource     string
	Detail       map[string]any
	ProjectID    string
	ServiceID    string
	DeploymentID string
}

// DriftView is one recorded drift with its classification and lifecycle state.
type DriftView struct {
	ID             int64          `json:"id"`
	Code           string         `json:"code"`
	Kind           string         `json:"kind"`
	Severity       string         `json:"severity"`
	Class          string         `json:"class"`
	Status         string         `json:"status"`
	Resource       string         `json:"resource"`
	Detail         map[string]any `json:"detail"`
	DetectedAt     time.Time      `json:"detected_at"`
	LastObservedAt time.Time      `json:"last_observed_at"`
	Observations   int            `json:"observations"`
	Recommended    string         `json:"recommended_action"`
	ManualReason   string         `json:"manual_reason,omitempty"`
}

// DriftCounts summarises open drift for the dashboard and the API.
type DriftCounts struct {
	Open     int `json:"open"`
	Critical int `json:"critical"`
	Approval int `json:"approval_required"`
	Manual   int `json:"manual_required"`
	Warning  int `json:"warning"`
	Info     int `json:"info"`
	// Installation counts open drifts that belong to no tenant (the engine, or a
	// resource whose project was deleted). It is a count, never a list.
	Installation int `json:"installation"`
}

const driftViewColumns = `id, code, kind, severity, policy_class, status,
	COALESCE(detail->>'resource',''), detail, detected_at, last_observed_at,
	observations, recommended_action, manual_reason`

func scanDriftView(row pgx.Row) (DriftView, error) {
	var d DriftView
	err := row.Scan(&d.ID, &d.Code, &d.Kind, &d.Severity, &d.Class, &d.Status,
		&d.Resource, &d.Detail, &d.DetectedAt, &d.LastObservedAt, &d.Observations,
		&d.Recommended, &d.ManualReason)
	if err == pgx.ErrNoRows {
		return d, ErrNotFound
	}
	return d, err
}

// initialStatus maps a policy class to the status a newly recorded drift starts
// in. A safe automatic action starts open and is closed only after verification.
func initialStatus(d reconcile.Decision) string {
	switch {
	case d.Manual:
		return string(reconcile.StatusManualRequired)
	case d.NeedsApproval:
		return string(reconcile.StatusAwaitingApproval)
	default:
		return string(reconcile.StatusOpen)
	}
}

// ObserveDrift records one observation. The same condition observed again
// updates the existing open row (last_observed_at, count, detail) instead of
// creating a duplicate. It returns the row id and whether it is a new row.
func (s *Store) ObserveDrift(ctx context.Context, f Finding) (int64, bool, error) {
	decision := reconcile.Decide(f.Code)
	detail := f.Detail
	if detail == nil {
		detail = map[string]any{}
	}
	detail["resource"] = f.Resource
	if f.ProjectID != "" {
		detail["project_id"] = f.ProjectID
	}
	if f.ServiceID != "" {
		detail["service_id"] = f.ServiceID
	}
	if f.DeploymentID != "" {
		detail["deployment_id"] = f.DeploymentID
	}
	manualReason := ""
	if decision.Manual {
		manualReason = decision.Reason
	}
	var id int64
	var created bool
	err := s.pool.QueryRow(ctx, `
		INSERT INTO drift_reports (kind, code, detail, severity, policy_class, status,
			last_observed_at, observations, recommended_action, manual_reason, org_id)
		VALUES ($1,$1,$2,$3,$4,$5,now(),1,$6,$7,
			(SELECT org_id FROM projects WHERE id = NULLIF($8,'')::uuid))
		ON CONFLICT (kind, (detail->>'resource')) WHERE resolved_at IS NULL
		DO UPDATE SET
			detail = EXCLUDED.detail,
			last_observed_at = now(),
			observations = drift_reports.observations + 1,
			code = EXCLUDED.code,
			severity = EXCLUDED.severity,
			policy_class = EXCLUDED.policy_class,
			recommended_action = EXCLUDED.recommended_action,
			manual_reason = EXCLUDED.manual_reason,
			-- A status set by policy is refreshed, but a drift that is mid-repair
			-- or awaiting a person keeps that status.
			status = CASE WHEN drift_reports.status IN ('repairing','awaiting_approval','manual_required')
				THEN drift_reports.status ELSE EXCLUDED.status END
		RETURNING id, (xmax = 0) AS created`,
		string(f.Code), detail, string(decision.Severity), string(decision.Class),
		initialStatus(decision), decision.Recommended, manualReason, f.ProjectID).Scan(&id, &created)
	return id, created, err
}

// ResolveDriftVerified closes one drift. Callers must have verified that the
// underlying condition is gone; this is not a "hide it" operation.
func (s *Store) ResolveDriftVerified(ctx context.Context, code reconcile.Code, resource string) error {
	return s.exec(ctx, `UPDATE drift_reports
		SET resolved_at=now(), status='resolved'
		WHERE kind=$1 AND resolved_at IS NULL AND detail->>'resource'=$2`,
		string(code), resource)
}

// ResolveVerifiedNotIn closes every open drift of one code whose resource is no
// longer present in the verified observation set.
func (s *Store) ResolveVerifiedNotIn(ctx context.Context, code reconcile.Code, resources []string) error {
	if resources == nil {
		resources = []string{}
	}
	return s.exec(ctx, `UPDATE drift_reports
		SET resolved_at=now(), status='resolved'
		WHERE kind=$1 AND resolved_at IS NULL AND NOT (detail->>'resource' = ANY($2::text[]))`,
		string(code), resources)
}

// SetDriftStatus moves one drift along its lifecycle.
func (s *Store) SetDriftStatus(ctx context.Context, id int64, status string, reason string) error {
	_, err := s.pool.Exec(ctx, `UPDATE drift_reports SET status=$2,
		manual_reason = COALESCE(NULLIF($3,''), manual_reason) WHERE id=$1`, id, status, reason)
	return err
}

// OpenDriftViews lists open drifts of one organization, most severe first.
// Installation-level rows (org_id NULL) are not listed: they can name another
// tenant's resources.
func (s *Store) OpenDriftViews(ctx context.Context, orgID string, limit int) ([]DriftView, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+driftViewColumns+` FROM drift_reports
		WHERE resolved_at IS NULL AND org_id = NULLIF($2,'')::uuid
		ORDER BY CASE severity WHEN 'critical' THEN 0 WHEN 'warning' THEN 1 ELSE 2 END,
		         last_observed_at DESC
		LIMIT $1`, clamp(limit, 1, 500), orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DriftView{}
	for rows.Next() {
		d, err := scanDriftView(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// DriftCounts returns the open drift summary for one organization.
func (s *Store) DriftCounts(ctx context.Context, orgID string) (DriftCounts, error) {
	var c DriftCounts
	err := s.pool.QueryRow(ctx, `
		SELECT count(*),
		       count(*) FILTER (WHERE severity='critical'),
		       count(*) FILTER (WHERE status='awaiting_approval'),
		       count(*) FILTER (WHERE status='manual_required'),
		       count(*) FILTER (WHERE severity='warning'),
		       count(*) FILTER (WHERE severity='info')
		FROM drift_reports WHERE resolved_at IS NULL AND org_id = NULLIF($1,'')::uuid`, orgID).
		Scan(&c.Open, &c.Critical, &c.Approval, &c.Manual, &c.Warning, &c.Info)
	return c, err
}

// InstallationDriftCount is the number of open drifts with no organization. It
// is reported as a count so an operator sees that something needs attention
// without a tenant learning another tenant's resource names.
func (s *Store) InstallationDriftCount(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM drift_reports WHERE resolved_at IS NULL AND org_id IS NULL`).Scan(&n)
	return n, err
}

// DriftCountsAll counts every open drift, for the reconciliation run record.
// It is not used to answer a tenant request.
func (s *Store) DriftCountsAll(ctx context.Context) (DriftCounts, error) {
	var c DriftCounts
	err := s.pool.QueryRow(ctx, `
		SELECT count(*),
		       count(*) FILTER (WHERE severity='critical'),
		       count(*) FILTER (WHERE status='awaiting_approval'),
		       count(*) FILTER (WHERE status='manual_required'),
		       count(*) FILTER (WHERE severity='warning'),
		       count(*) FILTER (WHERE severity='info')
		FROM drift_reports WHERE resolved_at IS NULL`).
		Scan(&c.Open, &c.Critical, &c.Approval, &c.Manual, &c.Warning, &c.Info)
	return c, err
}
