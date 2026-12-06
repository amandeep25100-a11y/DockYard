package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ---- projects ----

type CreateProjectInput struct {
	OrgID        string
	Name         string
	Slug         string
	Subdomain    string
	RepoProvider string
	RepoURL      string
	RepoBranch   string
	RepoOwner    string
	RepoName     string
	GitHubRepoID *int64
	BuildConfig  BuildConfig
	CreatedBy    string
	AppURL       string
}

func (s *Store) CreateProject(ctx context.Context, in CreateProjectInput) (Project, error) {
	bc, _ := json.Marshal(in.BuildConfig)
	var p Project
	err := s.withTx(ctx, func(tx pgx.Tx) error {
		var id string
		err := tx.QueryRow(ctx, `
			INSERT INTO projects (org_id, name, slug, subdomain, repo_provider, repo_url, repo_branch,
				repo_owner, repo_name, github_repo_id, build_config, created_by)
			VALUES ($1::uuid,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,NULLIF($12,'')::uuid)
			RETURNING id::text, created_at, updated_at`,
			in.OrgID, in.Name, in.Slug, in.Subdomain, in.RepoProvider, in.RepoURL, in.RepoBranch,
			in.RepoOwner, in.RepoName, in.GitHubRepoID, bc, in.CreatedBy).
			Scan(&id, &p.CreatedAt, &p.UpdatedAt)
		if err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("%w: project slug or subdomain already in use", ErrConflict)
			}
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO routes (project_id, hostname) VALUES ($1::uuid, $2)`, id, in.Subdomain); err != nil {
			return err
		}
		p.ID = id
		return nil
	})
	if err != nil {
		return p, err
	}
	p.OrgID, p.Name, p.Slug, p.Subdomain = in.OrgID, in.Name, in.Slug, in.Subdomain
	p.RepoProvider, p.RepoURL, p.RepoBranch = in.RepoProvider, in.RepoURL, in.RepoBranch
	p.RepoOwner, p.RepoName = in.RepoOwner, in.RepoName
	p.BuildConfig = in.BuildConfig
	p.URL = in.AppURL
	return p, nil
}

const projectColumns = `
	p.id::text, p.org_id::text, p.name, p.slug, p.repo_provider, p.repo_url, p.repo_branch,
	p.repo_owner, p.repo_name, p.subdomain, p.build_config, p.created_at, p.updated_at`

func scanProject(row pgx.Row, appURL func(sub string) string) (Project, error) {
	var p Project
	var raw []byte
	err := row.Scan(&p.ID, &p.OrgID, &p.Name, &p.Slug, &p.RepoProvider, &p.RepoURL, &p.RepoBranch,
		&p.RepoOwner, &p.RepoName, &p.Subdomain, &raw, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		return p, err
	}
	_ = json.Unmarshal(raw, &p.BuildConfig)
	if appURL != nil {
		p.URL = appURL(p.Subdomain)
	}
	return p, nil
}

func (s *Store) ListProjects(ctx context.Context, orgID string, appURL func(string) string) ([]Project, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+projectColumns+`
		FROM projects p WHERE p.org_id=$1::uuid AND p.deleted_at IS NULL
		ORDER BY p.created_at DESC`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Project{}
	for rows.Next() {
		p, err := scanProject(rows, appURL)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ProjectForOrg returns a project only when it belongs to the given org, so a
// caller cannot reach another tenant's project by guessing an id.
func (s *Store) ProjectForOrg(ctx context.Context, orgID, projectID string, appURL func(string) string) (Project, error) {
	p, err := scanProject(s.pool.QueryRow(ctx, `SELECT `+projectColumns+`
		FROM projects p WHERE p.id=$1::uuid AND p.org_id=$2::uuid AND p.deleted_at IS NULL`, projectID, orgID), appURL)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// ProjectBySubdomain resolves the hostname-facing identity for a deployment.
func (s *Store) ProjectBySubdomain(ctx context.Context, subdomain string) (Project, error) {
	p, err := scanProject(s.pool.QueryRow(ctx, `SELECT `+projectColumns+`
		FROM projects p WHERE p.subdomain=$1 AND p.deleted_at IS NULL`, subdomain), nil)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

func (s *Store) UpdateProject(ctx context.Context, orgID, projectID, name, branch string, bc BuildConfig) error {
	raw, _ := json.Marshal(bc)
	tag, err := s.pool.Exec(ctx, `
		UPDATE projects SET name=$3, repo_branch=$4, build_config=$5, updated_at=now()
		WHERE id=$1::uuid AND org_id=$2::uuid AND deleted_at IS NULL`, projectID, orgID, name, branch, raw)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteProject soft-deletes the project, removes its route and terminates the
// deployment records that are no longer reachable. Container removal is done by
// the worker during reconciliation (safe and auditable), not inline here.
func (s *Store) DeleteProject(ctx context.Context, orgID, projectID string) error {
	return s.withTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE projects SET deleted_at=now(), updated_at=now()
			WHERE id=$1::uuid AND org_id=$2::uuid AND deleted_at IS NULL`, projectID, orgID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		// Close route drift for this project's hostnames before the routes are
		// deleted; otherwise the reports would describe resources that no
		// longer exist and could never be resolved by reconciliation.
		if _, err := tx.Exec(ctx, `UPDATE drift_reports SET resolved_at=now()
			WHERE resolved_at IS NULL AND kind IN ('route_unavailable','route_stale')
			  AND detail->>'resource' IN (SELECT hostname FROM routes WHERE project_id=$1::uuid)`, projectID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM routes WHERE project_id=$1::uuid`, projectID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE deployments SET state='STOPPED', updated_at=now(), finished_at=now()
			WHERE project_id=$1::uuid AND state IN ('RUNNING','SUPERSEDED')`, projectID)
		return err
	})
}

