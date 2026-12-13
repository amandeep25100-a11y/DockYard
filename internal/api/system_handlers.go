package api

import (
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/dockyard/dockyard/internal/store"
)

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	status := map[string]any{"status": "ok"}
	code := http.StatusOK
	dbCtx, cancel := contextWithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := s.St.Pool().Ping(dbCtx); err != nil {
		status["database"] = "unreachable"
		status["status"] = "degraded"
		code = http.StatusServiceUnavailable
	} else {
		status["database"] = "ok"
	}
	dockerCtx, cancel2 := contextWithTimeout(ctx, 3*time.Second)
	defer cancel2()
	if err := s.DK.Ping(dockerCtx); err != nil {
		status["docker"] = "unreachable"
		status["status"] = "degraded"
		if code == http.StatusOK {
			code = http.StatusServiceUnavailable
		}
	} else {
		status["docker"] = "ok"
		status["docker_api"] = s.DK.Version()
	}
	writeJSON(w, code, status)
}

// liveness reports that the API process can answer. It deliberately does not
// touch PostgreSQL or Docker: a dependency outage must not make an orchestrator
// restart a healthy process.
func (s *Server) liveness(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":         "ok",
		"uptime_seconds": int(time.Since(s.started).Seconds()),
	})
}

func (s *Server) meta(w http.ResponseWriter, r *http.Request) {
	count, _ := s.St.UserCount(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"product":             "Dockyard",
		"tagline":             "Ship applications. Own your infrastructure.",
		"version":             s.version(),
		"github_configured":   s.GH.Configured(),
		"webhooks_configured": s.Cfg.GitHubWebhookSecret != "",
		"registration_open":   count == 0 || envBool("DOCKYARD_ALLOW_REGISTRATION"),
		"first_run":           count == 0,
		"public_host":         s.Cfg.PublicHost,
		"proxy_port":          s.Cfg.ProxyPort,
		"local_only_domain":   s.Cfg.LocalOnlyDomain(),
		"tls":                 false,
		"tls_note":            "Dockyard terminates plain HTTP here; put a TLS terminator in front for public hosts.",
	})
}

func (s *Server) version() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		v := info.Main.Version
		if v == "" || v == "(devel)" {
			for _, setting := range info.Settings {
				if setting.Key == "vcs.revision" && len(setting.Value) >= 7 {
					return "dev+" + setting.Value[:7]
				}
			}
			return "dev"
		}
		return v
	}
	return "dev"
}

func (s *Server) overview(w http.ResponseWriter, r *http.Request) {
	orgID, _, err := s.orgFor(r)
	if err != nil {
		forbidden(w, "forbidden", "no workspace available for this account")
		return
	}
	ov, err := s.St.OverviewForOrg(r.Context(), orgID)
	if err != nil {
		serverErr(w, s.Log, "overview", err)
		return
	}
	ov.Traffic.WindowStart = time.Now().Add(-time.Hour)
	ov.MetricIntervalS = int(s.Cfg.MetricsInterval.Seconds())
	writeJSON(w, http.StatusOK, ov)
}

func (s *Server) infrastructure(w http.ResponseWriter, r *http.Request) {
	orgID, _, err := s.orgFor(r)
	if err != nil {
		forbidden(w, "forbidden", "no workspace available for this account")
		return
	}
	containers, err := s.St.LiveContainers(r.Context(), orgID)
	if err != nil {
		serverErr(w, s.Log, "list containers", err)
		return
	}
	ids := make([]string, 0, len(containers))
	for _, c := range containers {
		ids = append(ids, c.DeploymentID)
	}
	metrics, _ := s.St.LatestMetrics(r.Context(), ids)
	workers, _ := s.St.WorkerPresence(r.Context())
	queue, _ := s.St.QueueDepth(r.Context())
	drift, _ := s.St.OpenDrifts(r.Context(), orgID, 50)
	disk := diskUsage("/")
	active, _ := s.St.ActiveJobCount(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"build": map[string]any{
			"worker_concurrency":    s.Cfg.WorkerConcurrency,
			"per_project_limit":     s.Cfg.ProjectBuildConcurrency,
			"max_queue":             s.Cfg.MaxQueueDepth,
			"queued":                queue,
			"active":                active,
			"disk_pressure":         pressureFromDisk(s.Cfg.DiskWarnPercent, s.Cfg.DiskCriticalPercent, disk),
			"disk_warn_percent":     s.Cfg.DiskWarnPercent,
			"disk_critical_percent": s.Cfg.DiskCriticalPercent,
			"build_memory_mb":       s.Cfg.BuildMemoryMB,
			"build_cpus":            s.Cfg.BuildCPUs,
			"build_timeout_seconds": int(s.Cfg.BuildTimeout.Seconds()),
			"isolation":             "BuildKit does not enforce per-build memory or CPU limits; concurrency, the build timeout and the disk gate bound a build",
		},
		"containers":              containers,
		"metrics":                 metrics,
		"workers":                 workers,
		"queue_depth":             queue,
		"drift":                   drift,
		"docker":                  map[string]any{"api_version": s.DK.Version(), "host": redactDockerHost(s.Cfg.DockerHost)},
		"metric_source":           "docker-engine:/containers/{id}/stats",
		"metric_interval_seconds": int(s.Cfg.MetricsInterval.Seconds()),
		"host": map[string]any{
			"cpus": runtime.NumCPU(), "go_version": runtime.Version(),
			"os": runtime.GOOS, "arch": runtime.GOARCH,
		},
		"disk": disk,
		"process": map[string]any{
			"uptime_seconds": int(time.Since(s.started).Seconds()),
			"goroutines":     runtime.NumGoroutine(),
		},
	})
}

