package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/dockyard/dockyard/internal/diagnose"
	"github.com/dockyard/dockyard/internal/intel"
	"github.com/dockyard/dockyard/internal/preflight"
	"github.com/dockyard/dockyard/internal/remediate"
	"github.com/dockyard/dockyard/internal/state"
	"github.com/dockyard/dockyard/internal/store"
)

// recoveryView is the honest status of a deployment's recovery. It is derived
// from the persisted state machine and the remediation audit trail; a recovery
// is only ever reported as complete once the deployment is RUNNING.
type recoveryView struct {
	Status string `json:"status"`
	Label  string `json:"label"`
	Detail string `json:"detail"`
}

type remediationView struct {
	store.RemediationRow
	ChangesView  []remediate.Change `json:"changes_detail"`
	EvidenceView []string           `json:"evidence_detail"`
	Approvable   bool               `json:"approvable"`
}

type intelligencePayload struct {
	Deployment   store.Deployment     `json:"deployment"`
	Inspection   *intel.Report        `json:"inspection,omitempty"`
	InspectionAt *time.Time           `json:"inspection_at,omitempty"`
	GeneratedBy  string               `json:"generated_by,omitempty"`
	Preflight    *preflight.Report    `json:"preflight,omitempty"`
	Diagnoses    []diagnose.Diagnosis `json:"diagnoses"`
	Remediations []remediationView    `json:"remediations"`
	Recovery     recoveryView         `json:"recovery"`
	Taxonomy     []string             `json:"failure_taxonomy"`
}

// deploymentIntelligence returns the complete DIR record of one deployment in a
// single response: what was inspected, what preflight found, how failures were
// diagnosed and which repairs were applied or proposed.
func (s *Server) deploymentIntelligence(w http.ResponseWriter, r *http.Request) {
	dep, _, ok := s.deployment(w, r)
	if !ok {
		return
	}
	out := intelligencePayload{
		Deployment: dep, Diagnoses: []diagnose.Diagnosis{},
		Remediations: []remediationView{}, Taxonomy: diagnose.AllCodes(),
	}
	if row, err := s.St.Inspection(r.Context(), dep.ID); err == nil {
		var rep intel.Report
		if json.Unmarshal(row.Payload, &rep) == nil {
			out.Inspection = &rep
		}
		out.GeneratedBy = row.GeneratedBy
		at := row.UpdatedAt
		out.InspectionAt = &at
	}
	if row, err := s.St.Preflight(r.Context(), dep.ID); err == nil {
		var pre preflight.Report
		if json.Unmarshal(row.Payload, &pre) == nil {
			out.Preflight = &pre
		}
	}
	if rows, err := s.St.Diagnoses(r.Context(), dep.ID, 20); err == nil {
		for _, row := range rows {
			var d diagnose.Diagnosis
			if json.Unmarshal(row.Payload, &d) == nil {
				if d.Category == "" {
					d.Category = diagnose.CategoryOf(row.Code)
				}
				out.Diagnoses = append(out.Diagnoses, d)
				continue
			}
			out.Diagnoses = append(out.Diagnoses, diagnose.Diagnosis{
				Code: row.Code, Category: diagnose.CategoryOf(row.Code),
				Stage: row.Stage, Summary: row.Summary,
			})
		}
	}
	if rows, err := s.St.Remediations(r.Context(), dep.ID); err == nil {
		for _, row := range rows {
			view := remediationView{RemediationRow: row}
			_ = json.Unmarshal(row.Changes, &view.ChangesView)
			if view.ChangesView == nil {
				view.ChangesView = []remediate.Change{}
			}
			_ = json.Unmarshal(row.Evidence, &view.EvidenceView)
			if view.EvidenceView == nil {
				view.EvidenceView = []string{}
			}
			view.Approvable = row.Status == "proposed" && row.RequiresApproval
			out.Remediations = append(out.Remediations, view)
		}
	}
	out.Recovery = recoveryFor(dep, out.Remediations)
	writeJSON(w, http.StatusOK, out)
}

