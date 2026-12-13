// Package api is Dockyard's control plane HTTP surface.
package api

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dockyard/dockyard/internal/auth"
	"github.com/dockyard/dockyard/internal/config"
	"github.com/dockyard/dockyard/internal/docker"
	"github.com/dockyard/dockyard/internal/github"
	"github.com/dockyard/dockyard/internal/ratelimit"
	"github.com/dockyard/dockyard/internal/store"
)

//go:embed all:static
var staticFiles embed.FS

type Server struct {
	Cfg *config.Config
	St  *store.Store
	DK  *docker.Client
	GH  *github.Client
	Log *slog.Logger

	mux          *http.ServeMux
	limiter      *ratelimit.Limiter
	loginLimiter *ratelimit.Limiter
	started      time.Time

	// Rate-limit rejections are coalesced: a flood must not turn into one
	// database row per rejected request.
	rlMu    sync.Mutex
	rlNoted map[string]time.Time
}

func New(cfg *config.Config, st *store.Store, dk *docker.Client, log *slog.Logger) *Server {
	s := &Server{
		Cfg: cfg, St: st, DK: dk, Log: log,
		GH:      github.New(cfg.GitHubClientID, cfg.GitHubClientSecret, cfg.GitHubBaseURL, cfg.GitHubOAuthBaseURL),
		mux:     http.NewServeMux(),
		started: time.Now(),
		rlNoted: map[string]time.Time{},
		limiter: ratelimit.New(cfg.RateLimitPerMinute, time.Minute),
		// Login attempts are limited much more aggressively than normal API
		// traffic: 10 attempts / 5 minutes per IP+email pair.
		loginLimiter: ratelimit.New(10, 5*time.Minute),
	}
	s.routes()
	return s
}

func (s *Server) Handler() http.Handler {
	return s.recoverer(s.requestLogger(s.securityHeaders(s.rateLimit(s.mux))))
}

