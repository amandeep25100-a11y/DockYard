package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dockyard/dockyard/internal/secrets"
	"github.com/dockyard/dockyard/migrations"
)

var ErrNotFound = errors.New("not found")
var ErrConflict = errors.New("conflict")
var ErrForbidden = errors.New("forbidden")

type Store struct {
	pool *pgxpool.Pool
	Box  *secrets.Box
	Log  *slog.Logger
}

func Open(ctx context.Context, dsn string, box *secrets.Box, log *slog.Logger) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("store: parse dsn: %w", err)
	}
	cfg.MaxConns = 12
	cfg.MinConns = 1
	cfg.MaxConnLifetime = 30 * time.Minute
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("store: connect: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("store: ping: %w", err)
	}
	return &Store{pool: pool, Box: box, Log: log}, nil
}

func (s *Store) Close()              { s.pool.Close() }
func (s *Store) Pool() *pgxpool.Pool { return s.pool }

// MigrationLockID is the PostgreSQL session-level advisory-lock key that
// serializes schema migrations across every Dockyard process that shares a
// database. It is the ASCII value of "Dockyard" (0x446f636b79617264) and must
// not change while an existing database may still be migrated.
const MigrationLockID int64 = 0x446f636b79617264

// Migrate applies embedded migrations in filename order. It is safe to run
// concurrently from the API and worker: a dedicated connection holds a
// session-level advisory lock across the whole migration sequence. Applied
// versions are recorded in schema_migrations.
func (s *Store) Migrate(ctx context.Context) error {
	entries, err := migrations.FS.ReadDir(".")
	if err != nil {
		return err
	}
	var names []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)

	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("migration lock connection: %w", err)
	}
	locked := false
	discarded := false
	defer func() {
		if discarded {
			return
		}
		if !locked {
			conn.Release()
			return
		}
		// The migration context may already be canceled. Release the session
		// lock with a fresh, bounded context; if it cannot be released safely,
		// discard the session instead of returning a locked connection to the
		// pool.
		releaseCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var unlocked bool
		err := conn.QueryRow(releaseCtx, `SELECT pg_advisory_unlock($1)`, MigrationLockID).Scan(&unlocked)
		if err != nil || !unlocked {
			if s.Log != nil {
				s.Log.Warn("migration lock release failed; discarding connection", "error", err, "unlocked", unlocked)
			}
			discardConn(conn)
			return
		}
		conn.Release()
	}()

	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, MigrationLockID); err != nil {
		// A canceled wait can race with the server granting the lock, so close
		// this session rather than returning a possibly locked connection.
		discardConn(conn)
		discarded = true
		return fmt.Errorf("migration lock acquire: %w", err)
	}
	locked = true

	// Create the version table before inspecting it. This is identical to the
	// definition in 0001_init.sql and makes the first migration work without
	// parsing database error strings.
	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version     text PRIMARY KEY,
		applied_at  timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		return fmt.Errorf("migration table: %w", err)
	}

	for _, name := range names {
		var exists bool
		if err := conn.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=$1)`, name).Scan(&exists); err != nil {
			return fmt.Errorf("migration %s check: %w", name, err)
		}
		if exists {
			continue
		}
		body, err := migrations.FS.ReadFile(name)
		if err != nil {
			return err
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return fmt.Errorf("migration %s begin: %w", name, err)
		}
		if _, err := tx.Exec(ctx, string(body)); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("migration %s: %w", name, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations(version) VALUES ($1)`, name); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("migration %s record: %w", name, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("migration %s commit: %w", name, err)
		}
		if s.Log != nil {
			s.Log.Info("migration applied", "version", name)
		}
	}
	return nil
}

// discardConn closes the underlying PostgreSQL session without returning it
// to the pool. Use it when a session-level advisory lock may remain held.
func discardConn(conn *pgxpool.Conn) {
	raw := conn.Hijack()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = raw.Close(ctx)
}

func (s *Store) withTx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) exec(ctx context.Context, sql string, args ...any) error {
	_, err := s.pool.Exec(ctx, sql, args...)
	return err
}

func (s *Store) scalar(ctx context.Context, q string, args ...any) (int64, error) {
	var n int64
	err := s.pool.QueryRow(ctx, q, args...).Scan(&n)
	return n, err
}

// ---- types ----

