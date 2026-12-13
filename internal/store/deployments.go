package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dockyard/dockyard/internal/state"
)

// ---- deployments ----

type CreateDeploymentInput struct {
	Project          Project
	Trigger          string
	Ref              string
	TriggeredBy      string
	IdempotencyKey   string
	RollbackOf       string
	ReuseImageTag    string
	ReuseImageDigest string
	BuildConfig      BuildConfig
	// Kind selects the application lifecycle. Empty keeps the classic
	// single-container behaviour.
	Kind string
	// NetworkName is the isolated Docker network of an application deployment.
	NetworkName string
	// Services pins the services of an application deployment. A rollback uses
	// it to reuse the immutable image digests of the version being restored
	// instead of rebuilding anything.
	Services []ServiceDeployment
}

// CreateDeployment allocates the next deployment number and its build job in a
// single serialized transaction. A per-project advisory lock makes the number
// allocation correct even with concurrent requests, and the idempotency key is
// checked inside the same lock so retries return the original deployment.
func (s *Store) CreateDeployment(ctx context.Context, in CreateDeploymentInput) (Deployment, error) {
	var d Deployment
	bc, _ := json.Marshal(in.BuildConfig)
	rollback := in.Trigger == "rollback"
	err := s.withTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, in.Project.ID); err != nil {
			return err
		}
		if in.IdempotencyKey != "" {
			var existing string
			err := tx.QueryRow(ctx, `SELECT id::text FROM deployments WHERE project_id=$1::uuid AND idempotency_key=$2`,
				in.Project.ID, in.IdempotencyKey).Scan(&existing)
			if err == nil {
				d.ID = existing
				d.ProjectID = in.Project.ID
				return errAlreadyExists
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		var number int
		if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(number),0)+1 FROM deployments WHERE project_id=$1::uuid`,
			in.Project.ID).Scan(&number); err != nil {
			return err
		}
		initial := state.Queued
		imageTag, imageDigest := in.ReuseImageTag, in.ReuseImageDigest
		// A single-container rollback needs the image it restores. An application
		// rollback pins one immutable digest per service instead, so the
		// deployment-level image stays empty by design.
		if rollback && imageTag == "" && len(in.Services) == 0 {
			return fmt.Errorf("%w: rollback requires an image", ErrConflict)
		}
		var id string
		var createdAt time.Time
		kind := in.Kind
		if kind == "" {
			kind = "single"
		}
		err := tx.QueryRow(ctx, `
			INSERT INTO deployments (project_id, org_id, number, state, ref, trigger, triggered_by,
				build_config, image_tag, image_digest, idempotency_key, rollback_of, kind, network_name)
			VALUES ($1::uuid,$2::uuid,$3,$4,$5,$6,NULLIF($7,'')::uuid,$8,$9,$10,NULLIF($11,''),NULLIF($12,'')::uuid,$13,$14)
			RETURNING id::text, created_at`,
			in.Project.ID, in.Project.OrgID, number, string(initial), in.Ref, in.Trigger, in.TriggeredBy,
			bc, imageTag, imageDigest, in.IdempotencyKey, in.RollbackOf, kind, in.NetworkName).
			Scan(&id, &createdAt)
		if err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("%w: deployment number or idempotency key collision", ErrConflict)
			}
			return err
		}
		if rollback {
			// A rollback reuses an existing image: it enters the pipeline at
			// IMAGE_READY (the one documented shortcut in the state machine).
			if err := tx.QueryRow(ctx, `UPDATE deployments SET state='IMAGE_READY', updated_at=now() WHERE id=$1::uuid RETURNING id::text`, id).Scan(&id); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO deployment_events (deployment_id, from_state, to_state, message)
				VALUES ($1::uuid,'QUEUED','IMAGE_READY','rollback: reusing image ' || $2::text)`, id, imageDigest); err != nil {
				return err
			}
		} else {
			if _, err := tx.Exec(ctx, `INSERT INTO build_jobs (deployment_id) VALUES ($1::uuid)`, id); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO deployment_events (deployment_id, from_state, to_state, message)
				VALUES ($1::uuid,'','QUEUED',$2)`, id, in.Trigger+" deployment queued"); err != nil {
				return err
			}
		}
		// A multi-service deployment snapshots which services it consists of, so
		// the history of an application version is explicit even if the service
		// definitions change later.
		for _, svc := range in.Services {
			sd := svc
			sd.DeploymentID = id
			bcSvc, _ := json.Marshal(sd.BuildConfig)
			if _, err := tx.Exec(ctx, `
				INSERT INTO service_deployments (deployment_id, service_id, service_name, service_type,
					image_tag, image_digest, image_size_bytes, state, internal_port, health_path, is_public, build_config)
				VALUES ($1::uuid, NULLIF($2,'')::uuid, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
				ON CONFLICT (deployment_id, service_name) DO NOTHING`,
				id, sd.ServiceID, sd.ServiceName, sd.ServiceType, sd.ImageTag, sd.ImageDigest,
				sd.ImageSizeBytes, defaultStr(sd.State, "pending"), sd.InternalPort, sd.HealthPath,
				sd.IsPublic, bcSvc); err != nil {
				return err
			}
		}
		d.ID, d.ProjectID, d.OrgID, d.Number, d.CreatedAt = id, in.Project.ID, in.Project.OrgID, number, createdAt
		d.BuildConfig = in.BuildConfig
		d.Kind = kind
		d.NetworkName = in.NetworkName
		return nil
	})
	if errors.Is(err, errAlreadyExists) {
		return s.DeploymentByIDInternal(ctx, d.ID)
	}
	if err != nil {
		return d, err
	}
	d.State = string(state.Queued)
	if rollback {
		d.State = string(state.ImageReady)
	}
	d.Ref, d.Trigger, d.ImageTag, d.ImageDigest = in.Ref, in.Trigger, in.ReuseImageTag, in.ReuseImageDigest
	return d, nil
}

var errAlreadyExists = errors.New("already exists")

// StalledDeployment is a deployment that has stopped making progress in a
// post-build state (the worker that owned it died or a step hung).
type StalledDeployment struct {
	ID    string
	State string
}

// StalledDeployments finds deployments that have not been updated for longer
// than the given window while in a state that should last seconds.
func (s *Store) StalledDeployments(ctx context.Context, olderThan time.Duration) ([]StalledDeployment, error) {
	rows, err := s.pool.Query(ctx, `SELECT d.id::text, d.state FROM deployments d
		WHERE d.state IN ('STARTING','HEALTH_CHECKING','DEPLOYING','ROLLING_BACK',
		                'INSPECTING','PREFLIGHT','VERIFYING_IMAGE','DIAGNOSING','REMEDIATING')
		  AND d.updated_at < now() - $1::interval
		  AND NOT EXISTS (
		      SELECT 1 FROM build_jobs j
		       WHERE j.deployment_id = d.id
		         AND j.state IN ('leased','running')
		         AND j.lease_expires_at IS NOT NULL
		         AND j.lease_expires_at > now())
		ORDER BY d.created_at`, fmt.Sprintf("%d seconds", int(olderThan.Seconds())))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StalledDeployment
	for rows.Next() {
		var d StalledDeployment
		if err := rows.Scan(&d.ID, &d.State); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ErrSuperseded means a newer deployment already holds the RUNNING slot for
// this project; the caller should retire this deployment instead of serving it.
var ErrSuperseded = errors.New("superseded by a newer deployment")

// PromoteDeployment is the atomic traffic switch.
//
// It serializes on the project row, supersedes every other RUNNING deployment,
// moves this one DEPLOYING → RUNNING and repoints the route in one transaction.
// The partial unique index on (project_id) WHERE state='RUNNING' is the final
// guard: two concurrent promotions can never both succeed. It returns the ids
// of deployments that were superseded so the worker can stop their containers
// only after the switch is durable.
func (s *Store) PromoteDeployment(ctx context.Context, deploymentID, projectID, hostname, publicService string, number int) ([]string, error) {
	var superseded []string
	stale := false
	err := s.withTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT id FROM projects WHERE id=$1::uuid FOR UPDATE`, projectID); err != nil {
			return err
		}
		var current string
		if err := tx.QueryRow(ctx, `SELECT state FROM deployments WHERE id=$1::uuid`, deploymentID).Scan(&current); err != nil {
			return err
		}
		if current != string(state.Deploying) {
			return fmt.Errorf("%w: deployment is %s, not DEPLOYING", ErrConflict, current)
		}
		var newerRunning string
		err := tx.QueryRow(ctx, `SELECT id::text FROM deployments
			WHERE project_id=$1::uuid AND state='RUNNING' AND number > $2 LIMIT 1`, projectID, number).Scan(&newerRunning)
		if err == nil {
			if _, uerr := tx.Exec(ctx, `UPDATE deployments SET state='SUPERSEDED', updated_at=now(),
				finished_at=COALESCE(finished_at, now()) WHERE id=$1::uuid AND state='DEPLOYING'`, deploymentID); uerr != nil {
				return uerr
			}
			if _, uerr := tx.Exec(ctx, `INSERT INTO deployment_events (deployment_id, from_state, to_state, message)
				VALUES ($1::uuid,'DEPLOYING','SUPERSEDED',$2)`, deploymentID,
				"a newer deployment won the promotion race"); uerr != nil {
				return uerr
			}
			// Commit the supersede, then report it: returning the sentinel from
			// inside the transaction would roll the state change back.
			stale = true
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		rows, err := tx.Query(ctx, `UPDATE deployments SET state='SUPERSEDED', updated_at=now(),
			finished_at=COALESCE(finished_at, now())
			WHERE project_id=$1::uuid AND state='RUNNING' AND id<>$2::uuid
			RETURNING id::text`, projectID, deploymentID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			superseded = append(superseded, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, id := range superseded {
			if _, err := tx.Exec(ctx, `INSERT INTO deployment_events (deployment_id, from_state, to_state, message)
				VALUES ($1::uuid,'RUNNING','SUPERSEDED',$2)`, id,
				fmt.Sprintf("superseded by deployment #%d", number)); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE deployments SET state='RUNNING', updated_at=now(),
			finished_at=now() WHERE id=$1::uuid AND state='DEPLOYING'`, deploymentID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("%w: deployment left DEPLOYING during promotion", ErrConflict)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO deployment_events (deployment_id, from_state, to_state, message)
			VALUES ($1::uuid,'DEPLOYING','RUNNING',$2)`, deploymentID,
			fmt.Sprintf("live at %s", hostname)); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO routes (project_id, hostname, deployment_id, service_name)
			VALUES ($1::uuid,$2,$3::uuid,$4)
			ON CONFLICT (hostname) DO UPDATE SET deployment_id=excluded.deployment_id,
				service_name=excluded.service_name, updated_at=now()`,
			projectID, hostname, deploymentID, publicService)
		return err
	})
	if err != nil {
		return nil, err
	}
	if stale {
		return nil, ErrSuperseded
	}
	return superseded, nil
}

const deploymentColumns = `
	d.id::text, d.project_id::text, d.org_id::text, d.number, d.state, d.ref, d.commit_sha,
	d.commit_message, d.commit_author, d.trigger, d.triggered_by::text, d.build_config,
	d.detected_language, d.dockerfile_path, d.image_tag, d.image_digest, d.image_size_bytes,
	d.build_started_at, d.build_finished_at, d.started_at, d.finished_at, d.failure_reason,
	d.kind, d.network_name, d.rollback_of::text, d.created_at, d.updated_at,
	COALESCE(p.name,''), COALESCE(p.slug,''), COALESCE(p.subdomain,''),
	CASE WHEN d.build_finished_at IS NOT NULL AND d.build_started_at IS NOT NULL
	     THEN EXTRACT(EPOCH FROM (d.build_finished_at - d.build_started_at))*1000 END,
	CASE WHEN d.finished_at IS NOT NULL AND d.started_at IS NOT NULL
	     THEN EXTRACT(EPOCH FROM (d.finished_at - d.started_at))*1000 END`

func scanDeployment(row pgx.Row) (Deployment, error) {
	var d Deployment
	var raw []byte
	var triggeredBy, rollbackOf *string
	var buildMS, deployMS *float64
	err := row.Scan(&d.ID, &d.ProjectID, &d.OrgID, &d.Number, &d.State, &d.Ref, &d.CommitSHA,
		&d.CommitMessage, &d.CommitAuthor, &d.Trigger, &triggeredBy, &raw,
		&d.DetectedLanguage, &d.DockerfilePath, &d.ImageTag, &d.ImageDigest, &d.ImageSizeBytes,
		&d.BuildStartedAt, &d.BuildFinishedAt, &d.StartedAt, &d.FinishedAt, &d.FailureReason,
		&d.Kind, &d.NetworkName, &rollbackOf, &d.CreatedAt, &d.UpdatedAt, &d.ProjectName, &d.ProjectSlug, &d.Subdomain,
		&buildMS, &deployMS)
	if err != nil {
		return d, err
	}
	_ = json.Unmarshal(raw, &d.BuildConfig)
	d.TriggeredBy, d.RollbackOf = triggeredBy, rollbackOf
	if buildMS != nil {
		v := int64(*buildMS)
		d.BuildDurationMS = &v
	}
	if deployMS != nil {
		v := int64(*deployMS)
		d.DeployDurationMS = &v
	}
	return d, nil
}

func (s *Store) DeploymentByIDInternal(ctx context.Context, id string) (Deployment, error) {
	d, err := scanDeployment(s.pool.QueryRow(ctx, `SELECT `+deploymentColumns+`
		FROM deployments d LEFT JOIN projects p ON p.id=d.project_id WHERE d.id=$1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return d, ErrNotFound
	}
	return d, err
}

func (s *Store) DeploymentForOrg(ctx context.Context, orgID, id string) (Deployment, error) {
	d, err := scanDeployment(s.pool.QueryRow(ctx, `SELECT `+deploymentColumns+`
		FROM deployments d LEFT JOIN projects p ON p.id=d.project_id
		WHERE d.id=$1::uuid AND d.org_id=$2::uuid`, id, orgID))
	if errors.Is(err, pgx.ErrNoRows) {
		return d, ErrNotFound
	}
	return d, err
}

type DeploymentFilter struct {
	ProjectID string
	State     string
	Limit     int
	Before    int64 // cursor: created_at unix micro of last seen row
}

func (s *Store) ListDeployments(ctx context.Context, orgID string, f DeploymentFilter) ([]Deployment, error) {
	limit := clamp(f.Limit, 1, 100)
	args := []any{orgID}
	q := `SELECT ` + deploymentColumns + ` FROM deployments d LEFT JOIN projects p ON p.id=d.project_id
		WHERE d.org_id=$1::uuid`
	if f.ProjectID != "" {
		args = append(args, f.ProjectID)
		q += fmt.Sprintf(" AND d.project_id=$%d::uuid", len(args))
	}
	if f.State != "" {
		args = append(args, f.State)
		q += fmt.Sprintf(" AND d.state=$%d", len(args))
	}
	if f.Before > 0 {
		args = append(args, time.UnixMicro(f.Before))
		q += fmt.Sprintf(" AND d.created_at < $%d", len(args))
	}
	args = append(args, limit+1)
	q += fmt.Sprintf(" ORDER BY d.created_at DESC, d.number DESC LIMIT $%d", len(args))
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Deployment{}
	for rows.Next() {
		d, err := scanDeployment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Transition performs a compare-and-set state change and records the event.
// Callers pass the state they observed; a mismatch is reported as ErrConflict so
// the loser of a race never overwrites the winner.
func (s *Store) Transition(ctx context.Context, deploymentID string, from, to state.State, message string) error {
	if err := state.Validate(from, to); err != nil {
		return err
	}
	return s.withTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE deployments SET state=$3, updated_at=now(),
				build_started_at = CASE WHEN $3='BUILDING' THEN COALESCE(build_started_at, now()) ELSE build_started_at END,
				build_finished_at = CASE WHEN $3='IMAGE_READY' THEN now() ELSE build_finished_at END,
				started_at = CASE WHEN $3='STARTING' THEN COALESCE(started_at, now()) ELSE started_at END,
				finished_at = CASE WHEN $3 IN ('RUNNING','FAILED','CANCELLED','SUPERSEDED','STOPPED') THEN COALESCE(finished_at, now()) ELSE finished_at END
			WHERE id=$1::uuid AND state=$2`,
			deploymentID, string(from), string(to))
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("%w: deployment %s is no longer %s", ErrConflict, deploymentID, from)
		}
		if to == state.ImageReady {
			if _, err := tx.Exec(ctx, `UPDATE build_jobs SET state='succeeded', updated_at=now() WHERE deployment_id=$1::uuid`, deploymentID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO deployment_events (deployment_id, from_state, to_state, message)
			VALUES ($1::uuid,$2,$3,$4)`, deploymentID, string(from), string(to), message); err != nil {
			return err
		}
		return nil
	})
}

// Fail moves a deployment to FAILED from whatever active state it is in and
// stores the reason. It reports whether the transition happened.
func (s *Store) Fail(ctx context.Context, deploymentID, reason string) (bool, error) {
	for attempt := 0; attempt < 3; attempt++ {
		var cur string
		if err := s.pool.QueryRow(ctx, `SELECT state FROM deployments WHERE id=$1::uuid`, deploymentID).Scan(&cur); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return false, ErrNotFound
			}
			return false, err
		}
		st := state.State(cur)
		if !state.Active(st) {
			return false, nil
		}
		if _, err := s.pool.Exec(ctx, `
			UPDATE deployments SET failure_reason=$2, updated_at=now() WHERE id=$1::uuid`, deploymentID, reason); err != nil {
			return false, err
		}
		err := s.Transition(ctx, deploymentID, st, state.Failed, reason)
		if err == nil {
			_, _ = s.pool.Exec(ctx, `UPDATE build_jobs SET state='failed', last_error=$2, updated_at=now()
				WHERE deployment_id=$1::uuid AND state IN ('queued','leased','running')`, deploymentID, reason)
			return true, nil
		}
		if !errors.Is(err, ErrConflict) {
			return false, err
		}
	}
	return false, fmt.Errorf("%w: could not fail %s (contended)", ErrConflict, deploymentID)
}