func (s *Server) securityEvents(w http.ResponseWriter, r *http.Request) {
	u := user(r)
	limit := 100
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 && v <= 200 {
		limit = v
	}
	var (
		events []store.SecurityEvent
		err    error
	)
	if u.IsAdmin {
		events, err = s.St.ListSecurityEvents(r.Context(), limit)
	} else {
		orgID, _, oerr := s.orgFor(r)
		if oerr != nil {
			forbidden(w, "forbidden", "no workspace available for this account")
			return
		}
		events, err = s.St.ListSecurityEventsForOrg(r.Context(), orgID, limit)
	}
	if err != nil {
		serverErr(w, s.Log, "security events", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events, "scope": adminScope(u.IsAdmin)})
}

func adminScope(admin bool) string {
	if admin {
		return "instance"
	}
	return "workspace"
}

func (s *Server) auditLogs(w http.ResponseWriter, r *http.Request) {
	orgID, _, err := s.orgFor(r)
	if err != nil {
		forbidden(w, "forbidden", "no workspace available for this account")
		return
	}
	logs, err := s.St.ListAuditLogs(r.Context(), orgID, 100)
	if err != nil {
		serverErr(w, s.Log, "audit logs", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"logs": logs})
}

func (s *Server) drift(w http.ResponseWriter, r *http.Request) {
	orgID, _, oerr := s.orgFor(r)
	if oerr != nil {
		forbidden(w, "forbidden", "no workspace available for this account")
		return
	}
	items, err := s.St.OpenDrifts(r.Context(), orgID, 100)
	if err != nil {
		serverErr(w, s.Log, "drift", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"drift": items})
}

func (s *Server) systemInfo(w http.ResponseWriter, r *http.Request) {
	// Host-wide memory, database pool and disk values are installation-level.
	// They were readable by every authenticated tenant; they are not any more.
	if !user(r).IsAdmin {
		forbidden(w, "admin_required", "installation information is administrator-only")
		return
	}
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	stat := s.St.Pool().Stat()
	writeJSON(w, http.StatusOK, map[string]any{
		"version":          s.version(),
		"go_version":       runtime.Version(),
		"goroutines":       runtime.NumGoroutine(),
		"heap_alloc_bytes": mem.HeapAlloc,
		"uptime_seconds":   int(time.Since(s.started).Seconds()),
		"database": map[string]any{
			"total_conns": stat.TotalConns(), "idle_conns": stat.IdleConns(),
			"acquired_conns": stat.AcquiredConns(), "max_conns": stat.MaxConns(),
		},
		"docker_api": s.DK.Version(),
		"disk":       diskUsage("/"),
		"worker_id":  s.Cfg.WorkerID,
	})
}

func diskUsage(path string) map[string]any {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(path, &fs); err != nil {
		return map[string]any{"available": false, "reason": "statfs failed"}
	}
	total := fs.Blocks * uint64(fs.Bsize)
	free := fs.Bavail * uint64(fs.Bsize)
	used := total - free
	pct := 0.0
	if total > 0 {
		pct = float64(used) / float64(total) * 100
	}
	return map[string]any{
		"available": true, "path": path,
		"total_bytes": total, "used_bytes": used, "free_bytes": free,
		"used_percent": pct,
		"source":       "statfs(" + path + ")",
	}
}

