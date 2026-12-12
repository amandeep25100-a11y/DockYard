package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/dockyard/dockyard/internal/proposals"
	"github.com/dockyard/dockyard/internal/remediate"
	"github.com/dockyard/dockyard/internal/store"
)

// repairProposalView adds the decoded change so a client does not have to parse
// the raw JSON, and says whether the proposal can still be decided.
type repairProposalView struct {
	proposals.Proposal
	Changes   []remediate.Change `json:"changes_detail"`
	Decidable bool               `json:"decidable"`
}

func proposalView(p proposals.Proposal) repairProposalView {
	v := repairProposalView{Proposal: p, Changes: []remediate.Change{}}
	_ = json.Unmarshal(p.ProposedChange, &v.Changes)
	if v.Changes == nil {
		v.Changes = []remediate.Change{}
	}
	notExpired := p.ExpiresAt == nil || p.ExpiresAt.After(time.Now())
	v.Decidable = p.Status == proposals.PendingApproval && p.ApprovalRequired && notExpired
	return v
}

// listRepairProposals returns a project's proposals, newest first.
func (s *Server) listRepairProposals(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.project(w, r)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.St.ProposalsForProject(r.Context(), p.ID, limit)
	if err != nil {
		s.serverErrLogged(w, "list repair proposals", err)
		return
	}
	out := make([]repairProposalView, 0, len(rows))
	for _, row := range rows {
		out = append(out, proposalView(row))
	}
	writeJSON(w, http.StatusOK, map[string]any{"proposals": out})
}

// getRepairProposal returns one proposal, scoped to the caller's workspace.
func (s *Server) getRepairProposal(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.proposal(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, proposalView(p))
}

func (s *Server) serverErrLogged(w http.ResponseWriter, op string, err error) {
	serverErr(w, s.Log, op, err)
}

// approveRepairProposal is the only approval entry point.
func (s *Server) approveRepairProposal(w http.ResponseWriter, r *http.Request) {
	prop, orgID, ok := s.proposal(w, r)
	if !ok {
		return
	}
	s.approveProposal(w, r, prop, orgID, false)
}

