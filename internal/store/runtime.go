package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ---- containers ----

func (s *Store) InsertContainer(ctx context.Context, deploymentID, dockerID, name string, hostPort, internalPort int) (ContainerRecord, error) {
	var c ContainerRecord
	err := s.pool.QueryRow(ctx, `
		INSERT INTO containers (deployment_id, docker_id, name, host_port, internal_port, state)
		VALUES ($1::uuid,$2,$3,$4,$5,'created')
		RETURNING id::text, deployment_id::text, docker_id, name, host_port, internal_port, state, health, created_at, updated_at`,
		deploymentID, dockerID, name, hostPort, internalPort).
		Scan(&c.ID, &c.DeploymentID, &c.DockerID, &c.Name, &c.HostPort, &c.InternalPort, &c.State, &c.Health, &c.CreatedAt, &c.UpdatedAt)
	return c, err
}

// InsertServiceContainer records a container that belongs to a service of a
// multi-service deployment.
func (s *Store) InsertServiceContainer(ctx context.Context, deploymentID, serviceName, dockerID, name string, hostPort, internalPort int) (ContainerRecord, error) {
	var c ContainerRecord
	err := s.pool.QueryRow(ctx, `
		INSERT INTO containers (deployment_id, service_name, docker_id, name, host_port, internal_port, state)
		VALUES ($1::uuid,$2,$3,$4,$5,$6,'created')
		RETURNING id::text, deployment_id::text, service_name, docker_id, name, host_port, internal_port, state, health, created_at, updated_at`,
		deploymentID, serviceName, dockerID, name, hostPort, internalPort).
		Scan(&c.ID, &c.DeploymentID, &c.ServiceName, &c.DockerID, &c.Name, &c.HostPort, &c.InternalPort, &c.State, &c.Health, &c.CreatedAt, &c.UpdatedAt)
	return c, err
}