// cleanupOrphans removes managed containers the database does not know about.
// This is the only automatic-ish deletion path and it requires an explicit
// admin request, is idempotent, and is audited per container.
func (s *Server) cleanupOrphans(w http.ResponseWriter, r *http.Request) {
	u := user(r)
	if !u.IsAdmin {
		forbidden(w, "admin_required", "only an instance administrator can remove orphan containers")
		return
	}
	orgID, _, _ := s.orgFor(r)
	live, err := s.St.AllLiveContainers(r.Context())
	if err != nil {
		serverErr(w, s.Log, "list containers", err)
		return
	}
	known := map[string]bool{}
	for _, c := range live {
		known[c.Name] = true
	}
	managed, err := s.DK.ListContainers(r.Context(), map[string]string{"dockyard.managed": "true"})
	if err != nil {
		serverErr(w, s.Log, "list docker containers", err)
		return
	}
	removed := []string{}
	for _, dc := range managed {
		name := strings.TrimPrefix(firstString(dc.Names), "/")
		if known[name] {
			continue
		}
		if err := s.DK.RemoveContainer(r.Context(), dc.ID, true); err != nil {
			s.Log.Warn("remove orphan", "container", name, "error", err)
			continue
		}
		removed = append(removed, name)
		_ = s.St.ResolveDrift(r.Context(), "container_orphan", name)
		s.St.Audit(r.Context(), orgID, u.ID, "container.orphan_removed", "container", name,
			map[string]any{"docker_id": dc.ID}, clientIP(r))
	}
	writeJSON(w, http.StatusOK, map[string]any{"removed": removed, "count": len(removed)})
}

func firstString(vals []string) string {
	if len(vals) == 0 {
		return ""
	}
	return vals[0]
}

func redactDockerHost(host string) string {
	if host == "" {
		return "unix:///var/run/docker.sock"
	}
	return host
}

// reconciliation reports what the last completed pass checked and what is still
// open. It reads the worker's recorded run; it never invents a result.
func (s *Server) reconciliation(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	last, err := s.St.LastReconcileRun(ctx)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		serverErr(w, s.Log, "read reconciliation run", err)
		return
	}
	runs, err := s.St.ReconcileRuns(ctx, 10)
	if err != nil {
		serverErr(w, s.Log, "read reconciliation runs", err)
		return
	}
	orgID, _, oerr := s.orgFor(r)
	if oerr != nil {
		forbidden(w, "forbidden", "no workspace available for this account")
		return
	}
	counts, err := s.St.DriftCounts(ctx, orgID)
	if err != nil {
		serverErr(w, s.Log, "count drift", err)
		return
	}
	drifts, err := s.St.OpenDriftViews(ctx, orgID, 100)
	if err != nil {
		serverErr(w, s.Log, "list drift", err)
		return
	}
	var lastVal any
	if last.ID != 0 {
		lastVal = last
	}
	// A pass that ran is not the same as a healthy installation. The state is
	// derived from the last pass result and the open drift, and it says which.
	installation, _ := s.St.InstallationDriftCount(ctx)
	counts.Installation = installation
	state, reason := reconciliationHealth(last, counts)
	writeJSON(w, http.StatusOK, map[string]any{
		"state":      state,
		"reason":     reason,
		"last":       lastVal,
		"recent":     runs,
		"open_drift": counts.Open,
		"counts":     counts,
		"drifts":     drifts,
	})
}

// reconciliationHealth answers "how is the infrastructure", which is a different
// question from "did the last pass run". Both are reported.
func reconciliationHealth(last store.ReconcileRun, c store.DriftCounts) (string, string) {
	if last.ID == 0 {
		return "unknown", "no reconciliation pass has completed yet"
	}
	if !last.OK || !last.DockerAvailable {
		return "failed", "the last pass could not inspect the infrastructure: " + last.Error
	}
	switch {
	case c.Critical > 0:
		return "degraded", fmt.Sprintf("%d critical drift(s) are open", c.Critical)
	case c.Manual > 0:
		return "degraded", fmt.Sprintf("%d drift(s) need a person", c.Manual)
	case c.Installation > 0:
		// The rows are not listed to a tenant, but the condition is real and the
		// installation is not healthy. Saying "healthy" here was a false report.
		return "degraded", fmt.Sprintf("%d installation-level drift(s) need a person", c.Installation)
	case c.Open > 0:
		return "degraded", fmt.Sprintf("%d drift(s) are waiting for approval or information", c.Open)
	default:
		return "healthy", "the last pass completed and no drift is open"
	}
}

// pressureFromDisk classifies the measured disk usage with the same thresholds
// the worker uses, so the API and the worker cannot disagree.
func pressureFromDisk(warn, critical int, disk map[string]any) string {
	if ok, _ := disk["available"].(bool); !ok {
		return "unavailable"
	}
	pct, ok := disk["used_percent"].(float64)
	if !ok {
		return "unavailable"
	}
	switch {
	case pct >= float64(critical):
		return "critical"
	case pct >= float64(warn):
		return "warning"
	default:
		return "ok"
	}
}