// ---- environment variables ----

func envContext(projectID, key string) string { return "env:" + projectID + ":" + key }

func (s *Store) UpsertEnvVar(ctx context.Context, projectID, key, value, userID string) error {
	enc, err := s.Box.Encrypt([]byte(value), envContext(projectID, key))
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO env_vars (project_id, key, value_enc, created_by)
		VALUES ($1::uuid,$2,$3,NULLIF($4,'')::uuid)
		ON CONFLICT (project_id, key) DO UPDATE SET value_enc=excluded.value_enc, updated_at=now()`,
		projectID, key, enc, userID)
	return err
}

func (s *Store) ListEnvVars(ctx context.Context, projectID string, reveal bool) ([]EnvVar, error) {
	rows, err := s.pool.Query(ctx, `SELECT key, value_enc, updated_at FROM env_vars WHERE project_id=$1::uuid ORDER BY key`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EnvVar{}
	for rows.Next() {
		var key string
		var enc []byte
		var updated time.Time
		if err := rows.Scan(&key, &enc, &updated); err != nil {
			return nil, err
		}
		v := EnvVar{Key: key, Secret: true, UpdatedAt: updated}
		if reveal {
			pt, err := s.Box.Decrypt(enc, envContext(projectID, key))
			if err != nil {
				return nil, fmt.Errorf("decrypt %s: %w", key, err)
			}
			v.Value = string(pt)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) DeleteEnvVar(ctx context.Context, projectID, key string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM env_vars WHERE project_id=$1::uuid AND key=$2`, projectID, key)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// EnvForRuntime returns the decrypted KEY=VALUE list handed to a container.
func (s *Store) EnvForRuntime(ctx context.Context, projectID string) ([]string, error) {
	vars, err := s.ListEnvVars(ctx, projectID, true)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(vars))
	for _, v := range vars {
		out = append(out, v.Key+"="+v.Value)
	}
	return out, nil
}

// ---- provider connections / webhooks ----

func (s *Store) SaveRepoConnection(ctx context.Context, orgID, login string, providerUserID int64, token string) error {
	enc, err := s.Box.Encrypt([]byte(token), "github:"+orgID)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO repository_connections (org_id, provider, account_login, provider_user_id, token_enc)
		VALUES ($1::uuid,'github',$2,$3,$4)
		ON CONFLICT (org_id, provider, provider_user_id)
		DO UPDATE SET token_enc=excluded.token_enc, account_login=excluded.account_login`,
		orgID, login, providerUserID, enc)
	return err
}

func (s *Store) GitHubToken(ctx context.Context, orgID string) (string, string, error) {
	var login string
	var enc []byte
	err := s.pool.QueryRow(ctx, `
		SELECT account_login, token_enc FROM repository_connections
		WHERE org_id=$1::uuid AND provider='github'
		ORDER BY created_at DESC LIMIT 1`, orgID).Scan(&login, &enc)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrNotFound
	}
	if err != nil {
		return "", "", err
	}
	pt, err := s.Box.Decrypt(enc, "github:"+orgID)
	if err != nil {
		return "", "", err
	}
	return login, string(pt), nil
}

// RecordWebhookDelivery returns false when this delivery id was already seen
// (GitHub retries deliveries; we must not deploy twice for one event).
func (s *Store) RecordWebhookDelivery(ctx context.Context, provider, deliveryID, event, projectID string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO webhook_deliveries (provider, delivery_id, event, project_id)
		VALUES ($1,$2,$3,NULLIF($4,'')::uuid) ON CONFLICT DO NOTHING`,
		provider, deliveryID, event, projectID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// ProjectByRepo resolves a webhook payload to a project scoped to one org. The
// webhook endpoint knows the repo id from the signed payload, never from a
// caller-supplied project id.
func (s *Store) ProjectByRepoID(ctx context.Context, repoID int64) (Project, error) {
	p, err := scanProject(s.pool.QueryRow(ctx, `SELECT `+projectColumns+`
		FROM projects p WHERE p.github_repo_id=$1 AND p.deleted_at IS NULL ORDER BY created_at LIMIT 1`, repoID), nil)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

func (s *Store) DomainPolicyExists(ctx context.Context, hostname string) (bool, error) {
	var n int64
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM projects WHERE lower(subdomain)=lower($1) AND deleted_at IS NULL`, hostname).Scan(&n)
	return n > 0, err
}

func normaliseGitURL(u string) string {
	u = strings.TrimSpace(u)
	return u
}