func (s *Server) routes() {
	m := s.mux

	// Public
	m.HandleFunc("GET /api/health", s.health)
	// Liveness answers for the process only. Readiness (the alias /api/health)
	// also checks PostgreSQL and Docker, so an operator or an external probe can
	// tell "the API is up" from "the platform can serve requests".
	m.HandleFunc("GET /api/health/live", s.liveness)
	m.HandleFunc("GET /api/health/ready", s.health)
	m.HandleFunc("GET /api/meta", s.meta)
	m.HandleFunc("POST /api/auth/register", s.register)
	m.HandleFunc("POST /api/auth/login", s.login)
	m.HandleFunc("POST /api/webhooks/github", s.githubWebhook)
	m.HandleFunc("GET /api/auth/github/callback", s.githubCallback)

	// Authenticated
	m.Handle("GET /api/auth/me", s.auth(s.me))
	m.Handle("GET /api/auth/github/start", s.auth(s.githubStart))
	m.Handle("POST /api/auth/logout", s.auth(s.requireCSRF(s.logout)))
	m.Handle("POST /api/auth/password", s.auth(s.requireCSRF(s.changePassword)))
	m.Handle("POST /api/auth/delete", s.auth(s.requireCSRF(s.deleteAccount)))

	m.Handle("GET /api/overview", s.auth(s.overview))
	m.Handle("GET /api/projects", s.auth(s.listProjects))
	m.Handle("POST /api/projects", s.auth(s.requireCSRF(s.createProject)))
	m.Handle("GET /api/projects/{id}", s.auth(s.getProject))
	m.Handle("PATCH /api/projects/{id}", s.auth(s.requireCSRF(s.updateProject)))
	m.Handle("DELETE /api/projects/{id}", s.auth(s.requireCSRF(s.deleteProject)))
	m.Handle("GET /api/projects/{id}/env", s.auth(s.listEnv))
	m.Handle("PUT /api/projects/{id}/env", s.auth(s.requireCSRF(s.putEnv)))
	m.Handle("DELETE /api/projects/{id}/env/{key}", s.auth(s.requireCSRF(s.deleteEnv)))
	m.Handle("GET /api/projects/{id}/deployments", s.auth(s.projectDeployments))
	m.Handle("POST /api/projects/{id}/deployments", s.auth(s.requireCSRF(s.createDeployment)))
	m.Handle("GET /api/projects/{id}/metrics", s.auth(s.projectMetrics))
	m.Handle("GET /api/projects/{id}/traffic", s.auth(s.projectTraffic))
	m.Handle("GET /api/projects/{id}/containers", s.auth(s.projectContainers))

	m.Handle("GET /api/deployments", s.auth(s.listDeployments))
	m.Handle("GET /api/deployments/{id}", s.auth(s.getDeployment))
	m.Handle("POST /api/deployments/{id}/cancel", s.auth(s.requireCSRF(s.cancelDeployment)))
	m.Handle("POST /api/deployments/{id}/rollback", s.auth(s.requireCSRF(s.rollbackDeployment)))
	m.Handle("POST /api/deployments/{id}/restart", s.auth(s.requireCSRF(s.restartDeployment)))
	m.Handle("POST /api/deployments/{id}/stop", s.auth(s.requireCSRF(s.stopDeployment)))
	m.Handle("GET /api/deployments/{id}/events", s.auth(s.deploymentEvents))
	m.Handle("GET /api/deployments/{id}/logs", s.auth(s.deploymentLogs))
	m.Handle("GET /api/deployments/{id}/logs/stream", s.auth(s.streamLogs))
	m.Handle("GET /api/deployments/{id}/metrics", s.auth(s.deploymentMetrics))
	m.Handle("GET /api/deployments/{id}/health", s.auth(s.deploymentHealth))

	// Deployment Intelligence & Recovery
	m.Handle("GET /api/deployments/{id}/intelligence", s.auth(s.deploymentIntelligence))
	m.Handle("POST /api/deployments/{id}/remediations/{rid}/approve", s.auth(s.requireCSRF(s.approveRemediation)))
	m.Handle("POST /api/deployments/{id}/remediations/{rid}/reject", s.auth(s.requireCSRF(s.rejectRemediation)))
	m.Handle("GET /api/intelligence/metrics", s.auth(s.intelligenceMetrics))

	// Immutable repair proposals: the object an operator approves.
	m.Handle("GET /api/projects/{id}/repair-proposals", s.auth(s.listRepairProposals))
	m.Handle("GET /api/repair-proposals/{id}", s.auth(s.getRepairProposal))
	m.Handle("POST /api/repair-proposals/{id}/approve", s.auth(s.requireCSRF(s.approveRepairProposal)))
	m.Handle("POST /api/repair-proposals/{id}/reject", s.auth(s.requireCSRF(s.rejectRepairProposal)))
	// Execution is a separate authority from approval: an approved
	// infrastructure proposal changes nothing until this endpoint runs.
	m.Handle("POST /api/repair-proposals/{id}/execute", s.auth(s.requireCSRF(s.executeRepairProposal)))
	m.Handle("GET /api/infrastructure/repair-proposals", s.auth(s.listInfrastructureProposals))

	// Multi-service orchestration: services, application deployments,
	// configuration history and safe Compose import.
	m.Handle("GET /api/projects/{id}/services", s.auth(s.listServices))
	m.Handle("POST /api/projects/{id}/services", s.auth(s.requireCSRF(s.createService)))
	m.Handle("GET /api/projects/{id}/configuration-history", s.auth(s.configurationHistory))
	m.Handle("POST /api/projects/{id}/configuration-promotions", s.auth(s.requireCSRF(s.promoteConfiguration)))
	m.Handle("POST /api/projects/{id}/compose/validate", s.auth(s.requireCSRF(s.validateCompose)))
	m.Handle("POST /api/projects/{id}/compose/import", s.auth(s.requireCSRF(s.importCompose)))
	m.Handle("GET /api/services/{id}", s.auth(s.getService))
	m.Handle("PATCH /api/services/{id}", s.auth(s.requireCSRF(s.patchService)))
	m.Handle("DELETE /api/services/{id}", s.auth(s.requireCSRF(s.deleteService)))
	m.Handle("GET /api/services/{id}/logs", s.auth(s.serviceLogs))
	m.Handle("GET /api/services/{id}/metrics", s.auth(s.serviceMetrics))
	m.Handle("GET /api/services/{id}/deployments", s.auth(s.serviceDeploymentHistory))

	// Managed persistent volumes. A volume is project-scoped; deletion needs the
	// volume name as confirmation and is refused while a service mounts it.
	m.Handle("GET /api/projects/{id}/volumes", s.auth(s.listProjectVolumes))
	m.Handle("POST /api/projects/{id}/volumes", s.auth(s.requireCSRF(s.createProjectVolume)))
	m.Handle("GET /api/volumes/{id}", s.auth(s.getVolume))
	m.Handle("DELETE /api/volumes/{id}", s.auth(s.requireCSRF(s.deleteVolume)))
	m.Handle("POST /api/volumes/{id}/attach", s.auth(s.requireCSRF(s.attachVolume)))
	m.Handle("POST /api/volumes/{id}/detach", s.auth(s.requireCSRF(s.detachVolume)))
	m.Handle("GET /api/deployments/{id}/services", s.auth(s.applicationDeploymentServices))

	m.Handle("GET /api/github/repos", s.auth(s.githubRepos))
	m.Handle("GET /api/github/repos/{owner}/{repo}/branches", s.auth(s.githubBranches))

	m.Handle("GET /api/security/events", s.auth(s.securityEvents))
	m.Handle("GET /api/audit-logs", s.auth(s.auditLogs))
	m.Handle("GET /api/infrastructure", s.auth(s.infrastructure))
	m.Handle("GET /api/drift", s.auth(s.drift))
	m.Handle("GET /api/reconciliation", s.auth(s.reconciliation))
	m.Handle("GET /api/system/info", s.auth(s.systemInfo))
	// One admin read for Docker, PostgreSQL, queue, worker, backup age and
	// release evidence. It contains no secret.
	m.Handle("GET /api/system/diagnostics", s.auth(s.diagnostics))
	m.Handle("POST /api/system/cleanup", s.auth(s.requireCSRF(s.cleanupOrphans)))
	// Build-cache inventory and a bounded, measured reclamation. Admin-only:
	// cache has no project ownership, so it is an installation-level action.
	m.Handle("GET /api/system/build-cache", s.auth(s.buildCache))
	m.Handle("POST /api/system/build-cache/reclaim", s.auth(s.requireCSRF(s.reclaimBuildCache)))

	// Static dashboard (SPA fallback, never intercepts /api/)
	m.Handle("/", s.staticHandler())
}

