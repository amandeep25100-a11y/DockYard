package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ManagedVolume is a Docker named volume that Dockyard created and owns.
//
// The row is the identity. The Docker name is a handle, and the labels on the
// Docker volume are the proof of ownership: the worker refuses to mount a volume
// whose labels do not name this instance, this project and this row.
type ManagedVolume struct {
	ID             string             `json:"id"`
	ProjectID      string             `json:"project_id"`
	ServiceID      *string            `json:"service_id,omitempty"`
	Name           string             `json:"name"`
	DockerName     string             `json:"docker_name"`
	Description    string             `json:"description"`
	Status         string             `json:"status"`
	Labels         map[string]string  `json:"labels"`
	CreatedBy      *string            `json:"created_by,omitempty"`
	CreatedAt      time.Time          `json:"created_at"`
	UpdatedAt      time.Time          `json:"updated_at"`
	LastAttachedAt *time.Time         `json:"last_attached_at,omitempty"`
	LastBackupAt   *time.Time         `json:"last_backup_at,omitempty"`
	Attachments    []VolumeAttachment `json:"attachments"`
	// Attached is true when at least one service definition mounts the volume.
	// It is derived from the service configuration, not stored.
	Attached bool `json:"attached"`
	// Live is true when a running container of the project's live deployment
	// mounts it. It is derived from container records.
	Live bool `json:"live"`
}

// VolumeAttachment is one service mount of a volume.
type VolumeAttachment struct {
	ServiceID   string `json:"service_id"`
	ServiceName string `json:"service_name"`
	MountPath   string `json:"mount_path"`
	ReadOnly    bool   `json:"read_only"`
	// Live means a container of the project's live deployment is running with
	// this mount.
	Live bool `json:"live"`
}

const volumeColumns = `v.id::text, v.project_id::text, v.service_id::text, v.name, v.docker_name,
	v.description, v.status, v.labels, v.created_by::text, v.created_at, v.updated_at,
	v.last_attached_at, v.last_backup_at`

// volumeColumnsBare is the same list for a RETURNING clause, where the table
// alias is not in scope.
const volumeColumnsBare = `id::text, project_id::text, service_id::text, name, docker_name,
	description, status, labels, created_by::text, created_at, updated_at,
	last_attached_at, last_backup_at`

func scanVolume(row pgx.Row) (ManagedVolume, error) {
	var v ManagedVolume
	var labels []byte
	err := row.Scan(&v.ID, &v.ProjectID, &v.ServiceID, &v.Name, &v.DockerName,
		&v.Description, &v.Status, &labels, &v.CreatedBy, &v.CreatedAt, &v.UpdatedAt,
		&v.LastAttachedAt, &v.LastBackupAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, ErrNotFound
	}
	if err != nil {
		return v, err
	}
	v.Labels = map[string]string{}
	_ = json.Unmarshal(labels, &v.Labels)
	v.Attachments = []VolumeAttachment{}
	return v, nil
}

// NewID returns a random UUIDv4 string. It is generated in Go so a Docker volume
// can be labelled with the row identity before the row is inserted.
func NewID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic("store: crypto/rand failed: " + err.Error())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// InstanceID returns the stable identity of this installation, creating it on
// first use. It is the value written into the dockyard.instance label.
func (s *Store) InstanceID(ctx context.Context) (string, error) {
	var id string
	err := s.pool.QueryRow(ctx, `
		INSERT INTO platform_settings (key, value) VALUES ('instance_id', $1)
		ON CONFLICT (key) DO UPDATE SET key = EXCLUDED.key
		RETURNING value`, NewID()).Scan(&id)
	if err != nil {
		return "", err
	}
	return id, nil
}

