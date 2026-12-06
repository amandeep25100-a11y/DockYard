package api

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/dockyard/dockyard/internal/auth"
	"github.com/dockyard/dockyard/internal/config"
	"github.com/dockyard/dockyard/internal/store"
)

type sessionPayload struct {
	User  store.User  `json:"user"`
	Orgs  []store.Org `json:"orgs"`
	Org   *store.Org  `json:"org"`
	CSRF  string      `json:"csrf_token"`
	Setup bool        `json:"first_run,omitempty"`
}

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email       string `json:"email"`
		Username    string `json:"username"`
		Password    string `json:"password"`
		DisplayName string `json:"display_name"`
	}
	if err := decodeJSON(w, r, &body, 64<<10); err != nil {
		badRequest(w, "invalid_body", err.Error())
		return
	}
	count, err := s.St.UserCount(r.Context())
	if err != nil {
		serverError(w, "could not check accounts")
		return
	}
	// Secure default: the first account is the operator. Further public
	// registration is disabled unless explicitly enabled.
	if count > 0 && !envBool("DOCKYARD_ALLOW_REGISTRATION") {
		forbidden(w, "registration_closed", "registration is closed on this instance")
		return
	}
	email, err := auth.NormalizeEmail(body.Email)
	if err != nil {
		badRequest(w, "invalid_email", err.Error())
		return
	}
	username, err := auth.NormalizeUsername(body.Username)
	if err != nil {
		badRequest(w, "invalid_username", err.Error())
		return
	}
	display := strings.TrimSpace(body.DisplayName)
	if display == "" {
		display = username
	}
	if len([]rune(display)) > 80 {
		badRequest(w, "invalid_display_name", "display name must be at most 80 characters")
		return
	}
	hash, err := auth.HashPassword(body.Password)
	if err != nil {
		badRequest(w, "weak_password", err.Error())
		return
	}
	u, org, err := s.St.CreateUser(r.Context(), email, username, display, hash)
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			conflict(w, "account_exists", "an account with that email or username already exists")
			return
		}
		serverError(w, "could not create account")
		return
	}
	s.St.Audit(r.Context(), org.ID, u.ID, "account.registered", "user", u.ID, nil, clientIP(r))
	s.startSession(w, r, u)
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := decodeJSON(w, r, &body, 16<<10); err != nil {
		badRequest(w, "invalid_body", err.Error())
		return
	}
	email, err := auth.NormalizeEmail(body.Email)
	if err != nil {
		badRequest(w, "invalid_email", "invalid email or password")
		return
	}
	key := clientIP(r) + "|" + email
	if !s.loginLimiter.Allow(key) {
		if s.noteRateLimit("login|" + key) {
			s.St.SecurityEvent(r.Context(), "login_rate_limited", "warning", "", "", clientIP(r),
				map[string]any{"email": email, "coalesced_window": "60s"})
		}
		w.Header().Set("Retry-After", fmt.Sprint(int(s.loginLimiter.RetryAfter(key).Seconds())+1))
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many login attempts; try again later")
		return
	}

	u, hash, err := s.St.CredentialsByEmail(r.Context(), email)
	if err != nil {
		// Verify against a dummy hash so an unknown account costs the same time
		// as a wrong password, and answer identically.
		auth.VerifyPassword(auth.DummyHash, body.Password)
		s.St.SecurityEvent(r.Context(), "login_failed", "info", "", "", clientIP(r),
			map[string]any{"email": email, "reason": "unknown_account"})
		unauthorized(w, "invalid email or password")
		return
	}
	if !auth.VerifyPassword(hash, body.Password) {
		s.St.SecurityEvent(r.Context(), "login_failed", "info", u.ID, "", clientIP(r),
			map[string]any{"reason": "bad_password"})
		unauthorized(w, "invalid email or password")
		return
	}
	s.loginLimiter.Reset(key)
	s.St.Audit(r.Context(), "", u.ID, "account.login", "user", u.ID, nil, clientIP(r))
	s.startSession(w, r, u)
}