func (s *Server) staticHandler() http.Handler {
	sub, err := fs.Sub(staticFiles, "static")
	if err != nil {
		panic(err)
	}
	fileServer := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			notFound(w, "route_not_found", "no such API route")
			return
		}
		// The SPA fallback exists for client-side routes a browser navigates to
		// with GET. A POST to an unimplemented path (for example /graphql) must
		// not answer 200 with HTML, which would look like a supported endpoint.
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			notFound(w, "route_not_found", "no such route")
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/")
		if path != "" {
			if _, err := fs.Stat(sub, path); err == nil {
				fileServer.ServeHTTP(w, r)
				return
			}
		}
		// Client-side routing: serve index.html for unknown non-asset paths.
		index, err := fs.ReadFile(sub, "index.html")
		if err != nil {
			http.Error(w, "dashboard was not built; run scripts/build-web.sh", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(index)
	})
}

// ---- middleware ----

type ctxKey int

const (
	ctxUser ctxKey = iota
	ctxSession
	ctxCSRF
)

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(s.Cfg.SessionCookie)
		if err != nil || cookie.Value == "" {
			unauthorized(w, "authentication required")
			return
		}
		user, sessionID, csrf, err := s.St.SessionUser(r.Context(), auth.TokenHash(cookie.Value))
		if err != nil {
			clearSessionCookie(w, s.Cfg)
			unauthorized(w, "session expired or invalid")
			return
		}
		s.St.TouchSession(r.Context(), sessionID)
		ctx := context.WithValue(r.Context(), ctxUser, user)
		ctx = context.WithValue(ctx, ctxSession, sessionID)
		ctx = context.WithValue(ctx, ctxCSRF, csrf)
		next(w, r.WithContext(ctx))
	}
}