// CreateManagedVolume records a volume. The caller creates the Docker volume
// with the returned row's labels; if that fails it deletes the row again.
func (s *Store) CreateManagedVolume(ctx context.Context, v ManagedVolume) (ManagedVolume, error) {
	if v.ID == "" {
		v.ID = NewID()
	}
	if v.Labels == nil {
		v.Labels = map[string]string{}
	}
	labels, _ := json.Marshal(v.Labels)
	var serviceID any
	if v.ServiceID != nil && *v.ServiceID != "" {
		serviceID = *v.ServiceID
	}
	row := s.pool.QueryRow(ctx, `
		INSERT INTO managed_volumes (id, project_id, service_id, name, docker_name, description, labels, created_by)
		VALUES ($1::uuid,$2::uuid,$3::uuid,$4,$5,$6,$7,NULLIF($8,'')::uuid)
		RETURNING `+volumeColumnsBare,
		v.ID, v.ProjectID, serviceID, v.Name, v.DockerName, v.Description, labels, deref(v.CreatedBy))
	out, err := scanVolume(row)
	if err != nil {
		if isUniqueViolation(err) {
			return out, fmt.Errorf("%w: a volume with that name already exists in this project", ErrConflict)
		}
		return out, err
	}
	return out, nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// ManagedVolumes lists a project's live volumes with their attachments.
func (s *Store) ManagedVolumes(ctx context.Context, projectID string) ([]ManagedVolume, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+volumeColumns+` FROM managed_volumes v
		WHERE v.project_id=$1::uuid AND v.status <> 'deleted'
		ORDER BY v.created_at DESC`, projectID)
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
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if err := s.attachVolume(ctx, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ManagedVolume loads one volume, scoped to the caller's organization.
func (s *Store) ManagedVolume(ctx context.Context, orgID, id string) (ManagedVolume, error) {
	v, err := scanVolume(s.pool.QueryRow(ctx, `SELECT `+volumeColumns+`
		FROM managed_volumes v JOIN projects p ON p.id=v.project_id
		WHERE v.id=$1::uuid AND p.org_id=$2::uuid AND p.deleted_at IS NULL`, id, orgID))
	if err != nil {
		return v, err
	}
	if err := s.attachVolume(ctx, &v); err != nil {
		return v, err
	}
	return v, nil
}

// ManagedVolumeForProject loads a volume for the worker. It never crosses a
// project boundary: the project id is part of the query.
func (s *Store) ManagedVolumeForProject(ctx context.Context, projectID, id string) (ManagedVolume, error) {
	return scanVolume(s.pool.QueryRow(ctx, `SELECT `+volumeColumns+`
		FROM managed_volumes v WHERE v.id=$1::uuid AND v.project_id=$2::uuid`, id, projectID))
}

// attachVolume fills the derived attachment fields.
func (s *Store) attachVolume(ctx context.Context, v *ManagedVolume) error {
	rows, err := s.pool.Query(ctx, `
		WITH live AS (
			SELECT id FROM deployments
			WHERE project_id=$1::uuid AND state IN ('RUNNING','DEPLOYING')
			ORDER BY number DESC LIMIT 1
		)
		SELECT s.id::text, s.name, m->>'mount_path',
		       COALESCE((m->>'read_only')::boolean, false),
		       EXISTS (
		         SELECT 1 FROM containers c, live l
		         WHERE c.deployment_id=l.id AND lower(c.service_name)=lower(s.name)
		           AND c.removed_at IS NULL AND c.state='running'
		       )
		FROM services s,
		     jsonb_array_elements(COALESCE(s.build_config->'volumes','[]'::jsonb)) m
		WHERE s.project_id=$1::uuid AND m->>'volume_id'=$2
		ORDER BY s.name`, v.ProjectID, v.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var a VolumeAttachment
		if err := rows.Scan(&a.ServiceID, &a.ServiceName, &a.MountPath, &a.ReadOnly, &a.Live); err != nil {
			return err
		}
		v.Attachments = append(v.Attachments, a)
		if a.Live {
			v.Live = true
		}
	}
	v.Attached = len(v.Attachments) > 0
	return rows.Err()
}

// VolumeInUse reports whether any service definition still mounts the volume.
func (s *Store) VolumeInUse(ctx context.Context, projectID, volumeID string) (bool, error) {
	var n int
	err := s.pool.QueryRow(ctx, `
		SELECT count(*) FROM services s,
		     jsonb_array_elements(COALESCE(s.build_config->'volumes','[]'::jsonb)) m
		WHERE s.project_id=$1::uuid AND m->>'volume_id'=$2`, projectID, volumeID).Scan(&n)
	return n > 0, err
}

// VolumeWriters lists the services that mount a volume read-write, excluding one
// service. Two services writing to the same filesystem is not a supported
// sharing mode, so the API refuses a second read-write mount.
func (s *Store) VolumeWriters(ctx context.Context, projectID, volumeID, exceptServiceID string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT s.name FROM services s,
		     jsonb_array_elements(COALESCE(s.build_config->'volumes','[]'::jsonb)) m
		WHERE s.project_id=$1::uuid AND m->>'volume_id'=$2
		  AND COALESCE((m->>'read_only')::boolean, false) = false
		  AND ($3 = '' OR s.id <> $3::uuid)
		ORDER BY s.name`, projectID, volumeID, exceptServiceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// MarkVolumeDeleted keeps the row as history after the Docker volume is removed.
func (s *Store) MarkVolumeDeleted(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE managed_volumes SET status='deleted', updated_at=now() WHERE id=$1::uuid`, id)
	return err
}

// TouchVolumeAttached records the last time a deployment mounted the volume.
func (s *Store) TouchVolumeAttached(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE managed_volumes SET last_attached_at=now(), updated_at=now() WHERE id=$1::uuid`, id)
	return err
}
