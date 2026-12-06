# Privacy notice (self-hosted Dockyard)

Dockyard is self-hosted software. The person or organization running an instance
(the **operator**) is the data controller for that instance. This document
describes exactly what the software stores so an operator can publish an accurate
notice. It is not legal advice.

## Data stored

| Category | Fields | Purpose |
|---|---|---|
| Account | Email, username, display name, Argon2id password hash, admin flag | Authentication and identification |
| Session | Token hash, CSRF token, IP address, user agent, timestamps | Keep the operator signed in, protect mutations, show session context |
| Projects | Name, slug, repository URL/branch, build configuration, health path | Build and route the application |
| Secrets | Environment variable names and AES-256-GCM ciphertext | Inject configuration into containers; values are never returned by the API |
| Deployments | Commit SHA, author name/email from the commit, message, image digest, state transitions, failure reason, durations | Deployment history and rollback |
| Logs | Build output, application stdout/stderr, platform events | Debugging and audit |
| Metrics | CPU, memory, network, PID counts, request counts, latency, status codes | Monitoring and capacity decisions |
| Security/audit | Login successes/failures, CSRF/rate-limit rejections, mutations with actor and IP | Abuse detection and accountability |

No analytics, advertising identifiers, tracking pixels or third-party SDKs are
included. Dockyard does not send email (no marketing, no password-reset email).

## Where data lives

- PostgreSQL on the operator's host (loopback by default).
- Docker Engine on the operator's host (containers, images, logs).
- The operator's browser (session cookie and theme preference in `localStorage`).

GitHub is contacted only if the operator configures GitHub OAuth, to list
repositories and branches, and to receive webhooks. Docker Hub or another registry
is contacted when a build pulls a base image. Those providers receive the network
request, not the operator's Dockyard data.

## Retention

| Data | Default retention |
|---|---|
| Sessions | 7 days, or revoked on logout/password change/deletion |
| Build and runtime logs | 7 days (hourly prune) |
| Request metrics | 7 days |
| Container/health metrics | 30 days |
| Deployments, events, audit, security events | Not pruned automatically |
| Account deletion | User, sessions, owned organizations, projects and cascaded records deleted immediately; backups follow the operator's backup policy |

## Rights and contact

Because the operator controls the instance, data-subject requests are handled by
the operator. Dockyard provides an in-product account deletion flow
(Settings → Delete account) that requires the password and the literal
confirmation `DELETE`, and reports what was removed.

Contact details are not hardcoded in the product. An operator must add their own
contact information before offering the instance to other people.