// recoveryFor maps the persisted state and remediation trail to a recovery
// status. It never reports "recovered" before the deployment is RUNNING.
func recoveryFor(dep store.Deployment, rs []remediationView) recoveryView {
	st := state.State(dep.State)
	pending := false
	verified := false
	// verifiedFollowUp is true only when the repair produced a new deployment,
	// so a verified in-place repair cannot hide a failure for another reason.
	verifiedFollowUp := false
	failedRepair := false
	rejected := false
	applied := false
	for _, r := range rs {
		switch r.Status {
		case "proposed":
			pending = true
		case "verified":
			verified = true
			if r.ResolvedDeploymentID != nil {
				verifiedFollowUp = true
			}
		case "applied":
			applied = true
		case "rejected":
			rejected = true
		case "failed", "expired":
			failedRepair = true
		}
	}
	switch st {
	case state.Running:
		if verified {
			return recoveryView{Status: "recovered", Label: "Recovered",
				Detail: "the deployment is serving traffic and every applied repair is verified"}
		}
		return recoveryView{Status: "none", Label: "Healthy", Detail: "the deployment is serving traffic"}
	case state.Diagnosing:
		return recoveryView{Status: "diagnosing", Label: "Diagnosing",
			Detail: "a failure was classified and a repair decision is being made"}
	case state.RemediationPlanned:
		return recoveryView{Status: "awaiting_approval", Label: "Awaiting approval",
			Detail: "a repair is proposed; nothing is applied until it is approved"}
	case state.Remediating:
		return recoveryView{Status: "repairing", Label: "Repairing",
			Detail: "an approved or automatic repair is being applied"}
	case state.Building, state.VerifyingImage:
		if applied || verified {
			return recoveryView{Status: "rebuilding", Label: "Rebuilding",
				Detail: "the repaired configuration is being rebuilt"}
		}
		return recoveryView{Status: "building", Label: "Building", Detail: "the image is being built"}
	case state.Starting, state.HealthChecking, state.Deploying:
		return recoveryView{Status: "verifying", Label: "Verifying",
			Detail: "the candidate container is being verified before traffic moves"}
	case state.Failed:
		if pending {
			return recoveryView{Status: "awaiting_approval", Label: "Awaiting approval",
				Detail: "the deployment failed and a proposed repair is waiting for your decision"}
		}
		// An approved repair queues a new deployment; this record stays FAILED,
		// so only a verified follow-up makes the recovery complete. A repair that
		// was verified in place did not stop this deployment from failing.
		if verifiedFollowUp {
			return recoveryView{Status: "recovered", Label: "Recovered",
				Detail: "the repair was verified by a follow-up deployment that is serving traffic"}
		}
		if verified {
			return recoveryView{Status: "manual_intervention", Label: "Manual intervention required",
				Detail: "a repair was verified, but the deployment failed for another reason; the failure evidence is below"}
		}
		if rejected {
			return recoveryView{Status: "manual_intervention", Label: "Manual intervention required",
				Detail: "the proposed repair was rejected, so nothing was applied; the failure evidence is below"}
		}
		if failedRepair {
			return recoveryView{Status: "manual_intervention", Label: "Manual intervention required",
				Detail: "the attempted repair was not verified; the failure evidence is below"}
		}
		return recoveryView{Status: "manual_intervention", Label: "Manual intervention required",
			Detail: "no safe automatic repair exists for this failure"}
	}
	return recoveryView{Status: "none", Label: "Not started", Detail: "no recovery activity recorded"}
}

