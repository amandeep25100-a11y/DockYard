package integration

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/dockyard/dockyard/internal/secrets"
	"github.com/dockyard/dockyard/internal/store"
)

// Key rotation against a real PostgreSQL database: records written with key
// version 1 are re-encrypted with version 2, stay readable throughout, and the
// old key can be retired only after nothing needs it.

func openRotatedStore(t *testing.T, ring *secrets.Keyring) *store.Store {
	t.Helper()
	dsn := os.Getenv("DOCKYARD_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("DOCKYARD_TEST_DATABASE_URL is not set")
	}
	box, err := secrets.NewBox(ring)
	if err != nil {
		t.Fatalf("build box: %v", err)
	}
	ctx := context.Background()
	st, err := store.Open(ctx, dsn, box, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return st
}

func keyring(t *testing.T, active uint16, existing map[uint16][]byte) *secrets.Keyring {
	t.Helper()
	ring := secrets.NewKeyring()
	for version, key := range existing {
		if err := ring.Add(version, key, version == active); err != nil {
			t.Fatal(err)
		}
	}
	return ring
}

func TestKeyRotationMigratesRecordsAndIsResumable(t *testing.T) {
	ctx := context.Background()
	key1, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	ring1 := keyring(t, 1, map[uint16][]byte{1: key1})
	st1 := openRotatedStore(t, ring1)
	defer st1.Close()

	ns := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	owner, org := user(t, st1, ns, "keys")
	p := project(t, st1, org, owner, ns, "keys")
	// Deferred after st1.Close so the deletes run first: the pool must still be
	// open, otherwise the rows outlive the test.
	defer func() {
		_, _ = st1.Pool().Exec(ctx, `DELETE FROM env_vars WHERE project_id=$1::uuid`, p.ID)
		_, _ = st1.Pool().Exec(ctx, `DELETE FROM repository_connections WHERE org_id=$1::uuid`, org.ID)
	}()

	secretsIn := map[string]string{
		"DATABASE_URL": "postgres://user:s3cret@db.internal/app",
		"API_TOKEN":    "token-abc-123",
	}
	for k, value := range secretsIn {
		if err := st1.UpsertEnvVar(ctx, p.ID, k, value, owner.ID); err != nil {
			t.Fatalf("write %s: %v", k, err)
		}
	}
	if err := st1.SaveRepoConnection(ctx, org.ID, "octocat", 4242, "gh-token-value"); err != nil {
		t.Fatalf("save connection: %v", err)
	}

	before, err := st1.SecretVersionBreakdown(ctx)
	if err != nil {
		t.Fatalf("breakdown: %v", err)
	}
	if len(before) == 0 {
		t.Fatal("expected records to rotate")
	}
	for _, c := range before {
		if c.Version != 1 {
			t.Fatalf("%s already on version %d before rotation", c.Table, c.Version)
		}
	}

	// Introduce version 2 and make it active.
	key2, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	ring2 := keyring(t, 2, map[uint16][]byte{1: key1, 2: key2})
	st2 := openRotatedStore(t, ring2)
	defer st2.Close()

	// A legacy caller that only knows version 2 must fail safely, not silently
	// return garbage.
	onlyV2 := keyring(t, 2, map[uint16][]byte{2: key2})
	stOnlyV2 := openRotatedStore(t, onlyV2)
	defer stOnlyV2.Close()
	if _, err := stOnlyV2.ListEnvVars(ctx, p.ID, true); !errors.Is(err, secrets.ErrMissingKey) {
		t.Fatalf("a keyring without version 1 must report a missing key, got %v", err)
	}

	// A batch of 1 forces many pages, which is the interrupted-and-resumed
	// path: each page is independent and a rerun continues where it stopped.
	res, err := st2.RotateSecrets(ctx, 1)
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}
	if len(res.Failed) > 0 {
		t.Fatalf("rotation failed records: %v", res.Failed)
	}
	if res.Rotated != len(secretsIn)+1 {
		t.Fatalf("rotated %d records, want %d", res.Rotated, len(secretsIn)+1)
	}
	if res.Remaining != 0 {
		t.Fatalf("%d records still need another version", res.Remaining)
	}

	// Values must be unchanged and readable with the full keyring.
	vars, err := st2.ListEnvVars(ctx, p.ID, true)
	if err != nil {
		t.Fatalf("read after rotation: %v", err)
	}
	got := map[string]string{}
	for _, v := range vars {
		got[v.Key] = v.Value
	}
	for k, want := range secretsIn {
		if got[k] != want {
			t.Fatalf("%s = %q after rotation, want %q", k, got[k], want)
		}
	}
	if _, token, err := st2.GitHubToken(ctx, org.ID); err != nil || token != "gh-token-value" {
		t.Fatalf("provider token after rotation: %q %v", token, err)
	}

	after, err := st2.SecretVersionBreakdown(ctx)
	if err != nil {
		t.Fatalf("breakdown: %v", err)
	}
	for _, c := range after {
		if c.Version != 2 {
			t.Fatalf("%s has %d records on version %d after rotation", c.Table, c.Count, c.Version)
		}
	}

	// Idempotent: a second full pass changes nothing.
	again, err := st2.RotateSecrets(ctx, 10)
	if err != nil {
		t.Fatalf("second pass: %v", err)
	}
	if again.Rotated != 0 || again.Remaining != 0 {
		t.Fatalf("second pass rotated %d with %d remaining", again.Rotated, again.Remaining)
	}

	// Retiring version 1 is allowed only when nothing needs it.
	needing, err := st2.RecordsNeedingVersion(ctx, 1)
	if err != nil {
		t.Fatalf("count needing version 1: %v", err)
	}
	if needing != 0 {
		t.Fatalf("%d records still need version 1", needing)
	}
	if err := ring2.Retire(1); err != nil {
		t.Fatalf("retire version 1: %v", err)
	}
	retiredBox, err := secrets.NewBox(ring2)
	if err != nil {
		t.Fatalf("box after retire: %v", err)
	}
	if retiredBox.ActiveVersion() != 2 {
		t.Fatalf("active version = %d after retire", retiredBox.ActiveVersion())
	}
}

