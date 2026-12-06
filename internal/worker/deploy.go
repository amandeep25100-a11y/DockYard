package worker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/dockyard/dockyard/internal/docker"
	"github.com/dockyard/dockyard/internal/state"
	"github.com/dockyard/dockyard/internal/store"
)

// deployImage takes a built image from IMAGE_READY to RUNNING.
//
// Zero-downtime contract: the previous RUNNING deployment keeps serving until
// the new container has passed health checks and the route has been switched,
// then it is superseded and stopped. Any failure before the switch leaves the
// old deployment untouched.
func (w *Worker) deployImage(ctx context.Context, deploymentID string) error {
	dep, err := w.st.DeploymentByIDInternal(ctx, deploymentID)
	if err != nil {
		return err
	}
	if dep.State == string(state.Running) {
		return nil // idempotent retry of a runtime action
	}
	if dep.State != string(state.ImageReady) {
		return fmt.Errorf("%w: %s cannot be deployed", errWrongState, dep.State)
	}
	project, err := w.st.ProjectForOrg(ctx, dep.OrgID, dep.ProjectID, nil)
	if err != nil {
		w.fail(ctx, dep.ID, "project lookup failed: "+err.Error())
		return err
	}
	if dep.ImageTag == "" {
		w.fail(ctx, dep.ID, "no image was recorded for this deployment")
		return fmt.Errorf("deployment %s has no image", dep.ID)
	}

	previous, prevErr := w.st.LiveDeployment(ctx, project.ID)
	if prevErr != nil && !errors.Is(prevErr, store.ErrNotFound) {
		return prevErr
	}

	env, err := w.st.EnvForRuntime(ctx, project.ID)
	if err != nil {
		w.fail(ctx, dep.ID, "could not load environment variables: "+err.Error())
		return err
	}
	internalPort := dep.BuildConfig.Port
	if internalPort == 0 {
		internalPort = w.cfg.DefaultPort
	}
	healthPath := dep.BuildConfig.HealthPath
	if healthPath == "" {
		healthPath = w.cfg.DefaultHealthPath
	}
	if !strings.HasPrefix(healthPath, "/") {
		healthPath = "/" + healthPath
	}

	if err := w.st.Transition(ctx, dep.ID, state.ImageReady, state.Starting, "creating container"); err != nil {
		return err
	}

	name := containerName(project.Slug, dep.Number)
	if _, inspectErr := w.dk.InspectContainer(ctx, name); inspectErr == nil {
		_ = w.dk.RemoveContainer(ctx, name, true)
	}

	env = ensurePort(env, internalPort)
	memoryMB := dep.BuildConfig.MemoryMB
	if memoryMB <= 0 {
		memoryMB = w.cfg.ContainerMemoryMB
	}
	cpus := dep.BuildConfig.CPUs
	if cpus <= 0 {
		cpus = w.cfg.ContainerCPUs
	}
	pids := w.cfg.ContainerPids
	initTrue := true
	portKey := strconv.Itoa(internalPort) + "/tcp"
	spec := docker.ContainerSpec{
		Name:         name,
		Image:        dep.ImageTag,
		Env:          env,
		ExposedPorts: map[string]struct{}{portKey: {}},
		Labels: map[string]string{
			"dockyard.managed":    "true",
			"dockyard.project":    project.Slug,
			"dockyard.deployment": dep.ID,
			"dockyard.commit":     dep.CommitSHA,
		},
		HostConfig: docker.HostConfig{
			PortBindings: map[string][]docker.PortBinding{portKey: {{HostIP: "127.0.0.1", HostPort: ""}}},
			Memory:       memoryMB * 1024 * 1024,
			NanoCPUs:     int64(cpus * 1e9),
			PidsLimit:    &pids,
			RestartPolicy: struct {
				Name              string `json:"Name"`
				MaximumRetryCount int    `json:"MaximumRetryCount,omitempty"`
			}{Name: "no"},
			SecurityOpt:    []string{"no-new-privileges:true"},
			CapDrop:        []string{"ALL"},
			ReadonlyRootfs: dep.BuildConfig.ReadOnlyRoot,
			Tmpfs:          map[string]string{"/tmp": "rw,noexec,nosuid,size=64m"},
			Init:           &initTrue,
		},
		StopTimeout: int(w.cfg.StopGracePeriod.Seconds()),
	}
	dockerID, err := w.dk.CreateContainer(ctx, spec)
	if err != nil {
		w.fail(ctx, dep.ID, "container create failed: "+err.Error())
		return err
	}
	rec, err := w.st.InsertContainer(ctx, dep.ID, dockerID, name, 0, internalPort)
	if err != nil {
		_ = w.dk.RemoveContainer(context.WithoutCancel(ctx), dockerID, true)
		w.fail(ctx, dep.ID, "could not record container: "+err.Error())
		return err
	}
	if err := w.dk.StartContainer(ctx, dockerID); err != nil {
		w.discardContainer(context.WithoutCancel(ctx), dockerID, rec.ID, "start failed")
		w.fail(ctx, dep.ID, "container failed to start: "+err.Error())
		return err
	}
	inspection, err := w.dk.InspectContainer(ctx, dockerID)
	if err != nil {
		w.discardContainer(context.WithoutCancel(ctx), dockerID, rec.ID, "inspect failed")
		w.fail(ctx, dep.ID, "container could not be inspected after start: "+err.Error())
		return err
	}
	hostPort := publishedPort(inspection, internalPort)
	if hostPort == 0 {
		w.discardContainer(context.WithoutCancel(ctx), dockerID, rec.ID, "no published port")
		w.fail(ctx, dep.ID, "container did not publish a host port")
		return fmt.Errorf("container %s published no port for %s", dockerID, portKey)
	}
	if err := w.st.UpdateContainerStarted(ctx, rec.ID, hostPort); err != nil {
		return err
	}
	rec.HostPort = hostPort

	if err := w.st.Transition(ctx, dep.ID, state.Starting, state.HealthChecking,
		fmt.Sprintf("container started on 127.0.0.1:%d", hostPort)); err != nil {
		return err
	}

	ok, lastErr := w.waitHealthy(ctx, dep.ID, hostPort, healthPath)
	if !ok {
		w.discardContainer(context.WithoutCancel(ctx), dockerID, rec.ID, "health check failed")
		w.fail(context.WithoutCancel(ctx), dep.ID, "health check failed: "+lastErr)
		return fmt.Errorf("health check failed: %s", lastErr)
	}

	if err := w.st.Transition(ctx, dep.ID, state.HealthChecking, state.Deploying,
		"switching traffic to new deployment"); err != nil {
		return err
	}
	// Re-verify immediately before the switch. If the container regressed since
	// its health check, nothing is switched and the previous deployment stays.
	if ok, _, _, detail := probeHTTP(ctx, hostPort, healthPath); !ok {
		if prevErr == nil && previous.ID != dep.ID && previous.State == string(state.Running) {
			_ = w.st.ClearRoute(ctx, project.Subdomain)
		}
		w.fail(ctx, dep.ID, "pre-switch verification failed: "+detail)
		return fmt.Errorf("pre-switch verification failed: %s", detail)
	}

	// Atomic promotion: supersede the old RUNNING deployment, mark this one
	// RUNNING and repoint the route in one transaction. The unique index makes a
	// second RUNNING deployment impossible even if two workers race.
	superseded, err := w.st.PromoteDeployment(ctx, dep.ID, project.ID, project.Subdomain, dep.Number)
	if errors.Is(err, store.ErrSuperseded) {
		w.retireDeployment(context.WithoutCancel(ctx), dep.ID, "a newer deployment already serves traffic")
		return nil
	}
	if err != nil {
		w.fail(ctx, dep.ID, "traffic switch failed: "+err.Error())
		return err
	}

	w.startLogStream(dep.ID, rec.ID, dockerID)

	for _, oldID := range superseded {
		w.retireDeployment(context.WithoutCancel(ctx), oldID, "superseded after traffic switch")
	}
	// A successful promotion is a new observed state for this project; any
	// container-level report left by an earlier failed, stopped or superseded
	// attempt is now stale, including reports whose container row is already
	// gone (so there is no name left in the database to match).
	_ = w.st.ResolveProjectDrifts(ctx, project.ID,
		[]string{"container_missing", "container_exited", "container_retired", "healthcheck_failing"})
	_ = w.st.ResolveDrift(ctx, "route_unavailable", project.Subdomain)
	w.st.Audit(ctx, dep.OrgID, "", "deployment.running", "deployment", dep.ID,
		map[string]any{"project": project.Slug, "number": dep.Number, "image": dep.ImageDigest}, "")
	w.log.Info("deployment running", "deployment_id", dep.ID, "project", project.Slug,
		"port", hostPort, "url", project.Subdomain)
	return nil
}

