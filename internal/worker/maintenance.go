package worker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/dockyard/dockyard/internal/state"
	"github.com/dockyard/dockyard/internal/store"
)

// jsonBytes marshals structured evidence for the remediation audit trail. A
// marshal failure yields an empty object rather than losing the record.
func jsonBytes(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte(`{}`)
	}
	return b
}

// maintenanceLoop owns recovery: interrupted builds, abandoned runtime actions,
// session and log retention.
func (w *Worker) maintenanceLoop(ctx context.Context) {
	short := time.NewTicker(30 * time.Second)
	hourly := time.NewTicker(time.Hour)
	defer short.Stop()
	defer hourly.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-short.C:
			w.recoverInterrupted(ctx)
			w.reapStalled(ctx)
			if n, err := w.st.ReclaimRuntimeJobs(ctx); err == nil && n > 0 {
				w.log.Warn("requeued abandoned runtime actions", "count", n)
			}
			// An approval request that nobody answered must not stay open.
			if n, err := w.st.ExpireProposals(ctx); err == nil && n > 0 {
				w.log.Info("expired repair proposals", "count", n)
			}
		case <-hourly.C:
			if n, err := w.st.PurgeExpiredSessions(ctx); err == nil && n > 0 {
				w.log.Info("purged expired sessions", "count", n)
			}
			if err := w.st.Prune(ctx, 7, 7, 30); err != nil {
				w.log.Warn("retention prune failed", "error", err)
			}
			if err := w.st.PruneReconcileRuns(ctx, 500); err != nil {
				w.log.Warn("prune reconcile runs", "error", err)
			}
		}
	}
}

// recoverInterrupted fails a build whose worker vanished and queues exactly one
// replacement deployment. Retries are marked with an idempotency key so a crash
// loop cannot fan out into unbounded deployments.
func (w *Worker) recoverInterrupted(ctx context.Context) {
	deps, err := w.st.InterruptedDeployments(ctx, 3)
	if err != nil {
		w.log.Warn("scan interrupted deployments", "error", err)
		return
	}
	for _, d := range deps {
		reason := "build worker lease expired; the build was interrupted"
		// Failing the interrupted deployment settles the repairs that were applied
		// to it, so the recovery record is written afterwards. Otherwise the
		// recovery itself would be swept up as failed by its own failure.
		w.fail(ctx, d.ID, reason)
		if strings.HasPrefix(d.Trigger, "rollback") {
			continue
		}
		if strings.HasPrefix(d.CommitSHA, "__recover") {
			continue
		}
		project, perr := w.st.ProjectForOrg(ctx, d.OrgID, d.ProjectID, nil)
		if perr != nil {
			continue
		}
		replacement, cerr := w.st.CreateDeployment(ctx, store.CreateDeploymentInput{
			Project:        project,
			Trigger:        "manual",
			Ref:            d.Ref,
			IdempotencyKey: "recover:" + d.ID,
			BuildConfig:    d.BuildConfig,
		})
		if cerr != nil {
			w.log.Warn("queue replacement deployment", "deployment_id", d.ID, "error", cerr)
			continue
		}
		// Worker recovery is a remediation like any other: it is recorded, and it
		// stays "applied" until the replacement deployment actually runs.
		remediationID, ierr := w.st.InsertRemediation(ctx, store.RemediationRow{
			DeploymentID: d.ID, Rule: "worker_lease_recovery", IssueID: "worker_lease_expired:" + d.ID,
			Status: "applied", Automated: true,
			Reason:       "the worker that owned this build stopped renewing its lease, so the deployment was failed instead of being left half-built, and a replacement was queued with the same configuration",
			Evidence:     jsonBytes(map[string]any{"state": d.State, "replacement_deployment": replacement.Number}),
			Verification: "the replacement deployment reaches RUNNING with the same image configuration",
		})
		if ierr != nil {
			w.log.Warn("record worker lease recovery", "deployment_id", d.ID, "error", ierr)
			continue
		}
		if err := w.st.SetRemediationFollowUp(ctx, remediationID, replacement.ID); err != nil {
			w.log.Warn("link recovery to replacement", "deployment_id", d.ID, "error", err)
		}
		w.log.Info("queued replacement deployment for interrupted build", "failed_deployment", d.ID)
	}
}

// reapStalled fails deployments that stopped progressing after their build
// finished (a worker crash during container start or traffic switch). The bound
// is generous compared with the actual step durations, so a healthy deployment
// is never touched; each failure is a persisted state transition with a reason.
func (w *Worker) reapStalled(ctx context.Context) {
	stalled, err := w.st.StalledDeployments(ctx, 5*time.Minute)
	if err != nil {
		w.log.Warn("scan stalled deployments", "error", err)
		return
	}
	for _, d := range stalled {
		reason := "deployment made no progress in " + d.State + " for over 5 minutes"
		cur, err := w.st.DeploymentState(ctx, d.ID)
		if err != nil || cur != d.State {
			continue // changed underneath us; leave it alone
		}
		if _, err := w.st.Fail(ctx, d.ID, reason); err != nil {
			w.log.Warn("fail stalled deployment", "deployment_id", d.ID, "error", err)
			continue
		}
		w.log.Warn("failed stalled deployment", "deployment_id", d.ID, "state", d.State)
		_ = w.st.InsertDrift(ctx, "deployment_stalled", d.ID, map[string]any{"state": d.State})
		w.retireDeployment(context.WithoutCancel(ctx), d.ID, "stalled deployment retired")
		_ = w.st.ResolveDrift(ctx, "deployment_stalled", d.ID)
	}
}

// CancelDeployment is used by tests and the API's cancel path; it deliberately
// goes through the state machine rather than writing state directly.
func (w *Worker) CancelDeployment(ctx context.Context, deploymentID string) error {
	cur, err := w.st.DeploymentState(ctx, deploymentID)
	if err != nil {
		return err
	}
	st := state.State(cur)
	if !state.Active(st) {
		return errors.New("deployment already finished; nothing to cancel")
	}
	return w.st.Transition(ctx, deploymentID, st, state.Cancelled, "cancelled by operator")
}
