package store

import (
	"context"
	"time"

	"github.com/dockyard/dockyard/internal/reconcile"
)

// ---- request metrics (written by the edge proxy) ----

type RequestMetricRow struct {
	ProjectID    string
	DeploymentID string
	Bucket       time.Time
	Requests     int
	Errors       int
	LatencySumMS int64
	LatencyMaxMS int
}

func (s *Store) AddRequestMetrics(ctx context.Context, rows []RequestMetricRow) error {
	if len(rows) == 0 {
		return nil
	}
	for _, r := range rows {
		if _, err := s.pool.Exec(ctx, `
			INSERT INTO request_metrics (project_id, deployment_id, bucket_start, requests, errors, latency_ms_sum, latency_ms_max)
			VALUES ($1::uuid,$2::uuid,$3,$4,$5,$6,$7)
			ON CONFLICT (project_id, deployment_id, bucket_start) DO UPDATE SET
				requests = request_metrics.requests + EXCLUDED.requests,
				errors = request_metrics.errors + EXCLUDED.errors,
				latency_ms_sum = request_metrics.latency_ms_sum + EXCLUDED.latency_ms_sum,
				latency_ms_max = GREATEST(request_metrics.latency_ms_max, EXCLUDED.latency_ms_max)`,
			r.ProjectID, r.DeploymentID, r.Bucket, r.Requests, r.Errors, r.LatencySumMS, r.LatencyMaxMS); err != nil {
			return err
		}
	}
	return nil
}

type RequestSummary struct {
	Requests    int64     `json:"requests"`
	Errors      int64     `json:"errors"`
	AvgLatency  float64   `json:"avg_latency_ms"`
	MaxLatency  int64     `json:"max_latency_ms"`
	WindowStart time.Time `json:"window_start"`
}

func (s *Store) RequestSummaryOrg(ctx context.Context, orgID string, since time.Time) (RequestSummary, error) {
	sum := RequestSummary{WindowStart: since}
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(rm.requests),0), COALESCE(SUM(rm.errors),0),
		       COALESCE(SUM(rm.latency_ms_sum),0), COALESCE(MAX(rm.latency_ms_max),0)
		FROM request_metrics rm JOIN projects p ON p.id=rm.project_id
		WHERE p.org_id=$1::uuid AND rm.bucket_start >= $2`, orgID, since).
		Scan(&sum.Requests, &sum.Errors, &sum.AvgLatency, &sum.MaxLatency)
	if err != nil {
		return sum, err
	}
	if sum.Requests > 0 {
		sum.AvgLatency = sum.AvgLatency / float64(sum.Requests)
	}
	return sum, err
}

func (s *Store) RequestSummaryProject(ctx context.Context, projectID string, since time.Time) (RequestSummary, error) {
	sum := RequestSummary{WindowStart: since}
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(requests),0), COALESCE(SUM(errors),0),
		       COALESCE(SUM(latency_ms_sum),0), COALESCE(MAX(latency_ms_max),0)
		FROM request_metrics WHERE project_id=$1::uuid AND bucket_start >= $2`, projectID, since).
		Scan(&sum.Requests, &sum.Errors, &sum.AvgLatency, &sum.MaxLatency)
	if sum.Requests > 0 {
		sum.AvgLatency = sum.AvgLatency / float64(sum.Requests)
	}
	return sum, err
}

type TrafficPoint struct {
	Bucket    time.Time `json:"bucket"`
	Requests  int       `json:"requests"`
	Errors    int       `json:"errors"`
	LatencyMS float64   `json:"latency_ms"`
}

