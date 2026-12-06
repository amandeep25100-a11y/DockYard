package auth

import (
	"strings"
	"testing"
)

func TestPasswordHashRoundTrip(t *testing.T) {
	hash, err := HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$") {
		t.Fatalf("unexpected hash format: %s", hash)
	}
	if !VerifyPassword(hash, "correct horse battery staple") {
		t.Fatal("correct password rejected")
	}
	for _, wrong := range []string{"", "Correct horse battery staple", "correct horse battery stapl"} {
		if VerifyPassword(hash, wrong) {
			t.Fatalf("wrong password %q accepted", wrong)
		}
	}
}

func TestPasswordHashesAreSalted(t *testing.T) {
	a, _ := HashPassword("same password value")
	b, _ := HashPassword("same password value")
	if a == b {
		t.Fatal("hashes must differ due to random salt")
	}
}

func TestPasswordPolicy(t *testing.T) {
	if err := ValidatePassword("short"); err == nil {
		t.Fatal("short password accepted")
	}
	if err := ValidatePassword(strings.Repeat("a", 12)); err != nil {
		t.Fatalf("12-character password rejected: %v", err)
	}
}

func TestMalformedHashRejected(t *testing.T) {
	for _, h := range []string{"", "plaintext", "$argon2i$v=19$m=65536,t=3,p=4$abc$def", "$argon2id$v=19$m=0,t=0,p=0$abc$def"} {
		if VerifyPassword(h, "whatever") {
			t.Fatalf("malformed hash %q accepted", h)
		}
	}
}

func TestUsernamePolicy(t *testing.T) {
	ok := []string{"aman", "aman-dev", "a_b.c", "user1234", "abc"}
	for _, u := range ok {
		if _, err := NormalizeUsername(u); err != nil {
			t.Fatalf("%q should be valid: %v", u, err)
		}
	}
	// Case is normalised, not rejected: "Aman" and "aman" must not be able to
	// collide as two different accounts. The stored/returned form is lowercase.
	if got, err := NormalizeUsername("Aman"); err != nil || got != "aman" {
		t.Fatalf("uppercase should normalise to lowercase, got %q err=%v", got, err)
	}
	bad := []string{"ab", "aman dev", "-aman", "aman-", "aman@x", "admin", "аман", "aman​"}
	for _, u := range bad {
		if _, err := NormalizeUsername(u); err == nil {
			t.Fatalf("%q should be rejected", u)
		}
	}
}

func TestUsernameBoundaryLength(t *testing.T) {
	two := "ab"
	three := "abc"
	thirtyNine := "a" + strings.Repeat("b", 37) + "c"
	forty := "a" + strings.Repeat("b", 38) + "c"
	if _, err := NormalizeUsername(two); err == nil {
		t.Fatal("2-char username must be rejected")
	}
	if _, err := NormalizeUsername(three); err != nil {
		t.Fatalf("3-char username must be accepted: %v", err)
	}
	if _, err := NormalizeUsername(thirtyNine); err != nil {
		t.Fatalf("39-char username must be accepted: %v", err)
	}
	if _, err := NormalizeUsername(forty); err == nil {
		t.Fatal("40-char username must be rejected")
	}
}

func TestUsernameConfusablesRejected(t *testing.T) {
	// Cyrillic 'а' vs Latin 'a' would render identically in many fonts.
	if _, err := NormalizeUsername("аman"); err == nil {
		t.Fatal("mixed-script username must be rejected")
	}
	// A zero-width space must not be stripped into a colliding identifier.
	if _, err := NormalizeUsername("am\u200ban"); err == nil {
		t.Fatal("zero-width characters must be rejected, not stripped")
	}
}

func TestEmailNormalisation(t *testing.T) {
	got, err := NormalizeEmail("  Aman@Example.COM ")
	if err != nil || got != "aman@example.com" {
		t.Fatalf("normalisation failed: %q %v", got, err)
	}
	for _, bad := range []string{"", "no-at", "a@b", "a b@c.com", "@x.com"} {
		if _, err := NormalizeEmail(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestTokenEntropyAndUniqueness(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		tok, err := NewToken(32)
		if err != nil {
			t.Fatal(err)
		}
		if len(tok) < 40 {
			t.Fatalf("token too short: %d", len(tok))
		}
		if seen[tok] {
			t.Fatal("duplicate token generated")
		}
		seen[tok] = true
	}
}

func TestSafeEqual(t *testing.T) {
	if !SafeEqual("abcd", "abcd") {
		t.Fatal("equal strings reported unequal")
	}
	if SafeEqual("abcd", "abce") || SafeEqual("abcd", "abc") {
		t.Fatal("unequal strings reported equal")
	}
}
