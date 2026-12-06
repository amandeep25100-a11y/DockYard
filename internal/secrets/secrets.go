// Package secrets provides authenticated encryption (AES-256-GCM) for values
// Dockyard must store and later replay: environment variables and provider
// tokens. The key is loaded from a file outside the database; ciphertext is
// bound to a context string (e.g. "env:<project>:<key>") so a ciphertext
// lifted from one row cannot be replayed into another.
package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
)

const KeySize = 32

var ErrDecrypt = errors.New("secrets: ciphertext could not be authenticated")

type Box struct{ aead cipher.AEAD }

// New builds a Box from a 32-byte key.
func New(key []byte) (*Box, error) {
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
	return &Box{aead: aead}, nil
}

// LoadKeyFile accepts either raw 32 bytes or a base64-encoded 32-byte key.
func LoadKeyFile(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("secrets: read key: %w", err)
	}
	trimmed := strings.TrimSpace(string(raw))
	if len(trimmed) == KeySize {
		return []byte(trimmed), nil
	}
	if decoded, err := base64.StdEncoding.DecodeString(trimmed); err == nil && len(decoded) == KeySize {
		return decoded, nil
	}
	return nil, fmt.Errorf("secrets: %s must contain a %d-byte key (raw or base64)", path, KeySize)
}

// GenerateKey returns a cryptographically random key (crypto/rand, never
// math/rand) suitable for writing to the key file.
func GenerateKey() ([]byte, error) {
	key := make([]byte, KeySize)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	return key, nil
}

// Encrypt returns nonce||ciphertext, which is safe to persist as bytea.
func (b *Box) Encrypt(plaintext []byte, context string) ([]byte, error) {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return b.aead.Seal(nonce, nonce, plaintext, []byte(context)), nil
}

// Decrypt authenticates and decrypts a value previously produced by Encrypt
// with the same context.
func (b *Box) Decrypt(ciphertext []byte, context string) ([]byte, error) {
	ns := b.aead.NonceSize()
	if len(ciphertext) < ns+b.aead.Overhead() {
		return nil, ErrDecrypt
	}
	out, err := b.aead.Open(nil, ciphertext[:ns], ciphertext[ns:], []byte(context))
	if err != nil {
		return nil, ErrDecrypt
	}
	return out, nil
}
