package integration

import (
	"context"
	"testing"
	"time"
)

// TestPruneRetentionPeriods exercises Prune against PostgreSQL with distinct
// periods for build logs, runtime logs and metrics, and with the fixed webhook
// and health-check retention windows.
func TestPruneRetentionPeriods(t *testing.T) {
	dsn := freshTestDatabase(t)
	ctx := context.Background()
	st := openTestStore(t, dsn, true)
	defer st.Close()

	var orgID, userID, projectID, deploymentID string
	if err := st.Pool().QueryRow(ctx,
		`INSERT INTO organizations (name, slug) VALUES ('Retention org', 'itest-retention-org') RETURNING id::text`).Scan(&orgID); err != nil {
		t.Fatalf("insert organization: %v", err)
	}
	if err := st.Pool().QueryRow(ctx,
		`INSERT INTO users (email, username, password_hash) VALUES ('itest-retention@example.test', 'itestretention', 'x') RETURNING id::text`).Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if err := st.Pool().QueryRow(ctx,
		`INSERT INTO projects (org_id, name, slug, repo_provider, repo_url, subdomain)
		 VALUES ($1::uuid, 'Retention', 'itest-retention', 'git', '/tmp/retention', 'itest-retention')
		 RETURNING id::text`, orgID).Scan(&projectID); err != nil {
		t.Fatalf("insert project: %v", err)
	}
	if err := st.Pool().QueryRow(ctx,
		`INSERT INTO deployments (project_id, org_id, number, state)
		 VALUES ($1::uuid, $2::uuid, 1, 'STOPPED') RETURNING id::text`, projectID, orgID).Scan(&deploymentID); err != nil {
		t.Fatalf("insert deployment: %v", err)
	}

	now := time.Now()
	const (
		buildLogDays   = 7
		runtimeLogDays = 3
		metricDays     = 1
	)
	insert := func(label, query string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, query, args...); err != nil {
			t.Fatalf("insert %s: %v", label, err)
		}
	}
	insert("old build log",
		`INSERT INTO build_logs (deployment_id, stream, line, created_at) VALUES ($1::uuid, 'stdout', 'old-build', $2)`,
		deploymentID, now.Add(-(buildLogDays+1)*24*time.Hour))
	insert("new build log",
		`INSERT INTO build_logs (deployment_id, stream, line, created_at) VALUES ($1::uuid, 'stdout', 'new-build', $2)`,
		deploymentID, now.Add(-(buildLogDays-1)*24*time.Hour))
	insert("old runtime log",
		`INSERT INTO runtime_logs (deployment_id, stream, line, ts) VALUES ($1::uuid, 'stdout', 'old-runtime', $2)`,
		deploymentID, now.Add(-(runtimeLogDays+1)*24*time.Hour))
	insert("new runtime log",
		`INSERT INTO runtime_logs (deployment_id, stream, line, ts) VALUES ($1::uuid, 'stdout', 'new-runtime', $2)`,
		deploymentID, now.Add(-(runtimeLogDays-1)*24*time.Hour))
	insert("old metric",
		`INSERT INTO deployment_metrics (deployment_id, ts, cpu_percent) VALUES ($1::uuid, $2, 12.5)`,
		deploymentID, now.Add(-(metricDays+1)*24*time.Hour))
	insert("new metric",
		`INSERT INTO deployment_metrics (deployment_id, ts, cpu_percent) VALUES ($1::uuid, $2, 12.5)`,
		deploymentID, now.Add(-(metricDays-1)*24*time.Hour))
	insert("old webhook delivery",
		`INSERT INTO webhook_deliveries (provider, delivery_id, event, received_at) VALUES ('retention', 'old-webhook', 'push', $1)`,
		now.Add(-31*24*time.Hour))
	insert("new webhook delivery",
		`INSERT INTO webhook_deliveries (provider, delivery_id, event, received_at) VALUES ('retention', 'new-webhook', 'push', $1)`,
		now.Add(-29*24*time.Hour))
	insert("old health check",
		`INSERT INTO health_checks (deployment_id, checked_at, ok, status_code, latency_ms) VALUES ($1::uuid, $2, true, 200, 5)`,
		deploymentID, now.Add(-15*24*time.Hour))
	insert("new health check",
		`INSERT INTO health_checks (deployment_id, checked_at, ok, status_code, latency_ms) VALUES ($1::uuid, $2, true, 200, 5)`,
		deploymentID, now.Add(-13*24*time.Hour))

	if err := st.Prune(ctx, buildLogDays, runtimeLogDays, metricDays); err != nil {
		t.Fatalf("Prune: %v", err)
	}

	check := func(label, query string, want int, args ...any) {
		t.Helper()
		var n int
		if err := st.Pool().QueryRow(ctx, query, args...).Scan(&n); err != nil {
			t.Fatalf("check %s: %v", label, err)
		}
		if n != want {
			t.Fatalf("%s count = %d after Prune, want %d", label, n, want)
		}
	}
	check("old build log", `SELECT count(*) FROM build_logs WHERE line='old-build'`, 0)
	check("old runtime log", `SELECT count(*) FROM runtime_logs WHERE line='old-runtime'`, 0)
	check("old metric", `SELECT count(*) FROM deployment_metrics WHERE ts < $1`, 0, now.Add(-(metricDays+12)*time.Hour))
	check("old webhook delivery", `SELECT count(*) FROM webhook_deliveries WHERE delivery_id='old-webhook'`, 0)
	check("old health check", `SELECT count(*) FROM health_checks WHERE checked_at < $1`, 0, now.Add(-14*24*time.Hour))

	check("new build log", `SELECT count(*) FROM build_logs WHERE line='new-build'`, 1)
	check("new runtime log", `SELECT count(*) FROM runtime_logs WHERE line='new-runtime'`, 1)
	check("new metric row", `SELECT count(*) FROM deployment_metrics WHERE deployment_id=$1::uuid`, 1, deploymentID)
	check("new webhook delivery", `SELECT count(*) FROM webhook_deliveries WHERE delivery_id='new-webhook'`, 1)
	check("new health check", `SELECT count(*) FROM health_checks WHERE deployment_id=$1::uuid`, 1, deploymentID)
}