func (s *Server) requireCSRF(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		expected, _ := r.Context().Value(ctxCSRF).(string)
		got := r.Header.Get("X-CSRF-Token")
		if expected == "" || !auth.SafeEqual(expected, got) {
			s.St.SecurityEvent(r.Context(), "csrf_rejected", "warning", userID(r), "", clientIP(r),
				map[string]any{"path": r.URL.Path, "method": r.Method})
			forbidden(w, "csfr_failed", "CSRF token missing or invalid")
			return
		}
		// Defence in depth: when a browser sends Origin, it must be this host.
		if origin := r.Header.Get("Origin"); origin != "" {
			host := hostOnly(origin)
			if host != r.Host && host != s.Cfg.PublicHost && !strings.HasSuffix(host, "."+s.Cfg.PublicHost) {
				if !(strings.HasPrefix(host, "127.0.0.1") || strings.HasPrefix(host, "localhost")) {
					forbidden(w, "origin_rejected", "cross-origin mutation rejected")
					return
				}
			}
		}
		next(w, r)
	}
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Permissions-Policy", "geolocation=(), microphone=(), camera=()")
		h.Set("Content-Security-Policy",
			"default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; "+
				"connect-src 'self'; font-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		if s.Cfg.CookieSecure {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) rateLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		key := clientIP(r)
		if !s.limiter.Allow(key) {
			w.Header().Set("Retry-After", strconv.Itoa(int(s.limiter.RetryAfter(key).Seconds())+1))
			if s.noteRateLimit(key + "|" + r.URL.Path) {
				s.St.SecurityEvent(r.Context(), "rate_limit_exceeded", "warning", "", "", key,
					map[string]any{"path": r.URL.Path, "coalesced_window": "60s"})
			}
			writeError(w, http.StatusTooManyRequests, "rate_limited", "too many requests; slow down")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// noteRateLimit reports whether this rejection should be persisted. The first
// rejection of a key/path within a minute is recorded; the rest are counted by
// the limiter but do not amplify into unbounded database writes.
func (s *Server) noteRateLimit(key string) bool {
	now := time.Now()
	s.rlMu.Lock()
	defer s.rlMu.Unlock()
	if last, ok := s.rlNoted[key]; ok && now.Sub(last) < time.Minute {
		return false
	}
	if len(s.rlNoted) > 1024 {
		for k, t := range s.rlNoted {
			if now.Sub(t) > 10*time.Minute {
				delete(s.rlNoted, k)
			}
		}
	}
	s.rlNoted[key] = now
	return true
}

func (s *Server) requestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		reqID := requestID()
		w.Header().Set("X-Request-ID", reqID)
		rec := &statusRecorder{ResponseWriter: w, status: 200}
		next.ServeHTTP(rec, r)
		s.Log.Info("http_request",
			"request_id", reqID,
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"bytes", rec.written,
			"duration_ms", time.Since(started).Milliseconds(),
			"ip", clientIP(r),
			"user_id", userID(r),
		)
	})
}

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				s.Log.Error("panic in handler", "path", r.URL.Path, "panic", rec)
				writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status  int
	written int64
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	n, err := r.ResponseWriter.Write(b)
	r.written += int64(n)
	return n, err
}

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// ---- helpers ----

func user(r *http.Request) store.User {
	u, _ := r.Context().Value(ctxUser).(store.User)
	return u
}

func userID(r *http.Request) string { return user(r).ID }

func sessionID(r *http.Request) string {
	v, _ := r.Context().Value(ctxSession).(string)
	return v
}

func csrfToken(r *http.Request) string {
	v, _ := r.Context().Value(ctxCSRF).(string)
	return v
}

// clientIP returns the socket peer address. Forwarding headers are deliberately
// ignored: Dockyard has no trusted proxy in front of the API, so X-Forwarded-For
// from a client is attacker-controlled data, not identity.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func hostOnly(raw string) string {
	raw = strings.TrimSpace(raw)
	if i := strings.Index(raw, "://"); i >= 0 {
		raw = raw[i+3:]
	}
	if i := strings.IndexAny(raw, "/"); i >= 0 {
		raw = raw[:i]
	}
	return raw
}

func requestID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "unknown"
	}
	return hex.EncodeToString(b)
}

func (s *Server) orgFor(r *http.Request) (string, string, error) {
	orgs, err := s.St.OrgsForUser(r.Context(), userID(r))
	if err != nil {
		return "", "", err
	}
	if len(orgs) == 0 {
		return "", "", store.ErrForbidden
	}
	want := r.Header.Get("X-Dockyard-Org")
	if want != "" {
		for _, o := range orgs {
			if o.ID == want {
				return o.ID, o.Role, nil
			}
		}
		return "", "", store.ErrForbidden
	}
	return orgs[0].ID, orgs[0].Role, nil
}

func (s *Server) requireWriter(r *http.Request) (string, string, error) {
	orgID, role, err := s.orgFor(r)
	if err != nil {
		return "", "", err
	}
	if role == "viewer" {
		return "", "", store.ErrForbidden
	}
	return orgID, role, nil
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) error {
	if maxBytes <= 0 {
		maxBytes = 1 << 20
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	// Reject trailing data so two JSON objects in one body cannot be smuggled.
	if dec.More() {
		return errors.New("request body must contain exactly one JSON object")
	}
	return nil
}

var _ = runtime.Version
