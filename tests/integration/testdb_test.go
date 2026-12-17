package integration

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dockyard/dockyard/internal/store"
)

// freshTestDatabase creates an empty PostgreSQL database for one test and drops
// it afterwards. It never drops or modifies the database named by
// DOCKYARD_TEST_DATABASE_URL; that database is only used as the maintenance
// connection. Tests skip when DOCKYARD_TEST_DATABASE_URL is not set.
func freshTestDatabase(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("DOCKYARD_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("DOCKYARD_TEST_DATABASE_URL is not set")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		t.Fatalf("DOCKYARD_TEST_DATABASE_URL must be a PostgreSQL URL: %v", err)
	}

	var random [4]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatalf("random database suffix: %v", err)
	}
	name := fmt.Sprintf("dockyard_itest_%d_%s", os.Getpid(), hex.EncodeToString(random[:]))
	quoted := pgx.Identifier{name}.Sanitize()

	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect maintenance database: %v", err)
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+quoted); err != nil {
		_ = admin.Close(ctx)
		t.Fatalf("create fresh test database %s: %v", name, err)
	}
	_ = admin.Close(ctx)

	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		conn, err := pgx.Connect(cleanupCtx, dsn)
		if err != nil {
			t.Logf("drop fresh test database %s: connect: %v", name, err)
			return
		}
		defer conn.Close(cleanupCtx)
		_, _ = conn.Exec(cleanupCtx,
			`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname=$1 AND pid <> pg_backend_pid()`,
			name)
		if _, err := conn.Exec(cleanupCtx, "DROP DATABASE IF EXISTS "+quoted); err != nil {
			t.Logf("drop fresh test database %s: %v", name, err)
		}
	})

	u.Path = "/" + name
	return u.String()
}

func openTestStore(t *testing.T, dsn string, migrate bool) *store.Store {
	t.Helper()
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.Open(ctx, dsn, nil, log)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if migrate {
		if err := st.Migrate(ctx); err != nil {
			st.Close()
			t.Fatalf("migrate: %v", err)
		}
	}
	return st
}
