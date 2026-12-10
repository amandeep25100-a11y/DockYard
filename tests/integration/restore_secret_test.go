package integration

import (
	"context"
	"os"
	"testing"

	"github.com/dockyard/dockyard/internal/secrets"
	"github.com/dockyard/dockyard/internal/store"
)

// TestRestoredSecretsDecrypt reads every environment secret from a restored
// database and decrypts it with the operator's key. A backup that restores rows
// but not usable ciphertext is not a successful backup, so this is checked
// against a real restored database, not against a fixture.
//
// Skipped unless the restore environment is supplied:
//
//	DOCKYARD_RESTORE_DATABASE_URL=postgres://.../dockyard_restore_selftest
//	DOCKYARD_RESTORE_KEY_FILE=./secrets/encryption.key
//	DOCKYARD_RESTORE_EXPECT=the plaintext of one known secret (optional)
func TestRestoredSecretsDecrypt(t *testing.T) {
	dsn := os.Getenv("DOCKYARD_RESTORE_DATABASE_URL")
	keyFile := os.Getenv("DOCKYARD_RESTORE_KEY_FILE")
	if dsn == "" || keyFile == "" {
		t.Skip("DOCKYARD_RESTORE_DATABASE_URL and DOCKYARD_RESTORE_KEY_FILE are not set")
	}
	ctx := context.Background()
	key, err := secrets.LoadKeyFile(keyFile)
	if err != nil {
		t.Fatalf("load key: %v", err)
	}
	box, err := secrets.New(key)
	if err != nil {
		t.Fatalf("build box: %v", err)
	}
	st, err := store.Open(ctx, dsn, box, nil)
	if err != nil {
		t.Fatalf("open restored store: %v", err)
	}
	defer st.Close()

	rows, err := st.Pool().Query(ctx, `SELECT project_id::text, key, value_enc FROM env_vars ORDER BY key`)
	if err != nil {
		t.Fatalf("query restored secrets: %v", err)
	}
	defer rows.Close()
	expect := os.Getenv("DOCKYARD_RESTORE_EXPECT")
	count := 0
	for rows.Next() {
		var projectID, name string
		var enc []byte
		if err := rows.Scan(&projectID, &name, &enc); err != nil {
			t.Fatalf("scan: %v", err)
		}
		plain, err := box.Decrypt(enc, "env:"+projectID+":"+name)
		if err != nil {
			t.Fatalf("restored secret %s could not be decrypted with the supplied key: %v", name, err)
		}
		if expect != "" && string(plain) == expect {
			count++
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate: %v", err)
	}
	if expect != "" {
		if count == 0 {
			t.Fatalf("no restored secret decrypted to the expected plaintext")
		}
	} else {
		t.Log("all restored secrets decrypted; set DOCKYARD_RESTORE_EXPECT to assert a value")
	}
}
