# Privacy, legal, accessibility and business-readiness review

This review applies the twenty-item checklist to Dockyard's dashboard, account
system and documentation. It records what exists, what was measured, and what is
missing. It is not a legal opinion and does not certify compliance with GDPR,
CCPA, WCAG or any other regime.

Status vocabulary: **PASS**, **FAIL**, **NOT TESTED**, **NOT APPLICABLE**.

| # | Item | Status | Evidence |
|---|---|---|---|
| 1 | Privacy policy | PASS | [docs/PRIVACY.md](docs/PRIVACY.md) lists collected fields, purpose, storage, retention, processors and rights. It explicitly says it is not legal advice. |
| 2 | Terms of service | NOT TESTED | [docs/TERMS.md](docs/TERMS.md) is an accurate draft (acceptable use, accounts, limits, security, termination, liability) but has had **no legal review** and is marked as such. |
| 3 | Refund policy | NOT APPLICABLE | No billing, plans, payments or checkout exists. There is nothing to refund and no invented guarantee. |
| 4 | Cookie policy | PASS | [docs/COOKIES.md](docs/COOKIES.md) documents the session cookie, the 10-minute OAuth state cookie and the theme value in `localStorage`. Names and attributes verified against `auth_handlers.go`, `github_handlers.go` and `App.tsx`. No third-party cookies. |
| 5 | Cookie consent banner | NOT APPLICABLE | Only essential cookies are set; there is no analytics, advertising or optional tracking to consent to. If an operator adds any, this item becomes applicable. |
| 6 | Form consent | PASS | Registration collects email, username, display name and password; required fields are marked and validated server-side. There is no bundled marketing consent and no pre-checked option. |
| 7 | Data minimization | PASS | No analytics or tracking SDKs; request bodies are not logged; environment values are masked in API responses and absent from logs; only commit author/message metadata is stored. Build and runtime logs are pruned after 7 days. |
| 8 | Third-party SDK audit | PASS | [docs/DEPENDENCIES.md](docs/DEPENDENCIES.md) inventories every direct dependency and external service. Go: `pgx`, `x/crypto` only. Web: React, React DOM, TanStack Query; TypeScript is build-time. No data is transmitted to a third party. |
| 9 | Dark patterns | PASS | No billing or upgrade prompts; account deletion is a normal Settings action with explicit confirmation; no forced opt-ins, hidden cancellation or obstructive flow. |
| 10 | Hidden fees | NOT APPLICABLE | No pricing or billing exists. |
| 11 | Fake reviews | PASS | The repository contains no testimonials, reviews, ratings, customer counts or logos. `grep` over `web/src` finds none; the dashboard shows only measured counts. |
| 12 | Unsupported claims | PASS | README states scope and limitations; [docs/BENCHMARKS.md](docs/BENCHMARKS.md) reports only measured numbers with hardware and method; security statuses include FAIL and NOT TESTED; no SLA, "enterprise-grade", "zero vulnerability" or isolation claim is made. |
| 13 | Accessibility alt text | PASS | DOM audit of the rendered dashboard: 0 images without `alt`, 0 controls without an accessible name, 0 unlabelled inputs. Icons are inline SVG with `aria-hidden`; tables have captions; charts are described by adjacent text. |
| 14 | Colour contrast | PASS | Computed from the actual CSS tokens in both themes (see below): normal text ≥ 4.5:1, large text and meaningful borders ≥ 3:1. Two tokens (`--faint`, `--border-strong`) failed the first audit and were corrected. |
| 15 | Keyboard navigation | PASS | Skip-link to main content, visible `:focus-visible` outline, native buttons/links, logical DOM order. The modal implements a focus trap, Escape to close, `aria-modal`, labelled title and focus restoration (verified in `web/src/ui.tsx`). Not a full manual walkthrough of every page. |
| 16 | Business details | PASS | No company name, address, registration number or contact is invented. Operator details are deliberately absent; an operator must supply their own before offering the instance publicly. |
| 17 | Age consent for children's data | NOT APPLICABLE | Developer infrastructure with no age-gated content and no children's data collection. |
| 18 | Email unsubscribe | NOT APPLICABLE | Dockyard sends no email at all — no marketing, notifications or password reset. |
| 19 | Font and image licensing | PASS | Typography uses system font stacks (no downloaded fonts); icons are hand-written inline SVG; no stock images, illustrations or third-party visual assets are bundled. |
| 20 | Data deletion requests | PASS | Settings → Delete account requires the password and the literal `DELETE`; it removes the user, their sessions and solely-owned organizations/projects by cascade, and reports that backups are retained. Verified live: after deletion, user = 0, organization = 0, project = 0. |

## Contrast measurements

Computed in the running dashboard by reading the resolved CSS custom properties
and applying the WCAG relative-luminance formula (both themes, 6 December 2026):

| Pair | Dark | Light | Requirement |
|---|---:|---:|---|
| Body text / background | 15.74:1 | 15.07:1 | 4.5:1 |
| Secondary text / surface | 6.77:1 | 6.01:1 | 4.5:1 |
| Muted captions (`--faint`) / surface | 4.99:1 | 4.81:1 | 4.5:1 |
| Accent link / background | 9.73:1 | 6.34:1 | 4.5:1 |
| Button text / accent fill | 9.29:1 | 7.05:1 | 4.5:1 |
| Input border (`--border-strong`) / surface | 3.32:1 | 3.17:1 | 3:1 (non-text) |

Before correction, `--faint` measured 4.06:1 (dark) and 3.84:1 (light), and
`--border-strong` 1.60:1 / 1.67:1. The tokens were changed to `#828a83` / `#6b726c`
and `#656d67` / `#8f8f86` respectively, then re-measured. This is a real fix, not a
claim about every element on every page.

## Gaps and obligations for whoever operates a public instance

1. **Terms need legal review** (item 2).
2. **Operator identity and contact** must be added by the operator, along with a
   real privacy contact (item 16 and `docs/PRIVACY.md`).
3. **Cookie consent** becomes applicable the moment any non-essential cookie or
   analytics is added (items 4–5).
4. **Backups** are outside the product; the operator must define retention and
   honour deletion requests in backups.
5. This review is **not** a WCAG 2.2 conformance audit, a GDPR/DPA review, or a
   security certification. Accessibility was checked structurally (DOM audit,
   token contrast, keyboard mechanics); no assistive-technology testing was done.
