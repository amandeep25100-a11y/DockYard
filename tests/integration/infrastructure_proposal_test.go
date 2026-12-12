package integration

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/dockyard/dockyard/internal/docker"
	"github.com/dockyard/dockyard/internal/proposals"
	"github.com/dockyard/dockyard/internal/repair"
	"github.com/dockyard/dockyard/internal/store"
)

// End-to-end infrastructure repair against a real PostgreSQL database and a
// real Docker engine: create the proposal, refuse execution before approval,
// refuse a stale fingerprint, execute exactly once, verify the resource, and
// prove that the approval itself changed nothing.
func TestInfrastructureRepairProposalLifecycle(t *testing.T) {
	st := openStore(t)
	dk := dockerClient(t)
	ctx := context.Background()
	ns := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	owner, org := user(t, st, ns, "infra")
	p := project(t, st, org, owner, ns, "infra")
	network := repair.NetworkName(p.Slug)

	// The name is unique to this test. A leftover object is only removed when
	// its labels prove this project owns it.
	if info, err := dk.InspectNetwork(ctx, network); err == nil {
		if info.Labels["dockyard.managed"] != "true" || info.Labels["dockyard.project"] != p.Slug {
			t.Fatalf("network %s exists and is not owned by this test", network)
		}
		if err := dk.RemoveNetwork(ctx, network); err != nil {
			t.Fatalf("remove leftover network: %v", err)
		}
	} else if !docker.IsNotFound(err) {
		t.Fatalf("inspect network: %v", err)
	}
	t.Cleanup(func() {
		bg := context.Background()
		if info, err := dk.InspectNetwork(bg, network); err == nil &&
			info.Labels["dockyard.project"] == p.Slug &&
			info.Labels["dockyard.managed"] == "true" {
			_ = dk.RemoveNetwork(bg, network)
		}
		_, _ = st.Pool().Exec(bg, `DELETE FROM repair_proposals WHERE project_id=$1::uuid`, p.ID)
	})

	change, preconditions, fingerprint, err := repair.BuildNetworkPlan(p.Slug, network)
	if err != nil {
		t.Fatalf("build plan: %v", err)
	}
	prop, err := proposals.Build(proposals.Input{
		ProjectID: p.ID, SymptomCode: "network_missing", RootCauseCode: "project_network_absent",
		Evidence: map[string]any{"network": network, "project_slug": p.Slug},
		Change:   change, Preconditions: preconditions,
		Scope: "infrastructure", Permission: "approval", ApprovalRequired: true,
		SubjectType: proposals.SubjectNetwork, SubjectID: network,
		ObservedFingerprint: fingerprint, Risk: "low", TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("build proposal: %v", err)
	}
	saved, err := st.InsertInfrastructureProposal(ctx, prop)
	if err != nil {
		t.Fatalf("insert proposal: %v", err)
	}
	if saved.Subject() != proposals.SubjectNetwork || saved.SubjectID != network {
		t.Fatalf("stored subject = %q/%q", saved.Subject(), saved.SubjectID)
	}
	if saved.OrgID != org.ID {
		t.Fatalf("org scope = %q, want %q", saved.OrgID, org.ID)
	}
	if err := proposals.Verify(saved); err != nil {
		t.Fatalf("stored proposal does not verify: %v", err)
	}

	// A repeated pass returns the open proposal instead of a second request.
	again, err := st.InsertInfrastructureProposal(ctx, prop)
	if err != nil {
		t.Fatalf("repeat insert: %v", err)
	}
	if again.ID != saved.ID {
		t.Fatalf("a repeated pass created a second approval request (%s and %s)", saved.ID, again.ID)
	}

	// Tenant isolation: another workspace cannot resolve the project and does
	// not see the proposal.
	_, otherOrg := user(t, st, ns, "infraother")
	if _, err := st.ProjectForOrg(ctx, otherOrg.ID, p.ID, nil); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("another organization resolved this project")
	}
	otherRows, err := st.InfrastructureProposals(ctx, otherOrg.ID, 50)
	if err != nil {
		t.Fatalf("list other tenant proposals: %v", err)
	}
	for _, row := range otherRows {
		if row.ID == saved.ID {
			t.Fatal("another organization can see this proposal")
		}
	}

	// Approval is required, and execution cannot start before it.
	if _, err := st.ClaimProposalExecution(ctx, saved.ID, fingerprint); !errors.Is(err, store.ErrConflict) {
		t.Fatal("an unapproved proposal was claimable")
	}
	approved, err := st.DecideProposal(ctx, saved.ID, proposals.Approved, owner.ID)
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if approved.Status != proposals.Approved || approved.ApprovedBy == nil {
		t.Fatalf("approved proposal = %+v", approved)
	}
	if _, err := st.DecideProposal(ctx, saved.ID, proposals.Approved, owner.ID); !errors.Is(err, store.ErrConflict) {
		t.Fatal("a second approval was accepted")
	}
	// Approval is not execution: the network must still be absent.
	if info, err := dk.InspectNetwork(ctx, network); err == nil {
		t.Fatalf("approval created network %s", info.ID)
	} else if !docker.IsNotFound(err) {
		t.Fatalf("inspect after approval: %v", err)
	}

	// A changed observed state makes the proposal stale.
	if _, err := st.ClaimProposalExecution(ctx, saved.ID, repair.NetworkFingerprint(network, p.Slug, true, true)); !errors.Is(err, store.ErrConflict) {
		t.Fatal("a stale fingerprint was claimable")
	}
	claimed, err := st.ClaimProposalExecution(ctx, saved.ID, fingerprint)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if claimed.Status != proposals.Executing || claimed.ExecutionAttempts != 1 || claimed.IdempotencyKey == "" {
		t.Fatalf("claimed proposal = %+v", claimed)
	}
	if _, err := st.ClaimProposalExecution(ctx, saved.ID, fingerprint); !errors.Is(err, store.ErrConflict) {
		t.Fatal("a proposal was executed twice concurrently")
	}

	out, err := repair.New(dk, slog.New(slog.NewTextHandler(io.Discard, nil))).Execute(ctx, claimed)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if !out.Executed || !out.Verified {
		t.Fatalf("execution outcome = %+v", out)
	}
	info, err := dk.InspectNetwork(ctx, network)
	if err != nil {
		t.Fatalf("the repaired network does not exist: %v", err)
	}
	if info.Labels["dockyard.managed"] != "true" || info.Labels["dockyard.project"] != p.Slug {
		t.Fatalf("repaired network labels = %v", info.Labels)
	}

	if err := st.FinishProposalExecution(ctx, claimed.ID, proposals.Succeeded,
		map[string]any{"verified": true}, ""); err != nil {
		t.Fatalf("finish: %v", err)
	}
	if err := st.FinishProposalExecution(ctx, claimed.ID, proposals.Succeeded, nil, ""); !errors.Is(err, store.ErrConflict) {
		t.Fatal("a finished execution was recorded twice")
	}
	final, err := st.Proposal(ctx, saved.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if final.Status != proposals.Succeeded || final.VerifiedAt == nil {
		t.Fatalf("final proposal = %+v", final)
	}
	if _, err := st.ClaimProposalExecution(ctx, saved.ID, fingerprint); !errors.Is(err, store.ErrConflict) {
		t.Fatal("a succeeded proposal was executed again")
	}
}

// A verification failure is recorded as such, never as a successful repair.
func TestFailedExecutionIsNotASuccess(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	ns := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	owner, org := user(t, st, ns, "infrafail")
	p := project(t, st, org, owner, ns, "infrafail")
	defer func() {
		_, _ = st.Pool().Exec(context.Background(),
			`DELETE FROM repair_proposals WHERE project_id=$1::uuid`, p.ID)
	}()
	network := repair.NetworkName(p.Slug)
	change, pre, fingerprint, err := repair.BuildNetworkPlan(p.Slug, network)
	if err != nil {
		t.Fatalf("build plan: %v", err)
	}
	prop, err := proposals.Build(proposals.Input{
		ProjectID: p.ID, SymptomCode: "network_missing", RootCauseCode: "project_network_absent",
		Evidence: map[string]any{}, Change: change, Preconditions: pre,
		Scope: "infrastructure", Permission: "approval", ApprovalRequired: true,
		SubjectType: proposals.SubjectNetwork, SubjectID: network,
		ObservedFingerprint: fingerprint, Risk: "low", TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	saved, err := st.InsertInfrastructureProposal(ctx, prop)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	if _, err := st.DecideProposal(ctx, saved.ID, proposals.Approved, owner.ID); err != nil {
		t.Fatalf("approve: %v", err)
	}
	claimed, err := st.ClaimProposalExecution(ctx, saved.ID, fingerprint)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if err := st.FinishProposalExecution(ctx, claimed.ID, proposals.VerificationFailed,
		map[string]any{"verified": false}, "the intended state did not verify"); err != nil {
		t.Fatalf("finish: %v", err)
	}
	final, err := st.Proposal(ctx, saved.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if final.Status != proposals.VerificationFailed {
		t.Fatalf("status = %q, want verification_failed", final.Status)
	}
	if final.VerifiedAt != nil {
		t.Fatal("a failed verification set a verified timestamp")
	}
	if final.LastError == "" {
		t.Fatal("a failed execution recorded no reason")
	}
}
