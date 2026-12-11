package secrets

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func newBox(t *testing.T) *Box {
	t.Helper()
	b, err := New(randomKey(t))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func randomKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, KeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	return key
}

// keyringWith builds a keyring whose active version is active. Every version
// listed gets its own fresh key.
func keyringWith(t *testing.T, active uint16, versions ...uint16) (*Keyring, map[uint16][]byte) {
	t.Helper()
	ring := NewKeyring()
	keys := map[uint16][]byte{}
	for _, v := range versions {
		k := randomKey(t)
		keys[v] = k
		if err := ring.Add(v, k, v == active); err != nil {
			t.Fatal(err)
		}
	}
	return ring, keys
}

// legacyEncrypt reproduces the implementation that existed before envelopes:
// nonce||ciphertext with no header, context as additional data.
func legacyEncrypt(t *testing.T, key, plaintext []byte, context string) []byte {
	t.Helper()
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	return aead.Seal(nonce, nonce, plaintext, []byte(context))
}

func TestRoundTrip(t *testing.T) {
	b := newBox(t)
	secret := []byte("postgres://user:pa55@db.internal/app")
	ct, err := b.Encrypt(secret, "env:proj:key")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ct, secret) {
		t.Fatal("ciphertext must not contain plaintext")
	}
	pt, err := b.Decrypt(ct, "env:proj:key")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(pt, secret) {
		t.Fatalf("round trip mismatch: %q", pt)
	}
}

func TestContextBindingRejectsReplay(t *testing.T) {
	b := newBox(t)
	ct, err := b.Encrypt([]byte("value"), "env:p1:KEY")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Decrypt(ct, "env:p2:KEY"); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("ciphertext must be bound to its context, got %v", err)
	}
}

func TestTamperDetected(t *testing.T) {
	b := newBox(t)
	ct, _ := b.Encrypt([]byte("value"), "ctx")
	ct[len(ct)-1] ^= 0x01
	if _, err := b.Decrypt(ct, "ctx"); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("tampered ciphertext must fail authentication, got %v", err)
	}
}

func TestNonceIsRandom(t *testing.T) {
	b := newBox(t)
	a, _ := b.Encrypt([]byte("same"), "ctx")
	c, _ := b.Encrypt([]byte("same"), "ctx")
	if bytes.Equal(a, c) {
		t.Fatal("identical plaintexts must produce different ciphertexts")
	}
}

func TestKeySizeValidation(t *testing.T) {
	if _, err := New([]byte("short")); err == nil {
		t.Fatal("short keys must be rejected")
	}
}

// A record written before key versioning existed must still decrypt after the
// upgrade, and must be reported as key version 1.
func TestLegacyCiphertextDecrypts(t *testing.T) {
	key := randomKey(t)
	box, err := New(key)
	if err != nil {
		t.Fatal(err)
	}
	legacy := legacyEncrypt(t, key, []byte("legacy-secret"), "env:p:K")
	if bytes.HasPrefix(legacy, []byte(magic)) {
		t.Skip("random legacy blob started with the envelope magic")
	}
	version, err := box.KeyVersion(legacy)
	if err != nil || version != LegacyKeyVersion {
		t.Fatalf("legacy ciphertext version = %d, err = %v", version, err)
	}
	pt, err := box.Decrypt(legacy, "env:p:K")
	if err != nil || string(pt) != "legacy-secret" {
		t.Fatalf("legacy decrypt: %q %v", pt, err)
	}
}

func TestNewCiphertextNamesItsKeyVersion(t *testing.T) {
	ring, keys := keyringWith(t, 2, 1, 2)
	box, err := NewBox(ring)
	if err != nil {
		t.Fatal(err)
	}
	ct, err := box.Encrypt([]byte("v2"), "ctx")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(ct, []byte(magic)) {
		t.Fatal("new ciphertext must carry the envelope magic")
	}
	if got, _ := box.KeyVersion(ct); got != 2 {
		t.Fatalf("key version = %d, want 2", got)
	}
	// The same keyring can still read version 1.
	old := legacyEncrypt(t, keys[1], []byte("v1"), "ctx")
	if pt, err := box.Decrypt(old, "ctx"); err != nil || string(pt) != "v1" {
		t.Fatalf("v1 decrypt: %q %v", pt, err)
	}
}

