package worker

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/dockyard/dockyard/internal/diagnose"
	"github.com/dockyard/dockyard/internal/docker"
	"github.com/dockyard/dockyard/internal/state"
	"github.com/dockyard/dockyard/internal/store"
)

// observeLoop samples real container metrics and reconciles desired vs observed
// state. Nothing here synthesises values: if the engine cannot report a number,
// the sample is stored as NULL and the UI shows it as unavailable.
func (w *Worker) observeLoop(ctx context.Context) {
	metricsEvery := w.cfg.MetricsInterval
	if metricsEvery < time.Second {
		metricsEvery = 5 * time.Second
	}
	metrics := time.NewTicker(metricsEvery)
	reconcile := time.NewTicker(20 * time.Second)
	defer metrics.Stop()
	defer reconcile.Stop()
	probeTick := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-metrics.C:
			w.sampleMetrics(ctx)
			probeTick++
			// Health probes are persisted every 30s rather than every sample
			// interval, keeping the history readable without losing failures.
			if probeTick%3 == 0 {
				w.probeHealth(ctx)
			}
		case <-reconcile.C:
			w.ReconcileOnce(ctx)
		}
	}
}

func (w *Worker) sampleMetrics(ctx context.Context) {
	containers, err := w.st.AllLiveContainers(ctx)
	if err != nil {
		w.log.Warn("list containers for metrics", "error", err)
		return
	}
	seen := make(map[string]bool, len(containers))
	for _, c := range containers {
		if c.DockerID == "" {
			continue
		}
		seen[c.DockerID] = true
		insp, err := w.dk.InspectContainer(ctx, c.DockerID)
		if err != nil {
			if docker.IsNotFound(err) {
				_ = w.st.InsertDrift(ctx, "container_missing", c.Name,
					map[string]any{"deployment_id": c.DeploymentID, "docker_id": c.DockerID})
				_ = w.st.MarkContainerRemoved(ctx, c.ID, "not found in docker engine")
				if c.DeploymentState == string(state.Running) {
					w.fail(ctx, c.DeploymentID, "container disappeared from the Docker engine")
				}
			}
			continue
		}
		_ = w.st.SetContainerHealth(ctx, c.ID, insp.RestartCount)
		if !insp.State.Running {
			exit := insp.State.ExitCode
			_ = w.st.UpdateContainer(ctx, c.ID, "exited", "unhealthy", &exit, strings.TrimSpace(insp.State.Error))
			if c.DeploymentState == string(state.Running) {
				reason := fmt.Sprintf("container exited with code %d", exit)
				if insp.State.OOMKilled {
					reason += " (OOM killed)"
				}
				// A running container that exits is an application failure, not a
				// deployment failure: record it with the same taxonomy so the
				// dashboard reports it next to build failures instead of hiding it.
				logs, _ := w.st.RuntimeLogTail(ctx, c.DeploymentID, 200)
				d := diagnose.Diagnosis{
					Code: diagnose.CodeProcessExited, Category: diagnose.CategoryRuntime,
					Severity: diagnose.SeverityHigh, Stage: "runtime",
					Summary:   "the application container exited",
					RootCause: reason,
					Evidence:  []string{reason, "docker state: " + insp.State.Status},
					LogLines:  tail(logs, 12),
					ExitCode:  &exit,
				}
				if insp.State.OOMKilled {
					d.Code = diagnose.CodeMemoryExhausted
					d.Severity = diagnose.SeverityCritical
					d.Summary = "the container exceeded its memory limit"
					d.RootCause = fmt.Sprintf("the kernel killed the process (exit %d, OOM killed)", exit)
				}
				w.persistDiagnosis(ctx, c.DeploymentID, d, nil)
				w.fail(ctx, c.DeploymentID, reason)
				_ = w.st.AddDeploymentNote(ctx, c.DeploymentID, reason)
				_ = w.st.InsertDrift(ctx, "container_exited", c.Name,
					map[string]any{"deployment_id": c.DeploymentID, "exit_code": exit})
			}
			w.stopStream(c.DeploymentID)
			continue
		}
		if c.State != "running" {
			_ = w.st.UpdateContainer(ctx, c.ID, "running", c.Health, nil, "")
		}
		stats, err := w.dk.StatsOnce(ctx, c.DockerID)
		if err != nil {
			continue
		}
		sample := convertStats(stats)
		// Measure CPU over the interval between two samples of the cumulative
		// container counter. Docker's one-shot stats response does not always
		// include a usable precpu_stats, and dividing by the host's absolute
		// system counter would report a meaningless near-zero percentage.
		if pct := w.cpuPercent(c.DockerID, stats.CPUStats.CPUUsage.TotalUsage); pct != nil {
			sample.CPUPercent = pct
		} else {
			sample.CPUPercent = nil
		}
		if err := w.st.InsertMetric(ctx, c.DeploymentID, c.ID, sample); err != nil {
			w.log.Warn("insert metric", "deployment_id", c.DeploymentID, "error", err)
		}
	}
	w.cpuMu.Lock()
	for id := range w.cpuPrev {
		if !seen[id] {
			delete(w.cpuPrev, id)
		}
	}
	w.cpuMu.Unlock()
}

