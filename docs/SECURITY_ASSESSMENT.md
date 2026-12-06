# Security assessment

This is Dockyard's security assessment against the twenty-item checklist. Each
item records the threat, the attack surface, the defensive implementation, how it
was verified, the observed result and a status. Statuses are evidence-based:

- **PASS** — a control exists and was verified by a test or a recorded probe.
- **FAIL** — the control is missing or a test showed a gap.
- **NOT TESTED** — implementation reviewed but not exercised (no credentials, no
  suitable environment).
- **NOT APPLICABLE** — the feature or protocol does not exist in Dockyard.

Raw probe output: [security-probes.txt](security-probes.txt). Tests:
`go test ./internal/...` and `DOCKYARD_TEST_DATABASE_URL=… go test ./tests/integration/…`.

## Scope and deployment model

Dockyard is a self-hosted, **trusted single-operator** platform. Containers share
the host kernel with the control plane; Docker is not treated as a hostile
multi-tenant boundary and no such claim is made. The API and edge proxy serve
plain HTTP and must sit behind a TLS terminator for any non-loopback deployment,
with `DOCKYARD_COOKIE_SECURE=true`. HTTP/2 is therefore not served by Dockyard
itself. These scope decisions shape several of the statuses below.

---

## 1. HTTP/2 Rapid Reset

**Threat.** Rapid stream creation and reset exhausts server resources
(CVE-2023-44487). **Surface.** TLS terminator, API, edge proxy.

**Implementation.** The API uses Go's `net/http` without TLS and the edge proxy is
an HTTP/1.1 Go server; no HTTP/2 listener is configured. If TLS or h2c is enabled
later, Go's default `MaxConcurrentStreams` (250) and the Go 1.21+ Rapid Reset
mitigations apply, but that configuration must be re-tested.

**Verification.** `curl --http2-prior-knowledge http://127.0.0.1:8090/api/health`
failed to negotiate (curl exit with status `000`), and `curl -sI` responds over
HTTP/1.1. No HTTP/2 preface is accepted.

**Result.** HTTP/2 cannot be reached on this surface. **Status: NOT APPLICABLE**
(HTTP/2 not served). If a TLS proxy is placed in front, item 1 must be re-run
against that proxy.

## 2. 52-character username

**Threat.** Boundary confusion, truncation collisions, database/backend
disagreement. **Surface.** Registration, login, account settings.

**Implementation.** The documented policy is 3–39 characters of `[a-z0-9._-]`,
starting and ending alphanumeric, lowercased before storage; reserved names are
rejected. The brief's 52 characters is not treated as a security boundary.
`users_username_length` CHECK (3–39) and a unique index on `lower(username)` make
the database agree with Go.

**Verification.** `TestUsernameBoundaryLength` (2 rejected, 3 and 39 accepted, 40
rejected), `TestUsernamePolicy`, `TestUsernameConfusablesRejected`; integration
`TestUsernameLengthEnforcedByDatabase` inserts a 40+ character username and the
database rejects it. Unicode and zero-width characters are rejected by the
identifier regex.

**Result.** Backend and database agree; no truncation path exists.
**Status: PASS.**

## 3. SAML bypass

**Threat.** Signature/issuer/audience/recipient validation gaps, assertion replay.
**Surface.** None — Dockyard has no SAML or SSO endpoint.

**Implementation.** None. No SAML library, route or configuration exists.

**Verification.** `grep -ri saml` over `internal/` and `cmd/` returns nothing.

**Result.** Nothing to bypass. **Status: NOT APPLICABLE.**

## 4. nOAuth / email spoofing

**Threat.** Trusting an unverified email to link a provider identity to an existing
account, enabling takeover. **Surface.** GitHub OAuth callback.

**Implementation.** The GitHub identity is keyed on the immutable numeric GitHub
user id (`SaveRepoConnection(org, login, id, token)`); the email claim is never
used for account linking, and the OAuth callback does not create or merge a
Dockyard user from GitHub. OAuth state is stored in a short-lived HttpOnly cookie
and compared before the code exchange.

**Verification.** Code review of `internal/api/github_handlers.go` and
`internal/github`; `TestOAuthURLIncludesState`, `TestAccountRequiresStableID`.
No `GITHUB_CLIENT_ID`/`SECRET` was available, so a live OAuth round trip was not
performed.

**Result.** The dangerous pattern (email-based automatic linking) is absent, but
the live flow is unexercised. **Status: NOT TESTED** (blocked on credentials; not
a PASS).

## 5. GraphQL aliases

**Threat.** Alias amplification and expensive nested queries. **Surface.** None —
Dockyard exposes REST only.

