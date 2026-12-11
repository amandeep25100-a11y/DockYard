// Command dockyard-keys manages the encryption keyring and re-encrypts stored
// secrets after a master-key rotation.
//
// It talks to the same database and keyring file as the API, worker and proxy,
// and it never logs plaintext or key material.
//
//	DOCKYARD_ENCRYPTION_KEY_FILE=./secrets/encryption.key \
//	DATABASE_URL=postgres://... dockyard-keys status
//
// Rotation is three deliberate steps:
//
//  1. dockyard-keys add --version 2 --generate   (writes the keyring, v2 active)
//  2. restart api, worker and proxy              (they now encrypt with v2)
//  3. dockyard-keys rewrite                      (re-encrypts existing rows)
//
// Retiring the old key is a fourth, explicit step that refuses while any record
// still needs it.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/dockyard/dockyard/internal/config"
	"github.com/dockyard/dockyard/internal/secrets"
	"github.com/dockyard/dockyard/internal/store"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "dockyard-keys:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return usage()
	}
	switch args[0] {
	case "status":
		return status(slice(args))
	case "add":
		return add(slice(args))
	case "rewrite":
		return rewrite(slice(args))
	case "verify":
		return verify(slice(args))
	case "retire":
		return retire(slice(args))
	case "help", "-h", "--help":
		return usage()
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func slice(args []string) []string {
	if len(args) <= 1 {
		return nil
	}
	return args[1:]
}

func usage() error {
	fmt.Fprint(os.Stderr, `dockyard-keys — encryption keyring and rotation

  status                          keyring, active version, records per version
  add --version N [--generate | --key-file PATH] [--no-activate]
                                  add a key version and make it active
  rewrite [--batch N]             re-encrypt records to the active version
  verify                          decrypt every record with this keyring
  retire --version N --yes        remove a key version once nothing needs it

Environment:
  DOCKYARD_ENCRYPTION_KEY_FILE    keyring file (default ./secrets/encryption.key)
  DATABASE_URL                    PostgreSQL connection string
`)
	return errors.New("no command given")
}

func keyringPath() string {
	cfg, err := config.Load()
	if err == nil {
		return cfg.EncryptionKeyFile
	}
	return "./secrets/encryption.key"
}

func databaseURL() string {
	if v := strings.TrimSpace(os.Getenv("DATABASE_URL")); v != "" {
		return v
	}
	cfg, err := config.Load()
	if err != nil {
		return ""
	}
	return cfg.DatabaseURL
}

func nowString() string { return time.Now().UTC().Format(time.RFC3339) }

func truncate(s string) string {
	if len(s) > 300 {
		return s[:300]
	}
	return s
}

func logger() *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
}

func openStore(ctx context.Context, ring *secrets.Keyring) (*store.Store, error) {
	box, err := secrets.NewBox(ring)
	if err != nil {
		return nil, err
	}
	dsn := databaseURL()
	if dsn == "" {
		return nil, errors.New("DATABASE_URL is required for this command")
	}
	return store.Open(ctx, dsn, box, logger())
}

func status(_ []string) error {
	path := keyringPath()
	ring, err := secrets.LoadKeyring(path)
	if err != nil {
		return err
	}
	fmt.Printf("keyring:        %s\n", path)
	fmt.Printf("active version: %d\n", ring.Active)
	versions := ring.Versions()
	names := make([]string, 0, len(versions))
	for _, v := range versions {
		tag := ""
		if v == ring.Active {
			tag = " (active)"
		}
		names = append(names, fmt.Sprintf("%d%s", v, tag))
	}
	fmt.Printf("key versions:   %s\n", strings.Join(names, ", "))

	ctx := context.Background()
	st, err := openStore(ctx, ring)
	if err != nil {
		fmt.Printf("database:       unavailable (%v)\n", err)
		return nil
	}
	defer st.Close()

	counts, err := st.SecretVersionBreakdown(ctx)
	if err != nil {
		fmt.Printf("records:        unavailable (%v)\n", err)
		return nil
	}
	if len(counts) == 0 {
		fmt.Println("records:        none")
	}
	sort.Slice(counts, func(i, j int) bool {
		if counts[i].Table != counts[j].Table {
			return counts[i].Table < counts[j].Table
		}
		return counts[i].Version < counts[j].Version
	})
	for _, c := range counts {
		note := ""
		if c.Version == ring.Active {
			note = " (current)"
		} else {
			note = " (needs rotation)"
		}
		fmt.Printf("  %-24s version %-3d %6d%s\n", c.Table, c.Version, c.Count, note)
	}
	for _, key := range []string{
		"key_rotation.started_at", "key_rotation.completed_at",
		"key_rotation.target_version", "key_rotation.active_version",
		"key_rotation.last_error", "key_rotation.retired_versions",
	} {
		if v, err := st.PlatformSetting(ctx, key); err == nil {
			fmt.Printf("%-24s %s\n", key+":", v)
		}
	}
	return nil
}