// approveRemediation applies a proposed repair to the project configuration and
// queues a new deployment with it. The original deployment record is never
// rewritten: approval produces a new attempt, which keeps history immutable.
func (s *Server) approveRemediation(w http.ResponseWriter, r *http.Request) {
	dep, orgID, ok := s.deployment(w, r)
	if !ok {
		return
	}
	if _, _, err := s.requireWriter(r); err != nil {
		forbidden(w, "forbidden", "read-only role cannot approve repairs")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("rid"), 10, 64)
	if err != nil {
		badRequest(w, "invalid_remediation", "remediation id must be a number")
		return
	}
	row, err := s.St.Remediation(r.Context(), dep.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		notFound(w, "remediation_not_found", "no such remediation for this deployment")
		return
	}
	if err != nil {
		serverErr(w, s.Log, "load remediation", err)
		return
	}
	if row.Status != "proposed" {
		conflict(w, "not_proposed", "this remediation is already "+row.Status)
		return
	}
	if !row.RequiresApproval {
		conflict(w, "no_approval_needed", "this repair does not require approval")
		return
	}
	var proposal remediate.Proposal
	var changes []remediate.Change
	_ = json.Unmarshal(row.Changes, &changes)
	proposal = remediate.Proposal{
		Rule: row.Rule, IssueID: row.IssueID, Reason: row.Reason, Changes: changes,
		Verification: row.Verification, Automated: row.Automated,
		RequiresApproval: row.RequiresApproval, Dockerfile: row.GeneratedConfig,
	}
	allowed, _, why := remediate.Authorize(&proposal)
	if !allowed {
		forbidden(w, "repair_not_permitted", why)
		return
	}
	project, err := s.St.ProjectForOrg(r.Context(), orgID, dep.ProjectID, s.Cfg.AppURL)
	if err != nil {
		notFound(w, "project_not_found", "project not found")
		return
	}
	next := remediate.Apply(project.BuildConfig, changes, dep.BuildConfig.Port, dep.BuildConfig.HealthPath)
	if err := validateBuildConfig(next); err != nil {
		badRequest(w, "invalid_build_config", err.Error())
		return
	}
	if err := s.St.UpdateProject(r.Context(), orgID, project.ID, project.Name, project.RepoBranch, next); err != nil {
		serverErr(w, s.Log, "apply approved repair", err)
		return
	}
	if err := s.St.UpdateRemediation(r.Context(), row.ID, "applied", "", next, userID(r)); err != nil {
		serverErr(w, s.Log, "record approval", err)
		return
	}
	newDep, err := s.St.CreateDeployment(r.Context(), store.CreateDeploymentInput{
		Project: project, Trigger: "manual", Ref: dep.Ref, TriggeredBy: userID(r),
		IdempotencyKey: "repair:" + strconv.FormatInt(row.ID, 10),
		BuildConfig:    next,
	})
	if err != nil {
		serverErr(w, s.Log, "queue repaired deployment", err)
		return
	}
	// Verification belongs to the follow-on deployment: the repair is only
	// verified if that deployment reaches RUNNING.
	if err := s.St.SetRemediationFollowUp(r.Context(), row.ID, newDep.ID); err != nil {
		serverErr(w, s.Log, "link repair to follow-up deployment", err)
		return
	}
	s.St.Audit(r.Context(), orgID, userID(r), "deployment.remediation_approved", "deployment", dep.ID,
		map[string]any{"remediation_id": row.ID, "rule": row.Rule, "new_deployment": newDep.Number}, clientIP(r))
	writeJSON(w, http.StatusAccepted, map[string]any{
		"approved": true, "remediation_id": row.ID, "deployment": newDep,
	})
}

// rejectRemediation records an operator decision against a proposed repair. The
// deployment stays failed and nothing is applied.
func (s *Server) rejectRemediation(w http.ResponseWriter, r *http.Request) {
	dep, orgID, ok := s.deployment(w, r)
	if !ok {
		return
	}
	if _, _, err := s.requireWriter(r); err != nil {
		forbidden(w, "forbidden", "read-only role cannot reject repairs")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("rid"), 10, 64)
	if err != nil {
		badRequest(w, "invalid_remediation", "remediation id must be a number")
		return
	}
	row, err := s.St.Remediation(r.Context(), dep.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		notFound(w, "remediation_not_found", "no such remediation for this deployment")
		return
	}
	if err != nil {
		serverErr(w, s.Log, "load remediation", err)
		return
	}
	if row.Status != "proposed" {
		conflict(w, "not_proposed", "this remediation is already "+row.Status)
		return
	}
	if err := s.St.UpdateRemediation(r.Context(), row.ID, "rejected", "", nil, userID(r)); err != nil {
		serverErr(w, s.Log, "reject remediation", err)
		return
	}
	s.St.Audit(r.Context(), orgID, userID(r), "deployment.remediation_rejected", "deployment", dep.ID,
		map[string]any{"remediation_id": row.ID, "rule": row.Rule}, clientIP(r))
	writeJSON(w, http.StatusOK, map[string]any{"rejected": true, "remediation_id": row.ID})
}

// intelligenceMetrics reports DIR activity aggregated from stored rows. Windowed
// and all-time figures are labelled separately; nothing is estimated.
func (s *Server) intelligenceMetrics(w http.ResponseWriter, r *http.Request) {
	orgID, _, err := s.orgFor(r)
	if err != nil {
		forbidden(w, "forbidden", "no workspace available for this account")
		return
	}
	window := r.URL.Query().Get("window")
	var since time.Time
	switch window {
	case "", "24h":
		since = time.Now().Add(-24 * time.Hour)
		window = "24h"
	case "7d":
		since = time.Now().Add(-7 * 24 * time.Hour)
	case "30d":
		since = time.Now().Add(-30 * 24 * time.Hour)
	case "all":
		since = time.Time{}
	default:
		badRequest(w, "invalid_window", "window must be 24h, 7d, 30d or all")
		return
	}
	m, err := s.St.IntelligenceMetricsForOrg(r.Context(), orgID, since)
	if err != nil {
		serverErr(w, s.Log, "intelligence metrics", err)
		return
	}
	m.Window = window
	writeJSON(w, http.StatusOK, m)
}