// cpuPercent returns CPU usage as a percentage of one core. It reports nothing
// on the first observation of a container (no interval yet) rather than a guess.
func (w *Worker) cpuPercent(dockerID string, total uint64) *float64 {
	now := time.Now()
	w.cpuMu.Lock()
	prev, ok := w.cpuPrev[dockerID]
	w.cpuPrev[dockerID] = cpuReading{total: total, at: now}
	w.cpuMu.Unlock()
	if !ok || !now.After(prev.at) || total < prev.total {
		return nil
	}
	elapsed := now.Sub(prev.at).Seconds()
	if elapsed < 0.2 {
		return nil
	}
	pct := float64(total-prev.total) / (elapsed * 1e9) * 100
	return &pct
}

func convertStats(s *docker.Stats) store.MetricSample {
	out := store.MetricSample{TS: time.Now().UTC()}
	mem := s.MemoryStats.Usage
	if cache, ok := s.MemoryStats.Stats["inactive_file"]; ok && mem > cache {
		mem -= cache
	} else if cache, ok := s.MemoryStats.Stats["cache"]; ok && mem > cache {
		mem -= cache
	}
	memInt := int64(mem)
	limit := int64(s.MemoryStats.Limit)
	out.MemBytes = &memInt
	if limit > 0 {
		out.MemLimit = &limit
	}
	var rx, tx int64
	for _, n := range s.Networks {
		rx += int64(n.RxBytes)
		tx += int64(n.TxBytes)
	}
	out.NetRx, out.NetTx = &rx, &tx
	pids := int(s.PidsStats.Current)
	out.Pids = &pids
	return out
}

func (w *Worker) probeHealth(ctx context.Context) {
	containers, err := w.st.AllLiveContainers(ctx)
	if err != nil {
		return
	}
	for _, c := range containers {
		if c.DeploymentState != string(state.Running) || c.HostPort == 0 || c.State != "running" {
			continue
		}
		dep, err := w.st.DeploymentByIDInternal(ctx, c.DeploymentID)
		if err != nil {
			continue
		}
		path := dep.BuildConfig.HealthPath
		if path == "" {
			path = w.cfg.DefaultHealthPath
		}
		ok, status, latency, detail := probeHTTP(ctx, c.HostPort, path)
		hc := store.HealthCheck{CheckedAt: time.Now().UTC(), OK: ok, StatusCode: status, LatencyMS: latency, Error: detail}
		_ = w.st.InsertHealthCheck(ctx, dep.ID, hc)
		health := "healthy"
		if !ok {
			health = "unhealthy"
		}
		if c.Health != health {
			_ = w.st.UpdateContainer(ctx, c.ID, "running", health, nil, "")
		}
		w.mu.Lock()
		failures := w.unhealthy[c.DeploymentID]
		if ok {
			w.unhealthy[c.DeploymentID] = 0
		} else {
			failures++
			w.unhealthy[c.DeploymentID] = failures
		}
		w.mu.Unlock()
		if !ok && failures == 3 {
			w.log.Warn("health checks failing", "deployment_id", dep.ID, "detail", detail)
			_ = w.st.InsertDrift(ctx, "healthcheck_failing", c.Name,
				map[string]any{"deployment_id": dep.ID, "status": status, "error": detail})
			w.st.SecurityEvent(ctx, "healthcheck_failing", "warning", "", dep.OrgID, "",
				map[string]any{"deployment_id": dep.ID, "error": detail})
		}
		if ok {
			_ = w.st.ResolveDrift(ctx, "healthcheck_failing", c.Name)
		}
	}
}

