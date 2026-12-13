package integration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/dockyard/dockyard/internal/state"
	"github.com/dockyard/dockyard/internal/store"
)

// The drift detectors must compare the recorded desired state with real Docker
// and PostgreSQL state. This test builds those states by hand, so each detector
// is proven against the condition it claims to find.
func TestReconcileDetectsWrongImageNetworkStallAndExpiredLease(t *testing.T) {
	st := openStore(t)
	dk := dockerClient(t)
	ctx := context.Background()
	w := reconcileWorker(t, st, dk)

	ns := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	owner, org := user(t, st, ns, "det")
	p := project(t, st, org, owner, ns, "det")
	network := "itest-det-net-" + ns
	if _, err := dk.CreateNetwork(ctx, network, map[string]string{
		"dockyard.managed": "true", "dockyard.project": p.Slug,
	}); err != nil {
		t.Fatalf("create network: %v", err)
	}
	t.Cleanup(func() {
		_ = dk.RemoveNetwork(context.Background(), network)
	})

	dep, err := st.CreateDeployment(ctx, store.CreateDeploymentInput{
		Project: p, Trigger: "manual", Ref: "main", IdempotencyKey: "det-" + ns,
		Kind: "application", NetworkName: network,
		Services: []store.ServiceDeployment{
			{ServiceName: "api", ServiceType: "backend", State: "built",
				ImageTag: "itest/api", ImageDigest: "sha256:pending", InternalPort: 8080},
		},
	})
	if err != nil {
		t.Fatalf("create deployment: %v", err)
	}

	ensureImage(t, "alpine:3.20")
	imageID := dockerRun(t, "image", "inspect", "--format", "{{.Id}}", "alpine:3.20")
	containerName := "itest-det-" + ns + "-api"
	dockerRun(t, "run", "-d", "--name", containerName,
		"--network", network, "--network-alias", "api",
		"--label", "dockyard.managed=true", "--label", "dockyard.project="+p.Slug,
		"--label", "dockyard.deployment="+dep.ID, "--label", "dockyard.service=api",
		"alpine:3.20", "sleep", "600")
	t.Cleanup(func() {
		_ = dk.RemoveContainer(context.Background(), containerName, true)
	})
	containerID := dockerRun(t, "inspect", "--format", "{{.Id}}", containerName)

	// The recorded digest is the immutable image id the container really runs.
	if _, err := st.Pool().Exec(ctx,
		`UPDATE service_deployments SET image_digest=$2 WHERE deployment_id=$1::uuid AND service_name='api'`,
		dep.ID, imageID); err != nil {
		t.Fatalf("record real digest: %v", err)
	}
	if _, err := st.InsertServiceContainer(ctx, dep.ID, "api", containerID, containerName, 0, 8080); err != nil {
		t.Fatalf("record container: %v", err)
	}
	promote(t, st, dep, p.ID, p.Subdomain, "api")

	// A correct container must produce neither finding.
	run := reconcilePass(t, w)
	if run.OK != true {
		t.Fatalf("reconcile failed: %s", run.Error)
	}
	if n := openDriftCount(t, st, "container_wrong_image", containerName); n != 0 {
		t.Fatalf("%d wrong-image reports on a correct container", n)
	}
	if n := openDriftCount(t, st, "container_wrong_network", containerName); n != 0 {
		t.Fatalf("%d wrong-network reports on a correctly attached container", n)
	}

	// Change the recorded digest: the detector must compare identity, not tags.
	if _, err := st.Pool().Exec(ctx,
		`UPDATE service_deployments SET image_digest='sha256:0000000000000000000000000000000000000000000000000000000000000000'
		 WHERE deployment_id=$1::uuid AND service_name='api'`, dep.ID); err != nil {
		t.Fatalf("tamper digest: %v", err)
	}
	reconcilePass(t, w)
	if n := openDriftCount(t, st, "container_wrong_image", containerName); n != 1 {
		t.Fatalf("%d wrong-image reports after a digest change, want 1", n)
	}
	var detail map[string]any
	if err := st.Pool().QueryRow(ctx, `SELECT detail FROM drift_reports
		WHERE kind='container_wrong_image' AND resolved_at IS NULL AND detail->>'resource'=$1
		ORDER BY detected_at DESC LIMIT 1`, containerName).Scan(&detail); err != nil {
		t.Fatalf("read wrong-image evidence: %v", err)
	}
	if detail["observed_image_id"] != imageID {
		t.Fatalf("evidence does not record the observed image: %+v", detail)
	}

	// Restore the digest; the report must resolve by re-observation.
	if _, err := st.Pool().Exec(ctx,
		`UPDATE service_deployments SET image_digest=$2 WHERE deployment_id=$1::uuid AND service_name='api'`,
		dep.ID, imageID); err != nil {
		t.Fatalf("restore digest: %v", err)
	}
	reconcilePass(t, w)
	if n := openDriftCount(t, st, "container_wrong_image", containerName); n != 0 {
		t.Fatalf("%d wrong-image reports after restore, want 0", n)
	}

	// Detach the container: missing attachment must be reported.
	if err := dk.DisconnectNetwork(ctx, network, containerID, true); err != nil {
		t.Fatalf("disconnect: %v", err)
	}
	reconcilePass(t, w)
	if n := openDriftCount(t, st, "container_wrong_network", containerName); n != 1 {
		t.Fatalf("%d wrong-network reports after detach, want 1", n)
	}

	// Stalled deployment: no state change for an hour, no active lease.
	ns2 := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	stalled, err := st.CreateDeployment(ctx, store.CreateDeploymentInput{
		Project: p, Trigger: "manual", Ref: "main", IdempotencyKey: "stall-" + ns2,
		BuildConfig: p.BuildConfig,
	})
	if err != nil {
		t.Fatalf("create stalled deployment: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, `UPDATE deployments SET state='DEPLOYING', updated_at=now()-interval '1 hour'
		WHERE id=$1::uuid`, stalled.ID); err != nil {
		t.Fatalf("seed stalled state: %v", err)
	}
	reconcilePass(t, w)
	if n := openDriftCount(t, st, "deployment_stalled", stalled.ID); n != 1 {
		t.Fatalf("%d stalled reports for an idle DEPLOYING deployment, want 1", n)
	}

	// An expired lease on an active job must be reported, and a completed job
	// must never be. The second deployment's job is set to leased and expired.
	var jobID int64
	if err := st.Pool().QueryRow(ctx, `UPDATE build_jobs SET state='leased', leased_by='itest-det',
		lease_expires_at=now()-interval '1 minute' WHERE deployment_id=$1::uuid RETURNING id`, stalled.ID).Scan(&jobID); err != nil {
		t.Fatalf("seed expired lease: %v", err)
	}
	reconcilePass(t, w)
	if n := openDriftCount(t, st, "job_lease_expired", fmt.Sprintf("job:%d", jobID)); n != 1 {
		t.Fatalf("%d expired-lease reports, want 1", n)
	}
	if _, err := st.Pool().Exec(ctx, `UPDATE build_jobs SET state='succeeded', lease_expires_at=NULL WHERE id=$1`, jobID); err != nil {
		t.Fatalf("complete job: %v", err)
	}
	reconcilePass(t, w)
	if n := openDriftCount(t, st, "job_lease_expired", fmt.Sprintf("job:%d", jobID)); n != 0 {
		t.Fatalf("%d expired-lease reports on a completed job, want 0", n)
	}
}

func promote(t *testing.T, st *store.Store, dep store.Deployment, projectID, hostname, publicService string) {
	t.Helper()
	chain := []state.State{state.Cloning, state.Building, state.ImageReady,
		state.Starting, state.HealthChecking, state.Deploying}
	cur := state.Queued
	for _, next := range chain {
		if err := st.Transition(context.Background(), dep.ID, cur, next, "test"); err != nil {
			t.Fatalf("transition %s → %s: %v", cur, next, err)
		}
		cur = next
	}
	if _, err := st.PromoteDeployment(context.Background(), dep.ID, projectID, hostname, publicService, dep.Number); err != nil {
		t.Fatalf("promote: %v", err)
	}
}

// reconcilePass waits for a pass that actually ran; another worker may hold the
// lease.
func reconcilePass(t *testing.T, w interface {
	ReconcileOnce(context.Context) store.ReconcileRun
}) store.ReconcileRun {
	t.Helper()
	for attempt := 0; attempt < 20; attempt++ {
		run := w.ReconcileOnce(context.Background())
		if !run.FinishedAt.IsZero() {
			return run
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Skip("another process holds the reconciliation lease")
	return store.ReconcileRun{}
}
