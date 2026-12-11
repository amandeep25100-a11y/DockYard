package integration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/dockyard/dockyard/internal/reconcile"
	"github.com/dockyard/dockyard/internal/store"
)

// Drift lifecycle against a real PostgreSQL database: one open row per
// condition, classification from the policy, verified resolution, and a new
// occurrence after the condition returns.
func TestDriftLifecycleIsDeduplicatedAndClassified(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	ns := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	owner, org := user(t, st, ns, "drift")
	p := project(t, st, org, owner, ns, "drift")
	defer func() {
		_, _ = st.Pool().Exec(context.Background(),
			`DELETE FROM drift_reports WHERE detail->>'resource' LIKE $1`, "itest-"+ns+"%")
	}()

	missing := "itest-" + ns + "-container"
	f := store.Finding{
		Code: reconcile.ContainerMissing, Resource: missing,
		ProjectID: p.ID,
		Detail:    map[string]any{"detail": "test fixture"},
	}

	id1, created, err := st.ObserveDrift(ctx, f)
	if err != nil {
		t.Fatalf("observe: %v", err)
	}
	if !created {
		t.Fatal("the first observation did not create a row")
	}
	id2, created, err := st.ObserveDrift(ctx, f)
	if err != nil {
		t.Fatalf("second observe: %v", err)
	}
	if created || id2 != id1 {
		t.Fatalf("a repeated observation created a duplicate row (created=%v id1=%d id2=%d)", created, id1, id2)
	}

	views, err := st.OpenDriftViews(ctx, 500)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	var got *store.DriftView
	for i := range views {
		if views[i].Resource == missing {
			got = &views[i]
		}
	}
	if got == nil {
		t.Fatal("the drift is not in the open list")
	}
	if got.Observations != 2 {
		t.Fatalf("observations = %d, want 2", got.Observations)
	}
	if got.Class != string(reconcile.ClassApprovalRequired) {
		t.Fatalf("class = %q, want %q", got.Class, reconcile.ClassApprovalRequired)
	}
	if got.Status != string(reconcile.StatusAwaitingApproval) {
		t.Fatalf("status = %q, want awaiting_approval", got.Status)
	}
	if got.Severity != "critical" {
		t.Fatalf("severity = %q, want critical", got.Severity)
	}

	// A manual-only code must not be put in an approval state.
	vol := "itest-" + ns + "-volume"
	if _, _, err := st.ObserveDrift(ctx, store.Finding{Code: reconcile.VolumeOrphan, Resource: vol}); err != nil {
		t.Fatalf("observe volume: %v", err)
	}
	for _, v := range mustViews(t, st, ctx) {
		if v.Resource == vol {
			if v.Status != string(reconcile.StatusManualRequired) {
				t.Fatalf("manual-only drift status = %q", v.Status)
			}
			if v.ManualReason == "" {
				t.Fatal("manual-only drift has no stated reason")
			}
		}
	}

	if err := st.ResolveDriftVerified(ctx, reconcile.ContainerMissing, missing); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	for _, v := range mustViews(t, st, ctx) {
		if v.Resource == missing {
			t.Fatal("a resolved drift is still open")
		}
	}

	// The condition returns: a new occurrence, not a silent reopen of history.
	id3, created, err := st.ObserveDrift(ctx, f)
	if err != nil {
		t.Fatalf("reappearance: %v", err)
	}
	if !created || id3 == id1 {
		t.Fatalf("reappearance did not create a new occurrence (created=%v id3=%d id1=%d)", created, id3, id1)
	}
	var resolved int
	if err := st.Pool().QueryRow(ctx,
		`SELECT count(*) FROM drift_reports WHERE id=$1 AND resolved_at IS NOT NULL`, id1).Scan(&resolved); err != nil {
		t.Fatalf("check history: %v", err)
	}
	if resolved != 1 {
		t.Fatal("the resolved history row was erased")
	}
}

func mustViews(t *testing.T, st *store.Store, ctx context.Context) []store.DriftView {
	t.Helper()
	v, err := st.OpenDriftViews(ctx, 500)
	if err != nil {
		t.Fatalf("list drifts: %v", err)
	}
	return v
}

// The pass lease lets one worker reconcile at a time and never blocks forever.
func TestReconcileLeaseExcludesConcurrentWorkers(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	name := fmt.Sprintf("itest-lease-%d", time.Now().UnixNano())

	ok, err := st.TryAcquireReconcileLease(ctx, name, "worker-a", 30*time.Second)
	if err != nil || !ok {
		t.Fatalf("first acquire: ok=%v err=%v", ok, err)
	}
	ok, err = st.TryAcquireReconcileLease(ctx, name, "worker-b", 30*time.Second)
	if err != nil {
		t.Fatalf("second acquire: %v", err)
	}
	if ok {
		t.Fatal("a second worker acquired the lease while it was held")
	}
	// The owner can renew.
	if ok, err = st.TryAcquireReconcileLease(ctx, name, "worker-a", 30*time.Second); err != nil || !ok {
		t.Fatalf("owner renew: ok=%v err=%v", ok, err)
	}
	if err := st.ReleaseReconcileLease(ctx, name, "worker-a"); err != nil {
		t.Fatalf("release: %v", err)
	}
	if ok, err = st.TryAcquireReconcileLease(ctx, name, "worker-b", 30*time.Second); err != nil || !ok {
		t.Fatalf("acquire after release: ok=%v err=%v", ok, err)
	}
	_ = st.ReleaseReconcileLease(ctx, name, "worker-b")
}