// ContainerNameTaken reports whether a container name is already recorded. The
// containers table keeps the history of every attempt, so a recreated project
// with the same slug and deployment numbers would otherwise collide with a name
// it used before.
func (s *Store) ContainerNameTaken(ctx context.Context, name string) (bool, error) {
	var exists bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM containers WHERE name=$1)`, name).Scan(&exists)
	return exists, err
}

func (s *Store) UpdateContainer(ctx context.Context, id, containerState, health string, exitCode *int, stopReason string) error {
	return s.exec(ctx, `UPDATE containers SET state=$2, health=$3, exit_code=$4, stop_reason=$5, updated_at=now()
		WHERE id=$1::uuid`, id, containerState, health, exitCode, truncate(stopReason, 500))
}

func (s *Store) MarkContainerRemoved(ctx context.Context, id, reason string) error {
	_, err := s.pool.Exec(ctx, `UPDATE containers SET removed_at=now(), state='removed', stop_reason=$2, updated_at=now()
		WHERE id=$1::uuid AND removed_at IS NULL`, id, truncate(reason, 500))
	return err
}

func (s *Store) LiveContainerForDeployment(ctx context.Context, deploymentID string) (ContainerRecord, error) {
	var c ContainerRecord
	err := s.pool.QueryRow(ctx, `
		SELECT id::text, deployment_id::text, service_name, docker_id, name, host_port, internal_port, state, health,
		       exit_code, restart_count, stop_reason, created_at, updated_at, removed_at
		FROM containers WHERE deployment_id=$1::uuid AND removed_at IS NULL
		ORDER BY created_at DESC LIMIT 1`, deploymentID).
		Scan(&c.ID, &c.DeploymentID, &c.ServiceName, &c.DockerID, &c.Name, &c.HostPort, &c.InternalPort, &c.State, &c.Health,
			&c.ExitCode, &c.RestartCount, &c.StopReason, &c.CreatedAt, &c.UpdatedAt, &c.RemovedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

func (s *Store) ContainersForDeployment(ctx context.Context, deploymentID string) ([]ContainerRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id::text, deployment_id::text, service_name, docker_id, name, host_port, internal_port, state, health,
		       exit_code, restart_count, stop_reason, created_at, updated_at, removed_at
		FROM containers WHERE deployment_id=$1::uuid ORDER BY created_at`, deploymentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ContainerRecord{}
	for rows.Next() {
		var c ContainerRecord
		if err := rows.Scan(&c.ID, &c.DeploymentID, &c.ServiceName, &c.DockerID, &c.Name, &c.HostPort, &c.InternalPort,
			&c.State, &c.Health, &c.ExitCode, &c.RestartCount, &c.StopReason, &c.CreatedAt, &c.UpdatedAt, &c.RemovedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

type ContainerView struct {
	ContainerRecord
	ProjectID        string `json:"project_id"`
	ProjectName      string `json:"project_name"`
	ProjectSlug      string `json:"project_slug"`
	DeploymentNumber int    `json:"deployment_number"`
	DeploymentState  string `json:"deployment_state"`
	CommitSHA        string `json:"commit_sha"`
	ImageDigest      string `json:"image_digest"`
	// NetworkName is the isolated network the deployment expects. It is empty
	// for a single-container deployment.
	NetworkName string `json:"network_name"`
	// ServiceImageDigest is the immutable digest recorded for this container's
	// service. For a single-container deployment it is empty and ImageDigest is
	// the expected identity.
	ServiceImageDigest string `json:"service_image_digest"`
}

func (s *Store) LiveContainers(ctx context.Context, orgID string) ([]ContainerView, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT c.id::text, c.deployment_id::text, c.service_name, c.docker_id, c.name, c.host_port, c.internal_port,
		       c.state, c.health, c.exit_code, c.restart_count, c.stop_reason, c.created_at, c.updated_at, c.removed_at,
		       p.id::text, p.name, p.slug, d.number, d.state, d.commit_sha, d.image_digest,
		       COALESCE(d.network_name,''), COALESCE(sd.image_digest,'')
		FROM containers c
		JOIN deployments d ON d.id=c.deployment_id
		JOIN projects p ON p.id=d.project_id
		LEFT JOIN service_deployments sd ON sd.deployment_id=c.deployment_id AND sd.service_name=c.service_name
		WHERE c.removed_at IS NULL AND p.org_id=$1::uuid AND p.deleted_at IS NULL
		ORDER BY c.created_at DESC`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ContainerView{}
	for rows.Next() {
		var v ContainerView
		if err := rows.Scan(&v.ID, &v.DeploymentID, &v.ServiceName, &v.DockerID, &v.Name, &v.HostPort, &v.InternalPort,
			&v.State, &v.Health, &v.ExitCode, &v.RestartCount, &v.StopReason, &v.CreatedAt, &v.UpdatedAt, &v.RemovedAt,
			&v.ProjectID, &v.ProjectName, &v.ProjectSlug, &v.DeploymentNumber, &v.DeploymentState,
			&v.CommitSHA, &v.ImageDigest, &v.NetworkName, &v.ServiceImageDigest); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// AllLiveContainers is used by reconciliation; it is intentionally global (one
// host) rather than org-scoped.
func (s *Store) AllLiveContainers(ctx context.Context) ([]ContainerView, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT c.id::text, c.deployment_id::text, c.service_name, c.docker_id, c.name, c.host_port, c.internal_port,
		       c.state, c.health, c.exit_code, c.restart_count, c.stop_reason, c.created_at, c.updated_at, c.removed_at,
		       p.id::text, p.name, p.slug, d.number, d.state, d.commit_sha, d.image_digest,
		       COALESCE(d.network_name,''), COALESCE(sd.image_digest,'')
		FROM containers c
		JOIN deployments d ON d.id=c.deployment_id
		JOIN projects p ON p.id=d.project_id
		LEFT JOIN service_deployments sd ON sd.deployment_id=c.deployment_id AND sd.service_name=c.service_name
		WHERE c.removed_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ContainerView{}
	for rows.Next() {
		var v ContainerView
		if err := rows.Scan(&v.ID, &v.DeploymentID, &v.ServiceName, &v.DockerID, &v.Name, &v.HostPort, &v.InternalPort,
			&v.State, &v.Health, &v.ExitCode, &v.RestartCount, &v.StopReason, &v.CreatedAt, &v.UpdatedAt, &v.RemovedAt,
			&v.ProjectID, &v.ProjectName, &v.ProjectSlug, &v.DeploymentNumber, &v.DeploymentState,
			&v.CommitSHA, &v.ImageDigest, &v.NetworkName, &v.ServiceImageDigest); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) UpdateContainerStarted(ctx context.Context, id string, hostPort int) error {
	return s.exec(ctx, `UPDATE containers SET host_port=$2, state='running', health='starting', updated_at=now()
		WHERE id=$1::uuid`, id, hostPort)
}

func (s *Store) SetContainerHealth(ctx context.Context, id string, restartCount int) error {
	return s.exec(ctx, `UPDATE containers SET restart_count=$2, updated_at=now() WHERE id=$1::uuid`, id, restartCount)
}

// ---- runtime actions ----

type RuntimeJob struct {
	ID           int64  `json:"id"`
	DeploymentID string `json:"deployment_id"`
	Action       string `json:"action"`
	Attempts     int    `json:"attempts"`
}

func (s *Store) EnqueueRuntimeJob(ctx context.Context, deploymentID, action string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO runtime_jobs (deployment_id, action) VALUES ($1::uuid,$2)`, deploymentID, action)
	return err
}

// ClaimRuntimeJob leases one queued runtime action with SKIP LOCKED, so two
// workers never execute the same restart/stop.
func (s *Store) ClaimRuntimeJob(ctx context.Context, workerID string) (*RuntimeJob, error) {
	var j RuntimeJob
	err := s.pool.QueryRow(ctx, `
		WITH c AS (
			SELECT id FROM runtime_jobs WHERE state='queued' ORDER BY id FOR UPDATE SKIP LOCKED LIMIT 1
		)
		UPDATE runtime_jobs r SET state='running', attempts=r.attempts+1, claimed_by=$1, claimed_at=now()
		FROM c WHERE r.id=c.id
		RETURNING r.id, r.deployment_id::text, r.action, r.attempts`, workerID).
		Scan(&j.ID, &j.DeploymentID, &j.Action, &j.Attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &j, err
}

func (s *Store) FinishRuntimeJob(ctx context.Context, id int64, jobState, errText string) error {
	return s.exec(ctx, `UPDATE runtime_jobs SET state=$2, error=$3, completed_at=now() WHERE id=$1`, id, jobState, truncate(errText, 2000))
}

func (s *Store) ReclaimRuntimeJobs(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE runtime_jobs SET state='queued', claimed_by='', claimed_at=NULL
		WHERE state='running' AND claimed_at < now() - interval '5 minutes'`)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// ---- logs ----

func (s *Store) AppendBuildLogs(ctx context.Context, deploymentID string, lines []BuildLog) error {
	if len(lines) == 0 {
		return nil
	}
	streams := make([]string, len(lines))
	texts := make([]string, len(lines))
	times := make([]time.Time, len(lines))
	for i, l := range lines {
		streams[i], texts[i], times[i] = l.Stream, l.Line, l.CreatedAt
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO build_logs (deployment_id, stream, line, created_at)
		SELECT $1::uuid, u.stream, u.line, u.ts
		FROM unnest($2::text[], $3::text[], $4::timestamptz[]) AS u(stream, line, ts)`,
		deploymentID, streams, texts, times)
	return err
}

// BuildLogs returns logs ordered by id, supporting tail-after-id streaming and
// a bounded substring search. Input is capped so an unbounded query is
// impossible.
func (s *Store) BuildLogs(ctx context.Context, deploymentID string, afterID int64, limit int, search string) ([]BuildLog, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, stream, line, created_at FROM build_logs
		WHERE deployment_id=$1::uuid AND id > $2 AND ($4 = '' OR line ILIKE '%' || $4 || '%')
		ORDER BY id LIMIT $3`, deploymentID, afterID, clamp(limit, 1, 2000), truncate(search, 100))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BuildLog{}
	for rows.Next() {
		var l BuildLog
		if err := rows.Scan(&l.ID, &l.Stream, &l.Line, &l.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func (s *Store) AppendRuntimeLogs(ctx context.Context, deploymentID, containerID string, lines []BuildLog) error {
	if len(lines) == 0 {
		return nil
	}
	streams := make([]string, len(lines))
	texts := make([]string, len(lines))
	times := make([]time.Time, len(lines))
	for i, l := range lines {
		streams[i], texts[i], times[i] = l.Stream, l.Line, l.CreatedAt
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO runtime_logs (deployment_id, container_id, stream, line, ts)
		SELECT $1::uuid, NULLIF($2,'')::uuid, u.stream, u.line, u.ts
		FROM unnest($3::text[], $4::text[], $5::timestamptz[]) AS u(stream, line, ts)`,
		deploymentID, containerID, streams, texts, times)
	return err
}

