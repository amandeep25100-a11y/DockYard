package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/dockyard/dockyard/internal/state"
	"github.com/dockyard/dockyard/internal/store"
)

func (s *Server) deployment(w http.ResponseWriter, r *http.Request) (store.Deployment, string, bool) {
	orgID, _, err := s.orgFor(r)
	if err != nil {
		forbidden(w, "forbidden", "no workspace available for this account")
		return store.Deployment{}, "", false
	}
	dep, err := s.St.DeploymentForOrg(r.Context(), orgID, r.PathValue("id"))
	if err != nil {
		notFound(w, "deployment_not_found", "deployment not found")
		return store.Deployment{}, "", false
	}
	return dep, orgID, true
}

func (s *Server) createDeployment(w http.ResponseWriter, r *http.Request) {
	p, orgID, ok := s.project(w, r)
	if !ok {
		return
	}
	if _, _, err := s.requireWriter(r); err != nil {
		forbidden(w, "forbidden", "read-only role cannot deploy")
		return
	}
	var body struct {
		Ref            string `json:"ref"`
		IdempotencyKey string `json:"idempotency_key"`
	}
	if r.ContentLength > 0 {
		if err := decodeJSON(w, r, &body, 64<<10); err != nil {
			badRequest(w, "invalid_body", err.Error())
			return
		}
	}
	if err := validateBranch(body.Ref); err != nil {
		badRequest(w, "invalid_ref", err.Error())
		return
	}
	if len(body.IdempotencyKey) > 200 {
		badRequest(w, "invalid_idempotency_key", "idempotency_key must be at most 200 characters")
		return
	}
	// Admission control: the queue is bounded, so a burst of deployments cannot
	// grow without limit. The refusal names the bound; nothing is queued.
	if queued, qerr := s.St.QueuedJobCount(r.Context()); qerr == nil && queued >= s.Cfg.MaxQueueDepth {
		conflict(w, "queue_full", fmt.Sprintf(
			"the build queue is full (%d of %d); retry when a build finishes", queued, s.Cfg.MaxQueueDepth))
		return
	}
	dep, err := s.St.CreateDeployment(r.Context(), store.CreateDeploymentInput{
		Project:        p,
		Trigger:        "manual",
		Ref:            firstNonEmptyStr(body.Ref, p.RepoBranch),
		TriggeredBy:    userID(r),
		IdempotencyKey: body.IdempotencyKey,
		BuildConfig:    p.BuildConfig,
	})
	if err != nil {
		serverErr(w, s.Log, "create deployment", err)
		return
	}
	s.St.Audit(r.Context(), orgID, userID(r), "deployment.created", "deployment", dep.ID,
		map[string]any{"project": p.Slug, "number": dep.Number, "ref": dep.Ref}, clientIP(r))
	writeJSON(w, http.StatusAccepted, dep)
}

