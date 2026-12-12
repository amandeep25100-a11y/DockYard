package secrets

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Keyring holds every key version this installation can use: one active key for
// new ciphertext, and the older keys still needed to read existing rows.
//
// The keyring lives in a file outside the database. A plain 32-byte key file
// (the original format, or a base64 value) is read as a keyring with a single
// key at version 1, so existing installations keep working unchanged.
type Keyring struct {
	Active uint16
	keys   map[uint16]*sealed
	raw    map[uint16][]byte
}

// NewKeyring returns an empty keyring.
func NewKeyring() *Keyring {
	return &Keyring{keys: map[uint16]*sealed{}, raw: map[uint16][]byte{}}
}

// Add registers a key version. active marks it as the version used for new
// ciphertext. A key version cannot be replaced by a different key.
func (k *Keyring) Add(version uint16, key []byte, active bool) error {
	if version == 0 {
		return errors.New("secrets: key version 0 is reserved")
	}
	if len(key) != KeySize {
		return fmt.Errorf("secrets: key version %d must be %d bytes, got %d", version, KeySize, len(key))
	}
	if prev, ok := k.raw[version]; ok && !equalBytes(prev, key) {
		return fmt.Errorf("secrets: key version %d already exists with a different key", version)
	}
	s, err := sealKey(key)
	if err != nil {
		return err
	}
	k.keys[version] = s
	k.raw[version] = append([]byte(nil), key...)
	if active {
		k.Active = version
	}
	return nil
}

// Has reports whether a version is present.
func (k *Keyring) Has(version uint16) bool {
	_, ok := k.keys[version]
	return ok
}

// Versions lists the key versions, lowest first.
func (k *Keyring) Versions() []uint16 {
	out := make([]uint16, 0, len(k.keys))
	for v := range k.keys {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// Validate checks that an active key exists and every key is usable.
func (k *Keyring) Validate() error {
	if len(k.keys) == 0 {
		return errors.New("secrets: keyring contains no keys")
	}
	if k.Active == 0 {
		return ErrNoActiveKey
	}
	if _, ok := k.keys[k.Active]; !ok {
		return fmt.Errorf("secrets: active key version %d is not in the keyring", k.Active)
	}
	return nil
}

// Key returns a copy of the raw key bytes for a version, for operator tooling.
func (k *Keyring) Key(version uint16) ([]byte, bool) {
	b, ok := k.raw[version]
	if !ok {
		return nil, false
	}
	return append([]byte(nil), b...), true
}

// Retire removes a key version. Callers must verify that no record still needs
// it; the rotation command refuses otherwise.
func (k *Keyring) Retire(version uint16) error {
	if version == k.Active {
		return errors.New("secrets: cannot retire the active key version")
	}
	if _, ok := k.keys[version]; !ok {
		return fmt.Errorf("secrets: key version %d is not in the keyring", version)
	}
	delete(k.keys, version)
	delete(k.raw, version)
	return nil
}

func (k *Keyring) key(version uint16) (*sealed, bool) {
	s, ok := k.keys[version]
	return s, ok
}

// keyringFile is the on-disk JSON shape. Keys are base64, as in the original
// single-key file, so operators can compare and copy them without extra tools.
type keyringFile struct {
	Format int               `json:"format"`
	Active uint16            `json:"active"`
	Keys   map[string]string `json:"keys"`
}

// LoadKeyring reads a keyring file. It accepts the JSON keyring and the plain
// single-key file written by deploy/generate-secrets.sh.
func LoadKeyring(path string) (*Keyring, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("secrets: read keyring: %w", err)
	}
	// A legacy key file may be exactly KeySize raw bytes. Check the raw length
	// before trimming: a random key can start or end with a byte that
	// TrimSpace removes, and trimming it would corrupt a valid key.
	if len(raw) == KeySize && !bytes.HasPrefix(raw, []byte("{")) {
		ring := NewKeyring()
		if err := ring.Add(LegacyKeyVersion, raw, true); err != nil {
			return nil, err
		}
		return ring, nil
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, fmt.Errorf("secrets: %s is empty", path)
	}
	if strings.HasPrefix(trimmed, "{") {
		var f keyringFile
		if err := json.Unmarshal([]byte(trimmed), &f); err != nil {
			return nil, fmt.Errorf("secrets: parse keyring %s: %w", path, err)
		}
		if f.Format != 0 && f.Format != 1 {
			return nil, fmt.Errorf("secrets: keyring %s has unsupported format %d", path, f.Format)
		}
		if len(f.Keys) == 0 {
			return nil, fmt.Errorf("secrets: keyring %s contains no keys", path)
		}
		ring := NewKeyring()
		for sv, enc := range f.Keys {
			version, perr := parseVersion(sv)
			if perr != nil {
				return nil, fmt.Errorf("secrets: keyring %s: %w", path, perr)
			}
			key, derr := decodeKey(enc)
			if derr != nil {
				return nil, fmt.Errorf("secrets: keyring %s version %d: %w", path, version, derr)
			}
			if err := ring.Add(version, key, false); err != nil {
				return nil, err
			}
		}
		ring.Active = f.Active
		if ring.Active == 0 {
			versions := ring.Versions()
			if len(versions) != 1 {
				return nil, fmt.Errorf("secrets: keyring %s must name an active key version", path)
			}
			ring.Active = versions[0]
		}
		if err := ring.Validate(); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		return ring, nil
	}
	key, err := decodeKey(trimmed)
	if err != nil {
		return nil, fmt.Errorf("secrets: %s: %w", path, err)
	}
	ring := NewKeyring()
	if err := ring.Add(LegacyKeyVersion, key, true); err != nil {
		return nil, err
	}
	return ring, nil
}

// LoadKeyFile returns the active key only. It is retained for the restore
// verification test; new code should load the whole keyring.
func LoadKeyFile(path string) ([]byte, error) {
	ring, err := LoadKeyring(path)
	if err != nil {
		return nil, err
	}
	key, ok := ring.raw[ring.Active]
	if !ok {
		return nil, ErrNoActiveKey
	}
	return append([]byte(nil), key...), nil
}

// Save writes the keyring atomically with mode 0600. An interrupted write never
// leaves a half-written keyring behind.
func (k *Keyring) Save(path string) error {
	if err := k.Validate(); err != nil {
		return err
	}
	f := keyringFile{Format: 1, Active: k.Active, Keys: map[string]string{}}
	for version, key := range k.raw {
		f.Keys[fmt.Sprintf("%d", version)] = base64.StdEncoding.EncodeToString(key)
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".keyring-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

func parseVersion(s string) (uint16, error) {
	var v int
	if _, err := fmt.Sscanf(strings.TrimSpace(s), "%d", &v); err != nil {
		return 0, fmt.Errorf("key version %q is not a number", s)
	}
	if v < 1 || v > 65535 {
		return 0, fmt.Errorf("key version %d is out of range", v)
	}
	return uint16(v), nil
}

func decodeKey(s string) ([]byte, error) {
	trimmed := strings.TrimSpace(s)
	if len(trimmed) == KeySize {
		return []byte(trimmed), nil
	}
	decoded, err := base64.StdEncoding.DecodeString(trimmed)
	if err != nil {
		return nil, fmt.Errorf("must contain a %d-byte key (raw or base64)", KeySize)
	}
	if len(decoded) != KeySize {
		return nil, fmt.Errorf("must contain a %d-byte key, got %d bytes", KeySize, len(decoded))
	}
	return decoded, nil
}

func equalBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
