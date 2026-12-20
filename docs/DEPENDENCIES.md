# Dependency and third-party inventory

Dockyard deliberately keeps its dependency surface small. This file lists every
direct dependency, what it does, and what data (if any) leaves the host.

## Go (control plane and worker)

| Module | Version | Purpose | Data sent out |
|---|---|---|---|
| `github.com/jackc/pgx/v5` | v5.13.0 | PostgreSQL driver and pool | None |
| `golang.org/x/crypto` | v0.61.0 | Argon2id password hashing | None |

Everything else is the Go standard library: `net/http`, `crypto/*`, `log/slog`,
`html` (escaping, not templating), `encoding/json`, `database/sql`-free pgx access.

## Web dashboard

| Package | Version | Purpose | Data sent out |
|---|---|---|---|
| `react` | ^19.0.0 | UI runtime | None |
| `react-dom` | ^19.0.0 | DOM renderer | None |
| `@tanstack/react-query` | ^5.62.0 | Server-state cache and request lifecycle | None |
| `typescript` (dev) | ^5.7.0 | Type checking | None |
| `@types/react`, `@types/react-dom` (dev) | ^19 | Types | None |

No analytics, error-reporting, font, icon, charting or UI-kit packages are
installed. Charts are hand-built from measured values in CSS/SVG; icons are inline
SVG written for this project. Bun is used only to install and bundle; it is not
shipped.

## Infrastructure

| Component | Version used | Role | Notes |
|---|---|---|---|
| Docker Engine | 29.9.2 | Container runtime and BuildKit builds | Local Unix socket; root-equivalent |
| PostgreSQL | 16.16 (`postgres:16-alpine`) | Durable metadata | Loopback `127.0.0.1:55432` |
| BuildKit | bundled with Docker | Image builds | Builds may reach the network to fetch dependencies |

## External services (optional)

| Service | When contacted | Data disclosed |
|---|---|---|
| GitHub API / OAuth | Only if `GITHUB_CLIENT_ID` and `SECRET` are configured | OAuth code exchange, repository/branch listing; a stored access token |
| GitHub webhooks | Only if `GITHUB_WEBHOOK_SECRET` is configured | Inbound push metadata, HMAC-verified |
| Container registry (Docker Hub by default) | During image builds | Base-image pull request; no Dockyard data |

No payment processor, email provider, SMS provider, analytics provider, CDN or
error tracker is integrated.

## Update policy

Go modules and web dependencies are pinned in `go.mod`/`web/package.json` (with a
lockfile). CI runs `gofmt`, `go vet`, the unit and integration test suites, the
dashboard typecheck and bundle, and a `security` job that runs `govulncheck`, builds
the production image, generates a CycloneDX SBOM (`scripts/sbom.sh`), runs Trivy
against the image and the `web/` lockfile at HIGH and CRITICAL (failing on
findings), and runs the release-signing self-test with disposable keys. See
`.github/workflows/ci.yml` and `docs/RELEASE_PROCESS.md`. No hosted CI run had been
observed on GitHub when this inventory was updated; the workflow defines the
checks above. Operators should still run `scripts/release-check.sh` and their own
scanning before a production deployment.
