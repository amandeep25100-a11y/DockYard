# Release signing and verification

This page describes what a Dockyard release signs, how the signature is verified,
and what the trust model does and does not cover.

## 1. What is signed

The signature covers `release-statement.json`, a canonical document that binds
the release identity together:

| Field | Meaning |
|---|---|
| `subject` | `image_digest` when a registry digest exists, otherwise `image_id` |
| `subject_value` | The immutable digest or image id |
| `version`, `commit` | The source revision |
| `image`, `image_id`, `image_digest` | The artifact identity from the manifest |
| `build.go_version`, `build.platform` | Go version and target platform read from the built API binary; both are required |
| `sbom_sha256` | sha256 of `go.cdx.json`, `frontend.cdx.json`, `image.cdx.json` |
| `scanners` | `govulncheck`, Trivy version, image and frontend scan results |
| `artifacts` | sha256 of every JSON artifact in the manifest |

Signing a tag alone is not accepted: a tag can move. When the image has not been
pushed there is no registry digest, so the statement uses the immutable image id
(`sha256:...`) and records that choice in `subject`. The manifest always records
both values.

## 2. Trust model

Dockyard is self-hosted. Its release build is not tied to a public OIDC identity,
and a self-hosted release must work without Fulcio or Rekor. The default is
**key-based signing with a release key pair**:

- the private key is kept outside the repository, for example
  `/etc/dockyard/release/cosign.key`, mode `0600`;
- the public key is distributed with the release (`cosign.pub`);
- the signature is a Sigstore bundle (`release-statement.sigstore.json`) that
  contains the signature and its verification material;
- the operation is offline for a key reference: no transparency log entry is
  uploaded.

Keyless signing is compatible with the same statement if the operator has an
OIDC issuer and a transparency log. It is not the default because it adds an
external dependency to every release, and a self-hosted release may not have one.

**The private key must never enter Git, a build log, an image layer or a
Dockyard environment file.** The scripts read it from `COSIGN_KEY` and take the
password from `COSIGN_PASSWORD`; neither is printed. `signing.json` records only
the sha256 of the public key.

## 3. Signing

```bash
export COSIGN_KEY=/secure/dockyard-release/cosign.key
export COSIGN_PUBLIC_KEY=/secure/dockyard-release/cosign.pub
export COSIGN_PASSWORD='...'          # from a secret store, not a file in Git
export DOCKYARD_REQUIRE_SIGNATURE=1   # production releases

./scripts/release-check.sh            # builds, scans, writes dist/release
./scripts/release-statement.sh dist/release
./scripts/sign-release.sh dist/release
```

`sign-release.sh` checks the statement against the artifacts **before** signing,
signs with `cosign sign-blob --bundle`, then verifies the result with the public
key. It writes `signing.json`:

| Field | Meaning |
|---|---|
| `signed`, `verified` | The real outcome of the two operations |
| `scheme` | `cosign-key-based` |
| `cosign_version` | The tool version |
| `signing_identity_sha256` | sha256 of the public key |
| `statement_sha256`, `bundle_sha256` | Checksums of what was signed |
| `transparency_log` | `false` for the key-based default |

Development builds work with no key. When `DOCKYARD_REQUIRE_SIGNATURE=1` is set,
a missing key, an unavailable cosign, a failed sign or a failed verification
exits non-zero and stops the release.

## 4. Verification

```bash
COSIGN_PUBLIC_KEY=/secure/dockyard-release/cosign.pub \
DOCKYARD_REQUIRE_SIGNATURE=1 \
DOCKYARD_EXPECTED_SIGNER_SHA256=<sha256 of cosign.pub> \
  ./scripts/verify-release.sh dist/release
```

`verify-release.sh` fails closed on:

- a missing or altered statement,
- a missing SBOM, or an SBOM whose checksum differs from the signed one,
- an artifact checksum that no longer matches,
- a scan result in the statement that is not `pass`,
- a missing bundle when a signature is required,
- a signature that does not verify with the supplied public key,
- a public key whose sha256 is not the recorded signing identity,
- a signing identity that is not `DOCKYARD_EXPECTED_SIGNER_SHA256` when set.

Add `DOCKYARD_VERIFY_IMAGE=1` to compare the local image id with the manifest.

## 5. Tested behaviour

`scripts/release-signing-selftest.sh` runs real Cosign operations with two
disposable key pairs in a temporary directory:

| Check | Result |
|---|---|
| The statement builds from the manifest and the SBOMs | pass |
| A real signature is produced and verifies | pass |
| An independent verification with the public key succeeds | pass |
| A wrong signer is rejected | pass |
| An altered statement is rejected | pass |
| A manifest with a different image id is rejected | pass |
| A missing SBOM is rejected | pass |
| A required but missing signature is rejected | pass |
| Production signing without a key fails closed | pass |

Run it with `DOCKYARD_COSIGN_BIN=/path/to/cosign ./scripts/release-signing-selftest.sh`.
CI runs the same script with cosign `v3.1.6`; no production key is used there.

## 6. Limitations

- Key-based signing proves possession of the release key, not the identity of a
  person. Protecting the key is the operator's responsibility; the documented
  procedure is to keep it outside the host that runs Dockyard.
- No transparency log is used by default, so a signature does not prove that the
  release was the only one signed with that key at that time.
- A local (unpushed) image has no registry digest. The statement then signs the
  image id and says so. A published release should sign the registry digest.
- Cosign is a release-host tool. It is not installed in the Dockyard image and
  Dockyard does not verify image signatures at deploy time.
- The signature covers the release statement, not the bytes of the binaries:
  the statement's checksums bind the SBOMs, and the manifest binds the image id.
  A reproducible rebuild is still not claimed (see `docs/RELEASE_PROCESS.md` §5).