**Verification.** No GraphQL dependency, handler or schema exists (`grep -ri
graphql` returns nothing). The SPA fallback serves the dashboard for unknown
`GET` paths only; `POST /graphql` was probed and returns **404**, so it cannot be
mistaken for a live endpoint.

**Result.** **Status: NOT APPLICABLE.**

## 6. 2FA code replay

**Threat.** Reuse of a TOTP within its window, brute force, recovery-code abuse.
**Surface.** None — multi-factor authentication is not implemented.

**Implementation.** No TOTP, recovery codes or MFA endpoints exist. The settings
page does not offer 2FA; nothing pretends it is enabled.

**Result.** **Status: NOT APPLICABLE.**

## 7. ReDoS regex

**Threat.** Catastrophic backtracking on user-controlled input. **Surface.**
Email/username validation, repository/slug parsing, log search.

**Implementation.** Go's `regexp` is RE2: linear time, no backreferences. Patterns
are anchored and simple. Inputs are bounded: JSON bodies ≤1 MiB, email ≤254 bytes,
username ≤39 characters; search queries are parameterized SQL with `ILIKE`
patterns built from escaped input.

**Verification.** `TestRegexesLinearOnAdversarialInput` feeds six ~1 MiB
adversarial strings (repeated `a`, `a.`, `-`, Cyrillic) through the real
validators: whole test 0.03 s, far below the 250 ms failure bound. No user-supplied
regex is compiled.

**Result.** **Status: PASS.**

## 8. JWT algorithm confusion

**Threat.** Accepting `alg: none` or an unexpected algorithm, key confusion.
**Surface.** None — Dockyard does not use JWTs.

**Implementation.** Sessions are opaque 32-byte random tokens; only their SHA-256
hash is stored. GitHub OAuth uses an opaque code exchange, not an ID token
assertion.

**Verification.** No JWT library or token parser in the module graph (`grep -ri jwt`
finds none).

**Result.** **Status: NOT APPLICABLE.**

## 9. HTTP request smuggling

**Threat.** CL/TE disagreement between front proxy, edge and backend allowing a
smuggled request. **Surface.** API, edge proxy, application container.

**Implementation.** Both servers are Go `net/http`, which rejects most ambiguous
framing and normalizes chunked requests. The edge never tunnels raw bytes: it
parses the request and `httputil.ReverseProxy` re-serializes it with a single
framing, so a CL/TE mismatch cannot survive the hop. Hop-by-hop headers are
handled by the reverse proxy, not copied. An explicit check rejects requests that
still present both a body length and a transfer encoding at the edge.

**Verification.** A raw socket sent `Content-Length: 4` together with
`Transfer-Encoding: chunked`:

- `POST :8090/api/auth/login` → `HTTP/1.1 401 Unauthorized` — the API accepted a
  single body (Go prefers `Transfer-Encoding` and drops the conflicting length)
  and rejected the dummy credentials. No smuggled prefix was parsed as a second
  request.
- `POST :8080` (edge) → `HTTP/1.1 200 OK` from the application, because Go's
  server consumed the chunked body and the reverse proxy emitted a **new,
  unambiguous** request; no second request was queued or executed.

**Result:** the control is structural (re-framing) plus an explicit rejection at
the API. **Status: PASS** for this stack; a third-party TLS terminator in front
must be assessed separately.

## 10. Cache poisoning

**Threat.** Poisoned shared cache serving one tenant's response to another, or
caching authenticated data. **Surface.** Edge proxy, API, browser.

**Implementation.** There is no shared HTTP cache. The edge proxies every request
and sets no cacheable response; routing is keyed only on the `Host` header and the
route table, never on `X-Forwarded-Host`. All `/api/*` responses set
`Cache-Control: no-store`. The dashboard shell is `no-cache`; the static bundle is
content-hashed. `X-Forwarded-*` is overwritten, so a client cannot influence cache
keys (there are none) or the application's view of its host.

**Verification.** Probe confirms `Cache-Control: no-store` on authenticated API
responses; code review confirms no cache layer and `SetXForwarded()`.

**Result.** **Status: PASS.**

## 11. Spoofed IP headers

**Threat.** Client-supplied `X-Forwarded-For`/`Forwarded` used for rate limiting,
audit or authorization. **Surface.** API middleware, login limiter, audit logs,
edge proxy.

**Implementation.** `clientIP` uses `r.RemoteAddr` only and explicitly ignores
forwarding headers. The proxy calls `pr.SetXForwarded()`, which **overwrites**
client values with the observed peer, host and scheme. No trusted-proxy list is
configurable, so there is no path that trusts an arbitrary header.

