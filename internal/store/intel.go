package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ---- inspection / preflight / diagnosis ----
//
// These rows hold JSON documents produced by the inspection, preflight and
// diagnosis engines. The store deliberately does not import those packages:
// the payload is owned by the engine that produced it, and a few columns are
// promoted so they can be indexed and aggregated with SQL.

type InspectionRow struct {
	DeploymentID string          `json:"deployment_id"`
	Mode         string          `json:"mode"`
	Monorepo     bool            `json:"monorepo"`
	BuildRoot    string          `json:"build_root"`
	Frameworks   []string        `json:"frameworks"`
	Payload      json.RawMessage `json:"payload"`
	GeneratedBy  string          `json:"generated_by"`
	CreatedAt    time.Time       `json:"created_at"`
	UpdatedAt    time.Time       `json:"updated_at"`
}

func (s *Store) UpsertInspection(ctx context.Context, row InspectionRow) error {
	if len(row.Payload) == 0 {
		row.Payload = json.RawMessage(`{}`)
	}
	if row.Frameworks == nil {
		row.Frameworks = []string{}
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO deployment_inspections (deployment_id, mode, monorepo, build_root, frameworks, payload, generated_by)
		VALUES ($1::uuid,$2,$3,$4,$5,$6,$7)
		ON CONFLICT (deployment_id) DO UPDATE SET
			mode=excluded.mode, monorepo=excluded.monorepo, build_root=excluded.build_root,
			frameworks=excluded.frameworks, payload=excluded.payload,
			generated_by=excluded.generated_by, updated_at=now()`,
		row.DeploymentID, row.Mode, row.Monorepo, row.BuildRoot, row.Frameworks, []byte(row.Payload), row.GeneratedBy)
	return err
}

func (s *Store) Inspection(ctx context.Context, deploymentID string) (InspectionRow, error) {
	var row InspectionRow
	var payload []byte
	err := s.pool.QueryRow(ctx, `
		SELECT deployment_id::text, mode, monorepo, build_root, frameworks, payload, generated_by, created_at, updated_at
		FROM deployment_inspections WHERE deployment_id=$1::uuid`, deploymentID).
		Scan(&row.DeploymentID, &row.Mode, &row.Monorepo, &row.BuildRoot, &row.Frameworks, &payload,
			&row.GeneratedBy, &row.CreatedAt, &row.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, ErrNotFound
	}
	row.Payload = payload
	return row, err
}

type PreflightRow struct {
	DeploymentID string          `json:"deployment_id"`
	BuildReady   bool            `json:"build_ready"`
	Blocked      bool            `json:"blocked"`
	FindingCount int             `json:"finding_count"`
	Payload      json.RawMessage `json:"payload"`
	CreatedAt    time.Time       `json:"created_at"`
	UpdatedAt    time.Time       `json:"updated_at"`
}

func (s *Store) UpsertPreflight(ctx context.Context, row PreflightRow) error {
	if len(row.Payload) == 0 {
		row.Payload = json.RawMessage(`{}`)
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO preflight_reports (deployment_id, build_ready, blocked, finding_count, payload)
		VALUES ($1::uuid,$2,$3,$4,$5)
		ON CONFLICT (deployment_id) DO UPDATE SET
			build_ready=excluded.build_ready, blocked=excluded.blocked,
			finding_count=excluded.finding_count, payload=excluded.payload, updated_at=now()`,
		row.DeploymentID, row.BuildReady, row.Blocked, row.FindingCount, []byte(row.Payload))
	return err
}

func (s *Store) Preflight(ctx context.Context, deploymentID string) (PreflightRow, error) {
	var row PreflightRow
	var payload []byte
	err := s.pool.QueryRow(ctx, `
		SELECT deployment_id::text, build_ready, blocked, finding_count, payload, created_at, updated_at
		FROM preflight_reports WHERE deployment_id=$1::uuid`, deploymentID).
		Scan(&row.DeploymentID, &row.BuildReady, &row.Blocked, &row.FindingCount, &payload, &row.CreatedAt, &row.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, ErrNotFound
	}
	row.Payload = payload
	return row, err
}

