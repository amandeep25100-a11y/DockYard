package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ---- users, orgs, sessions ----

// CreateUser creates the account and a personal organization atomically: an
// account with no organization could not own projects, so we never create one.
func (s *Store) CreateUser(ctx context.Context, email, username, displayName, passwordHash string) (User, Org, error) {
	var u User
	var o Org
	err := s.withTx(ctx, func(tx pgx.Tx) error {
		var userID string
		err := tx.QueryRow(ctx, `
			INSERT INTO users (email, username, display_name, password_hash, is_admin)
			VALUES ($1, $2, $3, $4, NOT EXISTS (SELECT 1 FROM users))
			RETURNING id::text, is_admin, created_at`, email, username, displayName, passwordHash).Scan(&userID, &u.IsAdmin, &u.CreatedAt)
		if err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("%w: email or username already registered", ErrConflict)
			}
			return err
		}
		oName := displayName + "'s workspace"
		if oName == "'s workspace" {
			oName = username + "'s workspace"
		}
		var orgID string
		slug := slugify(username) + "-workspace"
		if err := tx.QueryRow(ctx, `
			INSERT INTO organizations (name, slug) VALUES ($1, $2) RETURNING id::text, created_at`,
			oName, slug).Scan(&orgID, &o.CreatedAt); err != nil {
			if isUniqueViolation(err) {
				slug = slug + "-" + userID[:8]
				if err := tx.QueryRow(ctx, `INSERT INTO organizations (name, slug) VALUES ($1,$2) RETURNING id::text`,
					oName, slug).Scan(&orgID); err != nil {
					return err
				}
			} else {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO organization_members (org_id, user_id, role) VALUES ($1,$2,'owner')`, orgID, userID); err != nil {
			return err
		}
		u.ID, u.Email, u.Username, u.DisplayName = userID, email, username, displayName
		o.ID, o.Name, o.Slug, o.Role = orgID, oName, slug, "owner"
		return nil
	})
	return u, o, err
}

func (s *Store) CredentialsByEmail(ctx context.Context, email string) (User, string, error) {
	var u User
	var hash string
	err := s.pool.QueryRow(ctx, `
		SELECT id::text, email, username, display_name, is_admin, created_at, password_hash
		FROM users WHERE lower(email)=lower($1)`, email).
		Scan(&u.ID, &u.Email, &u.Username, &u.DisplayName, &u.IsAdmin, &u.CreatedAt, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return u, "", ErrNotFound
	}
	return u, hash, err
}

func (s *Store) UserByID(ctx context.Context, id string) (User, error) {
	var u User
	err := s.pool.QueryRow(ctx, `
		SELECT id::text, email, username, display_name, is_admin, created_at
		FROM users WHERE id=$1::uuid`, id).
		Scan(&u.ID, &u.Email, &u.Username, &u.DisplayName, &u.IsAdmin, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return u, ErrNotFound
	}
	return u, err
}

func (s *Store) UserCount(ctx context.Context) (int64, error) {
	return s.scalar(ctx, `SELECT count(*) FROM users`)
}

// UpdatePassword rotates the password hash and revokes every existing session
// except the caller's, so a stolen session cannot survive a password change.
func (s *Store) UpdatePassword(ctx context.Context, userID, hash, keepSessionID string) error {
	return s.withTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE users SET password_hash=$1, updated_at=now() WHERE id=$2::uuid`, hash, userID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM sessions WHERE user_id=$1::uuid AND id::text <> $2`, userID, keepSessionID)
		return err
	})
}

func (s *Store) OrgsForUser(ctx context.Context, userID string) ([]Org, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT o.id::text, o.name, o.slug, m.role
		FROM organization_members m JOIN organizations o ON o.id=m.org_id
		WHERE m.user_id=$1::uuid ORDER BY o.created_at`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Org
	for rows.Next() {
		var o Org
		if err := rows.Scan(&o.ID, &o.Name, &o.Slug, &o.Role); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// RoleInOrg returns the caller's role or ErrForbidden. Every project query is
// gated through membership, which is Dockyard's tenant boundary.
func (s *Store) RoleInOrg(ctx context.Context, userID, orgID string) (string, error) {
	var role string
	err := s.pool.QueryRow(ctx, `SELECT role FROM organization_members WHERE user_id=$1::uuid AND org_id=$2::uuid`, userID, orgID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrForbidden
	}
	return role, err
}

func (s *Store) CreateSession(ctx context.Context, userID string, tokenHash []byte, csrfToken string, ttl time.Duration, ip, ua string) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO sessions (id, user_id, token_hash, csrf_token, expires_at, ip, user_agent)
		VALUES (gen_random_uuid(), $1::uuid, $2, $3, now() + $4::interval, $5, $6)`,
		userID, tokenHash, csrfToken, ttl.String(), ip, truncate(ua, 300))
	return err
}

// SessionUser resolves a session token hash to its user, rejecting expired
// sessions in the query so an expired row can never authenticate.
func (s *Store) SessionUser(ctx context.Context, tokenHash []byte) (User, string, string, error) {
	var u User
	var sessionID, csrf string
	err := s.pool.QueryRow(ctx, `
		SELECT s.id::text, u.id::text, u.email, u.username, u.display_name, u.is_admin, u.created_at, s.csrf_token
		FROM sessions s JOIN users u ON u.id=s.user_id
		WHERE s.token_hash=$1 AND s.expires_at > now()`, tokenHash).
		Scan(&sessionID, &u.ID, &u.Email, &u.Username, &u.DisplayName, &u.IsAdmin, &u.CreatedAt, &csrf)
	if errors.Is(err, pgx.ErrNoRows) {
		return u, "", "", ErrNotFound
	}
	return u, sessionID, csrf, err
}

func (s *Store) TouchSession(ctx context.Context, sessionID string) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, _ = s.pool.Exec(ctx, `UPDATE sessions SET last_seen_at=now() WHERE id=$1::uuid`, sessionID)
}

func (s *Store) DeleteSession(ctx context.Context, tokenHash []byte) error {
	return s.exec(ctx, `DELETE FROM sessions WHERE token_hash=$1`, tokenHash)
}

func (s *Store) PurgeExpiredSessions(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE expires_at < now() - interval '1 day'`)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// DeleteAccount removes the user, their sessions and their personal orgs. The
// caller must confirm the account by re-authenticating.
func (s *Store) DeleteAccount(ctx context.Context, userID string) error {
	return s.withTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			DELETE FROM organizations o
			WHERE o.id IN (SELECT org_id FROM organization_members WHERE user_id=$1::uuid)
			  AND NOT EXISTS (
				SELECT 1 FROM organization_members m
				WHERE m.org_id=o.id AND m.user_id <> $1::uuid)`, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM organization_members WHERE user_id=$1::uuid`, userID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM users WHERE id=$1::uuid`, userID)
		return err
	})
}

// ---- audit / security ----

func (s *Store) Audit(ctx context.Context, orgID, userID, action, targetType, targetID string, meta map[string]any, ip string) {
	if meta == nil {
		meta = map[string]any{}
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO audit_logs (org_id, actor_user_id, action, target_type, target_id, metadata, ip)
		VALUES (NULLIF($1,'')::uuid, NULLIF($2,'')::uuid, $3, $4, $5, $6, $7)`,
		orgID, userID, action, targetType, targetID, meta, ip)
	if err != nil && s.Log != nil {
		s.Log.Warn("audit write failed", "action", action, "error", err)
	}
}

func (s *Store) SecurityEvent(ctx context.Context, kind, severity, userID, orgID, ip string, detail map[string]any) {
	if detail == nil {
		detail = map[string]any{}
	}
	if severity != "info" && severity != "warning" {
		severity = "critical"
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO security_events (kind, severity, user_id, org_id, ip, detail)
		VALUES ($1,$2,NULLIF($3,'')::uuid,NULLIF($4,'')::uuid,$5,$6)`,
		kind, severity, userID, orgID, ip, detail)
	if err != nil && s.Log != nil {
		s.Log.Warn("security event write failed", "kind", kind, "error", err)
	}
}

func (s *Store) ListSecurityEvents(ctx context.Context, limit int) ([]SecurityEvent, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, kind, severity, COALESCE(user_id::text,''), ip, detail, created_at
		FROM security_events ORDER BY id DESC LIMIT $1`, clamp(limit, 1, 200))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SecurityEvent{}
	for rows.Next() {
		var e SecurityEvent
		var uid string
		if err := rows.Scan(&e.ID, &e.Kind, &e.Severity, &uid, &e.IP, &e.Detail, &e.CreatedAt); err != nil {
			return nil, err
		}
		if uid != "" {
			e.UserID = &uid
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) ListSecurityEventsForOrg(ctx context.Context, orgID string, limit int) ([]SecurityEvent, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, kind, severity, COALESCE(user_id::text,''), ip, detail, created_at
		FROM security_events WHERE org_id=$1::uuid ORDER BY id DESC LIMIT $2`, orgID, clamp(limit, 1, 200))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SecurityEvent{}
	for rows.Next() {
		var e SecurityEvent
		var uid string
		if err := rows.Scan(&e.ID, &e.Kind, &e.Severity, &uid, &e.IP, &e.Detail, &e.CreatedAt); err != nil {
			return nil, err
		}
		if uid != "" {
			e.UserID = &uid
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) ListAuditLogs(ctx context.Context, orgID string, limit int) ([]AuditLog, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT a.id, COALESCE(u.email,'system'), a.action, a.target_type, a.target_id, a.metadata, a.ip, a.created_at
		FROM audit_logs a LEFT JOIN users u ON u.id=a.actor_user_id
		WHERE a.org_id=$1::uuid ORDER BY a.id DESC LIMIT $2`, orgID, clamp(limit, 1, 200))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuditLog{}
	for rows.Next() {
		var a AuditLog
		if err := rows.Scan(&a.ID, &a.ActorEmail, &a.Action, &a.TargetType, &a.TargetID, &a.Metadata, &a.IP, &a.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func isUniqueViolation(err error) bool {
	return err != nil && (contains(err.Error(), "duplicate key") || contains(err.Error(), "unique constraint"))
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func slugify(s string) string {
	out := make([]rune, 0, len(s))
	dash := false
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			out = append(out, r)
			dash = false
		case r >= 'A' && r <= 'Z':
			out = append(out, r+32)
			dash = false
		default:
			if !dash && len(out) > 0 {
				out = append(out, '-')
				dash = true
			}
		}
	}
	for len(out) > 0 && out[len(out)-1] == '-' {
		out = out[:len(out)-1]
	}
	if len(out) == 0 {
		return "workspace"
	}
	if len(out) > 30 {
		out = out[:30]
	}
	return string(out)
}