func (s *Server) startSession(w http.ResponseWriter, r *http.Request, u store.User) {
	token, err := auth.NewToken(32)
	if err != nil {
		serverError(w, "could not create session")
		return
	}
	csrf, err := auth.NewToken(32)
	if err != nil {
		serverError(w, "could not create session")
		return
	}
	err = s.St.CreateSession(r.Context(), u.ID, auth.TokenHash(token), csrf,
		s.Cfg.SessionTTL, clientIP(r), r.UserAgent())
	if err != nil {
		serverError(w, "could not create session")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     s.Cfg.SessionCookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.Cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(s.Cfg.SessionTTL.Seconds()),
	})
	orgs, _ := s.St.OrgsForUser(r.Context(), u.ID)
	payload := sessionPayload{User: u, Orgs: orgs, CSRF: csrf}
	if len(orgs) > 0 {
		payload.Org = &orgs[0]
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	u := user(r)
	orgs, err := s.St.OrgsForUser(r.Context(), u.ID)
	if err != nil {
		serverError(w, "could not load organizations")
		return
	}
	payload := sessionPayload{User: u, Orgs: orgs, CSRF: csrfToken(r)}
	if len(orgs) > 0 {
		org := orgs[0]
		if want := r.Header.Get("X-Dockyard-Org"); want != "" {
			for _, o := range orgs {
				if o.ID == want {
					org = o
					break
				}
			}
		}
		payload.Org = &org
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie(s.Cfg.SessionCookie)
	if err == nil {
		_ = s.St.DeleteSession(r.Context(), auth.TokenHash(cookie.Value))
	}
	clearSessionCookie(w, s.Cfg)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := decodeJSON(w, r, &body, 16<<10); err != nil {
		badRequest(w, "invalid_body", err.Error())
		return
	}
	u := user(r)
	_, hash, err := s.St.CredentialsByEmail(r.Context(), u.Email)
	if err != nil || !auth.VerifyPassword(hash, body.CurrentPassword) {
		s.St.SecurityEvent(r.Context(), "password_change_failed", "warning", u.ID, "", clientIP(r), nil)
		unauthorized(w, "current password is incorrect")
		return
	}
	newHash, err := auth.HashPassword(body.NewPassword)
	if err != nil {
		badRequest(w, "weak_password", err.Error())
		return
	}
	if err := s.St.UpdatePassword(r.Context(), u.ID, newHash, sessionID(r)); err != nil {
		serverError(w, "could not update password")
		return
	}
	s.St.Audit(r.Context(), "", u.ID, "account.password_changed", "user", u.ID, nil, clientIP(r))
	w.WriteHeader(http.StatusNoContent)
}

// deleteAccount implements the data-deletion requirement: it re-authenticates,
// removes the user, their sessions and personal organizations, and reports
// exactly what happened. Backups are not touched and that is stated to the user.
func (s *Server) deleteAccount(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Password string `json:"password"`
		Confirm  string `json:"confirm"`
	}
	if err := decodeJSON(w, r, &body, 16<<10); err != nil {
		badRequest(w, "invalid_body", err.Error())
		return
	}
	if body.Confirm != "DELETE" {
		badRequest(w, "confirmation_required", `type "DELETE" to confirm account deletion`)
		return
	}
	u := user(r)
	_, hash, err := s.St.CredentialsByEmail(r.Context(), u.Email)
	if err != nil || !auth.VerifyPassword(hash, body.Password) {
		unauthorized(w, "password is incorrect")
		return
	}
	orgs, _ := s.St.OrgsForUser(r.Context(), u.ID)
	if err := s.St.DeleteAccount(r.Context(), u.ID); err != nil {
		serverError(w, "could not delete account")
		return
	}
	clearSessionCookie(w, s.Cfg)
	for _, o := range orgs {
		s.St.Audit(r.Context(), o.ID, "", "account.deleted", "user", u.ID, nil, clientIP(r))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted": true,
		"detail": "Account, sessions and organizations owned solely by this account were deleted. " +
			"Container and deployment records belonging to deleted personal projects were removed by cascade. " +
			"Database backups are retained according to the operator's backup policy.",
	})
}

func clearSessionCookie(w http.ResponseWriter, cfg *config.Config) {
	http.SetCookie(w, &http.Cookie{
		Name: cfg.SessionCookie, Value: "", Path: "/", HttpOnly: true,
		Secure: cfg.CookieSecure, SameSite: http.SameSiteLaxMode, MaxAge: -1,
	})
}

func envBool(key string) bool {
	v := strings.TrimSpace(os.Getenv(key))
	return strings.EqualFold(v, "true") || v == "1"
}
