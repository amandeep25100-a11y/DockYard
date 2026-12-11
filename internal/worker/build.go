package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/dockyard/dockyard/internal/build"
	"github.com/dockyard/dockyard/internal/diagnose"
	"github.com/dockyard/dockyard/internal/intel"
	"github.com/dockyard/dockyard/internal/preflight"
	"github.com/dockyard/dockyard/internal/remediate"
	"github.com/dockyard/dockyard/internal/state"
	"github.com/dockyard/dockyard/internal/store"
)

// lineRing keeps the most recent build output in memory so a failure can be
// classified without a second database round trip. The database remains the
// authoritative log store.
type lineRing struct {
	mu    sync.Mutex
	lines []string
	max   int
}

func newLineRing(max int) *lineRing { return &lineRing{max: max} }

func (r *lineRing) Add(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, line)
	if len(r.lines) > r.max {
		r.lines = r.lines[len(r.lines)-r.max:]
	}
}

func (r *lineRing) Lines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.lines))
	copy(out, r.lines)
	return out
}

// buildRun is the per-deployment state of one build attempt sequence.
type buildRun struct {
	dep  store.Deployment
	proj store.Project
	cfg  store.BuildConfig
	rep  *intel.Report
	pre  *preflight.Report
	ring *lineRing
	logs *logBuffer
	// attempts is the number of automatic repairs already applied. It is
	// re-read from the database at the start so a worker restart cannot reset
	// the budget.
	attempts     int
	ruleAttempts map[string]int
	// pendingID is a repair recorded before the build (needs approval).
	pendingID int64
	// preflightDiagnosis is the diagnosis recorded while inspecting. It is
	// reused instead of classifying the same failure a second time.
	preflightDiagnosis *diagnose.Diagnosis
	// nestedRecorded avoids recording the same informational repair twice.
	nestedRecorded bool
}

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
	defer logs.Close()
	ring := newLineRing(240)
	logf := func(stream, line string) {
		logs.Write(stream, line)
		ring.Add(line)
	}

	run := &buildRun{
		dep: dep, proj: project, cfg: dep.BuildConfig, ring: ring, logs: logs,
		ruleAttempts: map[string]int{},
	}
	if attempts, perRule, err := w.st.RemediationBudget(jobCtx, dep.ID); err == nil {
		run.attempts, run.ruleAttempts = attempts, perRule
	}

	// A project with service definitions, or a repository that declares several
	// services, is deployed as one application. A single-service project returns
	// nil here and continues on the classic path, unchanged.
	plan, appErr := w.maybeApplication(jobCtx, run, logf)
	if appErr != nil {
		reason := appErr.Error()
		finished := w.finishBuildFailure(context.WithoutCancel(ctx), dep.ID, reason)
		if finished {
			_ = w.st.FinishJob(context.WithoutCancel(ctx), job.ID, "failed", reason)
		} else {
			_ = w.st.FinishJob(context.WithoutCancel(ctx), job.ID, "cancelled", reason)
		}
		w.log.Warn("application build failed", "deployment_id", dep.ID, "error", reason)
		return
	}
	if plan != nil {
		w.finishApplicationBuild(jobCtx, job, dep, plan, logf)
		return
	}

	res, buildErr := w.buildWithRemediation(jobCtx, run, logf)
	if buildErr != nil {
		reason := buildErr.Error()
		select {
		case <-jobCtx.Done():
			// Cancelled or timed out by the worker, not by the application.
			if ctx.Err() == nil && strings.Contains(reason, "cancel") {
				w.cancelRun(dep.ID, reason)
				_ = w.st.FinishJob(context.WithoutCancel(ctx), job.ID, "cancelled", reason)
				return
			}
		default:
		}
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
	// The image has been inspected and its digest recorded: only now is the
	// deployment IMAGE_READY.
	w.advance(ctxw, dep.ID, state.VerifyingImage, "verifying the built image")
	if err := w.advance(ctxw, dep.ID, state.ImageReady,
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

// buildWithRemediation runs the build, and on failure diagnoses it and applies a
// permitted repair before retrying. The loop is bounded by the remediation
// budget, so a failing build can never spin.
func (w *Worker) buildWithRemediation(ctx context.Context, run *buildRun, logf func(string, string)) (*build.Result, error) {
	for {
		res, err := w.builder.Run(ctx, build.Request{
			DeploymentID: run.dep.ID,
			RepoURL:      run.proj.RepoURL,
			Ref:          firstNonEmpty(run.dep.Ref, run.proj.RepoBranch),
			CommitSHA:    run.dep.CommitSHA,
			BuildConfig:  run.cfg,
			ImageTag:     imageTag(run.proj.Slug, run.dep.ID),
			Logf:         logf,
			OnCommit: func(sha, msg, author string) {
				if err := w.st.SetDeploymentCommit(context.WithoutCancel(ctx), run.dep.ID, sha, msg, author); err != nil {
					w.log.Warn("persist checked-out commit", "deployment_id", run.dep.ID, "error", err)
				}
			},
			OnInspect: func(rep *intel.Report) error {
				return w.onInspected(ctx, run, rep)
			},
			OnBuildStart: func() error {
				return w.advance(ctx, run.dep.ID, state.Building, "image build started")
			},
		})
		if err == nil {
			return res, nil
		}
		if ctx.Err() != nil {
			return nil, err
		}

		var d diagnose.Diagnosis
		switch f := diagnose.UnwrapFailure(err); {
		case run.preflightDiagnosis != nil:
			// The inspection stage already classified this failure with richer
			// evidence; record it once, not twice.
			d = *run.preflightDiagnosis
		case f != nil && f.Investigation != nil:
			// The build plane investigated the failure against the checkout.
			// Its root cause and evidence replace a log-only classification.
			d = *f.Investigation
			w.persistDiagnosis(ctx, run.dep.ID, d, err)
		default:
			d = diagnose.Classify(diagnose.Input{
				Stage: stageOf(err), Err: err, Logs: run.ring.Lines(),
			})
			w.persistDiagnosis(ctx, run.dep.ID, d, err)
		}
		logf("system", fmt.Sprintf("diagnosis %s (%s/%s): %s", d.Code, d.Category, d.Severity, d.RootCause))

		// A repair recorded before the build (needing approval) is not retried.
		if run.pendingID != 0 {
			return nil, errors.New(blockedMessage(d, run))
		}

		proposal, refusal := remediate.Propose(remediate.Input{
			Diagnosis: d, Report: run.rep, Config: run.cfg,
			Attempts: run.attempts, RuleAttempts: run.ruleAttempts,
		})
		if proposal == nil {
			return nil, errors.New(failureMessage(d, refusal))
		}
		allowed, needsApproval, why := remediate.Authorize(proposal)
		if !allowed {
			return nil, errors.New(failureMessage(d, why))
		}
		if needsApproval {
			id, recErr := w.recordProposal(ctx, run.dep.ID, proposal, 1)
			if recErr != nil {
				w.log.Warn("record proposal", "error", recErr)
			}
			run.pendingID = id
			w.recordRepairProposal(ctx, run.proj.ID, run.dep.ID, "", d, proposal, run.cfg)
			return nil, errors.New(failureMessage(d, "a repair was proposed and needs your approval: "+proposal.Reason))
		}
		next, applyErr := w.applyRepair(ctx, run.dep.ID, run.dep.OrgID, run.cfg, proposal, run.attempts+1)
		if applyErr != nil {
			return nil, applyErr
		}
		run.cfg = next
		run.attempts++
		run.ruleAttempts[proposal.Rule]++
		if run.attempts >= remediate.MaxAttempts {
			d2 := d
			d2.Code = diagnose.CodeRemediationExhaust
			d2.Summary = "no further safe repair is available"
			d2.RootCause = "the automatic repair budget for this deployment is exhausted"
			w.persistDiagnosis(ctx, run.dep.ID, d2, nil)
			return nil, errors.New(failureMessage(d2, "the automatic repair budget is exhausted"))
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(proposal.Backoff):
		}
	}
}

// onInspected persists the inspection and preflight reports and enforces the
// policy gate. It runs inside the build, after the repository has been cloned.
func (w *Worker) onInspected(ctx context.Context, run *buildRun, rep *intel.Report) error {
	run.rep = rep
	if err := w.advanceFrom(ctx, run.dep.ID, state.Cloning, state.Inspecting,
		fmt.Sprintf("inspected %d files: %s", rep.ScannedFiles, describeMode(rep))); err != nil {
		w.log.Warn("transition to INSPECTING failed", "error", err)
	}
	payload, err := json.Marshal(rep)
	if err != nil {
		payload = []byte(`{}`)
	}
	generatedBy := ""
	if rep.GeneratedDockerfile != "" {
		generatedBy = strings.Join(rep.GeneratedFrom, ", ")
	}
	if err := w.st.UpsertInspection(ctx, store.InspectionRow{
		DeploymentID: run.dep.ID, Mode: string(rep.Mode), Monorepo: rep.Monorepo,
		BuildRoot: rep.BuildRoot, Frameworks: rep.Frameworks, Payload: payload,
		GeneratedBy: generatedBy,
	}); err != nil {
		w.log.Warn("persist inspection", "deployment_id", run.dep.ID, "error", err)
	}

	// Adopt configuration the application itself declares. This is not an
	// invention: the port and the health route come from the repository (an
	// EXPOSE line, a start command, a declared route) and are recorded on the
	// deployment snapshot before the container is verified with them.
	derived := []string{}
	if run.cfg.Port == 0 && rep.Port > 0 {
		run.cfg.Port = rep.Port
		derived = append(derived, fmt.Sprintf("port %d", rep.Port))
	}
	if run.cfg.HealthPath == "" && rep.HealthPath != "" && rep.HealthPath != "/" {
		run.cfg.HealthPath = rep.HealthPath
		derived = append(derived, "health path "+rep.HealthPath)
	}
	if len(derived) > 0 {
		if err := w.st.UpdateDeploymentBuildConfig(ctx, run.dep.ID, run.cfg); err != nil {
			w.log.Warn("persist derived configuration", "error", err)
		}
		_ = w.st.AddDeploymentNote(ctx, run.dep.ID,
			"using the application's declared "+strings.Join(derived, " and "))
	}

	envKeys, _ := w.st.EnvKeys(ctx, run.proj.ID)
	pre := preflight.Assess(preflight.Input{Report: rep, Config: run.cfg, EnvKeys: envKeys})
	run.pre = &pre
	prePayload, _ := json.Marshal(pre)
	if err := w.st.UpsertPreflight(ctx, store.PreflightRow{
		DeploymentID: run.dep.ID, BuildReady: pre.Ready, Blocked: pre.Blocked,
		FindingCount: len(pre.Findings), Payload: prePayload,
	}); err != nil {
		w.log.Warn("persist preflight", "deployment_id", run.dep.ID, "error", err)
	}
	if err := w.advanceFrom(ctx, run.dep.ID, state.Inspecting, state.Preflight,
		"preflight: "+pre.Summary); err != nil {
		w.log.Warn("transition to PREFLIGHT failed", "error", err)
	}

	// An informational repair that is simply how the build is configured.
	if proposal, reason := remediate.ProposeForRepository(rep, run.cfg); proposal != nil {
		if proposal.Rule == "nested_service_configuration" && !run.nestedRecorded {
			run.nestedRecorded = true
			if id, err := w.recordProposal(ctx, run.dep.ID, proposal, 1); err == nil {
				_ = w.st.UpdateRemediation(ctx, id, "verified", "", nil, "")
			}
		} else if proposal.RequiresApproval {
			id, err := w.recordProposal(ctx, run.dep.ID, proposal, 1)
			if err != nil {
				w.log.Warn("record proposal", "error", err)
			}
			run.pendingID = id
			run.cfg.Architecture = ""
			d := diagnose.Diagnosis{
				Code: diagnose.CodePreflightBlocked, Category: diagnose.CategoryInfrastructure,
				Severity: diagnose.SeverityMedium, Stage: "preflight",
				Summary:   "the deployment architecture needs approval",
				RootCause: proposal.Reason,
				Evidence:  proposal.Evidence,
				LogLines:  run.ring.Lines(),
			}
			w.persistDiagnosis(ctx, run.dep.ID, d, nil)
			run.preflightDiagnosis = &d
			return &diagnose.Failure{Code: diagnose.CodePreflightBlocked, Stage: "preflight",
				Message: blockedMessage(d, run), Evidence: proposal.Evidence}
		} else if reason != "" {
			w.log.Info("no repository-level repair", "reason", reason)
		}
	}

	if pre.Blocked {
		blocking := pre.Blocking()
		d := diagnose.Diagnosis{
			Code: diagnose.CodePreflightBlocked, Category: diagnose.CategoryInfrastructure,
			Severity: diagnose.SeverityMedium, Stage: "preflight",
			Summary:   "preflight found a blocking condition",
			RootCause: blocking[0].RootCause,
			Evidence:  findingEvidence(blocking),
			LogLines:  run.ring.Lines(),
		}
		w.persistDiagnosis(ctx, run.dep.ID, d, nil)
		run.preflightDiagnosis = &d
		return &diagnose.Failure{Code: diagnose.CodePreflightBlocked, Stage: "preflight",
			Message:  "preflight blocked the build: " + blocking[0].RootCause,
			Evidence: findingEvidence(blocking)}
	}
	return nil
}

func findingEvidence(fs []preflight.Finding) []string {
	out := []string{}
	for _, f := range fs {
		out = append(out, f.ID+": "+f.RootCause)
		out = append(out, f.Evidence...)
		if len(out) >= 12 {
			break
		}
	}
	return out
}

func describeMode(rep *intel.Report) string {
	switch rep.Mode {
	case intel.ModeDockerfile:
		return "building with " + rep.DockerfilePath
	case intel.ModeSingle:
		return "single service in " + orRoot(rep.BuildRoot) + "/"
	case intel.ModeComposed:
		return "generated multi-service configuration"
	}
	return string(rep.Mode)
}

func orRoot(p string) string {
	if strings.TrimSpace(p) == "" {
		return "the repository root"
	}
	return p
}

// recordProposal stores a remediation decision and returns its id.
func (w *Worker) recordProposal(ctx context.Context, deploymentID string, p *remediate.Proposal, attempt int) (int64, error) {
	evidence, _ := json.Marshal(p.Evidence)
	changes, _ := json.Marshal(p.Changes)
	status := "proposed"
	if p.Automated && !p.RequiresApproval {
		status = "applied"
	}
	return w.st.InsertRemediation(ctx, store.RemediationRow{
		DeploymentID: deploymentID, Rule: p.Rule, IssueID: p.IssueID, Status: status,
		Automated: p.Automated, RequiresApproval: p.RequiresApproval, Reason: p.Reason,
		Evidence: evidence, Changes: changes, Verification: p.Verification,
		GeneratedConfig: p.Dockerfile, Attempt: attempt,
	})
}

// applyRepair records and applies one automatic repair, then moves the
// deployment through the diagnosis states so the timeline shows the repair and
// the next attempt starts from a known state.
func (w *Worker) applyRepair(ctx context.Context, deploymentID, orgID string, cfg store.BuildConfig, p *remediate.Proposal, attempt int) (store.BuildConfig, error) {
	id, err := w.recordProposal(ctx, deploymentID, p, attempt)
	if err != nil {
		return cfg, fmt.Errorf("could not record the repair: %w", err)
	}
	next := applyChanges(cfg, p)
	if err := w.st.UpdateDeploymentBuildConfig(ctx, deploymentID, next); err != nil {
		w.log.Warn("persist repaired build configuration", "error", err)
	}
	w.st.Audit(ctx, orgID, "", "deployment.remediation_applied", "deployment", deploymentID,
		map[string]any{"rule": p.Rule, "reason": p.Reason, "attempt": attempt}, "")
	_ = w.st.UpdateRemediation(ctx, id, "applied", "", next, "")
	_ = w.st.AddDeploymentNote(ctx, deploymentID, "repair applied: "+p.Rule+" — "+p.Reason)

	if err := w.advance(ctx, deploymentID, state.Diagnosing, "diagnosing: "+p.IssueID); err != nil {
		w.log.Warn("transition to DIAGNOSING failed", "error", err)
	}
	if err := w.advance(ctx, deploymentID, state.RemediationPlanned, "repair planned: "+p.Rule); err != nil {
		w.log.Warn("transition to REMEDIATION_PLANNED failed", "error", err)
	}
	if err := w.advance(ctx, deploymentID, state.Remediating, "applying repair: "+p.Rule); err != nil {
		w.log.Warn("transition to REMEDIATING failed", "error", err)
	}
	w.log.Info("remediation applied", "deployment_id", deploymentID, "rule", p.Rule, "attempt", attempt)
	return next, nil
}

// applyChanges mutates a build configuration snapshot deterministically.
func applyChanges(cfg store.BuildConfig, p *remediate.Proposal) store.BuildConfig {
	return remediate.Apply(cfg, p.Changes, p.Port, p.HealthPath)
}

func (w *Worker) persistDiagnosis(ctx context.Context, deploymentID string, d diagnose.Diagnosis, err error) {
	payload, _ := json.Marshal(d)
	if _, insertErr := w.st.InsertDiagnosis(ctx, store.DiagnosisRow{
		DeploymentID: deploymentID, Stage: d.Stage, Code: d.Code, Category: string(d.Category),
		Severity: string(d.Severity), Summary: d.Summary, Retryable: d.Retryable, Payload: payload,
	}); insertErr != nil {
		w.log.Warn("persist diagnosis", "deployment_id", deploymentID, "error", insertErr)
	}
	_ = w.st.AddDeploymentNote(ctx, deploymentID,
		fmt.Sprintf("diagnosis %s: %s", d.Code, d.Summary))
	if err != nil {
		_ = err
	}
}

func failureMessage(d diagnose.Diagnosis, refusal string) string {
	msg := fmt.Sprintf("%s (%s). %s", d.Summary, d.Code, d.RootCause)
	if !strings.HasSuffix(msg, ".") {
		msg += "."
	}
	if refusal != "" {
		msg += " No automatic repair was applied: " + refusal + "."
	}
	return msg
}

func blockedMessage(d diagnose.Diagnosis, run *buildRun) string {
	return fmt.Sprintf("deployment needs approval: %s. Approve the proposed repair from the deployment intelligence panel to continue.", d.RootCause)
}

func (w *Worker) cancelRun(deploymentID, reason string) {
	cur, err := w.st.DeploymentState(context.WithoutCancel(context.Background()), deploymentID)
	if err != nil {
		return
	}
	st := state.State(cur)
	if st == state.Cancelled || state.Terminal(st) {
		return
	}
	_ = w.st.Transition(context.WithoutCancel(context.Background()), deploymentID, st, state.Cancelled, reason)
}

// stageOf names the pipeline stage a failure came from, which is what makes a
// diagnosis explain "where" as well as "what".
func stageOf(err error) string {
	if f := diagnose.UnwrapFailure(err); f != nil && f.Stage != "" {
		return f.Stage
	}
	return "build"
}

// advance moves the deployment to a target state from whatever state it is in,
// using a compare-and-set transition. It is deliberately tolerant: if the
// deployment already moved (for example because an operator cancelled it), the
// caller is told and stops.
func (w *Worker) advance(ctx context.Context, deploymentID string, target state.State, reason string) error {
	cur, err := w.st.DeploymentState(ctx, deploymentID)
	if err != nil {
		return err
	}
	from := state.State(cur)
	if from == target {
		return nil
	}
	if !state.CanTransition(from, target) {
		return fmt.Errorf("%w: %s → %s", state.ErrInvalidTransition, from, target)
	}
	return w.st.Transition(ctx, deploymentID, from, target, reason)
}

// advanceFrom transitions only when the deployment is still in the expected
// state, so a retry that re-inspects does not try to re-enter a past state.
func (w *Worker) advanceFrom(ctx context.Context, deploymentID string, from, to state.State, reason string) error {
	cur, err := w.st.DeploymentState(ctx, deploymentID)
	if err != nil {
		return err
	}
	if state.State(cur) != from {
		return nil
	}
	return w.st.Transition(ctx, deploymentID, from, to, reason)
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
				// A finished job cannot be renewed. That is not a lost lease: the
				// build completed and the deployment continues. Only a job that is
				// still open but no longer ours means another worker took over.
				if errors.Is(err, store.ErrConflict) {
					if st, serr := w.st.JobState(ctx, jobID); serr == nil &&
						(st == "succeeded" || st == "failed" || st == "cancelled") {
						return
					}
				}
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
		// An applied repair that never reached RUNNING is not a success.
		_ = w.st.SettleRemediations(ctx, deploymentID, "failed", truncateReason(reason))
		w.settleProposals(ctx, deploymentID, false, map[string]any{"reason": truncateReason(reason)})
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
