package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
)

// AppServiceSpec is everything the worker needs to run one service of an
// application deployment: the definition (dependencies, command, limits) joined
// with this deployment's immutable image.
type AppServiceSpec struct {
	Name         string      `json:"name"`
	Type         string      `json:"type"`
	ServiceID    string      `json:"service_id,omitempty"`
	ImageTag     string      `json:"image_tag"`
	ImageDigest  string      `json:"image_digest"`
	InternalPort int         `json:"internal_port"`
	HealthPath   string      `json:"health_path"`
	Public       bool        `json:"public"`
	DependsOn    []string    `json:"depends_on"`
	Command      string      `json:"command"`
	BuildConfig  BuildConfig `json:"build_config"`
	State        string      `json:"state"`
	Error        string      `json:"error"`
}

// ApplicationPlan loads the service list of an application deployment. It is a
// join, not a recomputation: the images are the ones recorded for this
// deployment, so a rollback cannot silently pick up a newer image.
func (s *Store) ApplicationPlan(ctx context.Context, deploymentID string) ([]AppServiceSpec, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT sd.service_name, COALESCE(sd.service_type,'container'), COALESCE(sd.service_id::text,''),
		       sd.image_tag, sd.image_digest, sd.internal_port, sd.health_path, sd.is_public,
		       COALESCE(s.depends_on,'{}'), COALESCE(s.command,''), COALESCE(s.build_config,'{}'::jsonb),
		       sd.state, sd.error
		FROM service_deployments sd
		LEFT JOIN services s ON s.id = sd.service_id
		WHERE sd.deployment_id=$1::uuid
		ORDER BY sd.service_name`, deploymentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AppServiceSpec{}
	for rows.Next() {
		var spec AppServiceSpec
		var raw []byte
		if err := rows.Scan(&spec.Name, &spec.Type, &spec.ServiceID, &spec.ImageTag, &spec.ImageDigest,
			&spec.InternalPort, &spec.HealthPath, &spec.Public, &spec.DependsOn, &spec.Command,
			&raw, &spec.State, &spec.Error); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(raw, &spec.BuildConfig)
		if spec.DependsOn == nil {
			spec.DependsOn = []string{}
		}
		out = append(out, spec)
	}
	return out, rows.Err()
}

// PublicService returns the service that owns the project's hostname.
func (s *Store) PublicService(ctx context.Context, deploymentID string) (AppServiceSpec, error) {
	specs, err := s.ApplicationPlan(ctx, deploymentID)
	if err != nil {
		return AppServiceSpec{}, err
	}
	for _, spec := range specs {
		if spec.Public {
			return spec, nil
		}
	}
	return AppServiceSpec{}, ErrNotFound
}

// SetDeploymentKindNetwork records how a deployment is executed. It is written
// once, before the build, and is part of the deployment record from then on.
func (s *Store) SetDeploymentKindNetwork(ctx context.Context, deploymentID, kind, network string) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE deployments SET kind=$2, network_name=$3, updated_at=now() WHERE id=$1::uuid`,
		deploymentID, kind, network)
	return err
}

// DeploymentServiceStates returns the per-service state of a deployment for the
// API and the application timeline.
func (s *Store) DeploymentServiceStates(ctx context.Context, deploymentID string) ([]ServiceDeployment, error) {
	return s.ListServiceDeployments(ctx, deploymentID)
}

// RemediationByID loads a repair without knowing its deployment yet; the caller
// then verifies that the deployment belongs to the project it acts on.
func (s *Store) RemediationByID(ctx context.Context, id int64) (RemediationRow, error) {
	var row RemediationRow
	var evidence, changes, applied []byte
	err := s.pool.QueryRow(ctx, `
		SELECT id, deployment_id::text, rule, issue_id, status, automated, requires_approval, reason,
		       evidence, changes, verification, generated_config, attempt, error, applied_config,
		       created_at, applied_at, verified_at, decided_by::text
		FROM remediations WHERE id=$1`, id).
		Scan(&row.ID, &row.DeploymentID, &row.Rule, &row.IssueID, &row.Status, &row.Automated,
			&row.RequiresApproval, &row.Reason, &evidence, &changes, &row.Verification,
			&row.GeneratedConfig, &row.Attempt, &row.Error, &applied, &row.CreatedAt,
			&row.AppliedAt, &row.VerifiedAt, &row.DecidedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, ErrNotFound
	}
	row.Evidence, row.Changes, row.AppliedConfig = evidence, changes, applied
	return row, err
}

// ServicesOfKind counts services by type, used to decide whether a project is a
// multi-service application.
func (s *Store) ServicesOfKind(ctx context.Context, projectID, kind string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM services WHERE project_id=$1::uuid AND ($2='' OR type=$2)`, projectID, kind).Scan(&n)
	return n, err
}

// PreviousApplication finds the newest deployment of a project that is not the
// given one and has service images recorded. It is the rollback target for an
// application that fails after promotion.
func (s *Store) PreviousApplication(ctx context.Context, projectID, excludeID string) (Deployment, error) {
	d, err := scanDeployment(s.pool.QueryRow(ctx, `SELECT `+deploymentColumns+`
		FROM deployments d LEFT JOIN projects p ON p.id=d.project_id
		WHERE d.project_id=$1::uuid AND d.id<>$2::uuid AND d.kind='application'
		  AND d.state IN ('RUNNING','SUPERSEDED')
		  AND EXISTS (SELECT 1 FROM service_deployments sd WHERE sd.deployment_id=d.id AND sd.image_digest<>'')
		ORDER BY d.number DESC LIMIT 1`, projectID, excludeID))
	if errors.Is(err, pgx.ErrNoRows) {
		return d, ErrNotFound
	}
	return d, err
}
