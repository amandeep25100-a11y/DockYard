package api

import (
	"encoding/json"
	"net/http"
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
			// Approvable is always false now: only a repair proposal may be
			// approved, and this payload is the remediation history.
			view.Approvable = false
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

// approveRemediation is a deprecated adapter kept for API compatibility. It
// does not decide anything: it resolves the remediation to its repair proposal
// and delegates to the proposal state machine. Without a proposal the request is
// refused, so this route can never bypass the approval authority.
func (s *Server) approveRemediation(w http.ResponseWriter, r *http.Request) {
	dep, _, ok := s.deployment(w, r)
	if !ok {
		return
	}
	prop, orgID, ok := s.legacyProposal(w, r, dep.ID, r.PathValue("rid"))
	if !ok {
		return
	}
	s.approveProposal(w, r, prop, orgID, true)
}

// rejectRemediation is the deprecated counterpart: it delegates the decision to
// the proposal and never updates the remediation row directly.
func (s *Server) rejectRemediation(w http.ResponseWriter, r *http.Request) {
	dep, _, ok := s.deployment(w, r)
	if !ok {
		return
	}
	prop, orgID, ok := s.legacyProposal(w, r, dep.ID, r.PathValue("rid"))
	if !ok {
		return
	}
	s.rejectProposal(w, r, prop, orgID, true)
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