type User struct {
	ID          string    `json:"id"`
	Email       string    `json:"email"`
	Username    string    `json:"username"`
	DisplayName string    `json:"display_name"`
	IsAdmin     bool      `json:"is_admin"`
	CreatedAt   time.Time `json:"created_at"`
}

type Org struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Slug      string    `json:"slug"`
	Role      string    `json:"role,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type Project struct {
	ID             string          `json:"id"`
	OrgID          string          `json:"org_id"`
	Name           string          `json:"name"`
	Slug           string          `json:"slug"`
	RepoProvider   string          `json:"repo_provider"`
	RepoURL        string          `json:"repo_url"`
	RepoBranch     string          `json:"repo_branch"`
	RepoOwner      string          `json:"repo_owner"`
	RepoName       string          `json:"repo_name"`
	Subdomain      string          `json:"subdomain"`
	BuildConfig    BuildConfig     `json:"build_config"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
	URL            string          `json:"url"`
	Latest         *DeploymentInfo `json:"latest_deployment,omitempty"`
	LiveDeployment *DeploymentInfo `json:"live_deployment,omitempty"`
}

type BuildConfig struct {
	// Image is a prebuilt image (postgres, redis, …) used by a service instead
	// of a build definition. It is never guessed: it comes from the operator or
	// from a validated Compose file.
	Image      string `json:"image,omitempty"`
	Language   string `json:"language,omitempty"`
	Dockerfile string `json:"dockerfile,omitempty"`
	InstallCmd string `json:"install_cmd,omitempty"`
	BuildCmd   string `json:"build_cmd,omitempty"`
	StartCmd   string `json:"start_cmd,omitempty"`
	Port       int    `json:"port,omitempty"`
	HealthPath string `json:"health_path,omitempty"`
	// Architecture records an approved non-default deployment architecture.
	// It is only ever set by an operator decision; the value "generated"
	// authorises Dockyard to build one image that serves a static frontend and
	// a backend together.
	Architecture string `json:"architecture,omitempty"`
	// BuildRoot is the repository-relative directory the build context starts
	// from. Empty means the detected service root. It is set only by an
	// automatic repair that proved the file the Dockerfile copies lives there.
	BuildRoot string `json:"build_root,omitempty"`
	// DockerignoreExceptions are operator-approved `!pattern` lines appended to
	// the build context's .dockerignore inside the build workspace. The
	// repository is never modified.
	DockerignoreExceptions []string `json:"dockerignore_exceptions,omitempty"`
	ReadOnlyRoot           bool     `json:"readonly_rootfs,omitempty"`
	MemoryMB               int64    `json:"memory_mb,omitempty"`
	CPUs                   float64  `json:"cpus,omitempty"`
	// Volumes are the managed persistent mounts of this service. Each entry
	// names a managed_volumes row; the worker resolves it to a Docker volume and
	// verifies ownership labels before the container starts. The list is part of
	// the build configuration, so it is versioned and snapshotted per deployment.
	Volumes []VolumeMount `json:"volumes,omitempty"`
}

// VolumeMount attaches one managed volume to one container path.
type VolumeMount struct {
	VolumeID  string `json:"volume_id"`
	MountPath string `json:"mount_path"`
	ReadOnly  bool   `json:"read_only,omitempty"`
}

