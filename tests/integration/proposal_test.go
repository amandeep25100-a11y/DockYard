package integration

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/dockyard/dockyard/internal/proposals"
	"github.com/dockyard/dockyard/internal/store"
)

// proposalFixture creates an isolated project and deployment and returns both.
func proposalFixture(t *testing.T, st *store.Store, tag string) (store.Project, store.Deployment) {
	t.Helper()
	ctx := context.Background()
	ns := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	owner, org := user(t, st, ns, tag)
	p := project(t, st, org, owner, ns, tag)
	d, err := st.CreateDeployment(ctx, store.CreateDeploymentInput{
		Project: p, Trigger: "manual", Ref: "main",
		IdempotencyKey: "proposal-" + ns + "-" + tag, BuildConfig: p.BuildConfig,
	})
	if err != nil {
		t.Fatalf("create deployment: %v", err)
	}
	return p, d
}

func buildProposal(t *testing.T, p store.Project, d store.Deployment, ttl time.Duration, root string) proposals.Proposal {
	t.Helper()
	prop, err := proposals.Build(proposals.Input{
		ProjectID: p.ID, DeploymentID: d.ID,
		SymptomCode: "build_failed", RootCauseCode: "dockerignore_exclude",
		Evidence: map[string]any{"file": "Dockerfile", "pattern": "app"},
		Change:   []map[string]any{{"field": "build_root", "value": root}},
		// Approval is required: only the proposal state machine may decide it.
		ApprovalRequired:     true,
		ConfigurationVersion: proposals.ConfigVersion(p.BuildConfig),
		TTL:                  ttl,
	})
	if err != nil {
		t.Fatalf("build proposal: %v", err)
	}
	return prop
}

func proposalAuditCount(t *testing.T, st *store.Store, id string) int {
	t.Helper()
	var n int
	if err := st.Pool().QueryRow(context.Background(), `
		SELECT count(*) FROM audit_logs
		WHERE action='repair_proposal.expired' AND target_id=$1`, id).Scan(&n); err != nil {
		t.Fatalf("count expiry audit rows: %v", err)
	}
	return n
}

// An expired proposal cannot be approved, is expired exactly once, is audited,
// and its immutable evidence is not rewritten.
func TestProposalExpiryIsAtomicAndAudited(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	p, d := proposalFixture(t, st, "xpa")

	prop, err := st.InsertProposal(ctx, buildProposal(t, p, d, -time.Minute, "app"))
	if err != nil {
		t.Fatalf("insert proposal: %v", err)
	}
	if prop.ExpiresAt == nil || prop.ExpiresAt.After(time.Now()) {
		t.Fatalf("fixture must be overdue, expires_at=%v", prop.ExpiresAt)
	}
	before := string(prop.EvidenceSnapshot)

	// The conditional update in DecideProposal refuses an overdue proposal even
	// before the maintenance sweep marks it.
	if _, err := st.DecideProposal(ctx, prop.ID, proposals.Approved, ""); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("expired proposal approval error = %v, want ErrConflict", err)
	}
	if _, err := st.ExpireProposals(ctx); err != nil {
		t.Fatalf("expire proposals: %v", err)
	}
	got, err := st.Proposal(ctx, prop.ID)
	if err != nil {
		t.Fatalf("reload proposal: %v", err)
	}
	if got.Status != proposals.Expired {
		t.Fatalf("status = %q, want expired", got.Status)
	}
	if string(got.EvidenceSnapshot) != before {
		t.Fatal("expiration changed the proposal evidence")
	}
	if n := proposalAuditCount(t, st, prop.ID); n != 1 {
		t.Fatalf("expiry audit rows = %d, want 1", n)
	}
	// Duplicate processing is harmless.
	if _, err := st.ExpireProposals(ctx); err != nil {
		t.Fatalf("second expire run: %v", err)
	}
	if n := proposalAuditCount(t, st, prop.ID); n != 1 {
		t.Fatalf("second run wrote another audit row (count=%d)", n)
	}
	if _, err := st.DecideProposal(ctx, prop.ID, proposals.Approved, ""); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("approval after expiry error = %v, want ErrConflict", err)
	}

	// A later diagnosis may still create a new proposal for the same deployment.
	next := buildProposal(t, p, d, time.Hour, "service")
	if _, err := st.InsertProposal(ctx, next); err != nil {
		t.Fatalf("insert follow-up proposal: %v", err)
	}
}

