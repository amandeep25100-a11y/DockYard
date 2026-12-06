package auth

import (
	"strings"
	"testing"
	"time"
)

// Go's regexp package is RE2-based and therefore linear in the input length, but
// the policy also bounds input sizes. This test feeds adversarial, oversized
// values through the real validators and fails if any of them takes long enough
// to become a denial-of-service lever.
func TestRegexesLinearOnAdversarialInput(t *testing.T) {
	inputs := []string{
		strings.Repeat("a", 1<<20) + "@example.com",
		strings.Repeat("a.", 1<<19) + "@example.com",
		strings.Repeat("-", 1<<20) + "@example.com",
		strings.Repeat("a", 1<<20),
		strings.Repeat("а", 1<<20), // Cyrillic, multi-byte
		strings.Repeat("a1._-", 1<<18),
	}
	for _, in := range inputs {
		start := time.Now()
		_, _ = NormalizeEmail(in)
		_, _ = NormalizeUsername(in)
		if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
			t.Fatalf("validator took %s on %d-byte input", elapsed, len(in))
		}
	}
}