**Verification.** Code review of `internal/api/server.go` (`clientIP`) and
`internal/proxy/proxy.go` (Rewrite). Dynamically, 260 login attempts were sent
with a unique forged `X-Forwarded-For` on each: 240 returned 200 and 20 returned
429, i.e. the limiter kept counting the real peer address rather than the forged
header, and exactly one coalesced `rate_limit_exceeded` event was recorded.

**Result.** **Status: PASS**. A deployment behind a trusted proxy would need an
explicit, configured trust list; Dockyard has none by design.

## 12. Views bypassing Row-Level Security

**Threat.** A view or `SECURITY DEFINER` function exposing another tenant's rows;
missing RLS. **Surface.** PostgreSQL schema and application queries.

**Implementation.** There are no views and no `SECURITY DEFINER` functions. Every
project/deployment/log query filters by the organization derived from the session,
never from a request field. **Row-Level Security is not enabled** — the database
role used by the application can read all rows, so isolation depends on query
correctness.

**Verification.** Integration `TestTenantIsolation` creates two organizations and
asserts the second cannot read the first's project or deployment, and sees an empty
project list. Static review confirms no views/definer functions.

**Result.** Application-layer isolation passes, database-enforced isolation is
absent. **Status: FAIL** for the RLS requirement. This is an accepted,
documented limitation of the single-operator model, not a hidden gap.

## 13. Math.random token generation

**Threat.** Predictable session, CSRF, reset or invitation tokens. **Surface.**
Sessions, CSRF tokens, OAuth state.

**Implementation.** `auth.NewToken` and `secrets.GenerateKey` read from
`crypto/rand`; session tokens are 32 bytes (base64url). The frontend generates no
security tokens. CSRF tokens are 32 random bytes stored per session and compared in
constant time.

**Verification.** `grep -rn "math/rand"` finds only comments explaining that it is
not used. `TestTokenEntropyAndUniqueness` checks length, uniqueness and encoding;
`TestNonceIsRandom`.

**Result.** **Status: PASS.**

## 14. Timing attacks

**Threat.** Response timing reveals whether an account exists or whether a token
prefix is correct. **Surface.** Login, password change, CSRF validation, token
lookup.

**Implementation.** Unknown-account logins verify against a precomputed dummy
Argon2id hash and return the identical error as a wrong password. CSRF and token
comparisons use `crypto/subtle.ConstantTimeCompare`; session lookup is by SHA-256
hash with a unique index (no prefix comparison). Password change re-authenticates
and rate-limits.

**Verification.** Eight interleaved logins per case: a known email with a wrong
password averaged **71.1 ms** (median 66.9 ms); an unknown email averaged
**69.4 ms** (median 55.1 ms). Responses were byte-identical apart from the CSRF
token, and the unknown path performs the same dummy Argon2id verification. The
spread is noisy; this is a measured sample, not proof of statistical
indistinguishability under all load.

**Result.** **Status: PASS** with the stated measurement caveat.

## 15. Padding oracle

**Threat.** Chosen-ciphertext attacks on unauthenticated encryption.
**Surface.** Stored environment variables and provider tokens.

**Implementation.** Only AES-256-GCM (AEAD) is used. A random 96-bit nonce is
prefixed to each ciphertext; the value's context (`env:<project>:<key>`) is the
additional authenticated data, so a ciphertext cannot be moved between rows.
Decryption failure returns a single generic `ErrDecrypt`; no padding or partial
plaintext is exposed.

**Verification.** `TestTamperDetected` flips one ciphertext bit and expects
`ErrDecrypt`; `TestContextBindingRejectsReplay` moves a ciphertext to another
context and expects failure; `TestRoundTrip` confirms no plaintext in ciphertext.

**Result.** No padding oracle construction exists. **Status: PASS.**

## 16. Prototype pollution

**Threat.** `__proto__`/`constructor` keys altering object prototypes in the API or
dashboard. **Surface.** JSON request bodies, dashboard state.

**Implementation.** Go structs are decoded with unknown fields rejected; there is
no recursive merge of user objects anywhere in the backend. The dashboard has no
`dangerouslySetInnerHTML`, `eval` or dynamic property merge; data is rendered
through React text nodes.

**Verification.** `POST /api/projects` with `{"__proto__":{"isAdmin":true},…}`
returned `400` (unknown field). `grep` for `dangerouslySetInnerHTML|innerHTML|eval(`
in `web/src` returns nothing. Dependency versions are pinned in `web/package.json`.

**Result.** **Status: PASS.**

## 17. Template injection

**Threat.** User-controlled template expressions evaluated server-side, leading to
RCE or data exposure. **Surface.** Project names, build configuration, logs.