// waitHealthy polls the container until it answers or the deadline passes. Every
// attempt is persisted, so the dashboard shows the real probe history.
func (w *Worker) waitHealthy(ctx context.Context, deploymentID string, port int, path string) (bool, string) {
	deadline := time.Now().Add(w.cfg.HealthTimeout)
	interval := w.cfg.HealthInterval
	if interval <= 0 {
		interval = time.Second
	}
	lastErr := "no response"
	attempts := 0
	for {
		attempts++
		ok, status, latency, detail := probeHTTP(ctx, port, path)
		hc := store.HealthCheck{
			CheckedAt: time.Now().UTC(), OK: ok, StatusCode: status,
			LatencyMS: latency, Error: detail,
		}
		if err := w.st.InsertHealthCheck(ctx, deploymentID, hc); err != nil {
			w.log.Warn("persist health check", "error", err)
		}
		if ok {
			return true, ""
		}
		lastErr = detail
		if time.Now().After(deadline) {
			return false, fmt.Sprintf("%s (after %d attempts over %s)", lastErr, attempts, w.cfg.HealthTimeout)
		}
		select {
		case <-ctx.Done():
			return false, "cancelled: " + ctx.Err().Error()
		case <-time.After(interval):
		}
	}
}

func probeHTTP(ctx context.Context, port int, path string) (bool, int, int, string) {
	if path == "" {
		path = "/"
	}
	client := &http.Client{Timeout: 5 * time.Second}
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), nil)
	if err != nil {
		return false, 0, 0, err.Error()
	}
	started := time.Now()
	resp, err := client.Do(req)
	elapsed := int(time.Since(started).Milliseconds())
	if err != nil {
		return false, 0, elapsed, err.Error()
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	ok := resp.StatusCode >= 200 && resp.StatusCode < 400
	detail := ""
	if !ok {
		detail = fmt.Sprintf("status %d", resp.StatusCode)
	}
	return ok, resp.StatusCode, elapsed, detail
}