type DiagnosisRow struct {
	ID           int64           `json:"id"`
	DeploymentID string          `json:"deployment_id"`
	Stage        string          `json:"stage"`
	Code         string          `json:"code"`
	Category     string          `json:"category"`
	Severity     string          `json:"severity"`
	Summary      string          `json:"summary"`
	Retryable    bool            `json:"retryable"`
	Payload      json.RawMessage `json:"payload"`
	CreatedAt    time.Time       `json:"created_at"`
}

func (s *Store) InsertDiagnosis(ctx context.Context, row DiagnosisRow) (int64, error) {
	if len(row.Payload) == 0 {
		row.Payload = json.RawMessage(`{}`)
	}
	var id int64
	err := s.pool.QueryRow(ctx, `
		INSERT INTO deployment_diagnoses (deployment_id, stage, code, category, severity, summary, retryable, payload)
		VALUES ($1::uuid,$2,$3,$4,$5,$6,$7,$8) RETURNING id`,
		row.DeploymentID, row.Stage, row.Code, row.Category, row.Severity, truncate(row.Summary, 500),
		row.Retryable, []byte(row.Payload)).Scan(&id)
	return id, err
}

func (s *Store) Diagnoses(ctx context.Context, deploymentID string, limit int) ([]DiagnosisRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, deployment_id::text, stage, code, category, severity, summary, retryable, payload, created_at
		FROM deployment_diagnoses WHERE deployment_id=$1::uuid ORDER BY id DESC LIMIT $2`,
		deploymentID, clamp(limit, 1, 100))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DiagnosisRow{}
	for rows.Next() {
		var row DiagnosisRow
		var payload []byte
		if err := rows.Scan(&row.ID, &row.DeploymentID, &row.Stage, &row.Code, &row.Category,
			&row.Severity, &row.Summary, &row.Retryable, &payload, &row.CreatedAt); err != nil {
			return nil, err
		}
		row.Payload = payload
		out = append(out, row)
	}
	return out, rows.Err()
}

// ---- remediations ----

type RemediationRow struct {
	ID               int64           `json:"id"`
	DeploymentID     string          `json:"deployment_id"`
	Rule             string          `json:"rule"`
	IssueID          string          `json:"issue_id"`
	Status           string          `json:"status"`
	Automated        bool            `json:"automated"`
	RequiresApproval bool            `json:"requires_approval"`
	Reason           string          `json:"reason"`
	Evidence         json.RawMessage `json:"evidence"`
	Changes          json.RawMessage `json:"changes"`
	Verification     string          `json:"verification"`
	GeneratedConfig  string          `json:"generated_config,omitempty"`
	Attempt          int             `json:"attempt"`
	Error            string          `json:"error"`
	AppliedConfig    json.RawMessage `json:"applied_config,omitempty"`
	// ResolvedDeploymentID is the deployment that verifies this repair when the
	// repair produced a new deployment instead of rewriting the failed one.
	ResolvedDeploymentID *string    `json:"resolved_deployment_id,omitempty"`
	CreatedAt            time.Time  `json:"created_at"`
	AppliedAt            *time.Time `json:"applied_at,omitempty"`
	VerifiedAt           *time.Time `json:"verified_at,omitempty"`
	DecidedBy            *string    `json:"decided_by,omitempty"`
}

func (s *Store) InsertRemediation(ctx context.Context, row RemediationRow) (int64, error) {
	if len(row.Evidence) == 0 {
		row.Evidence = json.RawMessage(`[]`)
	}
	if len(row.Changes) == 0 {
		row.Changes = json.RawMessage(`[]`)
	}
	var id int64
	err := s.pool.QueryRow(ctx, `
		INSERT INTO remediations (deployment_id, rule, issue_id, status, automated, requires_approval,
			reason, evidence, changes, verification, generated_config, attempt, error)
		VALUES ($1::uuid,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13) RETURNING id`,
		row.DeploymentID, row.Rule, row.IssueID, row.Status, row.Automated, row.RequiresApproval,
		truncate(row.Reason, 2000), []byte(row.Evidence), []byte(row.Changes),
		truncate(row.Verification, 1000), row.GeneratedConfig, row.Attempt, truncate(row.Error, 1000)).Scan(&id)
	return id, err
}

func (s *Store) UpdateRemediation(ctx context.Context, id int64, status, errText string, appliedConfig any, decidedBy string) error {
	var cfg []byte
	if appliedConfig != nil {
		cfg, _ = json.Marshal(appliedConfig)
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE remediations SET status=$2, error=$3,
			applied_config=COALESCE($4::jsonb, applied_config),
			applied_at=CASE WHEN $2 IN ('applied') THEN COALESCE(applied_at, now()) ELSE applied_at END,
			verified_at=CASE WHEN $2='verified' THEN now() ELSE verified_at END,
			decided_by=COALESCE(NULLIF($5,'')::uuid, decided_by)
		WHERE id=$1`, id, status, truncate(errText, 1000), cfg, decidedBy)
	return err
}