func (s *Store) FinishDeployment(ctx context.Context, deploymentID string, to state.State, message string) error {
	var cur string
	if err := s.pool.QueryRow(ctx, `SELECT state FROM deployments WHERE id=$1::uuid`, deploymentID).Scan(&cur); err != nil {
		return err
	}
	return s.Transition(ctx, deploymentID, state.State(cur), to, message)
}

func (s *Store) SetDeploymentCommit(ctx context.Context, id, sha, message, author string) error {
	return s.exec(ctx, `UPDATE deployments SET commit_sha=$2, commit_message=$3, commit_author=$4, updated_at=now()
		WHERE id=$1::uuid`, id, sha, truncate(message, 2000), truncate(author, 300))
}

func (s *Store) SetBuildMeta(ctx context.Context, id, language, dockerfile string) error {
	return s.exec(ctx, `UPDATE deployments SET detected_language=$2, dockerfile_path=$3, updated_at=now()
		WHERE id=$1::uuid`, id, language, dockerfile)
}

func (s *Store) SetImage(ctx context.Context, id, tag, digest string, size int64) error {
	return s.exec(ctx, `UPDATE deployments SET image_tag=$2, image_digest=$3, image_size_bytes=$4, updated_at=now()
		WHERE id=$1::uuid`, id, tag, digest, size)
}