func TestUnknownKeyVersionRejected(t *testing.T) {
	ring, _ := keyringWith(t, 1, 1)
	box, err := NewBox(ring)
	if err != nil {
		t.Fatal(err)
	}
	// An envelope that names a version this keyring does not hold.
	forged := append([]byte(magic), FormatVersion, 0, 9)
	forged = append(forged, make([]byte, 40)...)
	if _, err := box.Decrypt(forged, "ctx"); !errors.Is(err, ErrMissingKey) {
		t.Fatalf("unknown version must report a missing key, got %v", err)
	}
	if _, err := box.KeyVersion(forged); err != nil {
		t.Fatalf("version of a well-formed envelope must parse: %v", err)
	}
}

func TestCiphertextFromAnotherKeyringFailsSafely(t *testing.T) {
	ringA, _ := keyringWith(t, 1, 1)
	boxA, _ := NewBox(ringA)
	ct, err := boxA.Encrypt([]byte("secret"), "ctx")
	if err != nil {
		t.Fatal(err)
	}
	ringB, _ := keyringWith(t, 1, 1)
	boxB, _ := NewBox(ringB)
	if _, err := boxB.Decrypt(ct, "ctx"); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("a different key must not decrypt, got %v", err)
	}
}

func TestMalformedCiphertextRejected(t *testing.T) {
	box := newBox(t)
	for _, bad := range [][]byte{
		nil,
		{0x01},
		append([]byte(magic), 9, 0, 1),    // unsupported format version
		append([]byte(magic), 1, 0, 0),    // key version 0
		append([]byte(magic), 1, 0, 1),    // header but no nonce
		append([]byte(magic), 1, 0, 1, 1), // header, short nonce
	} {
		if _, err := box.Decrypt(bad, "ctx"); err == nil {
			t.Fatalf("malformed ciphertext %x must be rejected", bad)
		}
	}
}

func TestKeyringFileRoundTrip(t *testing.T) {
	ring, keys := keyringWith(t, 3, 1, 3)
	path := filepath.Join(t.TempDir(), "encryption.key")
	if err := ring.Save(path); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("keyring mode = %o, want 600", mode)
	}
	loaded, err := LoadKeyring(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Active != 3 {
		t.Fatalf("active = %d, want 3", loaded.Active)
	}
	if got := loaded.Versions(); len(got) != 2 || got[0] != 1 || got[1] != 3 {
		t.Fatalf("versions = %v, want [1 3]", got)
	}
	if k, _ := loaded.Key(1); !bytes.Equal(k, keys[1]) {
		t.Fatal("loaded key 1 differs from the saved key")
	}
}

func TestLegacyKeyFileLoadsAsVersionOne(t *testing.T) {
	key := randomKey(t)
	path := filepath.Join(t.TempDir(), "encryption.key")
	if err := os.WriteFile(path, key, 0o600); err != nil {
		t.Fatal(err)
	}
	ring, err := LoadKeyring(path)
	if err != nil {
		t.Fatal(err)
	}
	if ring.Active != 1 || !ring.Has(1) {
		t.Fatalf("legacy file must load as version 1, got active %d", ring.Active)
	}
}

func TestKeyVersionCannotBeReplaced(t *testing.T) {
	ring, keys := keyringWith(t, 1, 1)
	if err := ring.Add(1, randomKey(t), false); err == nil {
		t.Fatal("a version must not accept a different key")
	}
	if err := ring.Add(1, keys[1], false); err != nil {
		t.Fatalf("re-adding the same key must be allowed: %v", err)
	}
}

func TestRetireGuards(t *testing.T) {
	ring, _ := keyringWith(t, 2, 1, 2)
	if err := ring.Retire(2); err == nil {
		t.Fatal("the active version must not be retired")
	}
	if err := ring.Retire(9); err == nil {
		t.Fatal("an absent version must not be retired")
	}
	if err := ring.Retire(1); err != nil {
		t.Fatalf("retiring an old version must work: %v", err)
	}
	if ring.Has(1) {
		t.Fatal("version 1 is still present after retirement")
	}
	if err := ring.Validate(); err != nil {
		t.Fatalf("keyring must stay valid: %v", err)
	}
}

func TestValidateRejectsBrokenKeyrings(t *testing.T) {
	empty := NewKeyring()
	if err := empty.Validate(); err == nil {
		t.Fatal("an empty keyring must not validate")
	}
	ring, _ := keyringWith(t, 1, 1)
	ring.Active = 2
	if err := ring.Validate(); !errors.Is(err, ErrNoActiveKey) && err == nil {
		t.Fatal("an active version without a key must not validate")
	}
}
