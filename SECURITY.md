# Security policy

## Supported versions

Dockyard is pre-1.0. Security fixes are applied to the `main` branch; there are no
maintained older release lines yet. Pin a commit if you deploy it.

## Reporting a vulnerability

Please do **not** open a public issue for a suspected vulnerability.

- Email the maintainer listed in the repository profile, or use GitHub's private
  vulnerability reporting for this repository.
- Include: affected version/commit, a description, reproduction steps or a proof
  of concept, and the impact you believe it has.
- Do not include real credentials, customer data or secrets in the report.
- Do not test against an instance you do not own or operate.

We aim to acknowledge within 7 days, agree a disclosure timeline, and credit
reporters who want credit. There is no bug bounty.

## Deployment model and scope

Dockyard is designed for a **trusted single-operator** deployment:

- Containers share the host kernel. Docker is not a hostile multi-tenant boundary.
- There is no TLS listener. Terminate TLS in front of the API and proxy and set
  `DOCKYARD_COOKIE_SECURE=true`.
- Only build repositories you trust: a build executes repository code in BuildKit
  with network access.
- The Docker socket gives the worker root-equivalent power. Do not expose the API
  to untrusted operators.

The full assessment, threat model and residual risks are in
[docs/SECURITY_ASSESSMENT.md](docs/SECURITY_ASSESSMENT.md) and
[docs/THREAT_MODEL.md](docs/THREAT_MODEL.md). Items marked NOT TESTED or FAIL there
are known limitations, not claims of security.

## Security-relevant defaults

| Control | Default |
|---|---|
| Session cookie | HttpOnly, SameSite=Lax, `Secure` only when `DOCKYARD_COOKIE_SECURE=true` |
| CSRF | Required on every mutating request (`X-CSRF-Token`) |
| Rate limit | 240 requests/minute per source IP, plus a stricter login limiter |
| Request body | 1 MiB JSON cap; webhook 5 MiB |
| Container limits | 1 CPU, 512 MiB, 256 PIDs, `restart=no` |
| Secrets | AES-256-GCM, key file outside the database |
| Registration | First account only unless `DOCKYARD_ALLOW_REGISTRATION=true` |
| Webhooks | Rejected unless `GITHUB_WEBHOOK_SECRET` is configured |