func (s *Store) LastGoodDeployment(ctx context.Context, projectID string) (Deployment, error) {
	d, err := scanDeployment(s.pool.QueryRow(ctx, `SELECT `+deploymentColumns+`
		FROM deployments d LEFT JOIN projects p ON p.id=d.project_id
		WHERE d.project_id=$1::uuid AND d.state IN ('RUNNING','SUPERSEDED') AND d.image_tag <> ''
		ORDER BY d.number DESC LIMIT 1`, projectID))
	if errors.Is(err, pgx.ErrNoRows) {
		return d, ErrNotFound
	}
	return d, err
}

func (s *Store) LiveDeployment(ctx context.Context, projectID string) (Deployment, error) {
	d, err := scanDeployment(s.pool.QueryRow(ctx, `SELECT `+deploymentColumns+`
		FROM deployments d LEFT JOIN projects p ON p.id=d.project_id
		WHERE d.project_id=$1::uuid AND d.state='RUNNING' ORDER BY d.number DESC LIMIT 1`, projectID))
	if errors.Is(err, pgx.ErrNoRows) {
		return d, ErrNotFound
	}
	return d, err
}

func (s *Store) DeploymentState(ctx context.Context, id string) (string, error) {
	var st string
	err := s.pool.QueryRow(ctx, `SELECT state FROM deployments WHERE id=$1::uuid`, id).Scan(&st)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return st, err
}

