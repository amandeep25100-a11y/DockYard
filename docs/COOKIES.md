# Cookies and local storage

Dockyard sets only what it needs to keep an operator signed in. There are no
analytics, advertising or third-party cookies, so there is nothing to consent to
beyond the essential session.

| Name | Type | Purpose | Attributes | Lifetime |
|---|---|---|---|---|
| `dockyard_session` | Cookie | Opaque session token (32 random bytes); the server stores only its SHA-256 hash | `HttpOnly`, `SameSite=Lax`, `Path=/`, `Secure` when `DOCKYARD_COOKIE_SECURE=true` | 7 days (configurable), cleared on logout |
| `dockyard_oauth_state` | Cookie | GitHub OAuth state + organization, compared after the callback | `HttpOnly`, `SameSite=Lax`, `Path=/api/auth/github` | 10 minutes |
| `dockyard-theme` | `localStorage` | Chosen colour theme (`dark`/`light`) | Not a cookie; not sent to the server | Until cleared |

No consent banner is shown because no optional tracking exists. If an operator adds
analytics or any non-essential cookie, they must add consent controls and update
this document and [PRIVACY.md](PRIVACY.md) before enabling it.
