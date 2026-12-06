package api

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/dockyard/dockyard/internal/auth"
	"github.com/dockyard/dockyard/internal/github"
	"github.com/dockyard/dockyard/internal/store"
)

const oauthCookie = "dockyard_oauth_state"

func (s *Server) githubStart(w http.ResponseWriter, r *http.Request) {
	orgID, _, err := s.orgFor(r)
	if err != nil {
		forbidden(w, "forbidden", "no workspace available for this account")
		return
	}
	if !s.GH.Configured() {
		writeError(w, http.StatusServiceUnavailable, "github_not_configured",
			"GitHub OAuth is not configured on this instance (set GITHUB_CLIENT_ID and GITHUB_CLIENT_SECRET)")
		return
	}
	state, err := auth.NewToken(32)
	if err != nil {
		serverError(w, "could not start OAuth flow")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: oauthCookie, Value: state + ":" + orgID, Path: "/api/auth/github",
		HttpOnly: true, Secure: s.Cfg.CookieSecure, SameSite: http.SameSiteLaxMode,
		MaxAge: 600,
	})
	redirect := s.Cfg.APIBaseURL + "/api/auth/github/callback"
	http.Redirect(w, r, s.GH.AuthURL(state, redirect), http.StatusFound)
}

func (s *Server) githubCallback(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie(oauthCookie)
	if err != nil {
		forbidden(w, "oauth_state_missing", "OAuth state cookie is missing; restart the GitHub connection flow")
		return
	}
	parts := strings.SplitN(cookie.Value, ":", 2)
	state := r.URL.Query().Get("state")
	if len(parts) != 2 || !auth.SafeEqual(parts[0], state) {
		s.St.SecurityEvent(r.Context(), "oauth_state_mismatch", "critical", "", "", clientIP(r), nil)
		forbidden(w, "oauth_state_invalid", "OAuth state did not match; the flow was rejected")
		return
	}
	orgID := parts[1]
	code := r.URL.Query().Get("code")
	if code == "" {
		badRequest(w, "oauth_code_missing", "GitHub did not return an authorization code")
		return
	}
	redirect := s.Cfg.APIBaseURL + "/api/auth/github/callback"
	token, err := s.GH.ExchangeCode(r.Context(), code, redirect)
	if err != nil {
		s.St.SecurityEvent(r.Context(), "oauth_exchange_failed", "warning", "", orgID, clientIP(r),
			map[string]any{"error": err.Error()})
		writeError(w, http.StatusBadGateway, "oauth_failed", "GitHub authorization failed")
		return
	}
	acct, err := s.GH.Account(r.Context(), token)
	if err != nil {
		writeError(w, http.StatusBadGateway, "oauth_failed", "could not read the GitHub account")
		return
	}
	// Identity is keyed on the immutable numeric GitHub user id. The email claim
	// is never used for linking: it is optional and unverified in GitHub's API.
	if err := s.St.SaveRepoConnection(r.Context(), orgID, acct.Login, acct.ID, token); err != nil {
		serverErr(w, s.Log, "save github connection", err)
		return
	}
	s.St.Audit(r.Context(), orgID, "", "github.connected", "org", orgID,
		map[string]any{"github_login": acct.Login, "github_user_id": acct.ID}, clientIP(r))
	http.SetCookie(w, &http.Cookie{Name: oauthCookie, Value: "", Path: "/api/auth/github",
		HttpOnly: true, MaxAge: -1, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, "/#/settings?github=connected", http.StatusFound)
}

func (s *Server) githubRepos(w http.ResponseWriter, r *http.Request) {
	orgID, _, err := s.orgFor(r)
	if err != nil {
		forbidden(w, "forbidden", "no workspace available for this account")
		return
	}
	if !s.GH.Configured() {
		writeError(w, http.StatusServiceUnavailable, "github_not_configured",
			"GitHub OAuth is not configured on this instance")
		return
	}
	login, token, err := s.St.GitHubToken(r.Context(), orgID)
	if err != nil {
		writeError(w, http.StatusConflict, "github_not_connected",
			"connect a GitHub account before listing repositories")
		return
	}
	repos, err := s.GH.ListRepos(r.Context(), token)
	if err != nil {
		writeError(w, http.StatusBadGateway, "github_api_error", "GitHub rejected the repository listing request")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"account": login, "repositories": repos})
}

