# Release process and supply-chain checks

This page describes what a Dockyard release must pass, what is produced, and how
to verify an artifact. Every command below was run for this milestone; the
results are in section 6.

## 1. Gates

`scripts/release-check.sh` runs the gates in order and stops at the first
failure. It never pushes, tags or publishes.

| Gate | Command | Fails when |
|---|---|---|
| Formatting | `gofmt -l cmd internal tests benchmarks` | any file is listed |
| Build | `go build ./...` | compile error |
| Vet | `go vet ./...` | vet finding |
| Unit tests | `go test ./internal/...` | test failure |
| Dashboard | `scripts/build-web.sh` | typecheck or bundle error |
| Compose | `docker compose -f deploy/compose.production.yml config` | invalid configuration |
| Image | `docker build -f deploy/Dockerfile` | build error |
| SBOM | `scripts/sbom.sh` | generation error |
| Go vulnerabilities | `govulncheck ./...` | any reachable vulnerability |
| Release statement | `scripts/release-statement.sh` | a required SBOM is missing, or the manifest has no image identity |
| Signing | `scripts/sign-release.sh` | production requires a signature and it is missing or does not verify |
| Verification | `scripts/check-release-statement.sh`, `scripts/verify-release.sh` | a checksum, SBOM or identity does not match |

Integration tests need PostgreSQL and Docker and are run separately:

```bash
DOCKYARD_TEST_DATABASE_URL=postgres://... go test ./tests/integration/... -count=1
```

## 2. SBOM

`scripts/sbom.sh [out-dir] [image]` writes three CycloneDX 1.5 documents:

| File | Contents | Source |
|---|---|---|
| `go.cdx.json` | every module in the build graph, with `pkg:golang` purls | `go list -m -json all` |
| `frontend.cdx.json` | every package in the dashboard lockfile, with `pkg:npm` purls | `web/bun.lock` |
| `image.cdx.json` | every apk package in the production image, with `pkg:apk/alpine` purls | `apk info -v` inside the image |

No component is invented. If `apk info` fails, the image document records the
error and contains no packages. Component lists are deterministic; only
`metadata.timestamp` changes between runs unless `SOURCE_DATE_EPOCH` is set.

## 3. Vulnerability scanning

Three scanners run, and each answers a different question. None of them is
treated as a substitute for another.

| Scanner | Scope | Question it answers |
|---|---|---|
| `govulncheck` | Go packages Dockyard imports | Is a known Go vulnerability **reachable** from our code? |
| Trivy image | The final production image: Alpine packages, the Go binaries, the base image | Does the artifact we ship contain a HIGH or CRITICAL known vulnerability? |
| Trivy filesystem | `web/bun.lock`, including dev dependencies | Does the dashboard's committed dependency set contain one? |

**Severity policy.**

| Severity | Rule |
|---|---|
| CRITICAL | Blocks the release. No exception exists in this repository |
| HIGH | Blocks the release, with `--ignore-unfixed=false`: a fix that exists but is not applied is still a finding |
| MEDIUM / LOW | Reported in the JSON artifact and reviewed; not a gate |

`scripts/release-check.sh` runs the image scan and the lockfile scan, writes
`trivy-image.json` and `trivy-frontend.json`, and exits non-zero on a finding. A
scanner that cannot run is recorded as `not_run` in the manifest, never as
`pass`. CI runs the same scans with `aquasecurity/trivy-action@0.28.0` and
`exit-code: 1`.

**Go.** `govulncheck` reports reachable vulnerabilities. A scan that finds none
still reports the modules it examined, and it does not prove that the dependency
graph is free of known issues: Trivy found 11 HIGH findings in `x/crypto` that
`govulncheck` did not flag as reachable. Both results are recorded, and the
dependency was upgraded.

**Image.** Trivy scans the built image, not the Dockerfile. The `Metadata`
section of `trivy-image.json` records the image digest it actually scanned, so a
result can be matched to a release.

**Frontend.** `bun audit` is not part of the pinned toolchain, and the project is
not switched to another package manager for that reason. Trivy reads the
committed `web/bun.lock` directly (`type: bun`) and reports the same package
versions the lockfile pins. `--include-dev-deps` adds the dev dependencies, which
also ship in the type definitions but not in the bundle.

**Scanner failure.** A missing or failing scanner sets `not_run` and the release
does not claim a scan. That is a release blocker in practice: the operator sees
`not_run` in the manifest.

## 3.1 Findings fixed in this milestone

| Finding | Where | Fix |
|---|---|---|
| 11 HIGH in `golang.org/x/crypto` v0.33.0 (CVE-2025-22869, CVE-2025-47913, CVE-2026-39828 … CVE-2026-56854) | `dockyard-api` binary in the image | Upgraded to v0.61.0; re-scan reports 0 |
| `CVE-2026-107891` in musl 1.2.5-r3 | Alpine 3.20 base (end of life) | Base image moved to `alpine:3.22` |
| 7 HIGH in busybox 1.37.0-r20 and libcrypto3/libssl3 3.5.9-r0 | Alpine 3.22 tag as published | `apk upgrade --no-cache` in the runtime stage takes the current patch level; re-scan reports 0 |