type RuntimeLog struct {
	ID     int64     `json:"id"`
	Stream string    `json:"stream"`
	Line   string    `json:"line"`
	TS     time.Time `json:"ts"`
}

func (s *Store) RuntimeLogs(ctx context.Context, deploymentID string, afterID int64, limit int, search string) ([]RuntimeLog, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, stream, line, ts FROM runtime_logs
		WHERE deployment_id=$1::uuid AND id > $2 AND ($4 = '' OR line ILIKE '%' || $4 || '%')
		ORDER BY id LIMIT $3`, deploymentID, afterID, clamp(limit, 1, 2000), truncate(search, 100))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RuntimeLog{}
	for rows.Next() {
		var l RuntimeLog
		if err := rows.Scan(&l.ID, &l.Stream, &l.Line, &l.TS); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// ---- routes ----

// RouteTargets returns the desired edge state. The proxy treats this as its
// source of truth and only ever routes to RUNNING deployments.
func (s *Store) RouteTargets(ctx context.Context) (map[string]RouteTarget, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT r.hostname, p.id::text, p.slug, d.id::text, COALESCE(c.host_port, 0),
		       (d.state IN ('DEPLOYING','RUNNING') AND c.state='running'
		        AND c.health IS DISTINCT FROM 'unhealthy') AS healthy
		FROM routes r
		JOIN projects p ON p.id=r.project_id
		JOIN deployments d ON d.id=r.deployment_id
		LEFT JOIN LATERAL (
			SELECT sc.host_port, sc.health, sc.state FROM containers sc
			WHERE sc.deployment_id=d.id AND sc.removed_at IS NULL
			  AND (r.service_name='' OR sc.service_name=r.service_name)
			ORDER BY sc.created_at DESC LIMIT 1
		) c ON true
		WHERE p.deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]RouteTarget{}
	for rows.Next() {
		var host string
		var t RouteTarget
		if err := rows.Scan(&host, &t.ProjectID, &t.ProjectSlug, &t.DeploymentID, &t.HostPort, &t.Healthy); err != nil {
			return nil, err
		}
		if t.HostPort == 0 {
			t.Healthy = false
		}
		out[host] = t
	}
	return out, rows.Err()
}

type RouteState struct {
	Hostname        string
	ProjectID       string
	DeploymentID    string
	DeploymentState string
	HasContainer    bool
}

func (s *Store) AllRoutes(ctx context.Context) ([]RouteState, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT r.hostname, r.project_id::text, COALESCE(r.deployment_id::text,''), COALESCE(d.state,''),
		       (r.deployment_id IS NOT NULL AND EXISTS (
		           SELECT 1 FROM containers c WHERE c.deployment_id=r.deployment_id
		           AND c.removed_at IS NULL AND c.state='running'))
		FROM routes r
		JOIN projects p ON p.id=r.project_id AND p.deleted_at IS NULL
		LEFT JOIN deployments d ON d.id=r.deployment_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RouteState{}
	for rows.Next() {
		var r RouteState
		var hasContainer bool
		if err := rows.Scan(&r.Hostname, &r.ProjectID, &r.DeploymentID, &r.DeploymentState, &hasContainer); err != nil {
			return nil, err
		}
		r.HasContainer = hasContainer
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetRoute points a project's hostname at a deployment. Both rows are updated
// in one transaction so the proxy can never observe a route to a deployment it
// cannot reach.
func (s *Store) SetRoute(ctx context.Context, projectID, hostname, deploymentID string) error {
	return s.withTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO routes (project_id, hostname, deployment_id) VALUES ($1::uuid,$2,$3::uuid)
			ON CONFLICT (hostname) DO UPDATE SET deployment_id=excluded.deployment_id, updated_at=now()`,
			projectID, hostname, deploymentID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE deployments SET updated_at=now() WHERE id=$1::uuid`, deploymentID)
		return err
	})
}

func (s *Store) ClearRoute(ctx context.Context, hostname string) error {
	return s.exec(ctx, `UPDATE routes SET deployment_id=NULL, updated_at=now() WHERE hostname=$1`, hostname)
}

func (s *Store) RouteDeployment(ctx context.Context, hostname string) (string, error) {
	var id string
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(deployment_id::text,'') FROM routes WHERE hostname=$1`, hostname).Scan(&id)
	return id, err
}