func (s *Server) listDeployments(w http.ResponseWriter, r *http.Request) {
	orgID, _, err := s.orgFor(r)
	if err != nil {
		forbidden(w, "forbidden", "no workspace available for this account")
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	deps, err := s.St.ListDeployments(r.Context(), orgID, store.DeploymentFilter{
		ProjectID: r.URL.Query().Get("project_id"),
		State:     r.URL.Query().Get("state"),
		Limit:     limit, Before: before,
	})
	if err != nil {
		serverErr(w, s.Log, "list deployments", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deployments": deps})
}

type deploymentDetail struct {
	Deployment   store.Deployment        `json:"deployment"`
	Events       []store.Event           `json:"events"`
	Containers   []store.ContainerRecord `json:"containers"`
	Health       []store.HealthCheck     `json:"health"`
	Metrics      []store.MetricSample    `json:"metrics"`
	MetricSource string                  `json:"metric_source"`
}

func (s *Server) getDeployment(w http.ResponseWriter, r *http.Request) {
	dep, _, ok := s.deployment(w, r)
	if !ok {
		return
	}
	detail := deploymentDetail{Deployment: dep, Events: []store.Event{},
		Containers: []store.ContainerRecord{}, Health: []store.HealthCheck{},
		Metrics: []store.MetricSample{}, MetricSource: "docker-engine:/containers/{id}/stats"}
	if evs, err := s.St.Events(r.Context(), dep.ID, 0); err == nil {
		detail.Events = evs
	}
	if cs, err := s.St.ContainersForDeployment(r.Context(), dep.ID); err == nil {
		detail.Containers = cs
	}
	if hc, err := s.St.HealthChecks(r.Context(), dep.ID, 50); err == nil {
		detail.Health = hc
	}
	if m, err := s.St.Metrics(r.Context(), dep.ID, time.Now().Add(-30*time.Minute), 200); err == nil {
		detail.Metrics = m
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) cancelDeployment(w http.ResponseWriter, r *http.Request) {
	dep, orgID, ok := s.deployment(w, r)
	if !ok {
		return
	}
	if _, _, err := s.requireWriter(r); err != nil {
		forbidden(w, "forbidden", "read-only role cannot cancel deployments")
		return
	}
	st := state.State(dep.State)
	if !state.Active(st) {
		conflict(w, "not_active", "deployment is already finished ("+dep.State+")")
		return
	}
	if err := s.St.Transition(r.Context(), dep.ID, st, state.Cancelled, "cancelled by operator"); err != nil {
		if errors.Is(err, store.ErrConflict) {
			conflict(w, "state_changed", "deployment state changed; refresh and retry")
			return
		}
		serverErr(w, s.Log, "cancel deployment", err)
		return
	}
	// A job that has not been claimed will never be claimed now that the
	// deployment is terminal; close it so queue depth reflects reality. A
	// running build observes the CANCELLED state and exits on its own.
	_ = s.St.CancelBuildJob(r.Context(), dep.ID, "deployment cancelled by operator")
	s.St.Audit(r.Context(), orgID, userID(r), "deployment.cancelled", "deployment", dep.ID, nil, clientIP(r))
	writeJSON(w, http.StatusOK, map[string]any{"cancelled": true, "state": string(state.Cancelled)})
}

func (s *Server) rollbackDeployment(w http.ResponseWriter, r *http.Request) {
	target, orgID, ok := s.deployment(w, r)
	if !ok {
		return
	}
	if _, _, err := s.requireWriter(r); err != nil {
		forbidden(w, "forbidden", "read-only role cannot roll back")
		return
	}
	// An application deployment records its images per service; only a
	// single-container deployment needs one deployment-level image.
	if target.Kind != "application" && (target.ImageTag == "" || target.ImageDigest == "") {
		conflict(w, "no_image", "this deployment has no built image to reuse")
		return
	}
	switch state.State(target.State) {
	case state.Running, state.Superseded, state.Stopped:
	default:
		conflict(w, "not_rollbackable", "only a deployment that has run can be rolled back to (state: "+target.State+")")
		return
	}
	project, err := s.St.ProjectForOrg(r.Context(), orgID, target.ProjectID, s.Cfg.AppURL)
	if err == nil {
		if live, liveErr := s.St.LiveDeployment(r.Context(), project.ID); liveErr == nil && live.ID == target.ID {
			conflict(w, "already_live", "this deployment is already serving traffic")
			return
		}
	}
	if err != nil {
		notFound(w, "project_not_found", "project not found")
		return
	}
	if target.Kind == "application" {
		// An application version is the complete set of service images. Rolling
		// back one service on its own would produce a version that never existed,
		// so every service of the target deployment is restored together.
		specs, serr := s.St.ApplicationPlan(r.Context(), target.ID)
		if serr != nil || len(specs) == 0 {
			conflict(w, "no_application_version", "this application deployment has no recorded service images to restore")
			return
		}
		services := make([]store.ServiceDeployment, 0, len(specs))
		for _, spec := range specs {
			if spec.ImageDigest == "" {
				conflict(w, "no_image", "service "+spec.Name+" has no immutable image digest; it cannot be restored")
				return
			}
			services = append(services, store.ServiceDeployment{
				ServiceID: spec.ServiceID, ServiceName: spec.Name, ServiceType: spec.Type,
				ImageTag: spec.ImageTag, ImageDigest: spec.ImageDigest, InternalPort: spec.InternalPort,
				HealthPath: spec.HealthPath, IsPublic: spec.Public, State: "built", BuildConfig: spec.BuildConfig,
			})
		}
		dep, aerr := s.St.CreateDeployment(r.Context(), store.CreateDeploymentInput{
			Project:     project,
			Trigger:     "rollback",
			Ref:         target.Ref,
			TriggeredBy: userID(r),
			RollbackOf:  target.ID,
			Kind:        "application",
			NetworkName: target.NetworkName,
			Services:    services,
		})
		if aerr != nil {
			serverErr(w, s.Log, "create application rollback", aerr)
			return
		}
		_ = s.St.SetDeploymentCommit(r.Context(), dep.ID, target.CommitSHA, target.CommitMessage, target.CommitAuthor)
		if err := s.St.EnqueueRuntimeJob(r.Context(), dep.ID, "deploy"); err != nil {
			serverErr(w, s.Log, "queue rollback", err)
			return
		}
		s.St.Audit(r.Context(), orgID, userID(r), "application.rollback_requested", "deployment", dep.ID,
			map[string]any{"rollback_of": target.ID, "project": project.Slug, "services": len(services)}, clientIP(r))
		writeJSON(w, http.StatusAccepted, dep)
		return
	}
	dep, err := s.St.CreateDeployment(r.Context(), store.CreateDeploymentInput{
		Project:          project,
		Trigger:          "rollback",
		Ref:              target.Ref,
		TriggeredBy:      userID(r),
		RollbackOf:       target.ID,
		ReuseImageTag:    target.ImageTag,
		ReuseImageDigest: target.ImageDigest,
		BuildConfig:      target.BuildConfig,
	})
	if err != nil {
		serverErr(w, s.Log, "create rollback deployment", err)
		return
	}
	_ = s.St.SetDeploymentCommit(r.Context(), dep.ID, target.CommitSHA, target.CommitMessage, target.CommitAuthor)
	if err := s.St.EnqueueRuntimeJob(r.Context(), dep.ID, "deploy"); err != nil {
		serverErr(w, s.Log, "queue rollback", err)
		return
	}
	s.St.Audit(r.Context(), orgID, userID(r), "deployment.rollback_requested", "deployment", dep.ID,
		map[string]any{"rollback_of": target.ID, "project": project.Slug}, clientIP(r))
	writeJSON(w, http.StatusAccepted, dep)
}

func (s *Server) restartDeployment(w http.ResponseWriter, r *http.Request) {
	dep, orgID, ok := s.deployment(w, r)
	if !ok {
		return
	}
	if _, _, err := s.requireWriter(r); err != nil {
		forbidden(w, "forbidden", "read-only role cannot restart containers")
		return
	}
	if dep.State != string(state.Running) {
		conflict(w, "not_running", "only a RUNNING deployment can be restarted")
		return
	}
	if err := s.St.EnqueueRuntimeJob(r.Context(), dep.ID, "restart"); err != nil {
		serverErr(w, s.Log, "queue restart", err)
		return
	}
	s.St.Audit(r.Context(), orgID, userID(r), "container.restart_requested", "deployment", dep.ID, nil, clientIP(r))
	writeJSON(w, http.StatusAccepted, map[string]any{"queued": true, "action": "restart"})
}

func (s *Server) stopDeployment(w http.ResponseWriter, r *http.Request) {
	dep, orgID, ok := s.deployment(w, r)
	if !ok {
		return
	}
	if _, _, err := s.requireWriter(r); err != nil {
		forbidden(w, "forbidden", "read-only role cannot stop containers")
		return
	}
	if dep.State != string(state.Running) {
		conflict(w, "not_running", "only a RUNNING deployment can be stopped")
		return
	}
	if err := s.St.EnqueueRuntimeJob(r.Context(), dep.ID, "stop"); err != nil {
		serverErr(w, s.Log, "queue stop", err)
		return
	}
	s.St.Audit(r.Context(), orgID, userID(r), "container.stop_requested", "deployment", dep.ID, nil, clientIP(r))
	writeJSON(w, http.StatusAccepted, map[string]any{"queued": true, "action": "stop"})
}

func (s *Server) deploymentEvents(w http.ResponseWriter, r *http.Request) {
	dep, _, ok := s.deployment(w, r)
	if !ok {
		return
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	events, err := s.St.Events(r.Context(), dep.ID, after)
	if err != nil {
		serverErr(w, s.Log, "load events", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events, "state": dep.State})
}

func (s *Server) logSource(w http.ResponseWriter, r *http.Request, dep store.Deployment, kind string, after int64, limit int, search string) (any, int64, bool) {
	switch kind {
	case "runtime":
		logs, err := s.St.RuntimeLogs(r.Context(), dep.ID, after, limit, search)
		if err != nil {
			serverErr(w, s.Log, "load runtime logs", err)
			return nil, 0, false
		}
		var next int64 = after
		if len(logs) > 0 {
			next = logs[len(logs)-1].ID
		}
		return logs, next, true
	default:
		logs, err := s.St.BuildLogs(r.Context(), dep.ID, after, limit, search)
		if err != nil {
			serverErr(w, s.Log, "load build logs", err)
			return nil, 0, false
		}
		var next int64 = after
		if len(logs) > 0 {
			next = logs[len(logs)-1].ID
		}
		return logs, next, true
	}
}

func (s *Server) deploymentLogs(w http.ResponseWriter, r *http.Request) {
	dep, _, ok := s.deployment(w, r)
	if !ok {
		return
	}
	kind := r.URL.Query().Get("type")
	if kind == "" {
		kind = "build"
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit == 0 {
		limit = 500
	}
	search := strings.TrimSpace(r.URL.Query().Get("search"))
	logsAny, next, ok := s.logSource(w, r, dep, kind, after, limit, search)
	if !ok {
		return
	}
	if r.URL.Query().Get("format") == "text" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition",
			fmt.Sprintf("attachment; filename=%s-%d-%s.log", dep.ProjectSlug, dep.Number, kind))
		w.Header().Set("Cache-Control", "no-store")
		switch entries := logsAny.(type) {
		case []store.BuildLog:
			for _, l := range entries {
				fmt.Fprintf(w, "%s [%s] %s\n", l.CreatedAt.UTC().Format(time.RFC3339Nano), l.Stream, l.Line)
			}
		case []store.RuntimeLog:
			for _, l := range entries {
				fmt.Fprintf(w, "%s [%s] %s\n", l.TS.UTC().Format(time.RFC3339Nano), l.Stream, l.Line)
			}
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"type": kind, "logs": logsAny, "next_after": next})
}

// streamLogs is a bounded server-sent-events tail of a log table. It reads by
// monotonically increasing id, so a client can reconnect with Last-Event-ID and
// never misses or duplicates a line.
func (s *Server) streamLogs(w http.ResponseWriter, r *http.Request) {
	dep, _, ok := s.deployment(w, r)
	if !ok {
		return
	}
	kind := r.URL.Query().Get("type")
	if kind == "" {
		kind = "build"
	}
	if kind != "build" && kind != "runtime" {
		badRequest(w, "invalid_type", "type must be build or runtime")
		return
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	if after == 0 {
		after, _ = strconv.ParseInt(r.Header.Get("Last-Event-ID"), 10, 64)
	}
	flusher, canFlush := w.(http.Flusher)
	if !canFlush {
		serverError(w, "streaming is not supported by this connection")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, "retry: 2000\n\n")
	flusher.Flush()

	ticker := time.NewTicker(700 * time.Millisecond)
	defer ticker.Stop()
	heartbeat := time.Now()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			logsAny, next, ok := s.logSource(w, r, dep, kind, after, 500, "")
			if !ok {
				return
			}
			switch entries := logsAny.(type) {
			case []store.BuildLog:
				for _, l := range entries {
					payload, _ := json.Marshal(map[string]any{
						"id": l.ID, "stream": l.Stream, "line": l.Line, "ts": l.CreatedAt,
					})
					fmt.Fprintf(w, "id: %d\nevent: log\ndata: %s\n\n", l.ID, payload)
				}
			case []store.RuntimeLog:
				for _, l := range entries {
					payload, _ := json.Marshal(map[string]any{
						"id": l.ID, "stream": l.Stream, "line": l.Line, "ts": l.TS,
					})
					fmt.Fprintf(w, "id: %d\nevent: log\ndata: %s\n\n", l.ID, payload)
				}
			}
			after = next
			if time.Since(heartbeat) > 15*time.Second {
				fmt.Fprint(w, ": keep-alive\n\n")
				heartbeat = time.Now()
			}
			flusher.Flush()
		}
	}
}

func (s *Server) deploymentMetrics(w http.ResponseWriter, r *http.Request) {
	dep, _, ok := s.deployment(w, r)
	if !ok {
		return
	}
	minutes, _ := strconv.Atoi(r.URL.Query().Get("minutes"))
	if minutes <= 0 || minutes > 1440 {
		minutes = 30
	}
	samples, err := s.St.Metrics(r.Context(), dep.ID, time.Now().Add(-time.Duration(minutes)*time.Minute), 500)
	if err != nil {
		serverErr(w, s.Log, "load metrics", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deployment_id": dep.ID, "samples": samples, "available": len(samples) > 0,
		"source":           "docker-engine:/containers/{id}/stats",
		"interval_seconds": int(s.Cfg.MetricsInterval.Seconds()),
	})
}

func (s *Server) deploymentHealth(w http.ResponseWriter, r *http.Request) {
	dep, _, ok := s.deployment(w, r)
	if !ok {
		return
	}
	checks, err := s.St.HealthChecks(r.Context(), dep.ID, 100)
	if err != nil {
		serverErr(w, s.Log, "load health checks", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"checks": checks, "available": len(checks) > 0})
}