// AddDeploymentNote records an operational event that does not change state
// (a container restart, a reconciliation repair) in the same audit stream.
func (s *Store) AddDeploymentNote(ctx context.Context, deploymentID, message string) error {
	var cur string
	if err := s.pool.QueryRow(ctx, `SELECT state FROM deployments WHERE id=$1::uuid`, deploymentID).Scan(&cur); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO deployment_events (deployment_id, from_state, to_state, message)
		VALUES ($1::uuid,$2,$2,$3)`, deploymentID, cur, truncate(message, 1000))
	return err
}

// InterruptedDeployments finds builds whose worker lease expired. The caller
// fails them (with a reason) and may queue one bounded replacement.
func (s *Store) InterruptedDeployments(ctx context.Context, maxAttempts int) ([]Deployment, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+deploymentColumns+`
		FROM deployments d
		LEFT JOIN projects p ON p.id=d.project_id
		JOIN build_jobs j ON j.deployment_id=d.id
		WHERE d.state IN ('CLONING','INSPECTING','PREFLIGHT','BUILDING','VERIFYING_IMAGE','DIAGNOSING','REMEDIATING')
		  AND j.lease_expires_at IS NOT NULL AND j.lease_expires_at < now()
		  AND j.attempts < $1`, maxAttempts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Deployment{}
	for rows.Next() {
		d, err := scanDeployment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) Events(ctx context.Context, deploymentID string, afterID int64) ([]Event, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, deployment_id::text, from_state, to_state, message, created_at
		FROM deployment_events WHERE deployment_id=$1::uuid AND id > $2 ORDER BY id LIMIT 500`, deploymentID, afterID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.DeploymentID, &e.FromState, &e.ToState, &e.Message, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---- build jobs ----

// ClaimJob leases one build job. FOR UPDATE SKIP LOCKED means N workers can
// claim concurrently without two of them ever seeing the same row.
//
// Scheduling is fair and bounded: a project that already has perProject builds
// running is skipped, and among eligible projects the one with the fewest
// running builds wins, then the oldest queued job. A single project therefore
// cannot occupy every build slot.
func (s *Store) ClaimJob(ctx context.Context, workerID string, lease time.Duration, perProject int) (*Job, error) {
	if perProject < 1 {
		perProject = 1
	}
	var j Job
	err := s.pool.QueryRow(ctx, `
		WITH active AS (
			SELECT d.project_id, count(*) AS n
			FROM build_jobs j JOIN deployments d ON d.id=j.deployment_id
			WHERE j.state IN ('leased','running')
			GROUP BY d.project_id
		), candidate AS (
			SELECT j.id FROM build_jobs j
			JOIN deployments d ON d.id=j.deployment_id
			LEFT JOIN active a ON a.project_id=d.project_id
			WHERE d.state='QUEUED'
			  AND j.state='queued'
			  AND j.available_at <= now()
			  AND COALESCE(a.n,0) < $3
			ORDER BY COALESCE(a.n,0) ASC, j.available_at ASC, j.id ASC
			FOR UPDATE OF j SKIP LOCKED
			LIMIT 1
		)
		UPDATE build_jobs j SET state='leased', leased_by=$1,
			lease_expires_at=now()+$2::interval, attempts=j.attempts+1, updated_at=now()
		FROM candidate WHERE j.id=candidate.id
		RETURNING j.id, j.deployment_id::text, j.attempts, j.leased_by, j.lease_expires_at`,
		workerID, lease.String(), perProject).
		Scan(&j.ID, &j.DeploymentID, &j.Attempts, &j.LeasedBy, &j.LeaseExpires)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &j, err
}

// JobState returns the current state of a build job. The heartbeat uses it to
// tell "the job finished while I was renewing" from "another worker owns it".
func (s *Store) JobState(ctx context.Context, jobID int64) (string, error) {
	var st string
	err := s.pool.QueryRow(ctx, `SELECT state FROM build_jobs WHERE id=$1`, jobID).Scan(&st)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return st, err
}

func (s *Store) StartJob(ctx context.Context, jobID int64, workerID string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE build_jobs SET state='running', updated_at=now()
		WHERE id=$1 AND leased_by=$2`, jobID, workerID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrConflict
	}
	return nil
}

func (s *Store) HeartbeatJob(ctx context.Context, jobID int64, workerID string, lease time.Duration) error {
	tag, err := s.pool.Exec(ctx, `UPDATE build_jobs SET lease_expires_at=now()+$3::interval, updated_at=now()
		WHERE id=$1 AND leased_by=$2 AND state IN ('leased','running')`, jobID, workerID, lease.String())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrConflict
	}
	return nil
}

// CancelBuildJob closes the build job of a deployment cancelled by an
// operator. Without this a deployment cancelled while still QUEUED would keep a
// claimable-looking job row that no worker can ever claim (ClaimJob joins on
// the deployment's QUEUED state), inflating queue depth indefinitely.
func (s *Store) CancelBuildJob(ctx context.Context, deploymentID, reason string) error {
	return s.exec(ctx, `UPDATE build_jobs SET state='cancelled', last_error=$2,
		lease_expires_at=NULL, updated_at=now()
		WHERE deployment_id=$1::uuid AND state IN ('queued','leased','running')`,
		deploymentID, truncate(reason, 500))
}

func (s *Store) FinishJob(ctx context.Context, jobID int64, jobState, lastError string) error {
	if jobState != "succeeded" && jobState != "failed" && jobState != "cancelled" {
		return fmt.Errorf("invalid job state %q", jobState)
	}
	return s.exec(ctx, `UPDATE build_jobs SET state=$2, last_error=$3, lease_expires_at=NULL, updated_at=now()
		WHERE id=$1`, jobID, jobState, truncate(lastError, 4000))
}

// ReclaimExpiredLeases requeues a job whose worker disappeared mid-build, and
// returns the deployments that need to be failed so a replacement can be
// queued. Requeuing is bounded by attempts to avoid a crash loop.
func (s *Store) ReclaimExpiredLeases(ctx context.Context, maxAttempts int) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		UPDATE build_jobs SET state='queued', leased_by='', lease_expires_at=NULL,
			available_at=now()+interval '5 seconds', updated_at=now()
		WHERE state IN ('leased','running') AND lease_expires_at < now() AND attempts < $1
		RETURNING deployment_id::text`, maxAttempts)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	return ids, rows.Err()
}

// CrashLoopDeployments returns deployments whose build job exhausted attempts.
func (s *Store) CrashLoopDeployments(ctx context.Context, maxAttempts int) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT d.id::text FROM deployments d JOIN build_jobs j ON j.deployment_id=d.id
		WHERE d.state IN ('QUEUED','CLONING','INSPECTING','PREFLIGHT','BUILDING','VERIFYING_IMAGE','DIAGNOSING','REMEDIATING')
		  AND j.attempts >= $1
		  AND (j.lease_expires_at IS NULL OR j.lease_expires_at < now())`, maxAttempts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// QueuedJobCount is the number of builds waiting for a worker. It is the queue
// depth an operator sees and the value the admission check compares with the
// configured bound.
func (s *Store) QueuedJobCount(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM build_jobs j
		JOIN deployments d ON d.id=j.deployment_id
		WHERE j.state='queued' AND d.state='QUEUED'`).Scan(&n)
	return n, err
}

// ActiveJobCount is the number of builds a worker currently owns.
func (s *Store) ActiveJobCount(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM build_jobs WHERE state IN ('leased','running')`).Scan(&n)
	return n, err
}