type Deployment struct {
	ID               string      `json:"id"`
	ProjectID        string      `json:"project_id"`
	OrgID            string      `json:"org_id"`
	Number           int         `json:"number"`
	State            string      `json:"state"`
	Ref              string      `json:"ref"`
	CommitSHA        string      `json:"commit_sha"`
	CommitMessage    string      `json:"commit_message"`
	CommitAuthor     string      `json:"commit_author"`
	Trigger          string      `json:"trigger"`
	TriggeredBy      *string     `json:"triggered_by,omitempty"`
	BuildConfig      BuildConfig `json:"build_config"`
	DetectedLanguage string      `json:"detected_language"`
	DockerfilePath   string      `json:"dockerfile_path"`
	ImageTag         string      `json:"image_tag"`
	ImageDigest      string      `json:"image_digest"`
	ImageSizeBytes   int64       `json:"image_size_bytes"`
	BuildStartedAt   *time.Time  `json:"build_started_at,omitempty"`
	BuildFinishedAt  *time.Time  `json:"build_finished_at,omitempty"`
	StartedAt        *time.Time  `json:"started_at,omitempty"`
	FinishedAt       *time.Time  `json:"finished_at,omitempty"`
	FailureReason    string      `json:"failure_reason"`
	// Kind is "single" for the classic one-container deployment and
	// "application" when the deployment is made of several services.
	Kind             string    `json:"kind"`
	NetworkName      string    `json:"network_name,omitempty"`
	RollbackOf       *string   `json:"rollback_of,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
	ProjectName      string    `json:"project_name,omitempty"`
	ProjectSlug      string    `json:"project_slug,omitempty"`
	Subdomain        string    `json:"subdomain,omitempty"`
	BuildDurationMS  *int64    `json:"build_duration_ms,omitempty"`
	DeployDurationMS *int64    `json:"deploy_duration_ms,omitempty"`
}

type DeploymentInfo struct {
	ID            string    `json:"id"`
	Number        int       `json:"number"`
	State         string    `json:"state"`
	CommitSHA     string    `json:"commit_sha"`
	CommitMessage string    `json:"commit_message"`
	CreatedAt     time.Time `json:"created_at"`
	ImageDigest   string    `json:"image_digest"`
}

type Event struct {
	ID           int64     `json:"id"`
	DeploymentID string    `json:"deployment_id"`
	FromState    string    `json:"from_state"`
	ToState      string    `json:"to_state"`
	Message      string    `json:"message"`
	CreatedAt    time.Time `json:"created_at"`
}

type ContainerRecord struct {
	ID           string     `json:"id"`
	DeploymentID string     `json:"deployment_id"`
	ServiceName  string     `json:"service_name,omitempty"`
	DockerID     string     `json:"docker_id"`
	Name         string     `json:"name"`
	HostPort     int        `json:"host_port"`
	InternalPort int        `json:"internal_port"`
	State        string     `json:"state"`
	Health       string     `json:"health"`
	ExitCode     *int       `json:"exit_code,omitempty"`
	RestartCount int        `json:"restart_count"`
	StopReason   string     `json:"stop_reason"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	RemovedAt    *time.Time `json:"removed_at,omitempty"`
}

type EnvVar struct {
	Key       string    `json:"key"`
	Secret    bool      `json:"is_secret"`
	Value     string    `json:"value,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

type Job struct {
	ID           int64
	DeploymentID string
	Attempts     int
	LeasedBy     string
	LeaseExpires *time.Time
	ProjectID    string
	Trigger      string
	State        string
}

type BuildLog struct {
	ID        int64     `json:"id"`
	Stream    string    `json:"stream"`
	Line      string    `json:"line"`
	CreatedAt time.Time `json:"created_at"`
}

type MetricSample struct {
	TS         time.Time `json:"ts"`
	CPUPercent *float64  `json:"cpu_percent"`
	MemBytes   *int64    `json:"mem_bytes"`
	MemLimit   *int64    `json:"mem_limit_bytes"`
	NetRx      *int64    `json:"net_rx_bytes"`
	NetTx      *int64    `json:"net_tx_bytes"`
	Pids       *int      `json:"pids"`
}

type HealthCheck struct {
	CheckedAt  time.Time `json:"checked_at"`
	OK         bool      `json:"ok"`
	StatusCode int       `json:"status_code"`
	LatencyMS  int       `json:"latency_ms"`
	Error      string    `json:"error"`
}

type SecurityEvent struct {
	ID        int64          `json:"id"`
	Kind      string         `json:"kind"`
	Severity  string         `json:"severity"`
	UserID    *string        `json:"user_id,omitempty"`
	IP        string         `json:"ip"`
	Detail    map[string]any `json:"detail"`
	CreatedAt time.Time      `json:"created_at"`
}

type AuditLog struct {
	ID         int64          `json:"id"`
	ActorEmail string         `json:"actor_email"`
	Action     string         `json:"action"`
	TargetType string         `json:"target_type"`
	TargetID   string         `json:"target_id"`
	Metadata   map[string]any `json:"metadata"`
	IP         string         `json:"ip"`
	CreatedAt  time.Time      `json:"created_at"`
}

type RouteTarget struct {
	ProjectID    string
	ProjectSlug  string
	DeploymentID string
	HostPort     int
	Healthy      bool
}

type Drift struct {
	ID         int64          `json:"id"`
	Kind       string         `json:"kind"`
	Detail     map[string]any `json:"detail"`
	DetectedAt time.Time      `json:"detected_at"`
}
