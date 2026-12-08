package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Service is one independently built and run part of an application.
//
// The durable configuration lives here; what is currently running lives in a
// service_deployments row plus its container. A project with one implicit
// service (the legacy single-container case) needs no rows at all, which is what
// keeps existing projects working untouched.
type Service struct {
	ID            string      `json:"id"`
	ProjectID     string      `json:"project_id"`
	Name          string      `json:"name"`
	Type          string      `json:"type"`
	Source        string      `json:"source"`
	Image         string      `json:"image,omitempty"`
	BuildRoot     string      `json:"build_root"`
	Dockerfile    string      `json:"dockerfile"`
	BuildConfig   BuildConfig `json:"build_config"`
	InternalPort  int         `json:"internal_port"`
	HealthPath    string      `json:"health_path"`
	Command       string      `json:"command"`
	DependsOn     []string    `json:"depends_on"`
	Public        bool        `json:"public"`
	DesiredState  string      `json:"desired_state"`
	ConfigVersion int         `json:"config_version"`
	CreatedAt     time.Time   `json:"created_at"`
	UpdatedAt     time.Time   `json:"updated_at"`
}

// Address is the internal address other services use to reach this one.
func (s Service) Address() string {
	if s.InternalPort <= 0 {
		return ""
	}
	return fmt.Sprintf("http://%s:%d", s.Name, s.InternalPort)
}

// ServiceState is a service definition plus what is actually running for it in
// the application's live deployment. Every observed field is read from the
// database or from the container record; nothing is synthesised.
type ServiceState struct {
	Service
	DeploymentNumber int    `json:"deployment_number,omitempty"`
	State            string `json:"state"`
	ImageDigest      string `json:"image_digest"`
	ContainerName    string `json:"container_name"`
	ContainerID      string `json:"container_id"`
	HostPort         int    `json:"host_port"`
	ContainerState   string `json:"container_state"`
	Health           string `json:"health"`
	RestartCount     int    `json:"restart_count"`
}

// ServiceDeployment is one service's participation in one application
// deployment: its image, its state and the ports it was given.
type ServiceDeployment struct {
	ID              string      `json:"id"`
	DeploymentID    string      `json:"deployment_id"`
	ServiceID       string      `json:"service_id"`
	ServiceName     string      `json:"service_name"`
	ServiceType     string      `json:"service_type"`
	ImageTag        string      `json:"image_tag"`
	ImageDigest     string      `json:"image_digest"`
	ImageSizeBytes  int64       `json:"image_size_bytes"`
	State           string      `json:"state"`
	InternalPort    int         `json:"internal_port"`
	HostPort        int         `json:"host_port"`
	HealthPath      string      `json:"health_path"`
	IsPublic        bool        `json:"is_public"`
	BuildConfig     BuildConfig `json:"build_config"`
	Error           string      `json:"error"`
	BuildStartedAt  *time.Time  `json:"build_started_at,omitempty"`
	BuildFinishedAt *time.Time  `json:"build_finished_at,omitempty"`
	StartedAt       *time.Time  `json:"started_at,omitempty"`
	ReadyAt         *time.Time  `json:"ready_at,omitempty"`
	CreatedAt       time.Time   `json:"created_at"`
	UpdatedAt       time.Time   `json:"updated_at"`
	// DeploymentNumber and DeploymentCreatedAt are filled by history queries so a
	// service timeline can show which application version each row belongs to.
	DeploymentNumber    int       `json:"deployment_number,omitempty"`
	DeploymentCreatedAt time.Time `json:"deployment_created_at,omitempty"`
}

const serviceColumns = `
	s.id::text, s.project_id::text, s.name, s.type, s.source, s.image, s.build_root,
	s.dockerfile, s.build_config, s.internal_port, s.health_path, s.command,
	s.depends_on, s.public, s.desired_state, s.config_version, s.created_at, s.updated_at`

func scanService(row pgx.Row) (Service, error) {
	var s Service
	var raw []byte
	err := row.Scan(&s.ID, &s.ProjectID, &s.Name, &s.Type, &s.Source, &s.Image, &s.BuildRoot,
		&s.Dockerfile, &raw, &s.InternalPort, &s.HealthPath, &s.Command,
		&s.DependsOn, &s.Public, &s.DesiredState, &s.ConfigVersion, &s.CreatedAt, &s.UpdatedAt)
	if err != nil {
		return s, err
	}
	_ = json.Unmarshal(raw, &s.BuildConfig)
	if s.DependsOn == nil {
		s.DependsOn = []string{}
	}
	return s, nil
}

