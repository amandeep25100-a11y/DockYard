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

**Go.** `govulncheck` reports only vulnerabilities reachable from Dockyard's
code, which is the set that matters. It is installed with:

```bash
go install golang.org/x/vuln/cmd/govulncheck@latest
```

**Image.** CI runs `aquasecurity/trivy-action` against the built image with
`severity: HIGH,CRITICAL` and `exit-code: 1`, so a high or critical finding fails
the job. Trivy is not installed on the development host; a local release should
run it in a container:

```bash
docker run --rm -v /var/run/docker.sock:/var/run/docker.sock \
  aquasec/trivy:latest image --severity HIGH,CRITICAL dockyard/dockyard:local
```

**Frontend.** `bun audit` is not part of the pinned toolchain. The lockfile is
included in the SBOM so a scanner can be pointed at it; this is a gap, listed in
section 7.

## 4. Artifacts and integrity

`scripts/release-check.sh` writes `dist/release/`:

```
manifest.json          version, commit, image id, image digest, scan status, checksums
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

| Check | Result |
|---|---|
| `gofmt -l cmd internal tests benchmarks` | no output |
| `go build ./...` | pass |
| `go vet ./...` | pass |
| `go test ./internal/...` | pass |
| `scripts/build-web.sh` | pass (638,365 B JS, 25,826 B CSS) |
| `docker compose config` | valid |
| Image build | `sha256:a43500532e6a6026e5f2a5ffc7815a1c319ab24460c8cf8123dc54f4f09000b6` |
| SBOM | 20 Go modules, 9 frontend packages, 30 apk packages |
| `govulncheck` before the upgrade | **8 reachable vulnerabilities** (pgx v5.7.2, x/text v0.22.0, Go 1.27.4 stdlib) |
| `govulncheck` after the upgrade, Go 1.27.5 | **0 reachable vulnerabilities** |
| Image CVE scan | not run locally (Trivy absent); CI job configured |

The eight findings were fixed, not suppressed: `pgx` moved to v5.13.0 and
`x/text` to v0.45.0, and the build image moved to `golang:1.27-alpine` so the
standard-library fixes are included.

## 7. Known gaps

- No artifact signing (cosign). Checksums and the image digest are the only
  integrity evidence.
- No local image CVE scan; the CI job is the only automated one.
- No frontend dependency audit in the toolchain.
- Reproducibility is not verified by rebuilding.
- The CI workflow has not been executed on GitHub from this environment; the
  commands it runs were executed locally.