// approveProposal applies a pending proposal. Every caller goes through this
// function, so the hash check, the configuration-version check, the expiry
// check and the conditional database update cannot be skipped by using another
// route. The proposal state machine remains the single decision authority.
func (s *Server) approveProposal(w http.ResponseWriter, r *http.Request, prop proposals.Proposal, orgID string, viaLegacyAdapter bool) {
	if _, _, err := s.requireWriter(r); err != nil {
		forbidden(w, "forbidden", "read-only role cannot approve repairs")
		return
	}
	if prop.Status != proposals.PendingApproval {
		conflict(w, "not_pending", "this proposal is already "+string(prop.Status))
		return
	}
	if !prop.ApprovalRequired {
		conflict(w, "no_approval_needed", "this repair does not require approval")
		return
	}
	if prop.ExpiresAt != nil && !prop.ExpiresAt.After(time.Now()) {
		// Record the expiry so the row does not stay pending forever. A race
		// with another decision is resolved by the conditional update below.
		_ = s.St.AdvanceProposal(r.Context(), prop.ID, proposals.PendingApproval, proposals.Expired,
			map[string]any{"reason": "the proposal expired before it was approved"}, "")
		conflict(w, "proposal_expired", "this proposal has expired; request a new diagnosis")
		return
	}
	if err := proposals.Verify(prop); err != nil {
		conflict(w, "proposal_tampered", err.Error())
		return
	}
	project, err := s.St.ProjectForOrg(r.Context(), orgID, prop.ProjectID, s.Cfg.AppURL)
	if err != nil {
		notFound(w, "project_not_found", "project not found")
		return
	}
	if prop.IsInfrastructure() {
		// An infrastructure repair is not a build-configuration change. The
		// approval is recorded and nothing is applied: execution is a separate
		// request that revalidates the subject.
		decided, err := s.St.DecideProposal(r.Context(), prop.ID, proposals.Approved, userID(r))
		if errors.Is(err, store.ErrConflict) {
			conflict(w, "already_decided", "this proposal is no longer awaiting approval (decided or expired)")
			return
		}
		if err != nil {
			serverErr(w, s.Log, "approve infrastructure proposal", err)
			return
		}
		s.St.Audit(r.Context(), orgID, userID(r), "repair_proposal.approved", "repair_proposal", prop.ID,
			map[string]any{"subject_type": string(prop.Subject()), "subject": prop.SubjectID,
				"action": prop.SymptomCode, "hash": prop.ProposalHash, "execution": "not_started"},
			clientIP(r))
		writeJSON(w, http.StatusOK, map[string]any{
			"proposal": proposalView(decided),
			"execution": map[string]any{
				"started": false,
				"reason":  "approval does not change the infrastructure; POST /api/repair-proposals/{id}/execute to run the approved repair",
			},
		})
		return
	}
	if current := proposals.ConfigVersion(project.BuildConfig); current != prop.ConfigurationVersion {
		// The configuration moved after the proposal was made. The proposal is
		// superseded, not applied: the operator approved a different state.
		_ = s.St.AdvanceProposal(r.Context(), prop.ID, proposals.PendingApproval, proposals.Superseded,
			map[string]any{"reason": "configuration changed after the proposal was created",
				"current_version": current}, "")
		conflict(w, "stale_configuration",
			"the project configuration changed after this proposal was created; request a new diagnosis")
		return
	}
	var changes []remediate.Change
	if err := json.Unmarshal(prop.ProposedChange, &changes); err != nil {
		badRequest(w, "invalid_change", "the proposal has no readable change")
		return
	}
	next := remediate.Apply(project.BuildConfig, changes, 0, "")
	if err := validateBuildConfig(next); err != nil {
		badRequest(w, "invalid_build_config", err.Error())
		return
	}
	// The conditional update is the concurrency guard: only one approval wins,
	// and an expired proposal can never become approved.
	decided, err := s.St.DecideProposal(r.Context(), prop.ID, proposals.Approved, userID(r))
	if errors.Is(err, store.ErrConflict) {
		conflict(w, "already_decided", "this proposal is no longer awaiting approval (decided or expired)")
		return
	}
	if err != nil {
		serverErr(w, s.Log, "approve repair proposal", err)
		return
	}
	if err := s.St.UpdateProject(r.Context(), orgID, project.ID, project.Name, project.RepoBranch, next); err != nil {
		serverErr(w, s.Log, "apply approved repair", err)
		return
	}
	if prop.RemediationID != nil {
		// The remediation table is history for the decision; the proposal is
		// the authority. This is a derived status write, not a second decision.
		_ = s.St.MarkRemediationDecision(r.Context(), *prop.RemediationID, "applied", userID(r))
	}
	// The repaired deployment builds the same ref the failed one used.
	ref := project.RepoBranch
	if failed, derr := s.St.DeploymentByIDInternal(r.Context(), prop.DeploymentID); derr == nil && failed.Ref != "" {
		ref = failed.Ref
	}
	newDep, err := s.St.CreateDeployment(r.Context(), store.CreateDeploymentInput{
		Project: project, Trigger: "manual", Ref: ref, TriggeredBy: userID(r),
		IdempotencyKey: "proposal:" + prop.ID,
		BuildConfig:    next,
	})
	if err != nil {
		// The approval is recorded; the deployment can be requested again.
		serverErr(w, s.Log, "queue repaired deployment", err)
		return
	}
	if err := s.St.AdvanceProposal(r.Context(), prop.ID, proposals.Approved, proposals.Queued,
		map[string]any{"deployment": newDep.Number}, newDep.ID); err != nil {
		s.Log.Warn("advance proposal to queued", "proposal", prop.ID, "error", err)
	}
	meta := map[string]any{"rule": prop.SymptomCode, "root_cause": prop.RootCauseCode,
		"new_deployment": newDep.Number, "hash": prop.ProposalHash}
	if viaLegacyAdapter {
		meta["via"] = "legacy_remediation_endpoint"
	}
	s.St.Audit(r.Context(), orgID, userID(r), "repair_proposal.approved", "repair_proposal", prop.ID,
		meta, clientIP(r))
	if viaLegacyAdapter {
		w.Header().Set("Deprecation", "true")
		w.Header().Set("Link", `</api/repair-proposals/`+prop.ID+`/approve>; rel="successor-version"`)
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"proposal": proposalView(decided), "deployment": newDep,
	})
}