func (s *Store) Remediation(ctx context.Context, deploymentID string, id int64) (RemediationRow, error) {
	var row RemediationRow
	var evidence, changes, applied []byte
	err := s.pool.QueryRow(ctx, `
		SELECT id, deployment_id::text, rule, issue_id, status, automated, requires_approval, reason,
		       evidence, changes, verification, generated_config, attempt, error, applied_config,
		       created_at, applied_at, verified_at, decided_by::text, resolved_deployment_id::text
		FROM remediations WHERE id=$1 AND deployment_id=$2::uuid`, id, deploymentID).
		Scan(&row.ID, &row.DeploymentID, &row.Rule, &row.IssueID, &row.Status, &row.Automated,
			&row.RequiresApproval, &row.Reason, &evidence, &changes, &row.Verification,
			&row.GeneratedConfig, &row.Attempt, &row.Error, &applied, &row.CreatedAt,
			&row.AppliedAt, &row.VerifiedAt, &row.DecidedBy, &row.ResolvedDeploymentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, ErrNotFound
	}
	row.Evidence, row.Changes, row.AppliedConfig = evidence, changes, applied
	return row, err
}

func (s *Store) Remediations(ctx context.Context, deploymentID string) ([]RemediationRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, deployment_id::text, rule, issue_id, status, automated, requires_approval, reason,
		       evidence, changes, verification, generated_config, attempt, error, applied_config,
		       created_at, applied_at, verified_at, decided_by::text, resolved_deployment_id::text
		FROM remediations WHERE deployment_id=$1::uuid ORDER BY id`, deploymentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RemediationRow{}
	for rows.Next() {
		var row RemediationRow
		var evidence, changes, applied []byte
		if err := rows.Scan(&row.ID, &row.DeploymentID, &row.Rule, &row.IssueID, &row.Status,
			&row.Automated, &row.RequiresApproval, &row.Reason, &evidence, &changes,
			&row.Verification, &row.GeneratedConfig, &row.Attempt, &row.Error, &applied,
			&row.CreatedAt, &row.AppliedAt, &row.VerifiedAt, &row.DecidedBy, &row.ResolvedDeploymentID); err != nil {
			return nil, err
		}
		row.Evidence, row.Changes, row.AppliedConfig = evidence, changes, applied
		out = append(out, row)
	}
	return out, rows.Err()
}

// RemediationBudget returns how many automatic repairs a deployment has already
// made, and how many times each rule was used. The policy engine uses this to
// enforce its bound; the count comes from the audit trail, not from memory, so
// a worker restart cannot reset the budget.
// RuntimeLogTail returns the newest runtime log lines of a deployment in
// chronological order. It is the evidence a health-check failure is diagnosed
// from (for example the port the application says it is listening on).
func (s *Store) RuntimeLogTail(ctx context.Context, deploymentID string, n int) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT line FROM (
			SELECT id, line FROM runtime_logs WHERE deployment_id=$1::uuid ORDER BY id DESC LIMIT $2
		) t ORDER BY id`, deploymentID, clamp(n, 1, 500))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return nil, err
		}
		out = append(out, line)
	}
	return out, rows.Err()
}

