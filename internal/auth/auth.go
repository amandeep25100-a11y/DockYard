// Package auth implements password hashing, session tokens, CSRF tokens and
// identifier policy for Dockyard.
//
// Tokens are generated with crypto/rand only; there is no math/rand anywhere in
// this codebase's security-sensitive paths.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

var (
	ErrInvalidPassword = errors.New("invalid password")
	ErrInvalidUsername = errors.New("invalid username")
)

// Argon2id parameters. 64 MiB / 3 iterations is comfortably above the OWASP
// minimum and still fast enough (<100ms) for an interactive login.
const (
	argonMemory  = 64 * 1024
	argonTime    = 3
	argonThreads = 4
	argonKeyLen  = 32
)

func HashPassword(password string) (string, error) {
	if err := ValidatePassword(password); err != nil {
		return "", err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s",
		argonMemory, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key)), nil
}

// VerifyPassword checks a password against an encoded argon2id hash in constant
// time with respect to the hash bytes.
func VerifyPassword(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var m, t uint64
	var p uint8
	for _, field := range strings.Split(parts[3], ",") {
		kv := strings.SplitN(field, "=", 2)
		if len(kv) != 2 {
			return false
		}
		switch kv[0] {
		case "m":
			m, _ = strconv.ParseUint(kv[1], 10, 32)
		case "t":
			t, _ = strconv.ParseUint(kv[1], 10, 32)
		case "p":
			v, _ := strconv.ParseUint(kv[1], 10, 8)
			p = uint8(v)
		}
	}
	if m == 0 || m > 1024*1024 || t == 0 || t > 32 || p == 0 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(want) == 0 {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, uint32(t), uint32(m), p, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

func ValidatePassword(pw string) error {
	if utf8.RuneCountInString(pw) < 12 {
		return fmt.Errorf("%w: must be at least 12 characters", ErrInvalidPassword)
	}
	if len(pw) > 1024 {
		return fmt.Errorf("%w: must be at most 1024 bytes", ErrInvalidPassword)
	}
	return nil
}

// Username policy (security checklist item 20, Unicode/confusables): account
// identifiers are ASCII-only and case-insensitively unique. We reject Unicode
// rather than stripping it, because stripping creates collisions and silently
// changes identity; display names and project names remain full Unicode.
var usernameRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9_.-]{1,37})[a-z0-9]$`)

var reservedUsernames = map[string]bool{
	"admin": true, "administrator": true, "root": true, "system": true,
	"dockyard": true, "support": true, "security": true, "api": true, "www": true,
}

func NormalizeUsername(raw string) (string, error) {
	u := strings.ToLower(strings.TrimSpace(raw))
	if !usernameRe.MatchString(u) {
		return "", fmt.Errorf("%w: use 3-39 characters of a-z, 0-9, '.', '_' or '-', starting and ending alphanumeric", ErrInvalidUsername)
	}
	if reservedUsernames[u] {
		return "", fmt.Errorf("%w: %q is reserved", ErrInvalidUsername, u)
	}
	return u, nil
}

var emailRe = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

func NormalizeEmail(raw string) (string, error) {
	e := strings.ToLower(strings.TrimSpace(raw))
	if len(e) < 3 || len(e) > 254 || !emailRe.MatchString(e) {
		return "", fmt.Errorf("invalid email address")
	}
	return e, nil
}

// NewToken returns a URL-safe random token with n bytes of entropy.
func NewToken(n int) (string, error) {
	if n < 16 {
		n = 16
	}
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func TokenHash(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// SafeEqual compares two strings without leaking their contents through timing.
func SafeEqual(a, b string) bool {
	if len(a) != len(b) {
		// Still perform a comparison to keep the code path length-independent.
		subtle.ConstantTimeCompare([]byte(a), []byte(a))
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// DummyHash is verified on unknown-account logins so response timing does not
// reveal whether an email exists.
var DummyHash, _ = HashPassword("dockyard-dummy-password-value")
