// Package integration exercises the PostgreSQL-backed store against a real
// database. Tests are skipped unless DOCKYARD_TEST_DATABASE_URL is set, so a
// plain `go test ./...` does not require infrastructure.
//
//	DOCKYARD_TEST_DATABASE_URL="$DATABASE_URL" go test ./tests/integration/...
package integration

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/dockyard/dockyard/internal/state"
	"github.com/dockyard/dockyard/internal/store"
)

func openStore(t *testing.T) *store.Store {
	t.Helper()
	dsn := os.Getenv("DOCKYARD_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("DOCKYARD_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	st, err := store.Open(ctx, dsn, nil, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() {
		// Drift reports are not foreign-keyed to projects, so a hard test cleanup
		// must remove the reports for test hostnames explicitly; otherwise they
		// outlive the test rows and pollute the operator's Infrastructure page.
		_, _ = st.Pool().Exec(ctx, `DELETE FROM drift_reports WHERE detail->>'resource' LIKE 'itest-%'`)
		_, _ = st.Pool().Exec(ctx, `DELETE FROM deployments WHERE project_id IN (SELECT id FROM projects WHERE slug LIKE 'itest-%')`)
		_, _ = st.Pool().Exec(ctx, `DELETE FROM projects WHERE slug LIKE 'itest-%'`)
		_, _ = st.Pool().Exec(ctx, `DELETE FROM organizations WHERE slug LIKE 'itest%'`)
		_, _ = st.Pool().Exec(ctx, `DELETE FROM users WHERE email LIKE 'itest-%@example.test'`)
		st.Close()
	})
	return st
}

func user(t *testing.T, st *store.Store, suffix, tag string) (store.User, store.Org) {
	t.Helper()
	ctx := context.Background()
	u, org, err := st.CreateUser(ctx,
		fmt.Sprintf("itest-%s-%s@example.test", suffix, tag),
		fmt.Sprintf("itest%s%s", suffix, tag),
		"Integration "+tag, "not-a-real-hash")
	if err != nil {
		t.Fatalf("create user %s: %v", tag, err)
	}
	return u, org
}

func project(t *testing.T, st *store.Store, org store.Org, owner store.User, suffix, tag string) store.Project {
	t.Helper()
	p, err := st.CreateProject(context.Background(), store.CreateProjectInput{
		OrgID: org.ID, Name: "Test " + tag, Slug: "itest-" + suffix + "-" + tag,
		Subdomain: "itest-" + suffix + "-" + tag, RepoProvider: "git",
		RepoURL: "/tmp/example", RepoBranch: "main", CreatedBy: owner.ID,
		BuildConfig: store.BuildConfig{Language: "go", Port: 8080, HealthPath: "/healthz"},
	})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	return p
}

// A project owned by one organization must be invisible to another, at every
// store entry point that takes a caller organization.
func TestTenantIsolation(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	ns := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)

	userA, orgA := user(t, st, ns, "a")
	_, orgB := user(t, st, ns, "b")
	pA := project(t, st, orgA, userA, ns, "a")

	if _, err := st.ProjectForOrg(ctx, orgA.ID, pA.ID, nil); err != nil {
		t.Fatalf("owner cannot read own project: %v", err)
	}
	if _, err := st.ProjectForOrg(ctx, orgB.ID, pA.ID, nil); err == nil {
		t.Fatal("organization B read organization A's project")
	}
	list, err := st.ListProjects(ctx, orgB.ID, nil)
	if err != nil {
		t.Fatalf("list projects: %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("organization B sees %d projects belonging to A", len(list))
	}

	d, err := st.CreateDeployment(ctx, store.CreateDeploymentInput{
		Project: pA, Trigger: "manual", Ref: "main", IdempotencyKey: "tenant-" + ns,
		BuildConfig: pA.BuildConfig,
	})
	if err != nil {
		t.Fatalf("create deployment: %v", err)
	}
	if _, err := st.DeploymentForOrg(ctx, orgB.ID, d.ID); err == nil {
		t.Fatal("organization B read organization A's deployment")
	}
	if _, err := st.DeploymentForOrg(ctx, orgA.ID, d.ID); err != nil {
		t.Fatalf("owner cannot read own deployment: %v", err)
	}
}

// The same idempotency key must never produce two deployments.
func TestDeploymentIdempotency(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	ns := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	u, org := user(t, st, ns, "i")
	p := project(t, st, org, u, ns, "i")

	in := store.CreateDeploymentInput{Project: p, Trigger: "manual", Ref: "main",
		IdempotencyKey: "same-" + ns, BuildConfig: p.BuildConfig}
	first, err := st.CreateDeployment(ctx, in)
	if err != nil {
		t.Fatalf("first create: %v", err)
	}
	second, err := st.CreateDeployment(ctx, in)
	if err == nil {
		t.Log("duplicate returned no error; verifying identity instead")
	}
	if second.ID != first.ID {
		t.Fatalf("idempotency key produced a second deployment: %s vs %s", first.ID, second.ID)
	}
	var count int
	if err := st.Pool().QueryRow(ctx, `SELECT count(*) FROM deployments WHERE project_id=$1::uuid`, p.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("expected 1 deployment, found %d", count)
	}
}

// Exactly one worker may claim a build job.
func TestBuildJobClaimIsExclusive(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	ns := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	u, org := user(t, st, ns, "c")
	p := project(t, st, org, u, ns, "c")
	if _, err := st.CreateDeployment(ctx, store.CreateDeploymentInput{
		Project: p, Trigger: "manual", Ref: "main", IdempotencyKey: "claim-" + ns,
		BuildConfig: p.BuildConfig,
	}); err != nil {
		t.Fatalf("create deployment: %v", err)
	}

	var deploymentID string
	if err := st.Pool().QueryRow(ctx, `SELECT id::text FROM deployments WHERE project_id=$1::uuid`, p.ID).Scan(&deploymentID); err != nil {
		t.Fatal(err)
	}

	const workers = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	claimed := 0
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			job, err := st.ClaimJob(ctx, fmt.Sprintf("itest-worker-%d", n), 30*time.Second, 4)
			// Other tests may leave claimable jobs in the database; count only
			// claims of this test's deployment.
			if err == nil && job.DeploymentID == deploymentID {
				mu.Lock()
				claimed++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	if claimed != 1 {
		t.Fatalf("expected exactly 1 successful claim of the job, got %d", claimed)
	}
	var attempts int
	if err := st.Pool().QueryRow(ctx, `SELECT attempts FROM build_jobs WHERE deployment_id=$1::uuid`, deploymentID).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 {
		t.Fatalf("job was claimed %d times (attempts column)", attempts)
	}
}

// Two promotions racing for the same project must leave exactly one RUNNING
// deployment; the loser is SUPERSEDED, never an error state.
func TestPromotionRaceLeavesOneRunning(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	ns := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	u, org := user(t, st, ns, "p")
	p := project(t, st, org, u, ns, "p")

	var deps []store.Deployment
	for i := 0; i < 2; i++ {
		d, err := st.CreateDeployment(ctx, store.CreateDeploymentInput{
			Project: p, Trigger: "manual", Ref: "main",
			IdempotencyKey: fmt.Sprintf("race-%s-%d", ns, i), BuildConfig: p.BuildConfig,
		})
		if err != nil {
			t.Fatalf("create deployment %d: %v", i, err)
		}
		deps = append(deps, d)
	}
	chain := []state.State{state.Cloning, state.Building, state.ImageReady,
		state.Starting, state.HealthChecking, state.Deploying}
	for i := range deps {
		cur := state.Queued
		for _, next := range chain {
			if err := st.Transition(ctx, deps[i].ID, cur, next, "test"); err != nil {
				t.Fatalf("transition %s → %s: %v", cur, next, err)
			}
			cur = next
		}
	}

	var wg sync.WaitGroup
	errs := make([]error, len(deps))
	for i := range deps {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_, errs[n] = st.PromoteDeployment(ctx, deps[n].ID, p.ID, p.Subdomain, "", deps[n].Number)
		}(i)
	}
	wg.Wait()

	var running, superseded int
	for _, d := range deps {
		cur, err := st.DeploymentState(ctx, d.ID)
		if err != nil {
			t.Fatal(err)
		}
		switch state.State(cur) {
		case state.Running:
			running++
		case state.Superseded:
			superseded++
		default:
			t.Fatalf("unexpected state %s", cur)
		}
	}
	if running != 1 || superseded != 1 {
		t.Fatalf("expected 1 RUNNING and 1 SUPERSEDED, got %d and %d (errors: %v)", running, superseded, errs)
	}
}

// The database must reject a username the Go policy rejects.
func TestUsernameLengthEnforcedByDatabase(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	ns := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	long := "a" + fmt.Sprintf("%s", ns) + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if len(long) <= 39 {
		long = long + "bbbbbbbbbb"
	}
	_, _, err := st.CreateUser(ctx, "itest-long-"+ns+"@example.test", long, "", "x")
	if err == nil {
		t.Fatal("database accepted a 40+ character username")
	}
}

// The edge resolves a route to the public service of an application, not to
// whichever container happens to be newest. This is the query that feeds real
// HTTP traffic, so it is covered against the real database.
func TestRouteTargetsSelectsThePublicService(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	ns := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	u, org := user(t, st, ns, "r")
	p := project(t, st, org, u, ns, "r")

	dep, err := st.CreateDeployment(ctx, store.CreateDeploymentInput{
		Project: p, Trigger: "manual", Ref: "main", IdempotencyKey: "route-" + ns,
		Kind: "application", NetworkName: "itest-network-" + ns,
		Services: []store.ServiceDeployment{
			{ServiceName: "api", ServiceType: "backend", State: "built", ImageTag: "itest/api", ImageDigest: "sha256:api", InternalPort: 8000},
			{ServiceName: "frontend", ServiceType: "frontend", State: "built", ImageTag: "itest/fe", ImageDigest: "sha256:fe", InternalPort: 80, IsPublic: true},
		},
	})
	if err != nil {
		t.Fatalf("create deployment: %v", err)
	}
	// The frontend container is created first and the API after it, so a query
	// that returns the newest container would route to the API.
	if _, err := st.InsertServiceContainer(ctx, dep.ID, "frontend", "docker-fe-"+ns, "itest-fe-"+ns, 32890, 80); err != nil {
		t.Fatalf("insert frontend container: %v", err)
	}
	if _, err := st.InsertServiceContainer(ctx, dep.ID, "api", "docker-api-"+ns, "itest-api-"+ns, 32891, 8000); err != nil {
		t.Fatalf("insert api container: %v", err)
	}
	chain := []state.State{state.Cloning, state.Building, state.ImageReady, state.Starting, state.HealthChecking, state.Deploying}
	cur := state.Queued
	for _, next := range chain {
		if err := st.Transition(ctx, dep.ID, cur, next, "test"); err != nil {
			t.Fatalf("transition %s → %s: %v", cur, next, err)
		}
		cur = next
	}
	if _, err := st.PromoteDeployment(ctx, dep.ID, p.ID, p.Subdomain, "frontend", dep.Number); err != nil {
		t.Fatalf("promote: %v", err)
	}
	targets, err := st.RouteTargets(ctx)
	if err != nil {
		t.Fatalf("route targets: %v", err)
	}
	target, ok := targets[p.Subdomain]
	if !ok {
		t.Fatalf("no route target for %s", p.Subdomain)
	}
	if target.HostPort != 32890 {
		t.Fatalf("route must point at the public service port 32890, got %d", target.HostPort)
	}
}
