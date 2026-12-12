package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/dockyard/dockyard/internal/proposals"
	"github.com/dockyard/dockyard/internal/reconcile"
	"github.com/dockyard/dockyard/internal/repair"
	"github.com/dockyard/dockyard/internal/store"
)

// listInfrastructureProposals lists the non-deployment proposals of the caller's
// organization. It uses the same tenant scope as every other proposal read.
func (s *Server) listInfrastructureProposals(w http.ResponseWriter, r *http.Request) {
	orgID, _, err := s.orgFor(r)
	if err != nil {
		forbidden(w, "forbidden", "no workspace available for this account")
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.St.InfrastructureProposals(r.Context(), orgID, limit)
	if err != nil {
		serverErr(w, s.Log, "list infrastructure proposals", err)
		return
	}
	out := make([]repairProposalView, 0, len(rows))
	for _, row := range rows {
		out = append(out, proposalView(row))
	}
	writeJSON(w, http.StatusOK, map[string]any{"proposals": out})
}

// executeRepairProposal runs one approved infrastructure repair.
//
// The order is deliberate and each step can refuse:
//
//	authorize → check the proposal is approved and unexpired → verify the hash
//	→ revalidate the tenant scope → observe the subject → claim the execution
//	(which re-checks the fingerprint) → execute → verify → record the result.
//
// Approval is not execution. A proposal that is pending, rejected, expired,
// superseded or already executed cannot be run, and a failed run is never
// recorded as a successful repair.
func (s *Server) executeRepairProposal(w http.ResponseWriter, r *http.Request) {
	prop, orgID, ok := s.proposal(w, r)
	if !ok {
		return
	}
	if _, _, err := s.requireWriter(r); err != nil {
		forbidden(w, "forbidden", "read-only role cannot execute repairs")
		return
	}
	if !prop.IsInfrastructure() {
		conflict(w, "not_infrastructure",
			"a deployment repair executes by queueing a repaired deployment through approval")
		return
	}
	if prop.Status == proposals.PendingApproval {
		conflict(w, "approval_required", "this repair must be approved before it can execute")
		return
	}
	if prop.Status != proposals.Approved {
		conflict(w, "not_executable", "this proposal is "+string(prop.Status)+
			"; only an approved, unexpired proposal can execute")
		return
	}
	ctx := r.Context()
	if prop.ExpiresAt != nil && !prop.ExpiresAt.After(time.Now()) {
		_ = s.St.AdvanceProposal(ctx, prop.ID, proposals.Approved, proposals.Expired,
			map[string]any{"reason": "the proposal expired before it was executed"}, "")
		conflict(w, "proposal_expired", "this proposal has expired; request a new diagnosis")
		return
	}
	if err := proposals.Verify(prop); err != nil {
		conflict(w, "proposal_tampered", err.Error())
		return
	}
	// Scope is revalidated now, not trusted from the approval request.
	if _, err := s.St.ProjectForOrg(ctx, orgID, prop.ProjectID, s.Cfg.AppURL); err != nil {
		conflict(w, "scope_changed", "the project of this repair is no longer available in this workspace")
		return
	}

	ex := repair.New(s.DK, s.Log)
	obs, fingerprint, err := ex.Observe(ctx, prop)
	if errors.Is(err, repair.ErrNoExecutor) {
		conflict(w, "no_executor", "no verified executor exists for this repair; it requires manual action")
		return
	}
	if err != nil {
		serverErr(w, s.Log, "observe repair subject", err)
		return
	}
	if obs.Exists && obs.Owned {
		// The subject was repaired by someone else while the proposal waited.
		// Executing would be redundant. The proposal is superseded, not
		// reported as an execution Dockyard did not perform.
		_ = s.St.AdvanceProposal(ctx, prop.ID, proposals.Approved, proposals.Superseded,
			map[string]any{
				"reason":     "the resource already matches the intended state; the repair is no longer necessary",
				"network_id": obs.ID,
			}, "")
		_ = s.St.ResolveDriftVerified(ctx, reconcile.Code(prop.SymptomCode), prop.SubjectID)
		s.St.Audit(ctx, orgID, userID(r), "repair_proposal.superseded", "repair_proposal", prop.ID,
			map[string]any{"subject_type": string(prop.Subject()), "subject": prop.SubjectID,
				"reason": "already satisfied", "hash": prop.ProposalHash}, clientIP(r))
		s.writeProposal(w, r, prop.ID, http.StatusOK,
			map[string]any{"executed": false, "already_satisfied": true})
		return
	}
	if obs.Exists {
		// The name is taken by a resource Dockyard cannot prove it owns. Doing
		// nothing is the only safe outcome.
		conflict(w, "ownership_unproven",
			"a resource with this name exists and Dockyard cannot prove it owns it; the repair needs manual review")
		return
	}

	claimed, err := s.St.ClaimProposalExecution(ctx, prop.ID, fingerprint)
	if errors.Is(err, store.ErrConflict) {
		conflict(w, "stale_or_not_approved",
			"the proposal is no longer approved, it expired, or the observed state changed")
		return
	}
	if err != nil {
		serverErr(w, s.Log, "claim repair execution", err)
		return
	}

	out, execErr := ex.Execute(ctx, claimed)
	status, reason := proposals.Succeeded, ""
	switch {
	case execErr != nil:
		status, reason = proposals.Failed, execErr.Error()
	case !out.Verified:
		status, reason = proposals.VerificationFailed,
			"the repair ran but the intended state did not verify"
	}
	if err := s.St.FinishProposalExecution(ctx, claimed.ID, status,
		map[string]any{"outcome": out, "observed_fingerprint": fingerprint}, reason); err != nil {
		s.Log.Warn("record repair execution", "proposal", claimed.ID, "error", err)
	}
	if status == proposals.Succeeded {
		_ = s.St.ResolveDriftVerified(ctx, reconcile.Code(prop.SymptomCode), prop.SubjectID)
	}
	s.St.Audit(ctx, orgID, userID(r), "repair_proposal.executed", "repair_proposal", claimed.ID,
		map[string]any{
			"subject_type": string(prop.Subject()), "subject": prop.SubjectID,
			"action": claimed.SymptomCode, "result": string(status),
			"executed": out.Executed, "verified": out.Verified,
			"attempt": claimed.ExecutionAttempts, "hash": claimed.ProposalHash,
		}, clientIP(r))

	code := http.StatusOK
	if status != proposals.Succeeded {
		code = http.StatusConflict
	}
	s.writeProposal(w, r, claimed.ID, code, map[string]any{
		"executed": out.Executed, "verified": out.Verified,
		"outcome": out.Detail, "error": reason,
	})
}

// writeProposal writes the reloaded proposal with the execution result, so a
// client never has to guess the final state.
func (s *Server) writeProposal(w http.ResponseWriter, r *http.Request, id string, code int, extra map[string]any) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer cancel()
	updated, err := s.St.Proposal(ctx, id)
	if err != nil {
		serverErr(w, s.Log, "reload repair proposal", err)
		return
	}
	body := map[string]any{"proposal": proposalView(updated)}
	for k, v := range extra {
		body[k] = v
	}
	writeJSON(w, code, body)
}