No finding was suppressed, ignored or filtered by identifier.

## 4. Artifacts and integrity

`scripts/release-check.sh` writes `dist/release/`:

```
manifest.json          version, commit, image id, image digest, scan status, build metadata, checksums
checksums.txt          sha256 of every SBOM
sbom/go.cdx.json
sbom/frontend.cdx.json
sbom/image.cdx.json
govulncheck.txt        full scanner output
```

The manifest records the image **id** always and the registry **digest** when the
image has been pushed. A digest is the identity to deploy: it cannot be changed
without changing the digest.

Verify a release:

```bash
cd dist/release && sha256sum -c checksums.txt
docker image inspect --format '{{.Id}}' dockyard/dockyard:local   # compare with manifest.image_id
```

## 5. Reproducibility

Dockyard does **not** claim reproducible builds. The Go binaries are built with
`-trimpath -buildvcs=false`, which removes path and VCS variance, but the base
image tag moves and BuildKit output is not byte-identical across hosts. The
manifest records what was built; it does not prove that a rebuild would match.
Two independent builds have not been compared.

## 6. Results for this milestone

`./scripts/release-check.sh` on the development host with Go 1.27.5, Trivy
0.77.0, govulncheck and Cosign v3.1.6, exit status 0. The signed release
statement is in `dist/release/` (ignored by Git; the signing key is not in the
repository).

| Check | Result |
|---|---|
| `gofmt -l cmd internal tests benchmarks` | no output |
| `go build ./...`, `go vet ./...`, `go test ./internal/...` | pass |
| `scripts/build-web.sh` | pass |
| `docker compose config` | valid |
| Image build | `sha256:c87ed856749bb351687b6221637820e0079a8534f2daa8b0465585e99957d4af` |
| SBOM | 20 Go modules, 9 frontend packages, 32 apk packages |
| `govulncheck` with Go 1.27.4 | **5 stdlib findings** (fixed in 1.27.5) |
| `govulncheck` with Go 1.27.5 | **0 vulnerabilities** |
| Trivy image, HIGH/CRITICAL, unfixed included | **0** |
| Trivy `web/bun.lock`, dev dependencies included | 9 packages, **0** |
| Cosign sign + verify, key-based, offline | **pass** |
| Signing identity (sha256 of public key) | `957b1fc84be9a0a1910a3b955277fb29c7d9ec1ca5ec47169009cfaa80881686` |
| Statement sha256 | `29e1f5c51200bf7091e201f52516b39363a457dc0a1fb35ef34de65a09b67a5f` |

**Tools versions and database age are part of the evidence.** The Trivy
vulnerability database used for this run was updated `2026-12-11T07:12:25Z`
(recorded in the manifest as `trivy_db_updated_at`). A database mirror download
timed out on this host, so the cached database was reused with
`DOCKYARD_TRIVY_SKIP_DB_UPDATE=1`. A database more than a few days old is a stale
finding set: re-run with a current database before publishing. The manifest says
which database was used, so this is visible, not hidden.

**Go toolchain.** `govulncheck` with the previous local toolchain (1.27.4) found
five reachable standard-library vulnerabilities, all fixed in 1.27.5. The module
now requires `go 1.27.5`, the production builder image is
`golang:1.27.5-alpine`, and the rebuilt scan reports none. The release image
digest above is the rebuilt one.

The gate was checked in both directions on the same host earlier in the project:
the scan of the outgoing `alpine:3.20` base image exited **1** with HIGH
findings, and the scan of the current image exits **0**.

### Scan history for the same image work

| Scan | Result |
|---|---|
| First scan of `alpine:3.20` image, `x/crypto` v0.33.0 | 2 HIGH OS packages + 11 HIGH Go findings, base image end-of-life |
| After `x/crypto` v0.61.0 | 7 HIGH OS packages, 0 Go findings |
| After `alpine:3.22` | 7 HIGH OS packages (busybox, libcrypto3, libssl3), 0 Go findings |
| After `apk upgrade --no-cache` in the runtime stage | **0 HIGH/CRITICAL** |

## 7. Signing and verification

A release statement binds the image identity, the commit, the SBOM checksums and
 the scan results, and is signed with Cosign. See `docs/RELEASE_SIGNING.md` for
the trust model, the commands and the tested rejection paths. Production sets
`DOCKYARD_REQUIRE_SIGNATURE=1`; development builds work without a key and record
that they are unsigned.

## 8. Known gaps

- **Signing is key-based and offline by default.** It proves possession of the
  release key and the association between the statement and the artifacts. It
  does not use a transparency log, and it is not verified at deploy time.
- **CI has not been executed.** The workflow is valid YAML and every command it
  runs was executed locally, but no GitHub run exists. A YAML parse is not a CI
  verification.
- **Reproducibility is not verified** by an independent rebuild.
- **The frontend scan covers the lockfile only.** A package that the lockfile
  does not pin cannot be reported, and the scan does not inspect the built bundle.
- **MEDIUM and LOW findings are not gated.** They are written to the JSON
  artifacts and must be reviewed by a person; the current image had none at those
  severities at the time of the run (the scan filter was HIGH and CRITICAL).