// ---- metrics ----

func (s *Store) InsertMetric(ctx context.Context, deploymentID, containerID string, m MetricSample) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO deployment_metrics (deployment_id, container_id, ts, cpu_percent, mem_bytes,
			mem_limit_bytes, net_rx_bytes, net_tx_bytes, pids)
		VALUES ($1::uuid, NULLIF($2,'')::uuid, $3, $4, $5, $6, $7, $8, $9)`,
		deploymentID, containerID, m.TS, m.CPUPercent, m.MemBytes, m.MemLimit, m.NetRx, m.NetTx, m.Pids)
	return err
}

func (s *Store) Metrics(ctx context.Context, deploymentID string, since time.Time, limit int) ([]MetricSample, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT ts, cpu_percent, mem_bytes, mem_limit_bytes, net_rx_bytes, net_tx_bytes, pids
		FROM deployment_metrics WHERE deployment_id=$1::uuid AND ts >= $2
		ORDER BY ts DESC LIMIT $3`, deploymentID, since, clamp(limit, 1, 2000))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MetricSample{}
	for rows.Next() {
		var m MetricSample
		if err := rows.Scan(&m.TS, &m.CPUPercent, &m.MemBytes, &m.MemLimit, &m.NetRx, &m.NetTx, &m.Pids); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) LatestMetrics(ctx context.Context, deploymentIDs []string) (map[string]MetricSample, error) {
	out := map[string]MetricSample{}
	if len(deploymentIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT ON (deployment_id)
		       deployment_id::text, ts, cpu_percent, mem_bytes, mem_limit_bytes, net_rx_bytes, net_tx_bytes, pids
		FROM deployment_metrics WHERE deployment_id = ANY($1::uuid[])
		ORDER BY deployment_id, ts DESC`, deploymentIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var m MetricSample
		if err := rows.Scan(&id, &m.TS, &m.CPUPercent, &m.MemBytes, &m.MemLimit, &m.NetRx, &m.NetTx, &m.Pids); err != nil {
			return nil, err
		}
		out[id] = m
	}
	return out, rows.Err()
}

func (s *Store) InsertHealthCheck(ctx context.Context, deploymentID string, hc HealthCheck) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO health_checks (deployment_id, checked_at, ok, status_code, latency_ms, error)
		VALUES ($1::uuid,$2,$3,$4,$5,$6)`,
		deploymentID, hc.CheckedAt, hc.OK, hc.StatusCode, hc.LatencyMS, truncate(hc.Error, 500))
	return err
}

func (s *Store) HealthChecks(ctx context.Context, deploymentID string, limit int) ([]HealthCheck, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT checked_at, ok, status_code, latency_ms, error FROM health_checks
		WHERE deployment_id=$1::uuid ORDER BY checked_at DESC LIMIT $2`, deploymentID, clamp(limit, 1, 500))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []HealthCheck{}
	for rows.Next() {
		var h HealthCheck
		if err := rows.Scan(&h.CheckedAt, &h.OK, &h.StatusCode, &h.LatencyMS, &h.Error); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}
