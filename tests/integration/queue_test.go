package integration

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/dockyard/dockyard/internal/store"
)

// Build scheduling against a real PostgreSQL database: the per-project limit is
// enforced, and a project with fewer running builds is served first so one
// project cannot occupy every slot.

func queueDeployment(t *testing.T, st *store.Store, p store.Project, userID, key string) store.Deployment {
	t.Helper()
	dep, err := st.CreateDeployment(context.Background(), store.CreateDeploymentInput{
		Project:        p,
		Trigger:        "manual",
		Ref:            p.RepoBranch,
		TriggeredBy:    userID,
		IdempotencyKey: key,
		BuildConfig:    p.BuildConfig,
	})
	if err != nil {
		t.Fatalf("queue deployment: %v", err)
	}
	return dep
}

func TestBuildQueueIsFairAndPerProjectBounded(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	ns := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)

	owner, org := user(t, st, ns, "queue")
	pA := project(t, st, org, owner, ns, "qa")
	pB := project(t, st, org, owner, ns, "qb")

	// Two queued builds for project A, one for project B.
	queueDeployment(t, st, pA, owner.ID, "q-a1")
	queueDeployment(t, st, pA, owner.ID, "q-a2")
	queueDeployment(t, st, pB, owner.ID, "q-b1")

	queued, err := st.QueuedJobCount(ctx)
	if err != nil {
		t.Fatalf("queued count: %v", err)
	}
	if queued < 3 {
		t.Fatalf("queued = %d, want at least 3", queued)
	}

	// With a per-project limit of 1, the first two claims must come from
	// different projects: the scheduler prefers the project with fewer active
	// builds, so A cannot take both slots.
	first, err := st.ClaimJob(ctx, "itest-worker", time.Minute, 1)
	if err != nil {
		t.Fatalf("first claim: %v", err)
	}
	second, err := st.ClaimJob(ctx, "itest-worker", time.Minute, 1)
	if err != nil {
		t.Fatalf("second claim: %v", err)
	}
	projectOf := func(depID string) string {
		var pid string
		if err := st.Pool().QueryRow(ctx,
			`SELECT project_id::text FROM deployments WHERE id=$1::uuid`, depID).Scan(&pid); err != nil {
			t.Fatalf("project of deployment: %v", err)
		}
		return pid
	}
	firstProject := projectOf(first.DeploymentID)
	secondProject := projectOf(second.DeploymentID)
	if firstProject == secondProject {
		t.Fatalf("both claims came from project %s; the per-project limit of 1 was not enforced", firstProject)
	}

	// Both projects now have one active build, so a third claim must wait.
	if _, err := st.ClaimJob(ctx, "itest-worker", time.Minute, 1); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("third claim returned %v, want no job while both projects are at their limit", err)
	}

	active, err := st.ActiveJobCount(ctx)
	if err != nil {
		t.Fatalf("active count: %v", err)
	}
	if active < 2 {
		t.Fatalf("active = %d, want at least 2", active)
	}

	// Release one lease and the queued work becomes claimable again.
	if err := st.HeartbeatJob(ctx, first.ID, "itest-worker", time.Minute); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, `UPDATE build_jobs SET state='succeeded' WHERE id=$1`, first.ID); err != nil {
		t.Fatalf("finish job: %v", err)
	}
	if _, err := st.ClaimJob(ctx, "itest-worker", time.Minute, 1); err != nil {
		t.Fatalf("claim after release: %v", err)
	}
}