// Two simultaneous approvals must produce exactly one decision.
func TestProposalConcurrentApproval(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	p, d := proposalFixture(t, st, "xpb")
	prop, err := st.InsertProposal(ctx, buildProposal(t, p, d, time.Hour, "app"))
	if err != nil {
		t.Fatalf("insert proposal: %v", err)
	}

	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, errs[i] = st.DecideProposal(ctx, prop.ID, proposals.Approved, "")
		}(i)
	}
	close(start)
	wg.Wait()

	success := 0
	for _, err := range errs {
		if err == nil {
			success++
		} else if !errors.Is(err, store.ErrConflict) {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if success != 1 {
		t.Fatalf("successful approvals = %d, want exactly 1", success)
	}
}

// Approval racing rejection must produce exactly one legal outcome.
func TestProposalApprovalVersusRejection(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	p, d := proposalFixture(t, st, "xpc")
	prop, err := st.InsertProposal(ctx, buildProposal(t, p, d, time.Hour, "app"))
	if err != nil {
		t.Fatalf("insert proposal: %v", err)
	}

	var wg sync.WaitGroup
	start := make(chan struct{})
	decisions := []proposals.Status{proposals.Approved, proposals.Rejected}
	errs := make([]error, len(decisions))
	for i, to := range decisions {
		wg.Add(1)
		go func(i int, to proposals.Status) {
			defer wg.Done()
			<-start
			_, errs[i] = st.DecideProposal(ctx, prop.ID, to, "")
		}(i, to)
	}
	close(start)
	wg.Wait()

	winner := ""
	success := 0
	for i, err := range errs {
		if err == nil {
			success++
			winner = string(decisions[i])
		} else if !errors.Is(err, store.ErrConflict) {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if success != 1 {
		t.Fatalf("successful decisions = %d, want exactly 1", success)
	}
	got, err := st.Proposal(ctx, prop.ID)
	if err != nil {
		t.Fatalf("reload proposal: %v", err)
	}
	if string(got.Status) != winner {
		t.Fatalf("stored status = %q, winner = %q", got.Status, winner)
	}
}

// Approval racing expiration must produce exactly one legal outcome: the row is
// never both approved and expired.
func TestProposalApprovalVersusExpiry(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	p, d := proposalFixture(t, st, "xpd")
	// The proposal is already due, so the expiry sweep and the approval compete
	// on the same row.
	prop, err := st.InsertProposal(ctx, buildProposal(t, p, d, -time.Millisecond, "app"))
	if err != nil {
		t.Fatalf("insert proposal: %v", err)
	}

	var wg sync.WaitGroup
	start := make(chan struct{})
	var approveErr, expireErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		_, approveErr = st.DecideProposal(ctx, prop.ID, proposals.Approved, "")
	}()
	go func() {
		defer wg.Done()
		<-start
		_, expireErr = st.ExpireProposals(ctx)
	}()
	close(start)
	wg.Wait()
	if expireErr != nil {
		t.Fatalf("expire proposals: %v", expireErr)
	}
	if approveErr != nil && !errors.Is(approveErr, store.ErrConflict) {
		t.Fatalf("unexpected approval error: %v", approveErr)
	}

	got, err := st.Proposal(ctx, prop.ID)
	if err != nil {
		t.Fatalf("reload proposal: %v", err)
	}
	switch got.Status {
	case proposals.Approved:
		if approveErr != nil {
			t.Fatalf("status approved but approval returned %v", approveErr)
		}
		if n := proposalAuditCount(t, st, prop.ID); n != 0 {
			t.Fatalf("approved proposal was also audited as expired (%d rows)", n)
		}
	case proposals.Expired:
		if approveErr == nil {
			t.Fatal("status expired but approval succeeded")
		}
	default:
		t.Fatalf("unexpected final status %q", got.Status)
	}
}

// The legacy remediation endpoint has no authority of its own: a remediation
// without a proposal has no researchable proposal to delegate to.
func TestProposalIsRequiredForApproval(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	p, d := proposalFixture(t, st, "xpe")
	id, err := st.InsertRemediation(ctx, store.RemediationRow{
		DeploymentID: d.ID, Rule: "dockerignore_exception", IssueID: "issue-xpe",
		Status: "proposed", Automated: true, RequiresApproval: true,
		Reason: "test fixture", Verification: "build succeeds",
	})
	if err != nil {
		t.Fatalf("insert remediation: %v", err)
	}
	if _, err := st.ProposalForRemediation(ctx, id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("ProposalForRemediation error = %v, want ErrNotFound", err)
	}

	// Once the proposal exists, it is the record that is decided, and the
	// remediation history mirrors that decision.
	prop, err := proposals.Build(proposals.Input{
		ProjectID: p.ID, DeploymentID: d.ID, RemediationID: &id,
		SymptomCode: "build_failed", RootCauseCode: "dockerignore_exclude",
		Evidence:         map[string]any{"issue": "issue-xpe"},
		Change:           []map[string]any{{"field": "build_root", "value": "app"}},
		ApprovalRequired: true, ConfigurationVersion: proposals.ConfigVersion(p.BuildConfig),
		TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("build proposal: %v", err)
	}
	stored, err := st.InsertProposal(ctx, prop)
	if err != nil {
		t.Fatalf("insert proposal: %v", err)
	}
	linked, err := st.ProposalForRemediation(ctx, id)
	if err != nil {
		t.Fatalf("ProposalForRemediation: %v", err)
	}
	if linked.ID != stored.ID {
		t.Fatalf("linked proposal = %s, want %s", linked.ID, stored.ID)
	}
	if err := st.MarkRemediationDecision(ctx, id, "rejected", ""); err != nil {
		t.Fatalf("mirror decision: %v", err)
	}
	row, err := st.Remediation(ctx, d.ID, id)
	if err != nil {
		t.Fatalf("reload remediation: %v", err)
	}
	if row.Status != "rejected" {
		t.Fatalf("remediation status = %q, want rejected", row.Status)
	}
}