func (w *Worker) discardContainer(ctx context.Context, dockerID, recordID, reason string) {
	if dockerID != "" {
		_ = w.dk.StopContainer(ctx, dockerID, w.cfg.StopGracePeriod)
		_ = w.dk.RemoveContainer(ctx, dockerID, true)
	}
	if recordID != "" {
		_ = w.st.MarkContainerRemoved(ctx, recordID, reason)
	}
}

// retireDeployment stops and removes the container of a deployment that is no
// longer serving (superseded). The state change already happened atomically
// with the route switch; this only reclaims the runtime resource.
func (w *Worker) retireDeployment(ctx context.Context, deploymentID, reason string) {
	rec, err := w.st.LiveContainerForDeployment(ctx, deploymentID)
	if err != nil {
		return
	}
	w.stopStream(deploymentID)
	if err := w.dk.StopContainer(ctx, rec.DockerID, w.cfg.StopGracePeriod); err != nil {
		w.log.Warn("stop retired container", "container", rec.Name, "error", err)
	}
	_ = w.dk.RemoveContainer(ctx, rec.DockerID, true)
	_ = w.st.MarkContainerRemoved(ctx, rec.ID, reason)
	_ = w.st.AddDeploymentNote(ctx, deploymentID, "container stopped: "+reason)
}

func (w *Worker) startLogStream(deploymentID, recordID, dockerID string) {
	w.stopStream(deploymentID)
	ctx, cancel := context.WithCancel(context.Background())
	w.mu.Lock()
	w.streams[deploymentID] = cancel
	w.mu.Unlock()
	go func() {
		defer cancel()
		rc, err := w.dk.StreamLogs(ctx, dockerID, time.Now().Add(-2*time.Second), 200)
		if err != nil {
			w.log.Warn("open runtime log stream", "container", dockerID, "error", err)
			return
		}
		defer rc.Close()
		buf := newRuntimeLogBuffer(w.st, deploymentID, recordID, 400*time.Millisecond)
		defer buf.Close()
		if err := docker.DemuxLogs(rc, func(l docker.LogLine) { buf.Write(l.Stream, l.Text) }); err != nil && ctx.Err() == nil {
			w.log.Debug("runtime log stream ended", "container", dockerID, "error", err)
		}
	}()
}