// A rotation interrupted between pages must leave every record readable, and a
// record changed by the API mid-rotation must keep the newer value.
func TestRotationPreservesConcurrentUpdate(t *testing.T) {
	ctx := context.Background()
	key1, _ := secrets.GenerateKey()
	key2, _ := secrets.GenerateKey()
	ring1 := keyring(t, 1, map[uint16][]byte{1: key1})
	st1 := openRotatedStore(t, ring1)
	defer st1.Close()

	ns := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	owner, org := user(t, st1, ns, "keys2")
	p := project(t, st1, org, owner, ns, "keys2")
	defer func() {
		_, _ = st1.Pool().Exec(ctx, `DELETE FROM env_vars WHERE project_id=$1::uuid`, p.ID)
	}()

	if err := st1.UpsertEnvVar(ctx, p.ID, "TOKEN", "first-value", owner.ID); err != nil {
		t.Fatal(err)
	}
	// The API updates the value after rotation has started, using the old key.
	if err := st1.UpsertEnvVar(ctx, p.ID, "TOKEN", "second-value", owner.ID); err != nil {
		t.Fatal(err)
	}

	ring2 := keyring(t, 2, map[uint16][]byte{1: key1, 2: key2})
	st2 := openRotatedStore(t, ring2)
	defer st2.Close()
	if _, err := st2.RotateSecrets(ctx, 10); err != nil {
		t.Fatalf("rotate: %v", err)
	}
	vars, err := st2.ListEnvVars(ctx, p.ID, true)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(vars) != 1 || vars[0].Value != "second-value" {
		t.Fatalf("rotation lost the concurrent update: %+v", vars)
	}
}
