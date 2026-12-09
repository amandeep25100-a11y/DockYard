package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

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
	v.Decidable = p.Status == proposals.PendingApproval && p.ApprovalRequired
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
		serverErr(w, s.Log, "list repair proposals", err)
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

// approveRepairProposal applies an approved change to the project configuration
// and queues a new deployment. The proposal is revalidated first: its hash must
// match its content and the configuration it was computed against must still be
// current, so a stale approval can never apply to a different configuration.
func (s *Server) approveRepairProposal(w http.ResponseWriter, r *http.Request) {
	prop, orgID, ok := s.proposal(w, r)
	if !ok {
		return
	}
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
	if err := proposals.Verify(prop); err != nil {
		conflict(w, "proposal_tampered", err.Error())
		return
	}
	project, err := s.St.ProjectForOrg(r.Context(), orgID, prop.ProjectID, s.Cfg.AppURL)
	if err != nil {
		notFound(w, "project_not_found", "project not found")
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
	// The conditional update is the concurrency guard: only one approval wins.
	decided, err := s.St.DecideProposal(r.Context(), prop.ID, proposals.Approved, userID(r))
	if errors.Is(err, store.ErrConflict) {
		conflict(w, "already_decided", "this proposal was already decided")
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
	s.St.Audit(r.Context(), orgID, userID(r), "repair_proposal.approved", "repair_proposal", prop.ID,
		map[string]any{"rule": prop.SymptomCode, "root_cause": prop.RootCauseCode,
			"new_deployment": newDep.Number, "hash": prop.ProposalHash}, clientIP(r))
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
	s.St.Audit(r.Context(), orgID, userID(r), "repair_proposal.rejected", "repair_proposal", prop.ID,
		map[string]any{"rule": prop.SymptomCode, "root_cause": prop.RootCauseCode,
			"hash": prop.ProposalHash}, clientIP(r))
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