func (w *Worker) restartDeployment(ctx context.Context, deploymentID string) error {
	dep, err := w.st.DeploymentByIDInternal(ctx, deploymentID)
	if err != nil {
		return err
	}
	if dep.State != string(state.Running) {
		return fmt.Errorf("%w: only RUNNING deployments can be restarted (state %s)", errWrongState, dep.State)
	}
	rec, err := w.st.LiveContainerForDeployment(ctx, dep.ID)
	if err != nil {
		return fmt.Errorf("no live container for deployment: %w", err)
	}
	if err := w.dk.RestartContainer(ctx, rec.DockerID, w.cfg.StopGracePeriod); err != nil {
		return err
	}
	if err := w.st.UpdateContainer(ctx, rec.ID, "running", "starting", nil, ""); err != nil {
		return err
	}
	healthPath := dep.BuildConfig.HealthPath
	if healthPath == "" {
		healthPath = w.cfg.DefaultHealthPath
	}
	ok, status, latency, detail := probeHTTP(ctx, rec.HostPort, healthPath)
	hc := store.HealthCheck{CheckedAt: time.Now().UTC(), OK: ok, StatusCode: status, LatencyMS: latency, Error: detail}
	_ = w.st.InsertHealthCheck(ctx, dep.ID, hc)
	health := "healthy"
	if !ok {
		health = "unhealthy"
	}
	_ = w.st.UpdateContainer(ctx, rec.ID, "running", health, nil, "restarted")
	_ = w.st.AddDeploymentNote(ctx, dep.ID, "container restarted by operator")
	w.st.Audit(ctx, dep.OrgID, "", "container.restarted", "deployment", dep.ID, map[string]any{"container": rec.Name}, "")
	return nil
}

func (w *Worker) stopDeployment(ctx context.Context, deploymentID string) error {
	dep, err := w.st.DeploymentByIDInternal(ctx, deploymentID)
	if err != nil {
		return err
	}
	rec, err := w.st.LiveContainerForDeployment(ctx, dep.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if err == nil {
		w.stopStream(dep.ID)
		if err := w.dk.StopContainer(ctx, rec.DockerID, w.cfg.StopGracePeriod); err != nil {
			w.log.Warn("stop container", "container", rec.Name, "error", err)
		}
		_ = w.dk.RemoveContainer(ctx, rec.DockerID, true)
		_ = w.st.MarkContainerRemoved(ctx, rec.ID, "stopped by operator")
	}
	if dep.State == string(state.Running) {
		if err := w.st.Transition(ctx, dep.ID, state.Running, state.Stopped, "stopped by operator"); err != nil {
			return err
		}
	}
	project, perr := w.st.ProjectForOrg(ctx, dep.OrgID, dep.ProjectID, nil)
	if perr == nil {
		if current, rerr := w.st.RouteDeployment(ctx, project.Subdomain); rerr == nil && current == dep.ID {
			_ = w.st.ClearRoute(ctx, project.Subdomain)
		}
	}
	w.st.Audit(ctx, dep.OrgID, "", "deployment.stopped", "deployment", dep.ID, map[string]any{}, "")
	return nil
}

func publishedPort(insp *docker.Inspection, internal int) int {
	key := strconv.Itoa(internal) + "/tcp"
	bindings := insp.NetworkSettings.Ports[key]
	for _, b := range bindings {
		if b.HostPort == "" {
			continue
		}
		if p, err := strconv.Atoi(b.HostPort); err == nil {
			return p
		}
	}
	return 0
}

func ensurePort(env []string, port int) []string {
	for _, kv := range env {
		if strings.HasPrefix(kv, "PORT=") {
			return env
		}
	}
	return append(env, fmt.Sprintf("PORT=%d", port))
}

func containerName(slug string, number int) string {
	name := fmt.Sprintf("dockyard-%s-%d", slug, number)
	if len(name) > 60 {
		name = name[:60]
	}
	return strings.TrimRight(name, "-")
}