// rejectRepairProposal records a rejection. Nothing is applied and the project
// configuration is untouched.
func (s *Server) rejectRepairProposal(w http.ResponseWriter, r *http.Request) {
	prop, orgID, ok := s.proposal(w, r)
	if !ok {
		return
	}
	s.rejectProposal(w, r, prop, orgID, false)
}

func (s *Server) rejectProposal(w http.ResponseWriter, r *http.Request, prop proposals.Proposal, orgID string, viaLegacyAdapter bool) {
	if _, _, err := s.requireWriter(r); err != nil {
		forbidden(w, "forbidden", "read-only role cannot reject repairs")
		return
	}
	decided, err := s.St.DecideProposal(r.Context(), prop.ID, proposals.Rejected, userID(r))
	if errors.Is(err, store.ErrConflict) {
		conflict(w, "already_decided", "this proposal is not pending approval")
		return
	}
	if err != nil {
		serverErr(w, s.Log, "reject repair proposal", err)
		return
	}
	if prop.RemediationID != nil {
		_ = s.St.MarkRemediationDecision(r.Context(), *prop.RemediationID, "rejected", userID(r))
	}
	s.St.Audit(r.Context(), orgID, userID(r), "repair_proposal.rejected", "repair_proposal", prop.ID,
		map[string]any{"rule": prop.SymptomCode, "root_cause": prop.RootCauseCode,
			"hash": prop.ProposalHash}, clientIP(r))
	if viaLegacyAdapter {
		w.Header().Set("Deprecation", "true")
		w.Header().Set("Link", `</api/repair-proposals/`+prop.ID+`/reject>; rel="successor-version"`)
	}
	writeJSON(w, http.StatusOK, proposalView(decided))
}

// proposal loads a proposal and confirms the caller can see its project.
func (s *Server) proposal(w http.ResponseWriter, r *http.Request) (proposals.Proposal, string, bool) {
	orgID, _, err := s.orgFor(r)
	if err != nil {
		forbidden(w, "forbidden", "no workspace available for this account")
		return proposals.Proposal{}, "", false
	}
	prop, err := s.St.Proposal(r.Context(), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		notFound(w, "proposal_not_found", "no such repair proposal")
		return proposals.Proposal{}, "", false
	}
	if err != nil {
		serverErr(w, s.Log, "load repair proposal", err)
		return proposals.Proposal{}, "", false
	}
	if _, err := s.St.ProjectForOrg(r.Context(), orgID, prop.ProjectID, s.Cfg.AppURL); err != nil {
		notFound(w, "proposal_not_found", "no such repair proposal")
		return proposals.Proposal{}, "", false
	}
	return prop, orgID, true
}

// legacyProposal resolves a remediation row to its proposal. The old endpoint is
// kept for API compatibility, but it is only an adapter: without a proposal
// there is no approval path, and it never decides a remediation on its own.
func (s *Server) legacyProposal(w http.ResponseWriter, r *http.Request, deploymentID, remediationID string) (proposals.Proposal, string, bool) {
	orgID, _, err := s.orgFor(r)
	if err != nil {
		forbidden(w, "forbidden", "no workspace available for this account")
		return proposals.Proposal{}, "", false
	}
	id, convErr := strconv.ParseInt(remediationID, 10, 64)
	if convErr != nil {
		badRequest(w, "invalid_remediation", "remediation id must be a number")
		return proposals.Proposal{}, "", false
	}
	row, err := s.St.Remediation(r.Context(), deploymentID, id)
	if errors.Is(err, store.ErrNotFound) {
		notFound(w, "remediation_not_found", "no such remediation for this deployment")
		return proposals.Proposal{}, "", false
	}
	if err != nil {
		serverErr(w, s.Log, "load remediation", err)
		return proposals.Proposal{}, "", false
	}
	prop, err := s.St.ProposalForRemediation(r.Context(), row.ID)
	if errors.Is(err, store.ErrNotFound) {
		conflict(w, "proposal_required",
			"approval must go through a repair proposal; none exists for this remediation")
		return proposals.Proposal{}, "", false
	}
	if err != nil {
		serverErr(w, s.Log, "load repair proposal", err)
		return proposals.Proposal{}, "", false
	}
	if prop.DeploymentID != deploymentID {
		notFound(w, "proposal_not_found", "no such repair proposal")
		return proposals.Proposal{}, "", false
	}
	return prop, orgID, true
}
