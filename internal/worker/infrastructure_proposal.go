package worker

import (
	"context"

	"github.com/dockyard/dockyard/internal/proposals"
	"github.com/dockyard/dockyard/internal/reconcile"
	"github.com/dockyard/dockyard/internal/repair"
	"github.com/dockyard/dockyard/internal/store"
)

// proposeInfrastructureRepairs records an immutable proposal for every drift
// that needs approval and for which a verified executor exists. It never
// changes the infrastructure: approval is a separate decision, and execution is
// a separate request.
//
// A policy may name an action that has no executor. Such a drift stays in
// awaiting_approval without a proposal, which is the honest state: there is
// nothing an operator could approve that Dockyard could carry out.
func (w *Worker) proposeInfrastructureRepairs(ctx context.Context, findings []store.Finding) {
	for _, f := range findings {
		d := reconcile.Decide(f.Code)
		if !d.NeedsApproval || !reconcile.Executor(d.Action) {
			continue
		}
		switch d.Action {
		case reconcile.ActionRecreateNetwork:
			w.proposeNetworkRepair(ctx, f)
		}
	}
}

// proposeNetworkRepair proposes recreating a missing, ownership-proven project
// network. The preconditions and the observed-state fingerprint are part of the
// proposal, so execution can refuse a state that moved after approval.
func (w *Worker) proposeNetworkRepair(ctx context.Context, f store.Finding) {
	slug, _ := f.Detail["project_slug"].(string)
	network, _ := f.Detail["network"].(string)
	change, preconditions, fingerprint, err := repair.BuildNetworkPlan(slug, network)
	if err != nil {
		w.log.Warn("network repair proposal skipped", "resource", f.Resource, "error", err)
		return
	}
	prop, err := proposals.Build(proposals.Input{
		ProjectID: f.ProjectID, DeploymentID: f.DeploymentID,
		SymptomCode: string(f.Code), RootCauseCode: "project_network_absent",
		Evidence: map[string]any{
			"finding":              f.Detail,
			"observed_fingerprint": fingerprint,
		},
		Change: change, Preconditions: preconditions,
		Scope: "infrastructure", Permission: "approval", ApprovalRequired: true,
		SubjectType: proposals.SubjectNetwork, SubjectID: network,
		ObservedFingerprint: fingerprint, Risk: "low", TTL: proposalTTL,
	})
	if err != nil {
		w.log.Warn("build network repair proposal", "resource", f.Resource, "error", err)
		return
	}
	saved, err := w.st.InsertInfrastructureProposal(ctx, prop)
	if err != nil {
		w.log.Warn("record network repair proposal", "resource", f.Resource, "error", err)
		return
	}
	w.log.Info("infrastructure repair proposal recorded",
		"proposal_id", saved.ID, "subject_type", saved.SubjectType, "subject", saved.SubjectID,
		"status", saved.Status)
}
