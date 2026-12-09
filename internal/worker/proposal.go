package worker

import (
	"context"
	"time"

	"github.com/dockyard/dockyard/internal/diagnose"
	"github.com/dockyard/dockyard/internal/proposals"
	"github.com/dockyard/dockyard/internal/remediate"
	"github.com/dockyard/dockyard/internal/store"
)

// proposalTTL is how long an approval request stays open. An abandoned request
// expires instead of waiting forever.
const proposalTTL = 7 * 24 * time.Hour

// recordRepairProposal stores the immutable proposal an operator must approve.
// It is created next to the remediation audit row: the remediation records the
// decision, the proposal records exactly what was proposed and against which
// configuration version.
func (w *Worker) recordRepairProposal(ctx context.Context, projectID, deploymentID, serviceID string,
	d diagnose.Diagnosis, p *remediate.Proposal, cfg store.BuildConfig) {
	if p == nil || !p.RequiresApproval {
		return
	}
	var svc *string
	if serviceID != "" {
		svc = &serviceID
	}
	rootCause := d.RootCauseCode
	if rootCause == "" {
		rootCause = d.Code
	}
	prop, err := proposals.Build(proposals.Input{
		ProjectID: projectID, DeploymentID: deploymentID, ServiceID: svc,
		SymptomCode: d.Code, RootCauseCode: rootCause,
		Evidence: map[string]any{
			"reason":        p.Reason,
			"evidence":      d.Evidence,
			"investigation": d.Investigation,
			"verification":  p.Verification,
		},
		Change: p.Changes, Scope: "project", Permission: "approval",
		ApprovalRequired: true, ConfigurationVersion: proposals.ConfigVersion(cfg),
		TTL: proposalTTL,
	})
	if err != nil {
		w.log.Warn("build repair proposal", "deployment_id", deploymentID, "error", err)
		return
	}
	if _, err := w.st.InsertProposal(ctx, prop); err != nil {
		w.log.Warn("record repair proposal", "deployment_id", deploymentID, "error", err)
	}
}

// settleProposals records whether the deployment that verified a proposal
// reached traffic. It never changes a proposal that is still awaiting approval.
func (w *Worker) settleProposals(ctx context.Context, deploymentID string, ok bool, result any) {
	if _, err := w.st.SettleProposalsForDeployment(ctx, deploymentID, ok, result); err != nil {
		w.log.Warn("settle repair proposals", "deployment_id", deploymentID, "error", err)
	}
}
