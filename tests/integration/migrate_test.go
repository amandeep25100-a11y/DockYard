package integration

import (
	"context"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/dockyard/dockyard/internal/store"
	"github.com/dockyard/dockyard/migrations"
)

func migrationNames(t *testing.T) []string {
	t.Helper()
	entries, err := migrations.FS.ReadDir(".")
	if err != nil {
		t.Fatalf("read embedded migrations: %v", err)
	}
	var names []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".sql") {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		t.Fatal("embedded migrations are empty")
	}
	return names
}

func expectedSchemaTables() []string {
	return []string{
		"schema_migrations", "users", "sessions", "organizations",
		"organization_members", "projects", "repository_connections",
		"deployments", "deployment_events", "build_jobs", "build_logs",
		"containers", "runtime_jobs", "routes", "domains", "env_vars",
		"deployment_metrics", "request_metrics", "health_checks",
		"runtime_logs", "audit_logs", "security_events", "webhook_deliveries",
		"drift_reports", "deployment_inspections", "preflight_reports",
		"deployment_diagnoses", "remediations", "services",
		"service_deployments", "configuration_versions", "repair_proposals",
		"platform_settings", "managed_volumes", "reconcile_runs",
		"reconcile_leases", "cache_reclaims",
	}
}

func TestConcurrentMigrateIsSerialized(t *testing.T) {
	dsn := freshTestDatabase(t)
	ctx := context.Background()
	st1 := openTestStore(t, dsn, false)
	defer st1.Close()
	st2 := openTestStore(t, dsn, false)
	defer st2.Close()

	start := make(chan struct{})
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, st := range []*store.Store{st1, st2} {
		wg.Add(1)
		go func(i int, st *store.Store) {
			defer wg.Done()
			<-start
			errs[i] = st.Migrate(ctx)
		}(i, st)
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent Migrate %d: %v", i, err)
		}
	}

	names := migrationNames(t)
	assertAppliedOnce(t, st1, names)

	for _, table := range expectedSchemaTables() {
		var exists bool
		if err := st1.Pool().QueryRow(ctx,
			`SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists); err != nil {
			t.Fatalf("check table %s: %v", table, err)
		}
		if !exists {
			t.Fatalf("expected schema table %s does not exist", table)
		}
	}
	checks := []struct {
		label string
		query string
		arg   string
	}{
		{"function repair_proposals_immutable", `SELECT EXISTS(SELECT 1 FROM pg_proc WHERE proname=$1)`, "repair_proposals_immutable"},
		{"trigger repair_proposals_immutable_trg", `SELECT EXISTS(SELECT 1 FROM pg_trigger WHERE tgname=$1)`, "repair_proposals_immutable_trg"},
		{"index deployments_one_running_per_project", `SELECT EXISTS(SELECT 1 FROM pg_class WHERE relkind='i' AND relname=$1)`, "deployments_one_running_per_project"},
		{"index drift_reports_open_identity_idx", `SELECT EXISTS(SELECT 1 FROM pg_class WHERE relkind='i' AND relname=$1)`, "drift_reports_open_identity_idx"},
		{"index repair_proposals_infrastructure_unique", `SELECT EXISTS(SELECT 1 FROM pg_class WHERE relkind='i' AND relname=$1)`, "repair_proposals_infrastructure_unique"},
		{"index cache_reclaims_started_idx", `SELECT EXISTS(SELECT 1 FROM pg_class WHERE relkind='i' AND relname=$1)`, "cache_reclaims_started_idx"},
	}
	for _, check := range checks {
		var exists bool
		if err := st1.Pool().QueryRow(ctx, check.query, check.arg).Scan(&exists); err != nil {
			t.Fatalf("check %s: %v", check.label, err)
		}
		if !exists {
			t.Fatalf("expected schema object %s does not exist", check.label)
		}
	}

	// A rerun from both stores must be a no-op and leave one row per version.
	if err := st1.Migrate(ctx); err != nil {
		t.Fatalf("rerun Migrate on store 1: %v", err)
	}
	if err := st2.Migrate(ctx); err != nil {
		t.Fatalf("rerun Migrate on store 2: %v", err)
	}
	assertAppliedOnce(t, st1, names)
}

func assertAppliedOnce(t *testing.T, st *store.Store, names []string) {
	t.Helper()
	ctx := context.Background()
	rows, err := st.Pool().Query(ctx, `SELECT version, count(*) FROM schema_migrations GROUP BY version ORDER BY version`)
	if err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	defer rows.Close()
	got := map[string]int{}
	for rows.Next() {
		var version string
		var count int
		if err := rows.Scan(&version, &count); err != nil {
			t.Fatalf("scan schema_migrations: %v", err)
		}
		got[version] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	if len(got) != len(names) {
		t.Fatalf("schema_migrations has %d versions, want %d: %v", len(got), len(names), got)
	}
	for _, name := range names {
		if got[name] != 1 {
			t.Fatalf("migration %s recorded %d times, want 1", name, got[name])
		}
	}
}

func TestMigrationFailureReleasesAdvisoryLock(t *testing.T) {
	dsn := freshTestDatabase(t)
	ctx := context.Background()
	st1 := openTestStore(t, dsn, false)
	defer st1.Close()

	names := migrationNames(t)
	last := "0015_cache_reclaims.sql"
	if names[len(names)-1] != last {
		t.Fatalf("test expects the final migration to be %s, got %s", last, names[len(names)-1])
	}
	// Apply the earlier migrations, then make the final migration fail on a
	// conflicting table that omits started_at.
	if err := st1.Migrate(ctx); err != nil {
		t.Fatalf("initial Migrate: %v", err)
	}
	if _, err := st1.Pool().Exec(ctx, `DELETE FROM schema_migrations WHERE version=$1`, last); err != nil {
		t.Fatalf("remove final migration record: %v", err)
	}
	if _, err := st1.Pool().Exec(ctx, `DROP TABLE cache_reclaims`); err != nil {
		t.Fatalf("drop cache_reclaims: %v", err)
	}
	if _, err := st1.Pool().Exec(ctx, `CREATE TABLE cache_reclaims (id bigint)`); err != nil {
		t.Fatalf("create conflicting cache_reclaims table: %v", err)
	}

	if err := st1.Migrate(ctx); err == nil {
		t.Fatal("Migrate succeeded despite the conflicting cache_reclaims table")
	}
	var recorded int
	if err := st1.Pool().QueryRow(ctx,
		`SELECT count(*) FROM schema_migrations WHERE version=$1`, last).Scan(&recorded); err != nil {
		t.Fatalf("check failed migration record: %v", err)
	}
	if recorded != 0 {
		t.Fatalf("failed migration %s was recorded %d times", last, recorded)
	}

	// An independent session must be able to take the advisory lock. If the
	// failed Migrate left it held on its pooled connection, this returns false.
	probe, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect lock probe: %v", err)
	}
	defer probe.Close(ctx)
	var acquired bool
	if err := probe.QueryRow(ctx,
		`SELECT pg_try_advisory_lock($1)`, store.MigrationLockID).Scan(&acquired); err != nil {
		t.Fatalf("probe advisory lock: %v", err)
	}
	if !acquired {
		t.Fatal("advisory lock is still held after the failed migration")
	}
	if _, err := probe.Exec(ctx, `SELECT pg_advisory_unlock($1)`, store.MigrationLockID); err != nil {
		t.Fatalf("release probe lock: %v", err)
	}
	if err := probe.Close(ctx); err != nil {
		t.Fatalf("close probe connection: %v", err)
	}

	// Remove the conflict: a second process must be able to acquire the lock
	// and complete the final migration.
	if _, err := st1.Pool().Exec(ctx, `DROP TABLE cache_reclaims`); err != nil {
		t.Fatalf("drop conflicting cache_reclaims table: %v", err)
	}
	st2 := openTestStore(t, dsn, false)
	defer st2.Close()
	if err := st2.Migrate(ctx); err != nil {
		t.Fatalf("Migrate after failed migration: %v", err)
	}
	var count int
	if err := st2.Pool().QueryRow(ctx,
		`SELECT count(*) FROM schema_migrations WHERE version=$1`, last).Scan(&count); err != nil {
		t.Fatalf("check final migration record: %v", err)
	}
	if count != 1 {
		t.Fatalf("final migration recorded %d times after recovery, want 1", count)
	}
	assertAppliedOnce(t, st2, names)
}