func (s *Store) TrafficSeries(ctx context.Context, projectID string, since time.Time) ([]TrafficPoint, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT bucket_start, SUM(requests), SUM(errors),
		       CASE WHEN SUM(requests)>0 THEN SUM(latency_ms_sum)::float8/SUM(requests) ELSE 0 END
		FROM request_metrics WHERE project_id=$1::uuid AND bucket_start >= $2
		GROUP BY bucket_start ORDER BY bucket_start`, projectID, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TrafficPoint{}
	for rows.Next() {
		var p TrafficPoint
		if err := rows.Scan(&p.Bucket, &p.Requests, &p.Errors, &p.LatencyMS); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ---- dashboard aggregates ----

type Overview struct {
	Projects           int64                   `json:"projects"`
	RunningDeployments int64                   `json:"running_deployments"`
	FailedDeployments  int64                   `json:"failed_deployments_24h"`
	Builds24h          int64                   `json:"builds_24h"`
	LiveContainers     int64                   `json:"live_containers"`
	Traffic            RequestSummary          `json:"traffic_1h"`
	Recent             []Deployment            `json:"recent_deployments"`
	Containers         []ContainerView         `json:"containers"`
	Metrics            map[string]MetricSample `json:"metrics_by_deployment"`
	MetricSource       string                  `json:"metric_source"`
	MetricIntervalS    int                     `json:"metric_interval_seconds"`
}

func (s *Store) OverviewForOrg(ctx context.Context, orgID string) (Overview, error) {
	ov := Overview{Traffic: RequestSummary{}}
	q := func(sql string, dest *int64) error {
		return s.pool.QueryRow(ctx, sql, orgID).Scan(dest)
	}
	if err := q(`SELECT count(*) FROM projects WHERE org_id=$1::uuid AND deleted_at IS NULL`, &ov.Projects); err != nil {
		return ov, err
	}
	if err := q(`SELECT count(*) FROM deployments d JOIN projects p ON p.id=d.project_id
		WHERE p.org_id=$1::uuid AND d.state='RUNNING' AND p.deleted_at IS NULL`, &ov.RunningDeployments); err != nil {
		return ov, err
	}
	if err := q(`SELECT count(*) FROM deployments d JOIN projects p ON p.id=d.project_id
		WHERE p.org_id=$1::uuid AND d.state='FAILED' AND d.updated_at > now()-interval '24 hours'`, &ov.FailedDeployments); err != nil {
		return ov, err
	}
	if err := q(`SELECT count(*) FROM deployments d JOIN projects p ON p.id=d.project_id
		WHERE p.org_id=$1::uuid AND d.build_started_at > now()-interval '24 hours'`, &ov.Builds24h); err != nil {
		return ov, err
	}
	if err := q(`SELECT count(*) FROM containers c JOIN deployments d ON d.id=c.deployment_id
		JOIN projects p ON p.id=d.project_id
		WHERE p.org_id=$1::uuid AND c.removed_at IS NULL AND p.deleted_at IS NULL`, &ov.LiveContainers); err != nil {
		return ov, err
	}
	deps, err := s.ListDeployments(ctx, orgID, DeploymentFilter{Limit: 8})
	if err != nil {
		return ov, err
	}
	ov.Recent = deps
	containers, err := s.LiveContainers(ctx, orgID)
	if err != nil {
		return ov, err
	}
	ov.Containers = containers
	ids := make([]string, 0, len(containers))
	for _, c := range containers {
		ids = append(ids, c.DeploymentID)
	}
	metrics, err := s.LatestMetrics(ctx, ids)
	if err != nil {
		return ov, err
	}
	ov.Metrics = metrics
	ov.MetricSource = "docker-engine:/containers/{id}/stats"
	ov.MetricIntervalS = 10
	traffic, err := s.RequestSummaryOrg(ctx, orgID, time.Now().Add(-time.Hour))
	if err != nil {
		return ov, err
	}
	ov.Traffic = traffic
	return ov, nil
}

// ---- drift ----

// InsertDrift records one detection. It applies the same taxonomy and policy
// classification as the reconciliation pass, so a health or disk finding is not
// a lower-quality record than a container finding.
func (s *Store) InsertDrift(ctx context.Context, kind, resource string, detail map[string]any) error {
	id, _, err := s.ObserveDrift(ctx, Finding{Code: reconcile.Code(kind), Resource: resource, Detail: detail})
	if err == nil && reconcile.Decide(reconcile.Code(kind)).Automatic {
		// A detection with an automatic policy still needs its repair; the
		// caller's own repair path closes it. Nothing is closed here.
		_ = id
	}
	return err
}

func (s *Store) ResolveDrift(ctx context.Context, kind, resource string) error {
	return s.ResolveDriftVerified(ctx, reconcile.Code(kind), resource)
}

// ResolveDriftsNotIn closes open reports of one kind whose resource is no
// longer observed. Reconciliation calls it for orphan containers so a report
// cannot outlive the condition it describes.
func (s *Store) ResolveDriftsNotIn(ctx context.Context, kind string, resources []string) error {
	if resources == nil {
		resources = []string{}
	}
	return s.exec(ctx, `UPDATE drift_reports SET resolved_at=now()
		WHERE kind=$1 AND resolved_at IS NULL AND NOT (detail->>'resource' = ANY($2::text[]))`, kind, resources)
}

// ResolveProjectDrifts closes reports tied to any deployment of a project. A
// successful new deployment is a new observed state for the whole project, so
// container reports left by earlier failed or superseded attempts are stale.
func (s *Store) ResolveProjectDrifts(ctx context.Context, projectID string, kinds []string) error {
	if len(kinds) == 0 {
		return nil
	}
	return s.exec(ctx, `UPDATE drift_reports SET resolved_at=now()
		WHERE resolved_at IS NULL AND kind = ANY($2::text[])
		  AND detail->>'deployment_id' IN (
		      SELECT id::text FROM deployments WHERE project_id=$1::uuid)`, projectID, kinds)
}

// OpenDrifts lists open drift of one organization. Installation-level rows are
// not listed, because they can name another tenant's resources.
func (s *Store) OpenDrifts(ctx context.Context, orgID string, limit int) ([]Drift, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, kind, detail, detected_at FROM drift_reports
		WHERE resolved_at IS NULL AND org_id = NULLIF($2,'')::uuid
		ORDER BY detected_at DESC LIMIT $1`, clamp(limit, 1, 200), orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Drift{}
	for rows.Next() {
		var d Drift
		if err := rows.Scan(&d.ID, &d.Kind, &d.Detail, &d.DetectedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ---- retention ----

func (s *Store) Prune(ctx context.Context, buildLogDays, runtimeLogDays, metricDays int) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM build_logs WHERE created_at < now() - make_interval(days => $1::int)`, buildLogDays); err != nil {
		return err
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM runtime_logs WHERE ts < now() - make_interval(days => $1::int)`, runtimeLogDays); err != nil {
		return err
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM deployment_metrics WHERE ts < now() - make_interval(days => $1::int)`, metricDays); err != nil {
		return err
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM webhook_deliveries WHERE received_at < now() - interval '30 days'`); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `DELETE FROM health_checks WHERE checked_at < now() - interval '14 days'`)
	return err
}

// WorkerPresence reports build-job leases currently held, which is the real
// signal for "is a build worker alive" (there is no separate worker registry).
type WorkerPresence struct {
	WorkerID  string    `json:"worker_id"`
	Leases    int64     `json:"active_leases"`
	ExpiresAt time.Time `json:"latest_lease_expiry"`
}

func (s *Store) WorkerPresence(ctx context.Context) ([]WorkerPresence, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT leased_by, count(*), max(lease_expires_at)
		FROM build_jobs WHERE lease_expires_at > now()
		GROUP BY leased_by ORDER BY leased_by`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WorkerPresence{}
	for rows.Next() {
		var w WorkerPresence
		if err := rows.Scan(&w.WorkerID, &w.Leases, &w.ExpiresAt); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *Store) QueueDepth(ctx context.Context) (int64, error) {
	return s.scalar(ctx, `SELECT count(*) FROM build_jobs WHERE state='queued'`)
}