func (s *Store) RemediationBudget(ctx context.Context, deploymentID string) (int, map[string]int, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT rule, count(*) FROM remediations
		WHERE deployment_id=$1::uuid AND automated AND status IN ('applied','verified','failed')
		GROUP BY rule`, deploymentID)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	total := 0
	perRule := map[string]int{}
	for rows.Next() {
		var rule string
		var n int
		if err := rows.Scan(&rule, &n); err != nil {
			return 0, nil, err
		}
		perRule[rule] = n
		total += n
	}
	return total, perRule, rows.Err()
}

// UpdateDeploymentBuildConfig rewrites the build configuration snapshot of a
// deployment after a verified repair, so the record matches what was built.
func (s *Store) UpdateDeploymentBuildConfig(ctx context.Context, deploymentID string, bc BuildConfig) error {
	raw, err := json.Marshal(bc)
	if err != nil {
		return err
	}
	return s.exec(ctx, `UPDATE deployments SET build_config=$2, updated_at=now() WHERE id=$1::uuid`, deploymentID, raw)
}

// SettleRemediations records the outcome of every repair that was applied but
// not yet verified. Verification is the deployment reaching RUNNING: until then
// a repair is unproven, so it is never reported as successful.
func (s *Store) SettleRemediations(ctx context.Context, deploymentID, status, errText string) error {
	if status != "verified" && status != "failed" {
		return fmt.Errorf("invalid remediation outcome %q", status)
	}
	// A repair is settled by the deployment whose outcome decides it: the one it
	// was applied to directly, or the follow-on deployment queued by an approved
	// proposal. Nothing is verified before that deployment is RUNNING.
	_, err := s.pool.Exec(ctx, `
		UPDATE remediations SET status=$2, error=CASE WHEN $2='failed' THEN $3 ELSE error END,
			verified_at=CASE WHEN $2='verified' THEN now() ELSE verified_at END
		WHERE status='applied' AND (deployment_id=$1::uuid OR resolved_deployment_id=$1::uuid)`,
		deploymentID, status, truncate(errText, 1000))
	return err
}

// SetRemediationFollowUp links an applied repair to the deployment that will
// verify it. It is used when an approved repair queues a new deployment instead
// of rewriting the failed one.
func (s *Store) SetRemediationFollowUp(ctx context.Context, id int64, deploymentID string) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE remediations SET resolved_deployment_id=$2::uuid WHERE id=$1`, id, deploymentID)
	return err
}