func add(args []string) error {
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	version := fs.Int("version", 0, "new key version (1-65535)")
	generate := fs.Bool("generate", false, "generate a random key")
	keyFile := fs.String("key-file", "", "read the new key from a file (raw or base64)")
	activate := fs.Bool("activate", true, "make the new version active for encryption")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *version <= 0 || *version > 65535 {
		return errors.New("--version must be between 1 and 65535")
	}
	path := keyringPath()
	ring, err := secrets.LoadKeyring(path)
	if err != nil {
		return err
	}
	if ring.Has(uint16(*version)) {
		return fmt.Errorf("key version %d already exists in %s", *version, path)
	}
	var key []byte
	switch {
	case *generate && *keyFile != "":
		return errors.New("use --generate or --key-file, not both")
	case *generate:
		if key, err = secrets.GenerateKey(); err != nil {
			return err
		}
	case *keyFile != "":
		src, lerr := secrets.LoadKeyring(*keyFile)
		if lerr != nil {
			return lerr
		}
		key, _ = src.Key(src.Active)
		if key == nil {
			return fmt.Errorf("%s has no key", *keyFile)
		}
	default:
		return errors.New("--generate or --key-file is required")
	}
	if err := ring.Add(uint16(*version), key, *activate); err != nil {
		return err
	}
	// Save the keyring before recording anything: a keyring that is not on disk
	// must not be reported as active.
	if err := ring.Save(path); err != nil {
		return err
	}
	ctx := context.Background()
	if st, err := openStore(ctx, ring); err == nil {
		defer st.Close()
		_ = st.SetPlatformSetting(ctx, "key_rotation.target_version", strconv.Itoa(*version))
		_ = st.SetPlatformSetting(ctx, "key_rotation.active_version", strconv.Itoa(int(ring.Active)))
		_ = st.SetPlatformSetting(ctx, "key_rotation.started_at", nowString())
		_ = st.SetPlatformSetting(ctx, "key_rotation.last_error", "")
	}
	fmt.Printf("added key version %d to %s\n", *version, path)
	if ring.Active == uint16(*version) {
		fmt.Println("the new version is active for encryption")
		fmt.Println("restart api, worker and proxy, then run: dockyard-keys rewrite")
	} else {
		fmt.Printf("the active version is still %d\n", ring.Active)
	}
	return nil
}

