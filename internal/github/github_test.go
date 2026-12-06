package github

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestVerifySignature(t *testing.T) {
	body := []byte(`{"ref":"refs/heads/main"}`)
	secret := "s3cret-webhook-value"
	good := sign(secret, body)
	if !VerifySignature(secret, body, good) {
		t.Fatal("valid signature rejected")
	}
	if VerifySignature(secret, append(body, ' '), good) {
		t.Fatal("signature accepted for modified body")
	}
	if VerifySignature("other-secret", body, good) {
		t.Fatal("signature accepted for wrong secret")
	}
	for _, bad := range []string{"", "sha1=abcd", "sha256=zzzz", "sha256=", "deadbeef"} {
		if VerifySignature(secret, body, bad) {
			t.Fatalf("malformed header %q accepted", bad)
		}
	}
}

func TestParsePush(t *testing.T) {
	body, _ := json.Marshal(map[string]any{
		"ref":        "refs/heads/main",
		"after":      "abc123",
		"repository": map[string]any{"id": 42, "full_name": "aman/demo", "private": false},
		"head_commit": map[string]any{
			"id": "abc123", "message": "fix: thing",
			"author": map[string]any{"name": "Aman", "email": "a@example.com"},
		},
	})
	ev, err := ParsePush(body)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Repository.ID != 42 || ev.Branch() != "main" || ev.HeadCommit.ID != "abc123" {
		t.Fatalf("unexpected parse result %+v", ev)
	}
}

func TestParsePushRequiresRepoID(t *testing.T) {
	if _, err := ParsePush([]byte(`{"ref":"refs/heads/main"}`)); err == nil {
		t.Fatal("push payload without repository id must be rejected")
	}
}

func TestOAuthURLIncludesState(t *testing.T) {
	c := New("client-id", "secret", "", "")
	u := c.AuthURL("state-123", "http://localhost:8090/api/auth/github/callback")
	if !strings.Contains(u, "state=state-123") || !strings.Contains(u, "client_id=client-id") {
		t.Fatalf("unexpected auth URL %s", u)
	}
	if strings.Contains(u, "secret") {
		t.Fatal("client secret must never appear in the authorization URL")
	}
}

func TestAccountRequiresStableID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			return
		}
		w.Write([]byte(`{"login":"aman"}`))
	}))
	defer srv.Close()
	c := New("id", "secret", srv.URL, srv.URL)
	if _, err := c.Account(nil, "tok"); err == nil {
		t.Fatal("account without id must be rejected")
	}
}