func (s *Server) githubBranches(w http.ResponseWriter, r *http.Request) {
	orgID, _, err := s.orgFor(r)
	if err != nil {
		forbidden(w, "forbidden", "no workspace available for this account")
		return
	}
	_, token, err := s.St.GitHubToken(r.Context(), orgID)
	if err != nil {
		writeError(w, http.StatusConflict, "github_not_connected", "connect a GitHub account first")
		return
	}
	branches, err := s.GH.Branches(r.Context(), token, r.PathValue("owner"), r.PathValue("repo"))
	if err != nil {
		writeError(w, http.StatusBadGateway, "github_api_error", "could not list branches")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"branches": branches})
}

// githubWebhook authenticates with HMAC, not with a session. Every accepted
// delivery id is stored so a replay cannot trigger a second deployment.
func (s *Server) githubWebhook(w http.ResponseWriter, r *http.Request) {
	if s.Cfg.GitHubWebhookSecret == "" {
		writeError(w, http.StatusServiceUnavailable, "webhook_not_configured",
			"GITHUB_WEBHOOK_SECRET is not configured; webhook deliveries are rejected")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 5<<20))
	if err != nil {
		badRequest(w, "invalid_body", "could not read webhook body")
		return
	}
	if !github.VerifySignature(s.Cfg.GitHubWebhookSecret, body, r.Header.Get("X-Hub-Signature-256")) {
		s.St.SecurityEvent(r.Context(), "webhook_signature_invalid", "critical", "", "", clientIP(r),
			map[string]any{"delivery": r.Header.Get("X-GitHub-Delivery")})
		writeError(w, http.StatusUnauthorized, "invalid_signature", "webhook signature verification failed")
		return
	}
	event := r.Header.Get("X-GitHub-Event")
	delivery := strings.TrimSpace(r.Header.Get("X-GitHub-Delivery"))
	if delivery == "" {
		badRequest(w, "missing_delivery_id", "X-GitHub-Delivery header is required for replay protection")
		return
	}
	if event == "ping" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "event": "ping"})
		return
	}
	if event != "push" {
		writeJSON(w, http.StatusOK, map[string]any{"ignored": true, "reason": "event " + event + " is not handled"})
		return
	}
	push, err := github.ParsePush(body)
	if err != nil {
		badRequest(w, "invalid_payload", err.Error())
		return
	}
	if push.Deleted || push.After == "" || strings.Trim(push.After, "0") == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ignored": true, "reason": "branch deletion or empty commit"})
		return
	}
	project, err := s.St.ProjectByRepoID(r.Context(), push.Repository.ID)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ignored": true, "reason": "no project tracks this repository"})
		return
	}
	if project.RepoBranch != push.Branch() {
		writeJSON(w, http.StatusOK, map[string]any{"ignored": true,
			"reason": "push is to " + push.Branch() + ", project tracks " + project.RepoBranch})
		return
	}
	first, err := s.St.RecordWebhookDelivery(r.Context(), "github", delivery, event, project.ID)
	if err != nil {
		serverErr(w, s.Log, "record webhook", err)
		return
	}
	if !first {
		writeJSON(w, http.StatusOK, map[string]any{"duplicate": true, "delivery": delivery})
		return
	}
	dep, err := s.St.CreateDeployment(r.Context(), store.CreateDeploymentInput{
		Project:        project,
		Trigger:        "webhook",
		Ref:            push.Branch(),
		IdempotencyKey: "webhook:" + delivery,
		BuildConfig:    project.BuildConfig,
	})
	if err != nil && !errors.Is(err, store.ErrConflict) {
		serverErr(w, s.Log, "create webhook deployment", err)
		return
	}
	s.St.Audit(r.Context(), project.OrgID, "", "deployment.webhook", "deployment", dep.ID,
		map[string]any{"delivery": delivery, "repo": push.Repository.FullName, "branch": push.Branch()}, clientIP(r))
	writeJSON(w, http.StatusAccepted, map[string]any{
		"accepted": true, "deployment_id": dep.ID, "project": project.Slug,
		"commit": push.After, "delivery": delivery,
	})
}