// EnvKeys returns the configured environment variable names of a project. It
// never decrypts values: preflight only needs to know which names exist.
func (s *Store) EnvKeys(ctx context.Context, projectID string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT key FROM env_vars WHERE project_id=$1::uuid ORDER BY key`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// ---- metrics ----

type CategoryCount struct {
	Category string `json:"category"`
	Count    int64  `json:"count"`
}

type CodeCount struct {
	Code  string `json:"code"`
	Count int64  `json:"count"`
}

type RuleCount struct {
	Rule     string `json:"rule"`
	Total    int64  `json:"total"`
	Verified int64  `json:"verified"`
	Failed   int64  `json:"failed"`
}

// IntelligenceMetrics aggregates DIR activity from real rows. Windowed values
// are computed over the requested interval; all-time values are labelled as
// such, and no value is ever synthesised when there is no data.
type IntelligenceMetrics struct {
	Window              string          `json:"window"`
	WindowStart         time.Time       `json:"window_start"`
	Deployments         int64           `json:"deployments"`
	Finished            int64           `json:"finished"`
	Succeeded           int64           `json:"succeeded"`
	Failed              int64           `json:"failed"`
	SuccessRate         float64         `json:"success_rate"`
	AvgBuildMS          float64         `json:"avg_build_ms"`
	AvgRecoveryMS       float64         `json:"avg_recovery_ms"`
	RecoveredCount      int64           `json:"recovered_deployments"`
	RemediationAttempts int64           `json:"remediation_attempts"`
	RemediationVerified int64           `json:"remediation_verified"`
	RemediationFailed   int64           `json:"remediation_failed"`
	RemediationSuccess  float64         `json:"remediation_success_rate"`
	RemediationRules    []RuleCount     `json:"remediation_rules"`
	PendingApproval     int64           `json:"pending_approval"`
	Rollbacks           int64           `json:"rollbacks"`
	WorkerRecoveries    int64           `json:"worker_recoveries"`
	ContainerRestarts   int64           `json:"container_restarts_total"`
	Categories          []CategoryCount `json:"failure_categories"`
	Codes               []CodeCount     `json:"failure_codes"`
	Provenance          string          `json:"provenance"`
}

// IntelligenceMetricsForOrg aggregates per workspace. since is the start of the
// rolling window; pass a zero time for all recorded history.
func (s *Store) IntelligenceMetricsForOrg(ctx context.Context, orgID string, since time.Time) (IntelligenceMetrics, error) {
	m := IntelligenceMetrics{
		Codes: []CodeCount{}, Categories: []CategoryCount{}, RemediationRules: []RuleCount{},
		Provenance: "postgres: deployments, deployment_diagnoses, remediations, containers",
		Window:     "all",
	}
	args := []any{orgID}
	window := ""
	if !since.IsZero() {
		window = " AND d.created_at >= $2"
		args = append(args, since)
		m.Window = "rolling"
		m.WindowStart = since
	}
	q := func(sql string, dest *int64) error {
		return s.pool.QueryRow(ctx, sql, args...).Scan(dest)
	}
	base := ` FROM deployments d JOIN projects p ON p.id=d.project_id WHERE p.org_id=$1::uuid`
	if err := q(`SELECT count(*)`+base+window, &m.Deployments); err != nil {
		return m, err
	}
	if err := q(`SELECT count(*)`+base+window+` AND d.state IN ('RUNNING','SUPERSEDED','STOPPED')`, &m.Succeeded); err != nil {
		return m, err
	}
	if err := q(`SELECT count(*)`+base+window+` AND d.state='FAILED'`, &m.Failed); err != nil {
		return m, err
	}
	m.Finished = m.Succeeded + m.Failed
	if m.Finished > 0 {
		m.SuccessRate = float64(m.Succeeded) / float64(m.Finished)
	}
	var avg *float64
	if err := s.pool.QueryRow(ctx, `SELECT avg(EXTRACT(EPOCH FROM (d.build_finished_at - d.build_started_at))*1000)`+
		base+window+` AND d.build_finished_at IS NOT NULL AND d.build_started_at IS NOT NULL`, args...).Scan(&avg); err != nil {
		return m, err
	}
	if avg != nil {
		m.AvgBuildMS = *avg
	}
	if err := q(`SELECT count(*)`+base+window+` AND d.trigger='rollback'`, &m.Rollbacks); err != nil {
		return m, err
	}
	// Deployments that failed at least once and are now serving: progress made
	// by the pipeline rather than a fresh success.
	if err := q(`SELECT count(DISTINCT d.id)`+base+window+
		` AND d.state IN ('RUNNING','SUPERSEDED') AND EXISTS (SELECT 1 FROM deployment_diagnoses g WHERE g.deployment_id=d.id)`, &m.RecoveredCount); err != nil {
		return m, err
	}

	remediationWhere := ` FROM remediations r JOIN deployments d ON d.id=r.deployment_id
		JOIN projects p ON p.id=d.project_id WHERE p.org_id=$1::uuid`
	rargs := []any{orgID}
	rwindow := ""
	if !since.IsZero() {
		rwindow = " AND r.created_at >= $2"
		rargs = append(rargs, since)
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*)`+remediationWhere+rwindow, rargs...).Scan(&m.RemediationAttempts); err != nil {
		return m, err
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*)`+remediationWhere+rwindow+` AND r.status='verified'`, rargs...).Scan(&m.RemediationVerified); err != nil {
		return m, err
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*)`+remediationWhere+rwindow+` AND r.status IN ('failed','rejected','expired')`, rargs...).Scan(&m.RemediationFailed); err != nil {
		return m, err
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*)`+remediationWhere+rwindow+` AND r.status='proposed'`, rargs...).Scan(&m.PendingApproval); err != nil {
		return m, err
	}
	tried := m.RemediationVerified + m.RemediationFailed
	if tried > 0 {
		m.RemediationSuccess = float64(m.RemediationVerified) / float64(tried)
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*)`+remediationWhere+rwindow+
		` AND r.rule='worker_lease_recovery'`, rargs...).Scan(&m.WorkerRecoveries); err != nil {
		return m, err
	}
	var avgRecovery *float64
	if err := s.pool.QueryRow(ctx, `SELECT avg(EXTRACT(EPOCH FROM (r.verified_at - r.created_at))*1000)`+
		remediationWhere+rwindow+` AND r.status='verified' AND r.verified_at IS NOT NULL`, rargs...).Scan(&avgRecovery); err != nil {
		return m, err
	}
	if avgRecovery != nil {
		m.AvgRecoveryMS = *avgRecovery
	}

	ruleRows, err := s.pool.Query(ctx, `
		SELECT r.rule, count(*),
		       count(*) FILTER (WHERE r.status='verified'),
		       count(*) FILTER (WHERE r.status IN ('failed','rejected','expired'))`+
		remediationWhere+rwindow+` GROUP BY r.rule ORDER BY count(*) DESC`, rargs...)
	if err != nil {
		return m, err
	}
	for ruleRows.Next() {
		var rc RuleCount
		if err := ruleRows.Scan(&rc.Rule, &rc.Total, &rc.Verified, &rc.Failed); err != nil {
			ruleRows.Close()
			return m, err
		}
		m.RemediationRules = append(m.RemediationRules, rc)
	}
	ruleRows.Close()

	catRows, err := s.pool.Query(ctx, `
		SELECT g.category, count(*) FROM deployment_diagnoses g
		JOIN deployments d ON d.id=g.deployment_id JOIN projects p ON p.id=d.project_id
		WHERE p.org_id=$1::uuid`+windowFor(window, "g.created_at")+`
		GROUP BY g.category ORDER BY count(*) DESC`, argsFor(window, args)...)
	if err != nil {
		return m, err
	}
	for catRows.Next() {
		var cc CategoryCount
		if err := catRows.Scan(&cc.Category, &cc.Count); err != nil {
			catRows.Close()
			return m, err
		}
		m.Categories = append(m.Categories, cc)
	}
	catRows.Close()

	codeRows, err := s.pool.Query(ctx, `
		SELECT g.code, count(*) FROM deployment_diagnoses g
		JOIN deployments d ON d.id=g.deployment_id JOIN projects p ON p.id=d.project_id
		WHERE p.org_id=$1::uuid`+windowFor(window, "g.created_at")+`
		GROUP BY g.code ORDER BY count(*) DESC LIMIT 20`, argsFor(window, args)...)
	if err != nil {
		return m, err
	}
	for codeRows.Next() {
		var cc CodeCount
		if err := codeRows.Scan(&cc.Code, &cc.Count); err != nil {
			codeRows.Close()
			return m, err
		}
		m.Codes = append(m.Codes, cc)
	}
	codeRows.Close()

	if err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(c.restart_count),0) FROM containers c
		JOIN deployments d ON d.id=c.deployment_id JOIN projects p ON p.id=d.project_id
		WHERE p.org_id=$1::uuid`, orgID).Scan(&m.ContainerRestarts); err != nil {
		return m, err
	}
	return m, nil
}

// windowFor re-uses the deployment window argument against another column.
func windowFor(window, column string) string {
	if window == "" {
		return ""
	}
	return " AND " + column + " >= $2"
}

func argsFor(window string, args []any) []any {
	if window == "" {
		return args[:1]
	}
	return args[:2]
}

var _ = fmt.Sprintf
