package integration

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dockyard/dockyard/internal/config"
	"github.com/dockyard/dockyard/internal/docker"
	"github.com/dockyard/dockyard/internal/reconcile"
	"github.com/dockyard/dockyard/internal/store"
	"github.com/dockyard/dockyard/internal/worker"
)

// An engine that does not answer must never be read as an empty engine. This
// runs a real reconciliation pass against a socket that does not exist and
// proves that (a) the pass reports unavailability, (b) it does not repair, and
// (c) an existing drift is NOT resolved from missing evidence.
func TestReconcileTreatsAnUnreachableEngineAsAnOutage(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	ns := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	owner, org := user(t, st, ns, "outage")
	p := project(t, st, org, owner, ns, "outage")
	resource := "itest-" + ns + "-missing-container"
	defer func() {
		_, _ = st.Pool().Exec(context.Background(),
			`DELETE FROM drift_reports WHERE detail->>'resource' = $1`, resource)
		_, _ = st.Pool().Exec(context.Background(),
			`DELETE FROM drift_reports WHERE kind='docker_unavailable' AND detail->>'resource'='docker-engine'`)
	}()

	driftID, _, err := st.ObserveDrift(ctx, store.Finding{
		Code: reconcile.ContainerMissing, Resource: resource, ProjectID: p.ID,
		Detail: map[string]any{"detail": "test fixture: the deployment is RUNNING"},
	})
	if err != nil {
		t.Fatalf("seed drift: %v", err)
	}

	// A socket path that does not exist. Nothing is stopped or restarted on the
	// host, and the engine the user runs is untouched.
	socket := filepath.Join(os.TempDir(), "dockyard-no-engine-"+ns+".sock")
	_ = os.Remove(socket)
	dk, err := docker.NewLazy("unix://" + socket)
	if err != nil {
		t.Fatalf("docker client: %v", err)
	}
	w := worker.New(&config.Config{WorkerID: "outage-test-" + ns, StopGracePeriod: time.Second},
		st, dk, slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError})))

	// Another worker may hold the reconciliation lease. A skipped pass writes
	// nothing, so wait for a pass that actually ran.
	var run store.ReconcileRun
	for attempt := 0; attempt < 20; attempt++ {
		run = w.ReconcileOnce(ctx)
		if !run.FinishedAt.IsZero() {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if run.FinishedAt.IsZero() {
		t.Skip("another worker holds the reconciliation lease; the outage pass could not run")
	}
	if run.OK {
		t.Fatalf("a pass with no reachable engine reported success: %+v", run)
	}
	if run.DockerAvailable {
		t.Fatalf("a pass with no reachable engine reported Docker as available: %+v", run)
	}
	if run.RepairsAttempted != 0 || run.RepairsVerified != 0 {
		t.Fatalf("an outage pass attempted repairs: %+v", run)
	}

	// The seeded drift is still open: absence of evidence is not evidence of
	// absence.
	var resolved *time.Time
	var status string
	if err := st.Pool().QueryRow(ctx,
		`SELECT resolved_at, status FROM drift_reports WHERE id=$1`, driftID).Scan(&resolved, &status); err != nil {
		t.Fatalf("read seeded drift: %v", err)
	}
	if resolved != nil {
		t.Fatalf("an outage resolved a drift it did not observe (status %q)", status)
	}

	// The outage itself is recorded, as installation-level manual drift.
	var count int
	if err := st.Pool().QueryRow(ctx, `SELECT count(*) FROM drift_reports
		WHERE resolved_at IS NULL AND code='docker_unavailable' AND detail->>'resource'='docker-engine'`).Scan(&count); err != nil {
		t.Fatalf("read docker_unavailable: %v", err)
	}
	if count == 0 {
		t.Fatal("the outage was not recorded as docker_unavailable drift")
	}
	var kindClass, kindStatus string
	if err := st.Pool().QueryRow(ctx, `SELECT policy_class, status FROM drift_reports
		WHERE resolved_at IS NULL AND code='docker_unavailable' AND detail->>'resource'='docker-engine'
		ORDER BY detected_at DESC LIMIT 1`).Scan(&kindClass, &kindStatus); err != nil {
		t.Fatalf("read outage classification: %v", err)
	}
	if kindClass != string(reconcile.ClassManualOnly) || kindStatus != string(reconcile.StatusManualRequired) {
		t.Fatalf("outage classification = %s/%s", kindClass, kindStatus)
	}
}
