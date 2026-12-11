// Package worker is Dockyard's execution plane. It is the only component that
// builds images and manipulates containers; the API records intent and observes
// state.
//
// Reliability model: a job lease lives in PostgreSQL and is renewed by a
// heartbeat. If a worker dies, the lease expires and the maintenance loop fails
// the interrupted deployment and queues a replacement (bounded by attempts).
package worker

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/dockyard/dockyard/internal/build"
	"github.com/dockyard/dockyard/internal/config"
	"github.com/dockyard/dockyard/internal/docker"
	"github.com/dockyard/dockyard/internal/store"
)

type Worker struct {
	cfg     *config.Config
	st      *store.Store
	dk      *docker.Client
	builder *build.Builder
	log     *slog.Logger

	mu        sync.Mutex
	streams   map[string]context.CancelFunc
	unhealthy map[string]int

	// cpuPrev keeps the previous cumulative CPU counter per container so CPU
	// percentage is measured over the real sampling interval instead of relying
	// on a precpu_stats field that one-shot Docker stats may leave empty.
	cpuMu   sync.Mutex
	cpuPrev map[string]cpuReading

	// lastDiskState is the pressure state of the previous check, so the log
	// records a change instead of repeating the same warning.
	lastDiskState string
}

type cpuReading struct {
	total uint64
	at    time.Time
}

func New(cfg *config.Config, st *store.Store, dk *docker.Client, log *slog.Logger) *Worker {
	return &Worker{
		cfg: cfg, st: st, dk: dk, log: log,
		builder: &build.Builder{
			Root: cfg.BuildRoot, Timeout: cfg.BuildTimeout,
			DockerHost: cfg.DockerHost, Docker: dk, Log: log,
		},
		streams:   map[string]context.CancelFunc{},
		unhealthy: map[string]int{},
		cpuPrev:   map[string]cpuReading{},
	}
}

func (w *Worker) Run(ctx context.Context) {
	concurrency := w.cfg.WorkerConcurrency
	if concurrency < 1 {
		concurrency = 1
	}
	w.log.Info("worker starting", "worker_id", w.cfg.WorkerID, "build_concurrency", concurrency,
		"docker_api", w.dk.Version())
	var wg sync.WaitGroup
	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			w.buildLoop(ctx, n)
		}(i)
	}
	wg.Add(1)
	go func() { defer wg.Done(); w.runtimeLoop(ctx) }()
	wg.Add(1)
	go func() { defer wg.Done(); w.observeLoop(ctx) }()
	wg.Add(1)
	go func() { defer wg.Done(); w.maintenanceLoop(ctx) }()
	<-ctx.Done()
	w.stopAllStreams()
	wg.Wait()
}

func (w *Worker) buildLoop(ctx context.Context, n int) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		// A full disk is a measured condition, not a guess. At the critical
		// threshold no new build is claimed; queued jobs stay queued and the
		// condition is reported. Application volumes are never touched.
		disk := w.diskPressure()
		w.noteDiskPressure(ctx, disk)
		if disk.State == diskCritical {
			sleep(ctx, 10*time.Second)
			continue
		}
		job, err := w.st.ClaimJob(ctx, w.cfg.WorkerID, w.cfg.LeaseDuration, w.cfg.ProjectBuildConcurrency)
		if errors.Is(err, store.ErrNotFound) {
			sleep(ctx, 1500*time.Millisecond)
			continue
		}
		if err != nil {
			w.log.Warn("claim build job failed", "error", err)
			sleep(ctx, 3*time.Second)
			continue
		}
		w.log.Info("build job claimed", "job_id", job.ID, "deployment_id", job.DeploymentID,
			"attempt", job.Attempts, "slot", n)
		w.processBuild(ctx, job)
	}
}

func (w *Worker) runtimeLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		job, err := w.st.ClaimRuntimeJob(ctx, w.cfg.WorkerID)
		if errors.Is(err, store.ErrNotFound) {
			sleep(ctx, 1000*time.Millisecond)
			continue
		}
		if err != nil {
			w.log.Warn("claim runtime job failed", "error", err)
			sleep(ctx, 3*time.Second)
			continue
		}
		w.log.Info("runtime action", "action", job.Action, "deployment_id", job.DeploymentID, "job_id", job.ID)
		// Runtime work continues even if the parent context is cancelled during
		// shutdown only insofar as the current step; a half-finished traffic
		// switch is worse than a short grace period.
		actCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		var actErr error
		switch job.Action {
		case "deploy":
			actErr = w.deployImage(actCtx, job.DeploymentID)
		case "restart":
			actErr = w.restartDeployment(actCtx, job.DeploymentID)
		case "stop":
			actErr = w.stopDeployment(actCtx, job.DeploymentID)
		default:
			actErr = errors.New("unknown runtime action " + job.Action)
		}
		cancel()
		if actErr != nil {
			w.log.Warn("runtime action failed", "action", job.Action, "error", actErr)
			_ = w.st.FinishRuntimeJob(context.WithoutCancel(ctx), job.ID, "failed", actErr.Error())
			continue
		}
		_ = w.st.FinishRuntimeJob(context.WithoutCancel(ctx), job.ID, "done", "")
	}
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func (w *Worker) stopAllStreams() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for id, cancel := range w.streams {
		cancel()
		delete(w.streams, id)
	}
}

func (w *Worker) stopStream(deploymentID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if cancel, ok := w.streams[deploymentID]; ok {
		cancel()
		delete(w.streams, deploymentID)
	}
}