func (s *Store) ListServices(ctx context.Context, projectID string) ([]Service, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+serviceColumns+` FROM services s
		WHERE s.project_id=$1::uuid ORDER BY s.name`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Service{}
	for rows.Next() {
		svc, err := scanService(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, svc)
	}
	return out, rows.Err()
}

// ServiceStates returns the definitions together with the observed state from
// the project's live deployment (the highest-numbered RUNNING/DEPLOYING one).
func (s *Store) ServiceStates(ctx context.Context, projectID string) ([]ServiceState, error) {
	rows, err := s.pool.Query(ctx, `
		WITH live AS (
			SELECT id, number FROM deployments
			WHERE project_id=$1::uuid AND state IN ('RUNNING','DEPLOYING')
			ORDER BY number DESC LIMIT 1
		)
		SELECT `+serviceColumns+`,
			COALESCE(d.number,0), COALESCE(sd.state,''), COALESCE(sd.image_digest,''),
			COALESCE(c.name,''), COALESCE(c.docker_id,''), COALESCE(sd.host_port,0),
			COALESCE(c.state,''), COALESCE(c.health,''), COALESCE(c.restart_count,0)
		FROM services s
		LEFT JOIN live l ON true
		LEFT JOIN deployments d ON d.id=l.id
		LEFT JOIN service_deployments sd ON sd.deployment_id=l.id AND lower(sd.service_name)=lower(s.name)
		LEFT JOIN containers c ON c.deployment_id=l.id AND lower(c.service_name)=lower(s.name) AND c.removed_at IS NULL
		WHERE s.project_id=$1::uuid
		ORDER BY s.name`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ServiceState{}
	for rows.Next() {
		var v ServiceState
		var raw []byte
		if err := rows.Scan(&v.ID, &v.ProjectID, &v.Name, &v.Type, &v.Source, &v.Image, &v.BuildRoot,
			&v.Dockerfile, &raw, &v.InternalPort, &v.HealthPath, &v.Command,
			&v.DependsOn, &v.Public, &v.DesiredState, &v.ConfigVersion, &v.CreatedAt, &v.UpdatedAt,
			&v.DeploymentNumber, &v.State, &v.ImageDigest, &v.ContainerName, &v.ContainerID,
			&v.HostPort, &v.ContainerState, &v.Health, &v.RestartCount); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(raw, &v.BuildConfig)
		if v.DependsOn == nil {
			v.DependsOn = []string{}
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) ServiceByID(ctx context.Context, orgID, id string) (Service, error) {
	svc, err := scanService(s.pool.QueryRow(ctx, `SELECT `+serviceColumns+`
		FROM services s JOIN projects p ON p.id=s.project_id
		WHERE s.id=$1::uuid AND p.org_id=$2::uuid AND p.deleted_at IS NULL`, id, orgID))
	if errors.Is(err, pgx.ErrNoRows) {
		return svc, ErrNotFound
	}
	return svc, err
}

func (s *Store) ServiceByName(ctx context.Context, projectID, name string) (Service, error) {
	svc, err := scanService(s.pool.QueryRow(ctx, `SELECT `+serviceColumns+`
		FROM services s WHERE s.project_id=$1::uuid AND lower(s.name)=lower($2)`, projectID, name))
	if errors.Is(err, pgx.ErrNoRows) {
		return svc, ErrNotFound
	}
	return svc, err
}

// CreateService inserts a service definition. The name is unique per project and
// a definition is never silently replaced: a conflicting create is a conflict.
func (s *Store) CreateService(ctx context.Context, in Service) (Service, error) {
	bc, _ := json.Marshal(in.BuildConfig)
	deps := in.DependsOn
	if deps == nil {
		deps = []string{}
	}
	var id string
	err := s.pool.QueryRow(ctx, `
		INSERT INTO services (project_id, name, type, source, image, build_root, dockerfile,
			build_config, internal_port, health_path, command, depends_on, public, desired_state)
		VALUES ($1::uuid,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
		RETURNING id::text`,
		in.ProjectID, in.Name, in.Type, defaultStr(in.Source, "configured"), in.Image, in.BuildRoot,
		in.Dockerfile, bc, in.InternalPort, in.HealthPath, in.Command, deps, in.Public,
		defaultStr(in.DesiredState, "running")).Scan(&id)
	if err != nil {
		if isUniqueViolation(err) {
			return Service{}, fmt.Errorf("%w: a service named %q already exists", ErrConflict, in.Name)
		}
		return Service{}, err
	}
	return s.ServiceByIDAny(ctx, id)
}

// ServiceByIDAny loads a service without an organization check. Only used after
// an ownership check has already happened.
func (s *Store) ServiceByIDAny(ctx context.Context, id string) (Service, error) {
	svc, err := scanService(s.pool.QueryRow(ctx, `SELECT `+serviceColumns+` FROM services s WHERE s.id=$1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return svc, ErrNotFound
	}
	return svc, err
}

// ServicePatch is a partial update of a service definition.
type ServicePatch struct {
	Name         *string
	Type         *string
	Image        *string
	BuildRoot    *string
	Dockerfile   *string
	BuildConfig  *BuildConfig
	InternalPort *int
	HealthPath   *string
	Command      *string
	DependsOn    *[]string
	Public       *bool
	DesiredState *string
}

func (s *Store) UpdateService(ctx context.Context, orgID, id string, p ServicePatch) (Service, error) {
	cur, err := s.ServiceByID(ctx, orgID, id)
	if err != nil {
		return Service{}, err
	}
	if p.Name != nil {
		cur.Name = *p.Name
	}
	if p.Type != nil {
		cur.Type = *p.Type
	}
	if p.Image != nil {
		cur.Image = *p.Image
	}
	if p.BuildRoot != nil {
		cur.BuildRoot = *p.BuildRoot
	}
	if p.Dockerfile != nil {
		cur.Dockerfile = *p.Dockerfile
	}
	if p.BuildConfig != nil {
		cur.BuildConfig = *p.BuildConfig
	}
	if p.InternalPort != nil {
		cur.InternalPort = *p.InternalPort
	}
	if p.HealthPath != nil {
		cur.HealthPath = *p.HealthPath
	}
	if p.Command != nil {
		cur.Command = *p.Command
	}
	if p.DependsOn != nil {
		cur.DependsOn = *p.DependsOn
	}
	if p.Public != nil {
		cur.Public = *p.Public
	}
	if p.DesiredState != nil {
		cur.DesiredState = *p.DesiredState
	}
	bc, _ := json.Marshal(cur.BuildConfig)
	deps := cur.DependsOn
	if deps == nil {
		deps = []string{}
	}
	// Editing a service definition is a configuration change: it bumps the
	// service's version and records a configuration version row in the same
	// transaction, so history can never disagree with the definition.
	err = s.withTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE services SET name=$2, type=$3, image=$4, build_root=$5, dockerfile=$6,
				build_config=$7, internal_port=$8, health_path=$9, command=$10, depends_on=$11,
				public=$12, desired_state=$13, config_version=config_version+1, updated_at=now()
			WHERE id=$1::uuid AND project_id=(SELECT id FROM projects WHERE id=$14::uuid AND org_id=$15::uuid)`,
			id, cur.Name, cur.Type, cur.Image, cur.BuildRoot, cur.Dockerfile, bc, cur.InternalPort,
			cur.HealthPath, cur.Command, deps, cur.Public, cur.DesiredState, cur.ProjectID, orgID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return insertConfigVersionTx(ctx, tx, ConfigVersionInput{
			ProjectID: cur.ProjectID, ServiceID: id, Scope: "service", Config: cur.BuildConfig,
			Source: "manual", Note: "service definition updated",
		})
	})
	if err != nil {
		if isUniqueViolation(err) {
			return Service{}, fmt.Errorf("%w: a service named %q already exists", ErrConflict, cur.Name)
		}
		return Service{}, err
	}
	return s.ServiceByID(ctx, orgID, id)
}

func (s *Store) DeleteService(ctx context.Context, orgID, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM services s USING projects p
		WHERE s.id=$1::uuid AND p.id=s.project_id AND p.org_id=$2::uuid`, id, orgID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SyncDetectedServices records what repository inspection found. Detected rows
// are refreshed; a service the user configured is never overwritten, and a
// detected service that disappeared is only removed when nothing is running for
// it.
func (s *Store) SyncDetectedServices(ctx context.Context, projectID string, detected []Service) (int, error) {
	changed := 0
	err := s.withTx(ctx, func(tx pgx.Tx) error {
		existing := map[string]Service{}
		rows, err := tx.Query(ctx, `SELECT `+serviceColumns+` FROM services s WHERE s.project_id=$1::uuid`, projectID)
		if err != nil {
			return err
		}
		for rows.Next() {
			svc, err := scanService(rows)
			if err != nil {
				rows.Close()
				return err
			}
			existing[svc.Name] = svc
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, d := range detected {
			seen[d.Name] = true
			cur, ok := existing[d.Name]
			if ok && cur.Source != "detected" {
				continue // user-owned definition wins
			}
			bc, _ := json.Marshal(d.BuildConfig)
			deps := d.DependsOn
			if deps == nil {
				deps = []string{}
			}
			if ok {
				if _, err := tx.Exec(ctx, `
					UPDATE services SET type=$2, image=$3, build_root=$4, dockerfile=$5, build_config=$6,
						internal_port=$7, health_path=$8, command=$9, depends_on=$10, public=$11, updated_at=now()
					WHERE id=$1::uuid`, cur.ID, d.Type, d.Image, d.BuildRoot, d.Dockerfile, bc,
					d.InternalPort, d.HealthPath, d.Command, deps, d.Public); err != nil {
					return err
				}
				changed++
				continue
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO services (project_id, name, type, source, image, build_root, dockerfile,
					build_config, internal_port, health_path, command, depends_on, public)
				VALUES ($1::uuid,$2,$3,'detected',$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
				projectID, d.Name, d.Type, d.Image, d.BuildRoot, d.Dockerfile, bc,
				d.InternalPort, d.HealthPath, d.Command, deps, d.Public); err != nil {
				return err
			}
			changed++
		}
		for name, cur := range existing {
			if cur.Source != "detected" || seen[name] {
				continue
			}
			var live int
			if err := tx.QueryRow(ctx, `
				SELECT count(*) FROM containers c
				JOIN deployments d ON d.id=c.deployment_id
				WHERE d.project_id=$1::uuid AND lower(c.service_name)=lower($2) AND c.removed_at IS NULL`,
				projectID, name).Scan(&live); err != nil {
				return err
			}
			if live > 0 {
				continue // still running; the operator decides
			}
			if _, err := tx.Exec(ctx, `DELETE FROM services WHERE id=$1::uuid`, cur.ID); err != nil {
				return err
			}
			changed++
		}
		return nil
	})
	return changed, err
}

// ---- service deployments ----

const serviceDeploymentColumns = `
	id::text, deployment_id::text, COALESCE(service_id::text,''), service_name, service_type,
	image_tag, image_digest, image_size_bytes, state, internal_port, host_port, health_path,
	is_public, build_config, error, build_started_at, build_finished_at, started_at, ready_at, created_at`

func scanServiceDeployment(row pgx.Row) (ServiceDeployment, error) {
	var sd ServiceDeployment
	var raw []byte
	err := row.Scan(&sd.ID, &sd.DeploymentID, &sd.ServiceID, &sd.ServiceName, &sd.ServiceType,
		&sd.ImageTag, &sd.ImageDigest, &sd.ImageSizeBytes, &sd.State, &sd.InternalPort,
		&sd.HostPort, &sd.HealthPath, &sd.IsPublic, &raw, &sd.Error,
		&sd.BuildStartedAt, &sd.BuildFinishedAt, &sd.StartedAt, &sd.ReadyAt, &sd.CreatedAt)
	if err != nil {
		return sd, err
	}
	_ = json.Unmarshal(raw, &sd.BuildConfig)
	return sd, nil
}

// InsertServiceDeployment creates or refreshes a service's row for a deployment.
func (s *Store) InsertServiceDeployment(ctx context.Context, in ServiceDeployment) (ServiceDeployment, error) {
	bc, _ := json.Marshal(in.BuildConfig)
	sd, err := scanServiceDeployment(s.pool.QueryRow(ctx, `
		INSERT INTO service_deployments (deployment_id, service_id, service_name, service_type,
			image_tag, image_digest, image_size_bytes, state, internal_port, health_path,
			is_public, build_config)
		VALUES ($1::uuid, NULLIF($2,'')::uuid, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		ON CONFLICT (deployment_id, service_name) DO UPDATE SET
			service_id=EXCLUDED.service_id, service_type=EXCLUDED.service_type,
			image_tag=EXCLUDED.image_tag, image_digest=EXCLUDED.image_digest,
			image_size_bytes=EXCLUDED.image_size_bytes, state=EXCLUDED.state,
			internal_port=EXCLUDED.internal_port, health_path=EXCLUDED.health_path,
			is_public=EXCLUDED.is_public, build_config=EXCLUDED.build_config, updated_at=now()
		RETURNING `+serviceDeploymentColumns,
		in.DeploymentID, in.ServiceID, in.ServiceName, in.ServiceType, in.ImageTag, in.ImageDigest,
		in.ImageSizeBytes, defaultStr(in.State, "pending"), in.InternalPort, in.HealthPath,
		in.IsPublic, bc))
	if errors.Is(err, pgx.ErrNoRows) {
		return sd, ErrNotFound
	}
	return sd, err
}

// ServiceDeploymentUpdate is a partial update of a service's deployment row.
type ServiceDeploymentUpdate struct {
	State           string
	ImageTag        string
	ImageDigest     string
	ImageSize       int64
	HostPort        int
	InternalPort    int
	Error           string
	MarkBuildStart  bool
	MarkBuildFinish bool
	MarkStarted     bool
	MarkReady       bool
}

func (s *Store) UpdateServiceDeployment(ctx context.Context, deploymentID, serviceName string, u ServiceDeploymentUpdate) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE service_deployments SET
			state=COALESCE(NULLIF($3,''), state),
			image_tag=COALESCE(NULLIF($4,''), image_tag),
			image_digest=COALESCE(NULLIF($5,''), image_digest),
			image_size_bytes=CASE WHEN $6 > 0 THEN $6 ELSE image_size_bytes END,
			host_port=CASE WHEN $7 > 0 THEN $7 ELSE host_port END,
			internal_port=CASE WHEN $13 > 0 THEN $13 ELSE internal_port END,
			error=$8,
			build_started_at=CASE WHEN $9 THEN now() ELSE build_started_at END,
			build_finished_at=CASE WHEN $10 THEN now() ELSE build_finished_at END,
			started_at=CASE WHEN $11 THEN now() ELSE started_at END,
			ready_at=CASE WHEN $12 THEN now() ELSE ready_at END,
			updated_at=now()
		WHERE deployment_id=$1::uuid AND lower(service_name)=lower($2)`,
		deploymentID, serviceName, u.State, u.ImageTag, u.ImageDigest, u.ImageSize, u.HostPort,
		truncate(u.Error, 1000), u.MarkBuildStart, u.MarkBuildFinish, u.MarkStarted, u.MarkReady,
		u.InternalPort)
	return err
}

func (s *Store) ListServiceDeployments(ctx context.Context, deploymentID string) ([]ServiceDeployment, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+serviceDeploymentColumns+`
		FROM service_deployments WHERE deployment_id=$1::uuid ORDER BY service_name`, deploymentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ServiceDeployment{}
	for rows.Next() {
		sd, err := scanServiceDeployment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sd)
	}
	return out, rows.Err()
}

// MarkServiceDeploymentsState bulk-updates every service of a deployment. Used
// when an application fails or is superseded.
func (s *Store) MarkServiceDeploymentsState(ctx context.Context, deploymentID, states, target string, errText string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE service_deployments SET state=$3, error=$4, updated_at=now()
		WHERE deployment_id=$1::uuid AND state = ANY($2)`,
		deploymentID, states, target, truncate(errText, 1000))
	return err
}

// ---- configuration versions ----

type ConfigVersion struct {
	ID            string          `json:"id"`
	ProjectID     string          `json:"project_id"`
	ServiceID     string          `json:"service_id,omitempty"`
	Version       int             `json:"version"`
	Scope         string          `json:"scope"`
	Config        BuildConfig     `json:"config"`
	Services      json.RawMessage `json:"services"`
	Source        string          `json:"source"`
	Rule          string          `json:"rule"`
	Evidence      json.RawMessage `json:"evidence"`
	RemediationID *int64          `json:"remediation_id,omitempty"`
	DeploymentID  string          `json:"deployment_id,omitempty"`
	Note          string          `json:"note"`
	CreatedBy     string          `json:"created_by,omitempty"`
	CreatedAt     time.Time       `json:"created_at"`
}

type ConfigVersionInput struct {
	ProjectID     string
	ServiceID     string
	Scope         string
	Config        BuildConfig
	Services      any
	Source        string
	Rule          string
	Evidence      any
	RemediationID int64
	DeploymentID  string
	Note          string
	CreatedBy     string
}

// insertConfigVersionTx allocates the next version for its scope and stores it.
// The caller must already hold a transaction; the advisory lock makes concurrent
// promotions serialize instead of colliding on the unique index.
func insertConfigVersionTx(ctx context.Context, tx pgx.Tx, in ConfigVersionInput) error {
	if in.Scope == "" {
		in.Scope = "project"
	}
	services := in.Services
	if services == nil {
		services = []any{}
	}
	evidence := in.Evidence
	if evidence == nil {
		evidence = []any{}
	}
	sb, _ := json.Marshal(services)
	eb, _ := json.Marshal(evidence)
	cb, _ := json.Marshal(in.Config)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, in.ProjectID+":"+in.Scope); err != nil {
		return err
	}
	var next int
	if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(version),0)+1 FROM configuration_versions
		WHERE project_id=$1::uuid AND scope=$2 AND COALESCE(service_id,'00000000-0000-0000-0000-000000000000'::uuid)=COALESCE(NULLIF($3,'')::uuid,'00000000-0000-0000-0000-000000000000'::uuid)`,
		in.ProjectID, in.Scope, in.ServiceID).Scan(&next); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO configuration_versions (project_id, service_id, version, scope, config, services,
			source, rule, evidence, remediation_id, deployment_id, note, created_by)
		VALUES ($1::uuid, NULLIF($2,'')::uuid, $3, $4, $5, $6, $7, $8, $9, NULLIF($10,0), NULLIF($11,'')::uuid, $12, NULLIF($13,'')::uuid)`,
		in.ProjectID, in.ServiceID, next, in.Scope, cb, sb, defaultStr(in.Source, "manual"),
		in.Rule, eb, in.RemediationID, in.DeploymentID, truncate(in.Note, 500), in.CreatedBy)
	return err
}

// RecordConfigVersion stores a configuration version outside a transaction.
func (s *Store) RecordConfigVersion(ctx context.Context, in ConfigVersionInput) error {
	return s.withTx(ctx, func(tx pgx.Tx) error { return insertConfigVersionTx(ctx, tx, in) })
}

func (s *Store) ListConfigVersions(ctx context.Context, projectID string, limit int) ([]ConfigVersion, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id::text, project_id::text, COALESCE(service_id::text,''), version, scope, config,
			services, source, rule, evidence, remediation_id, COALESCE(deployment_id::text,''),
			note, COALESCE(created_by::text,''), created_at
		FROM configuration_versions WHERE project_id=$1::uuid
		ORDER BY created_at DESC, version DESC LIMIT $2`, projectID, clamp(limit, 1, 200))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ConfigVersion{}
	for rows.Next() {
		var v ConfigVersion
		var cfg, services, evidence []byte
		if err := rows.Scan(&v.ID, &v.ProjectID, &v.ServiceID, &v.Version, &v.Scope, &cfg,
			&services, &v.Source, &v.Rule, &evidence, &v.RemediationID, &v.DeploymentID,
			&v.Note, &v.CreatedBy, &v.CreatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(cfg, &v.Config)
		v.Services, v.Evidence = services, evidence
		out = append(out, v)
	}
	return out, rows.Err()
}

// ServiceSnapshot renders the services of a project for storage in a
// configuration version. It is configuration only: no observed state.
func (s *Store) ServiceSnapshot(ctx context.Context, projectID string) ([]Service, error) {
	return s.ListServices(ctx, projectID)
}

// ApplicationServiceContainers lists the live containers of one deployment,
// keyed by service name, for routing and readiness checks.
func (s *Store) ApplicationServiceContainers(ctx context.Context, deploymentID string) ([]ContainerRecord, error) {
	return s.ContainersForDeployment(ctx, deploymentID)
}

func defaultStr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
