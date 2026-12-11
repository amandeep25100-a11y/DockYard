// Package secrets provides authenticated encryption (AES-256-GCM) for values
// Dockyard must store and later replay: environment variables and provider
// tokens.
//
// Ciphertext carries an explicit format and key version, so a record written
// before versioning existed and a record written after it are both readable and
// never confused. The plaintext is bound to a context string (for example
// "env:<project>:<key>") as authenticated additional data, so a ciphertext
// lifted from one row cannot be replayed into another.
//
// Format (version 1):
//
//	magic "\x89DKY" | format byte (1) | key version (uint16 big endian) | nonce | ciphertext+tag
//
// Records written before key versioning are nonce||ciphertext with no header.
// They are read as key version 1. A legacy value is never interpreted as
// plaintext: if it does not authenticate, decryption fails.
package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
)

const (
	// KeySize is the AES-256 key length in bytes.
	KeySize = 32
	// FormatVersion is the version of the ciphertext envelope.
	FormatVersion = 1
	// LegacyKeyVersion is the version assumed for ciphertext written before
	// envelopes existed, which is the original single master key.
	LegacyKeyVersion uint16 = 1
)

const magic = "\x89DKY"

// headerLen is magic + format byte + two version bytes.
const headerLen = len(magic) + 3

var (
	// ErrDecrypt means the ciphertext did not authenticate. The cause is
	// deliberately not reported in detail.
	ErrDecrypt = errors.New("secrets: ciphertext could not be authenticated")
	// ErrMalformed means the bytes are not a ciphertext Dockyard produced.
	ErrMalformed = errors.New("secrets: ciphertext is malformed")
	// ErrNoActiveKey means the keyring has no key marked active.
	ErrNoActiveKey = errors.New("secrets: keyring has no active key")
)

// UnknownKeyVersionError reports a ciphertext written with a key version this
// keyring does not hold. The message names the version, never the key.
type UnknownKeyVersionError struct{ Version uint16 }

func (e *UnknownKeyVersionError) Error() string {
	return fmt.Sprintf("secrets: no key for ciphertext key version %d; add it to the keyring", e.Version)
}

// Is lets errors.Is(err, ErrMissingKey) succeed for any unknown version.
func (e *UnknownKeyVersionError) Is(target error) bool { return target == ErrMissingKey }

// ErrMissingKey is the sentinel for UnknownKeyVersionError.
var ErrMissingKey = errors.New("secrets: key version is not in the keyring")

// Box encrypts with the active key and decrypts with any key in the keyring.
type Box struct{ ring *Keyring }

// New builds a Box from a single 32-byte key, used as key version 1. It exists
// for callers and tests that hold one key; production code loads a keyring.
func New(key []byte) (*Box, error) {
	ring := NewKeyring()
	if err := ring.Add(LegacyKeyVersion, key, true); err != nil {
		return nil, err
	}
	return NewBox(ring)
}

// NewBox validates the keyring and returns a Box over it.
func NewBox(ring *Keyring) (*Box, error) {
	if ring == nil {
		return nil, errors.New("secrets: keyring is nil")
	}
	if err := ring.Validate(); err != nil {
		return nil, err
	}
	return &Box{ring: ring}, nil
}

// ActiveVersion reports the key version used for new ciphertext.
func (b *Box) ActiveVersion() uint16 { return b.ring.Active }

// Encrypt returns an envelope for plaintext bound to context.
func (b *Box) Encrypt(plaintext []byte, context string) ([]byte, error) {
	key, ok := b.ring.key(b.ring.Active)
	if !ok {
		return nil, ErrNoActiveKey
	}
	nonce := make([]byte, key.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	out := make([]byte, 0, headerLen+len(nonce)+len(plaintext)+key.aead.Overhead())
	out = append(out, magic...)
	out = append(out, FormatVersion, byte(b.ring.Active>>8), byte(b.ring.Active))
	out = append(out, nonce...)
	return key.aead.Seal(out, nonce, plaintext, []byte(context)), nil
}

// Decrypt authenticates and decrypts a value produced by Encrypt with the same
// context, using the key version the ciphertext names.
func (b *Box) Decrypt(ciphertext []byte, context string) ([]byte, error) {
	version, payload, err := split(ciphertext)
	if err != nil {
		return nil, err
	}
	key, ok := b.ring.key(version)
	if !ok {
		return nil, &UnknownKeyVersionError{Version: version}
	}
	ns := key.aead.NonceSize()
	if len(payload) < ns+key.aead.Overhead() {
		return nil, ErrMalformed
	}
	out, err := key.aead.Open(nil, payload[:ns], payload[ns:], []byte(context))
	if err != nil {
		return nil, ErrDecrypt
	}
	return out, nil
}

// KeyVersion reports which key version a ciphertext needs, without decrypting
// it and without touching key material. It is what rotation progress counts.
func (b *Box) KeyVersion(ciphertext []byte) (uint16, error) {
	version, _, err := split(ciphertext)
	return version, err
}

// split validates the envelope and returns the key version and the
// nonce||ciphertext portion.
func split(ciphertext []byte) (uint16, []byte, error) {
	if len(ciphertext) < 2 {
		return 0, nil, ErrMalformed
	}
	if len(ciphertext) >= headerLen && string(ciphertext[:len(magic)]) == magic {
		if ciphertext[len(magic)] != FormatVersion {
			return 0, nil, fmt.Errorf("secrets: unsupported ciphertext format %d", ciphertext[len(magic)])
		}
		version := uint16(ciphertext[len(magic)+1])<<8 | uint16(ciphertext[len(magic)+2])
		if version == 0 {
			return 0, nil, ErrMalformed
		}
		return version, ciphertext[headerLen:], nil
	}
	// Legacy: nonce||ciphertext from the original single-key implementation.
	return LegacyKeyVersion, ciphertext, nil
}

// sealed is one key version ready for use.
type sealed struct{ aead cipher.AEAD }

func sealKey(key []byte) (*sealed, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("secrets: key must be %d bytes, got %d", KeySize, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &sealed{aead: aead}, nil
}

// GenerateKey returns a cryptographically random key (crypto/rand, never
// math/rand) suitable for writing to a key file.
func GenerateKey() ([]byte, error) {
	key := make([]byte, KeySize)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	return key, nil
}
