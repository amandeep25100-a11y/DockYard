# Security policy

## Supported versions

Dockyard is **pre-1.0** software. No tagged release exists, and no release
artifacts are published. Users build Dockyard from source.

- **Source branch where fixes may be made:** `release/1.0-cert`, the current
default branch. Maintainers may make security fixes there when they have time
and the fix is verified. It is the only branch where security fixes are made.
- **Supported tagged releases:** none. There are no tagged releases and no older
release lines to backport fixes to.
- **Builds and support:** every build comes from source. You are responsible for
the commit you build and deploy. No version, branch, commit or build has a
support guarantee, and there is no response-time guarantee. No fix is promised
for any particular issue or time.

If you deploy Dockyard, pin a commit and review the changes before upgrading.

## Reporting a vulnerability

Please do **not** open a public issue for a suspected vulnerability.

Use GitHub's **private vulnerability reporting** for this repository:

1. Open the repository's **Security** tab.
2. Select **Report a vulnerability** and complete the private advisory form.

> **Maintainer action:** GitHub private vulnerability reporting was disabled on
> this repository when this policy was prepared. The maintainer must enable it in
> **Settings → Code security → Private vulnerability reporting** before
> reporters can use this route. Do not invent or rely on an email address that is
> not published in the repository profile or by the maintainer.

If private reporting is not available, contact the maintainer through a private
channel listed on the maintainer's GitHub profile, and do not include
vulnerability details in a public issue, pull request, discussion or commit
message.

Include:

- the affected commit, version or release tag;
- the component (API, worker, edge proxy, dashboard, scripts, deployment files);
- a description of the issue and the security impact you believe it has;
- reproduction steps, a proof of concept, or the exact commands and observed
  output;
- any preconditions, such as deployment model or configuration.

Do **not** include real credentials, customer data, personal data or production
secrets in the report. Use disposable test data and a disposable instance.

Do **not** test against an instance you do not own or operate. Do not run
denial-of-service tests, scans or exploitation against third-party hosts.

There is no bug bounty and no response-time guarantee. A maintainer will review
the report when available, agree a disclosure timeline with the reporter, and
credit reporters who want credit. Please allow time for a fix before public
disclosure.

## Deployment model and scope

Dockyard is designed for a **trusted single-operator** deployment:

- Containers share the host kernel. Docker is not treated as a hostile
  multi-tenant boundary, and Dockyard does not claim hostile multi-tenant
  isolation.
- The worker mounts `/var/run/docker.sock`, which is root-equivalent on the host.
  Do not expose the API or worker configuration to untrusted operators.
- The API and edge proxy serve plain HTTP. There is no TLS listener. Terminate
  TLS in front of them and set `DOCKYARD_COOKIE_SECURE=true` for non-loopback
  deployments.
- Only build repositories you trust: a build executes repository code inside
  BuildKit with network access.
- PostgreSQL row-level security is not used; tenant isolation is enforced in the
  application and reviewed in [docs/THREAT_MODEL.md](docs/THREAT_MODEL.md).
- A build executes trusted repository code, not untrusted contributor code. Do
  not treat BuildKit as a security sandbox for hostile repositories.

### In scope

- Authentication, session management, CSRF protection and rate limiting.
- Secret handling: AES-256-GCM envelope, keyring file permissions and key
  rotation behavior.
- Tenant scoping of projects, deployments, logs, metrics, drift, repair
  proposals and admin-only endpoints.
- The edge proxy: host routing, header overwriting
  (`X-Forwarded-For`, `X-Forwarded-Host`, `X-Forwarded-Proto`), request handling
  and health-aware target selection.
- Worker behavior: leases, promotion, reconciliation, cleanup ownership checks,
  backup/restore scripts and volume ownership labels.
- Release and supply chain checks: `govulncheck`, Trivy scans, SBOM, Cosign
  signing and verification.
- Webhook signature verification and replay protection.

### Out of scope

- Vulnerabilities in features that are explicitly **not implemented** (TLS
  termination, custom domains, SSO/2FA, billing, email). They are listed in
  [IMPLEMENTATION_STATUS.md](IMPLEMENTATION_STATUS.md).
- Security of third-party TLS terminators, reverse proxies, container registries,
  Docker Engine, PostgreSQL or the Linux host, unless Dockyard's configuration or
  scripts make the issue worse.
- Dependency vulnerabilities that have no reachable path in Dockyard; report them
  upstream or in a private advisory if you believe they affect Dockyard. The CI
  and release gate scan the production image and web dependencies at HIGH and
  CRITICAL and fail on findings.
- The documented trust decisions: single-operator scope, trusted repositories,
  root-equivalent Docker socket access, and the absence of a hostile multi-tenant
  boundary.

The full assessment, threat model and residual risks are in
[docs/SECURITY_ASSESSMENT.md](docs/SECURITY_ASSESSMENT.md) and
[docs/THREAT_MODEL.md](docs/THREAT_MODEL.md). Items marked NOT TESTED or FAIL there
are known limitations, not claims of security. The assessment found one FAIL item
(no PostgreSQL row-level security, with application-enforced tenant scoping and an
accepted residual risk) and one NOT TESTED item (GitHub OAuth live flow).

## Security-relevant defaults

| Control | Default |
|---|---|
| Session cookie | HttpOnly, SameSite=Lax, `Secure` only when `DOCKYARD_COOKIE_SECURE=true` |
| CSRF | Required on every mutating request (`X-CSRF-Token`) |
| Rate limit | 240 requests/minute per source IP, plus a stricter login limiter |
| Request body | 1 MiB JSON cap; webhook 5 MiB |
| Container limits | 1 CPU, 512 MiB, 256 PIDs, `restart=no` |
| Secrets | AES-256-GCM with versioned ciphertext; key file outside the database |
| Registration | First account only unless `DOCKYARD_ALLOW_REGISTRATION=true` |
| Webhooks | Rejected unless `GITHUB_WEBHOOK_SECRET` is configured |
| Admin endpoints | Installation diagnostics and system info are administrator-only |
| Build admission | Bounded queue and disk-pressure gate before claiming a build |

## Security maintenance checklist for maintainers

These repository settings are outside the source tree and were not changed by the
documentation update that added this policy:

- Enable GitHub **private vulnerability reporting** so the reporting route above
  works.
- Require the CI checks on the default branch after verifying that a hosted
  workflow run succeeds.
- Review Dependabot or equivalent alerts and the Trivy scan results for each
  dependency, base-image or Go toolchain update.
- Keep the release gate (`scripts/release-check.sh`) and signing checks
  (`scripts/verify-release.sh`) passing before publishing an artifact.