func rewrite(args []string) error {
	fs := flag.NewFlagSet("rewrite", flag.ContinueOnError)
	batch := fs.Int("batch", 200, "records per page")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *batch <= 0 || *batch > 5000 {
		return errors.New("--batch must be between 1 and 5000")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ring, err := secrets.LoadKeyring(keyringPath())
	if err != nil {
		return err
	}
	st, err := openStore(ctx, ring)
	if err != nil {
		return err
	}
	defer st.Close()

	total := 0
	for pass := 1; ; pass++ {
		res, err := st.RotateSecrets(ctx, *batch)
		if err != nil {
			_ = st.SetPlatformSetting(context.Background(), "key_rotation.last_error", truncate(err.Error()))
			return err
		}
		total += res.Rotated
		fmt.Printf("pass %d: rotated %d, skipped %d concurrent, failed %d, remaining %d\n",
			pass, res.Rotated, res.SkippedConcurrent, len(res.Failed), res.Remaining)
		for _, f := range res.Failed {
			fmt.Fprintf(os.Stderr, "  failed: %s\n", f)
		}
		if len(res.Failed) > 0 {
			_ = st.SetPlatformSetting(ctx, "key_rotation.last_error",
				truncate(fmt.Sprintf("%d records could not be re-encrypted", len(res.Failed))))
			return errors.New("rotation stopped with failed records; nothing was overwritten")
		}
		if res.Remaining == 0 {
			_ = st.SetPlatformSetting(ctx, "key_rotation.completed_at", nowString())
			_ = st.SetPlatformSetting(ctx, "key_rotation.active_version", strconv.Itoa(int(ring.Active)))
			_ = st.SetPlatformSetting(ctx, "key_rotation.last_error", "")
			fmt.Printf("complete: %d records now use key version %d\n", total, ring.Active)
			return nil
		}
		if res.Rotated == 0 && res.SkippedConcurrent == 0 {
			return fmt.Errorf("%d records still need another key version; is a key missing from %s?",
				res.Remaining, keyringPath())
		}
	}
}

func verify(_ []string) error {
	ctx := context.Background()
	ring, err := secrets.LoadKeyring(keyringPath())
	if err != nil {
		return err
	}
	st, err := openStore(ctx, ring)
	if err != nil {
		return err
	}
	defer st.Close()
	checked, failed, err := st.VerifySecrets(ctx)
	if err != nil {
		return err
	}
	for _, f := range failed {
		fmt.Fprintf(os.Stderr, "  cannot decrypt: %s\n", f)
	}
	if len(failed) > 0 {
		_ = st.SetPlatformSetting(ctx, "key_rotation.last_error",
			truncate(fmt.Sprintf("%d records cannot be decrypted with the current keyring", len(failed))))
		return fmt.Errorf("%d of %d records cannot be decrypted", len(failed), checked)
	}
	_ = st.SetPlatformSetting(ctx, "key_rotation.last_error", "")
	fmt.Printf("verified: %d records decrypt with key version %d\n", checked, ring.Active)
	return nil
}

func retire(args []string) error {
	fs := flag.NewFlagSet("retire", flag.ContinueOnError)
	version := fs.Int("version", 0, "key version to remove")
	yes := fs.Bool("yes", false, "confirm retirement")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !*yes {
		return errors.New("retiring a key needs --yes; it cannot be undone")
	}
	if *version <= 0 {
		return errors.New("--version is required")
	}
	path := keyringPath()
	ring, err := secrets.LoadKeyring(path)
	if err != nil {
		return err
	}
	if ring.Active == uint16(*version) {
		return fmt.Errorf("version %d is active; make another version active first", *version)
	}
	if !ring.Has(uint16(*version)) {
		return fmt.Errorf("version %d is not in %s", *version, path)
	}
	ctx := context.Background()
	st, err := openStore(ctx, ring)
	if err != nil {
		return err
	}
	defer st.Close()
	needing, err := st.RecordsNeedingVersion(ctx, uint16(*version))
	if err != nil {
		return err
	}
	if needing > 0 {
		return fmt.Errorf("%d records still need key version %d; run 'dockyard-keys rewrite' first",
			needing, *version)
	}
	if err := ring.Retire(uint16(*version)); err != nil {
		return err
	}
	if err := ring.Save(path); err != nil {
		return err
	}
	retired, _ := st.PlatformSetting(ctx, "key_rotation.retired_versions")
	list := strconv.Itoa(*version)
	if retired != "" {
		list = retired + "," + list
	}
	_ = st.SetPlatformSetting(ctx, "key_rotation.retired_versions", list)
	fmt.Printf("retired key version %d; it is no longer in %s\n", *version, path)
	fmt.Println("keep an offline copy of the retired key until its re-encryption is verified by a restore test")
	return nil
}
