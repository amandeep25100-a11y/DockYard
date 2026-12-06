# Threat model

Scope: a single Dockyard instance (API, worker, edge proxy, PostgreSQL, Docker
Engine) operated by one trusted administrator on one host. Multi-tenant hostile
isolation is **out of scope** and stated as such.

## Assets

| Asset | Why it matters |
|---|---|
| Operator credentials and sessions | Full control of projects, deployments and environment secrets |
| Environment-variable secrets | Database URLs, API keys used by deployed applications |
| Repository content and build output | May contain proprietary source code |
| Deployment integrity | Serving the wrong image or an attacker's code is the worst outcome |
| Host and Docker socket | Root-equivalent control of every container and the host |
| Audit and deployment history | Needed to explain what happened |

## Actors

- **Operator** — trusted, authenticated, may configure projects and secrets.
- **Application user** — anonymous HTTP client of a deployed app; untrusted.
- **Repository author** — can change build inputs; semi-trusted (builds execute
  code by design).
- **Network attacker** — can send arbitrary requests to the edge/API; untrusted.
- **Malicious insider with database access** — out of scope for confidentiality of
  env secrets (the key is outside the database, but host access is game over).

## Trust boundaries

```mermaid
flowchart TD
  Internet -->|untrusted| Edge[Edge proxy :8080]
  Internet -->|untrusted| API[API :8090]
  OperatorBrowser --> Edge
  OperatorBrowser --> API
  API -->|session auth| DB[(PostgreSQL)]
  Worker -->|SQL, Docker socket| DB
  Worker -->|root-equivalent| Docker[Docker Engine]
  Edge -->|HTTP loopback| App[Application container]
  Build[BuildKit] -->|network + repo| Internet
```

1. **Browser ↔ API/edge.** All input is untrusted: Host header, cookies, JSON,
   query strings, log search terms.
2. **API/worker ↔ PostgreSQL.** Trusted, same host, loopback only.
3. **Worker ↔ Docker socket.** Full privilege; the API never gets this access.
4. **Edge ↔ application.** The app is untrusted from the platform's perspective
   (it can return hostile headers); the platform is untrusted from the app's
   perspective (but the app must be able to trust `X-Forwarded-*`).
5. **Build ↔ network.** Builds can fetch dependencies; this is code execution with
   network egress and is why only trusted repositories should be built.

## Threats and mitigations

| Threat | Vector | Mitigation | Residual risk |
|---|---|---|---|
| Account takeover | Credential stuffing, timing oracle | Argon2id, per-IP+email login limit, dummy-hash timing equalization, generic errors, HttpOnly session | No 2FA; password reuse |
| Session theft | XSS, CSRF, cookie theft | CSP without inline scripts, no `dangerouslySetInnerHTML`, HttpOnly + SameSite=Lax, per-session CSRF header, Origin check | A compromised browser is out of scope |
| Secret disclosure | API responses, logs, database dump | AES-256-GCM with external key, masked listing, no env values in logs, `no-store` | Host/root access can read the key file |
| Arbitrary code via templates | Project names, build config | No server templates, fixed Dockerfile generation, JSON only | Dockerfile builds are code execution by design |
| Command injection | Repo URL/branch, build args | Arguments passed as argv, not a shell string; repo path validated | A malicious Dockerfile is still code |
| Cross-tenant data access | IDOR on project/deployment/log endpoints | Every query scoped by session organization; integration test with two orgs | No RLS (item 12); a query bug could leak |
| Request smuggling | CL/TE disagreement | Go servers on both ends; edge re-frames requests; explicit rejection at API | Front TLS proxy must be assessed separately |
| Cache poisoning | Forged forwarding headers, shared cache | No cache; Host-only routing; `SetXForwarded` overwrites | None in this architecture |
| Log/SSE cross-user access | Guessing deployment IDs | Auth + org check before streaming; UUIDs | None known |
| Webhook forgery/replay | Forged push, replayed delivery | HMAC-SHA256 over raw body, constant-time compare, unique delivery id, project resolution by repo id and branch | Secret rotation is manual |
| Build resource exhaustion | Huge repo, long build, fork bomb | Build timeout, memory/CPU limits on build container, BuildKit; runtime 1 CPU/512 MiB/256 PIDs | No per-user quota |
| Container escape | Hostile app image | Docker defaults, dropped capabilities where configured, no privileged mode, non-root where image allows | **Shared kernel: not a hostile-tenant boundary** |
| Serving a broken image | Failed deploy replacing healthy one | Atomic promotion after health checks; failed build/deploy preserves previous deployment | Race window ≤1 s in edge route cache |
| Database compromise | SQL injection | Parameterized queries throughout; no string-built SQL with user values | Direct DB access is trusted |
| Availability | Request flood, giant bodies | Rate limit 240/min/IP, 1 MiB JSON cap, 5 MiB webhook cap, timeouts | Single process, in-memory limiter |
| Supply chain | Malicious dependency | Two direct Go dependencies (pgx, x/crypto), pinned web deps, no postinstall scripts | No automated CVE scanning in CI yet |

## Explicit non-goals

- Protecting against a malicious host administrator or Docker daemon compromise.
- Running mutually hostile tenants on one kernel.
- Guaranteeing availability; there is no SLA and no HA control plane.
- Hiding infrastructure details from the operator (system endpoints are
  authenticated and org-scoped, but the operator is trusted).
- Legal compliance certification; see [COMPLIANCE.md](../COMPLIANCE.md).
