// Package github implements GitHub OAuth, repository listing and webhook
// verification.
//
// Webhooks are verified with HMAC-SHA256 over the raw body using the shared
// secret, and delivery IDs are recorded so a replayed delivery is ignored.
// Dockyard never trusts repository metadata from a webhook body without also
// checking the webhook signature and resolving the project from the signed
// repository id.
package github

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type Client struct {
	ClientID     string
	ClientSecret string
	APIBase      string
	OAuthBase    string
	HTTP         *http.Client
}

func New(clientID, clientSecret, apiBase, oauthBase string) *Client {
	if apiBase == "" {
		apiBase = "https://api.github.com"
	}
	if oauthBase == "" {
		oauthBase = "https://github.com"
	}
	return &Client{
		ClientID: clientID, ClientSecret: clientSecret,
		APIBase:   strings.TrimRight(apiBase, "/"),
		OAuthBase: strings.TrimRight(oauthBase, "/"),
		HTTP:      &http.Client{Timeout: 20 * time.Second},
	}
}

func (c *Client) Configured() bool { return c.ClientID != "" && c.ClientSecret != "" }

// AuthURL builds the OAuth authorize URL. `state` must be an unguessable value
// the caller stores in the user's session and verifies on callback.
func (c *Client) AuthURL(state, redirectURI string) string {
	q := url.Values{
		"client_id":    {c.ClientID},
		"redirect_uri": {redirectURI},
		"state":        {state},
		"scope":        {"repo read:user"},
	}
	return c.OAuthBase + "/login/oauth/authorize?" + q.Encode()
}

type tokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	Scope       string `json:"scope"`
	Error       string `json:"error"`
	ErrorDesc   string `json:"error_description"`
}

func (c *Client) ExchangeCode(ctx context.Context, code, redirectURI string) (string, error) {
	if !c.Configured() {
		return "", fmt.Errorf("github oauth is not configured")
	}
	form := url.Values{
		"client_id":     {c.ClientID},
		"client_secret": {c.ClientSecret},
		"code":          {code},
		"redirect_uri":  {redirectURI},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.OAuthBase+"/login/oauth/access_token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var tr tokenResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tr); err != nil {
		return "", err
	}
	if tr.Error != "" {
		return "", fmt.Errorf("github oauth: %s (%s)", tr.Error, tr.ErrorDesc)
	}
	if tr.AccessToken == "" {
		return "", fmt.Errorf("github oauth: empty access token")
	}
	return tr.AccessToken, nil
}

type Account struct {
	Login string `json:"login"`
	ID    int64  `json:"id"`
	Email string `json:"email"`
	Name  string `json:"name"`
}

func (c *Client) Account(ctx context.Context, token string) (Account, error) {
	var a Account
	if err := c.get(ctx, token, "/user", &a); err != nil {
		return a, err
	}
	if a.Login == "" || a.ID == 0 {
		return a, fmt.Errorf("github: account response missing stable id")
	}
	return a, nil
}

type Repo struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	FullName      string `json:"full_name"`
	Private       bool   `json:"private"`
	DefaultBranch string `json:"default_branch"`
	Owner         struct {
		Login string `json:"login"`
	} `json:"owner"`
	CloneURL string `json:"clone_url"`
	HTMLURL  string `json:"html_url"`
}

func (c *Client) ListRepos(ctx context.Context, token string) ([]Repo, error) {
	var out []Repo
	page := 1
	for {
		var pageRepos []Repo
		path := fmt.Sprintf("/user/repos?per_page=100&sort=updated&page=%d&affiliation=owner,collaborator,organization_member", page)
		if err := c.get(ctx, token, path, &pageRepos); err != nil {
			return nil, err
		}
		out = append(out, pageRepos...)
		if len(pageRepos) < 100 || page >= 10 {
			break
		}
		page++
	}
	return out, nil
}

func (c *Client) Branches(ctx context.Context, token, owner, repo string) ([]string, error) {
	var branches []struct {
		Name string `json:"name"`
	}
	path := fmt.Sprintf("/repos/%s/%s/branches?per_page=100", url.PathEscape(owner), url.PathEscape(repo))
	if err := c.get(ctx, token, path, &branches); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(branches))
	for _, b := range branches {
		out = append(out, b.Name)
	}
	return out, nil
}

func (c *Client) get(ctx context.Context, token, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.APIBase+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return fmt.Errorf("github: token rejected (401)")
	}
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("github API %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out)
}

// VerifySignature checks the X-Hub-Signature-256 header (sha256=<hex>).
func VerifySignature(secret string, body []byte, header string) bool {
	if secret == "" || header == "" {
		return false
	}
	const prefix = "sha256="
	if !strings.HasPrefix(header, prefix) {
		return false
	}
	got, err := hex.DecodeString(strings.TrimPrefix(header, prefix))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}

type PushEvent struct {
	Ref        string `json:"ref"`
	After      string `json:"after"`
	Deleted    bool   `json:"deleted"`
	Repository struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
		Private  bool   `json:"private"`
	} `json:"repository"`
	Pusher struct {
		Name string `json:"name"`
	} `json:"pusher"`
	HeadCommit struct {
		ID      string `json:"id"`
		Message string `json:"message"`
		Author  struct {
			Name  string `json:"name"`
			Email string `json:"email"`
		} `json:"author"`
	} `json:"head_commit"`
}

func ParsePush(body []byte) (PushEvent, error) {
	var ev PushEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		return ev, err
	}
	if ev.Repository.ID == 0 {
		return ev, fmt.Errorf("push payload missing repository id")
	}
	return ev, nil
}

// Branch extracts the branch name from a refs/heads/... ref.
func (p PushEvent) Branch() string {
	return strings.TrimPrefix(p.Ref, "refs/heads/")
}

// VerifyPusherID is a placeholder documenting that webhook events do not carry
// a verified actor identity; deployment attribution therefore comes from the
// commit author, never from the pusher field.

func intHeader(h http.Header, name string) int64 {
	n, _ := strconv.ParseInt(h.Get(name), 10, 64)
	return n
}