// reconcile compares PostgreSQL (desired), Docker (observed) and the route
// table. It repairs routes (a pointer) and retires containers whose deployment
// is already in a terminal state, because the desired state for those is
// unambiguously "not serving". Orphan containers with no database owner are
// only reported, never deleted: that is an explicit operator decision.
func (w *Worker) reconcile(ctx context.Context) {
	dockerContainers, err := w.dk.ListContainers(ctx, map[string]string{"dockyard.managed": "true"})
	if err != nil {
		w.log.Warn("reconcile: list docker containers", "error", err)
		return
	}
	dbContainers, err := w.st.AllLiveContainers(ctx)
	if err != nil {
		w.log.Warn("reconcile: list db containers", "error", err)
		return
	}
	seen := map[string]bool{}
	seenNames := make([]string, 0, len(dockerContainers))
	for _, dc := range dockerContainers {
		name := strings.TrimPrefix(firstOr(dc.Names, ""), "/")
		seen[name] = true
		seenNames = append(seenNames, name)
		found := false
		for _, c := range dbContainers {
			if c.Name == name {
				found = true
				break
			}
		}
		if !found {
			_ = w.st.InsertDrift(ctx, "container_orphan", name,
				map[string]any{"docker_id": dc.ID, "docker_state": dc.State, "image": dc.Image})
		}
	}
	_ = w.st.ResolveDriftsNotIn(ctx, "container_orphan", seenNames)
	for _, c := range dbContainers {
		if c.DockerID != "" {
			switch state.State(c.DeploymentState) {
			case state.Failed, state.Superseded, state.Stopped, state.Cancelled:
				// The deployment no longer serves traffic; reclaim the container.
				w.stopStream(c.DeploymentID)
				if err := w.dk.StopContainer(ctx, c.DockerID, w.cfg.StopGracePeriod); err != nil && !docker.IsNotFound(err) {
					w.log.Warn("retire terminal container", "container", c.Name, "error", err)
					continue
				}
				if err := w.dk.RemoveContainer(ctx, c.DockerID, true); err != nil && !docker.IsNotFound(err) {
					w.log.Warn("remove terminal container", "container", c.Name, "error", err)
					continue
				}
				_ = w.st.MarkContainerRemoved(ctx, c.ID, "deployment is "+c.DeploymentState)
				_ = w.st.InsertDrift(ctx, "container_retired", c.Name, map[string]any{
					"deployment_id": c.DeploymentID, "deployment_state": c.DeploymentState,
				})
				// Retirement is a completed repair, not an unresolved difference.
				// Keep the record for history but close it so the Infrastructure
				// page only lists conditions that still need attention.
				_ = w.st.ResolveDrift(ctx, "container_retired", c.Name)
				_ = w.st.ResolveDrift(ctx, "container_exited", c.Name)
				_ = w.st.ResolveDrift(ctx, "container_missing", c.Name)
				w.log.Info("retired container of finished deployment", "container", c.Name, "state", c.DeploymentState)
				continue
			}
		}
		if seen[c.Name] {
			_ = w.st.ResolveDrift(ctx, "container_missing", c.Name)
			continue
		}
		_ = w.st.InsertDrift(ctx, "container_missing", c.Name,
			map[string]any{"deployment_id": c.DeploymentID, "docker_id": c.DockerID})
		_ = w.st.MarkContainerRemoved(ctx, c.ID, "absent from docker engine during reconcile")
		if c.DeploymentState == string(state.Running) {
			w.fail(ctx, c.DeploymentID, "container is missing from the Docker engine")
		}
	}

	routes, err := w.st.AllRoutes(ctx)
	if err != nil {
		return
	}
	for _, r := range routes {
		live := (r.DeploymentState == string(state.Running) || r.DeploymentState == string(state.Deploying)) && r.HasContainer
		if live {
			_ = w.st.ResolveDrift(ctx, "route_stale", r.Hostname)
			_ = w.st.ResolveDrift(ctx, "route_unavailable", r.Hostname)
			continue
		}
		target, terr := w.st.LiveDeployment(ctx, r.ProjectID)
		if terr == nil && target.ID != "" {
			if err := w.st.SetRoute(ctx, r.ProjectID, r.Hostname, target.ID); err == nil {
				// Repairing a route is an automatic remediation; it is recorded in
				// the same audit trail as build repairs.
				if rid, rerr := w.st.InsertRemediation(ctx, store.RemediationRow{
					DeploymentID: target.ID, Rule: "stale_route_removed",
					IssueID: "stale_route:" + r.Hostname, Status: "verified", Automated: true,
					Reason: "the route pointed at a deployment that is not serving; it now points at the live deployment",
					Evidence: jsonBytes(map[string]any{
						"hostname": r.Hostname, "previous_deployment": r.DeploymentID,
						"repaired_to": target.ID,
					}), Verification: "the proxy route resolves to a RUNNING deployment with a live container",
				}); rerr == nil {
					_ = w.st.UpdateRemediation(ctx, rid, "verified", "", nil, "")
				}
				_ = w.st.InsertDrift(ctx, "route_stale", r.Hostname, map[string]any{
					"previous_deployment": r.DeploymentID, "repaired_to": target.ID,
					"previous_state": r.DeploymentState,
				})
				// The repair succeeded, so the report is closed immediately; it is
				// retained as an audit trail but is no longer an open difference.
				_ = w.st.ResolveDrift(ctx, "route_stale", r.Hostname)
				_ = w.st.ResolveDrift(ctx, "route_unavailable", r.Hostname)
				w.log.Info("reconcile repaired route", "hostname", r.Hostname, "deployment_id", target.ID)
			}
			continue
		}
		_ = w.st.InsertDrift(ctx, "route_unavailable", r.Hostname, map[string]any{
			"deployment_id": r.DeploymentID, "state": r.DeploymentState,
		})
	}
}

func firstOr(vals []string, def string) string {
	if len(vals) == 0 {
		return def
	}
	return vals[0]
}
