package secrets

import (
	"bytes"
	"crypto/rand"
	"errors"
	"testing"
)

func newBox(t *testing.T) *Box {
	t.Helper()
	key := make([]byte, KeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	b, err := New(key)
	if err != nil {
		t.Fatal(err)
	}
	return b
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