**Implementation.** There is no server-side template engine: the API returns JSON,
and the dashboard is a static React bundle. Build configuration is data used to
select a fixed Dockerfile template; values are passed as build arguments, never
concatenated into a shell command. Log lines are stored and returned as text.

**Verification.** A project named `{{7*7}} ${7*7}` was created: the API returned
the literal string (slug `7-7-7-7`), proving no evaluation. `grep` finds no
`html/template` execution of user data and no `sh -c` with interpolated config.

**Result.** **Status: PASS.**

## 18. XXE file read

**Threat.** External entity expansion reading local files or making outbound
requests. **Surface.** None — Dockyard parses JSON only.

**Verification.** `grep -rn "encoding/xml"` over `internal/` and `cmd/` returns
nothing; webhook and API bodies are JSON with size limits.

**Result.** **Status: NOT APPLICABLE.**

## 19. WebSocket hijacking

**Threat.** Cross-site WebSocket connection, unauthorized subscriptions, cross-user
log access. **Surface.** None over WebSocket — Dockyard uses Server-Sent Events for
log streaming.

**Implementation (SSE analogue).** The stream endpoint is behind session auth;
authorization checks the deployment's organization before any event; the cookie is
`SameSite=Lax` and the dashboard CSP restricts `connect-src` to `'self'`; no CORS
headers are emitted; log lines are scoped to the deployment. Message size is
bounded by log-line limits.

**Verification.** Unauthenticated `GET /api/deployments/<id>/logs/stream` returns
`401` before streaming (probe). Cross-origin reads are blocked by the absence of
CORS and by `SameSite=Lax` for the cookie.

**Result.** No WebSocket endpoint exists. **Status: NOT APPLICABLE** for
WebSockets; the SSE controls above are in place and the unauthenticated case was
verified.

## 20. Unicode normalization and confusables

**Threat.** Homograph/confusable identifiers creating ambiguous accounts or
projects; normalization mismatches; over-aggressive stripping that breaks
international text. **Surface.** Usernames, project names/slugs.

**Implementation.** Usernames are normalized to lowercase and restricted to ASCII
`[a-z0-9._-]`; non-ASCII, mixed-script and zero-width characters are rejected
rather than stripped. Uniqueness is enforced on `lower(username)`. Display names
and project display names accept Unicode and are stored/rendered as text; project
slugs are generated as lowercase ASCII. The policy is documented in
`internal/auth/auth.go`.

**Verification.** `TestUsernameConfusablesRejected` rejects Cyrillic `аман` and a
zero-width-space variant; `TestUsernamePolicy` covers case folding; a project
named with CJK/symbols is accepted as a display name while its slug is ASCII
(demonstrated by the template-injection probe, whose name contained symbols and
whose slug was `7-7-7-7`).

**Result.** No ambiguous-identifier collision path. **Status: PASS.**

---

## Additional controls not in the checklist

| Control | Implementation | Evidence |
|---|---|---|
| CSRF | Per-session token returned in JSON, required in `X-CSRF-Token`; constant-time compare; Origin check | Missing token → `403` (probe) |
| Session security | 32-byte opaque token, SHA-256 at rest, HttpOnly/SameSite=Lax, Secure when configured, expiry and logout revocation | login/logout flows, password change revokes other sessions |
| Security headers | CSP (no inline scripts), X-Frame-Options DENY, nosniff, Referrer-Policy, Permissions-Policy, HSTS when cookies are secure | header probe |
| Rate limiting | 240 req/min/IP on `/api/*`, tighter per-IP+email login limiter, security events on rejection | code review; `Retry-After` emitted |
| Webhook authentication | HMAC-SHA256 over the raw body, constant-time compare, unique delivery id for replay protection | `TestVerifySignature`, handler review |
| Secrets at rest | AES-256-GCM, key outside the database, masked in API responses | `internal/secrets` tests |
| Auditability | Audit log for mutations, security events for auth/abuse, deployment event history | API endpoints and database rows |
| Account deletion | Re-authentication, explicit `DELETE` confirmation, cascade of user/org/project rows | live probe: user, org and project counts all `0` afterwards |

## Residual risks

1. **No TLS and no HSTS by default.** Must run behind a TLS terminator; cookies
   are only marked Secure when configured.
2. **No RLS.** Database-enforced tenant isolation is absent (item 12).
3. **Trusted workloads.** Builds execute repository content with network access;
   a malicious repository is code execution inside the build sandbox and can reach
   the network. Do not build untrusted repositories.
4. **GitHub flows unexercised** without credentials (item 4).
5. **Rate limiting is per process and in-memory**, so restarting the API resets
   counters; it is not a distributed limiter.
6. **No 2FA, SSO or password reset by email**, so account security rests on the
   password and session controls above.
