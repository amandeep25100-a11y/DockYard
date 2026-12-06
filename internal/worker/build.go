package worker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dockyard/dockyard/internal/build"
	"github.com/dockyard/dockyard/internal/state"
	"github.com/dockyard/dockyard/internal/store"
)

// processBuild runs one claimed build job end to end. Every exit path finishes
// the job row so a job can never be left "running" forever by a handled error.
func (w *Worker) processBuild(ctx context.Context, job *store.Job) {
	jobCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	dep, err := w.st.DeploymentByIDInternal(jobCtx, job.DeploymentID)
	if err != nil {
		w.log.Error("load deployment for build", "deployment_id", job.DeploymentID, "error", err)
		_ = w.st.FinishJob(context.WithoutCancel(ctx), job.ID, "failed", "deployment missing")
		return
	}
	project, err := w.st.ProjectForOrg(jobCtx, dep.OrgID, dep.ProjectID, nil)
	if err != nil {
		w.fail(jobCtx, dep.ID, "project is not available: "+err.Error())
		_ = w.st.FinishJob(context.WithoutCancel(ctx), job.ID, "failed", err.Error())
		return
	}
	if dep.State != string(state.Queued) {
		// Cancelled while waiting in the queue (or already handled).
		_ = w.st.FinishJob(context.WithoutCancel(ctx), job.ID, "cancelled", "deployment is "+dep.State)
		return
	}

	// Lease heartbeat: losing the lease cancels the build immediately, so two
	// workers can never write to the same deployment.
	go w.heartbeat(jobCtx, cancel, job.ID)
	// Cancellation watcher: an operator cancelling the deployment stops the
	// build instead of letting it run to completion.
	go w.watchCancellation(jobCtx, cancel, dep.ID)

	if err := w.st.Transition(jobCtx, dep.ID, state.Queued, state.Cloning, "cloning "+project.RepoURL); err != nil {
		_ = w.st.FinishJob(context.WithoutCancel(ctx), job.ID, "failed", err.Error())
		return
	}
	if err := w.st.StartJob(jobCtx, job.ID, w.cfg.WorkerID); err != nil {
		w.fail(jobCtx, dep.ID, "job lease was lost before the build started")
		return
	}

	logs := newLogBuffer(w.st, dep.ID, 250*time.Millisecond)
	res, buildErr := w.builder.Run(jobCtx, build.Request{
		DeploymentID: dep.ID,
		RepoURL:      project.RepoURL,
		Ref:          firstNonEmpty(dep.Ref, project.RepoBranch),
		CommitSHA:    dep.CommitSHA,
		BuildConfig:  dep.BuildConfig,
		ImageTag:     imageTag(project.Slug, dep.ID),
		Logf:         logs.Write,
		OnCommit: func(sha, msg, author string) {
			if err := w.st.SetDeploymentCommit(context.WithoutCancel(jobCtx), dep.ID, sha, msg, author); err != nil {
				w.log.Warn("persist checked-out commit", "deployment_id", dep.ID, "error", err)
			}
		},
		OnBuildStart: func() error {
			return w.st.Transition(jobCtx, dep.ID, state.Cloning, state.Building, "image build started")
		},
	})
	logs.Close()

	if buildErr != nil {
		reason := buildErr.Error()
		finished := w.finishBuildFailure(context.WithoutCancel(ctx), dep.ID, reason)
		if finished {
			_ = w.st.FinishJob(context.WithoutCancel(ctx), job.ID, "failed", reason)
		} else {
			_ = w.st.FinishJob(context.WithoutCancel(ctx), job.ID, "cancelled", reason)
		}
		w.log.Warn("build failed", "deployment_id", dep.ID, "error", reason)
		return
	}

	ctxw := context.WithoutCancel(ctx)
	if err := w.st.SetDeploymentCommit(ctxw, dep.ID, res.CommitSHA, res.CommitMessage, res.CommitAuthor); err != nil {
		w.log.Warn("persist commit metadata", "error", err)
	}
	if err := w.st.SetBuildMeta(ctxw, dep.ID, res.Language, res.Dockerfile); err != nil {
		w.log.Warn("persist build metadata", "error", err)
	}
	if err := w.st.SetImage(ctxw, dep.ID, res.ImageTag, res.ImageDigest, res.SizeBytes); err != nil {
		w.fail(ctxw, dep.ID, "could not persist image metadata: "+err.Error())
		_ = w.st.FinishJob(ctxw, job.ID, "failed", err.Error())
		return
	}
	if err := w.st.Transition(ctxw, dep.ID, state.Building, state.ImageReady,
		fmt.Sprintf("image %s built in %.1fs", shortDigest(res.ImageDigest), res.Duration.Seconds())); err != nil {
		w.log.Warn("transition to IMAGE_READY failed", "error", err)
	}
	_ = w.st.FinishJob(ctxw, job.ID, "succeeded", "")

	// Deployment continues on a context that is not cancelled by worker
	// shutdown: switching traffic half-way is worse than finishing the step.
	deployCtx, deployCancel := context.WithTimeout(context.WithoutCancel(ctx),
		w.cfg.HealthTimeout+3*time.Minute)
	defer deployCancel()
	if err := w.deployImage(deployCtx, dep.ID); err != nil {
		w.log.Warn("deployment failed", "deployment_id", dep.ID, "error", err)
	}
}

func (w *Worker) heartbeat(ctx context.Context, cancel context.CancelFunc, jobID int64) {
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := w.st.HeartbeatJob(ctx, jobID, w.cfg.WorkerID, w.cfg.LeaseDuration); err != nil {
				w.log.Warn("build lease lost; cancelling build", "job_id", jobID, "error", err)
				cancel()
				return
			}
		}
	}
}

func (w *Worker) watchCancellation(ctx context.Context, cancel context.CancelFunc, deploymentID string) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			st, err := w.st.DeploymentState(ctx, deploymentID)
			if err != nil {
				continue
			}
			if st == string(state.Cancelled) {
				cancel()
				return
			}
		}
	}
}

// finishBuildFailure decides whether the deployment should be marked FAILED or
// left CANCELLED, and writes the reason. Returns true when it failed.
func (w *Worker) finishBuildFailure(ctx context.Context, deploymentID, reason string) bool {
	cur, err := w.st.DeploymentState(ctx, deploymentID)
	if err != nil {
		return false
	}
	if cur == string(state.Cancelled) {
		return false
	}
	ok, err := w.st.Fail(ctx, deploymentID, truncateReason(reason))
	if err != nil {
		w.log.Error("mark deployment failed", "deployment_id", deploymentID, "error", err)
	}
	return ok
}

func (w *Worker) fail(ctx context.Context, deploymentID, reason string) {
	ok, err := w.st.Fail(ctx, deploymentID, truncateReason(reason))
	if err != nil {
		w.log.Error("mark deployment failed", "deployment_id", deploymentID, "error", err)
	}
	if ok {
		w.log.Info("deployment marked failed", "deployment_id", deploymentID)
	}
}

func truncateReason(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 1800 {
		return s[:1800]
	}
	return s
}

func imageTag(slug, deploymentID string) string {
	short := strings.ReplaceAll(deploymentID, "-", "")
	if len(short) > 12 {
		short = short[:12]
	}
	return "dockyard/" + slug + ":" + short
}

func shortDigest(d string) string {
	d = strings.TrimPrefix(d, "sha256:")
	if len(d) > 12 {
		return "sha256:" + d[:12]
	}
	return d
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

var errWrongState = errors.New("deployment is not in the expected state")
