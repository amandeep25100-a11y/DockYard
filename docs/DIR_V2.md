# Repository-Aware Build Diagnosis (DIR v2)

DIR v1 answered "what failed" from Docker's output. This version answers **why**
by inspecting the repository, and then decides whether a repair is permitted,
applies it only when it is, and proves the result with a real rebuild.

## 1. Architecture

```
clone → inspect → resolve build configuration → preflight → docker build
      → on failure: buildlog.Parse → investigate.Run → diagnose.Diagnosis
      → remediate.Propose (policy) → apply / propose / manual
      → bounded rebuild → image digest → health → promotion
```

| Stage | Package | Responsibility |
| --- | --- | --- |
| Failure detection | `internal/build` | Runs Docker and captures every line. On failure it calls the investigator **while the checkout still exists**. |
| Log parsing | `internal/buildlog` | Turns BuildKit output into steps, instructions, paths, exit codes and an error class. Never executes anything found in a log. |
| Evidence collection | `internal/investigate` | Resolves the context, checks every referenced path, evaluates `.dockerignore`, detects traversal and symlink escapes. |
| Root-cause classification | `internal/investigate` | Chooses one cause, a confidence level and the alternatives it rejected. |
| Remediation planning | `internal/remediate` | Maps a proven cause to a rule; refuses otherwise. |
| Policy | `internal/remediate` | `automatic`, `approval` or `manual`. |
| Execution | `internal/worker`, `internal/build` | Applies the change to the deployment's build configuration and rebuilds. |
| Verification | `internal/build`, `internal/worker` | Rebuild, image digest, then the existing health and promotion checks. |
| Audit | `internal/store` | One `remediations` row per decision with evidence, change and outcome. |

The symptom and the root cause are separate fields on the persisted diagnosis:
`code` stays the vocabulary the metrics already use, `root_cause_code` says what
the investigation proved.

## 1a. The failure that motivated this work

The repository `stellar-skill-proof` has no Dockerfile, and its only detectable
service is `frontend/` (Next.js). Dockyard generated:

```dockerfile
COPY frontend/package.json ./package.json
COPY frontend/package-lock.json ./package-lock.json
COPY frontend/ ./
```

and built it with `frontend/` as the context. Docker answered:

```
#9 ERROR: failed to calculate checksum of ref …: "/frontend": not found
Dockerfile.dockyard:6
ERROR: failed to solve: failed to compute cache key: … "/frontend": not found
```

Dockyard recorded `missing_source_file` and reported that no deterministic
repair existed. The repository was correct; Dockyard's generator was not: it
repeated the service directory inside a context that already was that directory.

The renderer now emits context-relative paths. Rebuilding the same repository
with the corrected Dockerfile passed the `COPY` steps that used to fail and ran
`npm ci` and `next build`. That build then stopped on a genuine repository
defect: `Type error: Cannot find module '@stellar/stellar-sdk'` — the frontend
imports a package its manifest does not declare. That is classified as a
dependency fault with manual intervention, and Dockyard does not invent the
dependency or a version for it.

## 2. Root-cause taxonomy

| Code | Meaning | Confidence source |
| --- | --- | --- |
| `missing_source_file` | The path is absent from the whole checkout. | exact resolution |
| `build_context_mismatch` | The file exists but outside the selected context. | measured on disk |
| `dockerignore_exclusion` | The file exists in the context but a rule hides it. | rule matched |
| `dockerfile_path_mismatch` | Docker could not read or parse the Dockerfile. | Docker's own message |
| `service_root_mismatch` | The selected service root is not the application's directory. | exactly one candidate root |
| `case_sensitive_path_mismatch` | The path differs only in capitalisation. | one case-insensitive match |
| `generated_dockerfile_invalid` | Dockyard's generated Dockerfile names a path its own context cannot hold. | every path exists after removing the prefix |
| `dependency_manifest_missing` | The copied manifest was never committed. | exact resolution |
| `invalid_build_command` | A script or executable the build invokes does not exist. | manifest compared with the command |
| `build_stage_failure` | A stage-to-stage copy cannot find what an earlier stage should have produced. | `--from` present |
| `unsafe_build_path` | Traversal, absolute path or symlink escape. | path analysis |
| `base_image_unavailable` | The `FROM` image or registry does not exist. | registry answer |
| `unknown_root_cause` | The evidence does not decide. | — |

### Confidence

| Level | Meaning |
| --- | --- |
| `verified` | The evidence proves it: a path was resolved and measured. |
| `likely` | Strong indirect evidence; one named alternative remains. |
| `possible` | Consistent, but not sufficient to repair. |
| `unknown` | The failure could not be investigated. |

Every diagnosis also carries `confidence_reason`, so the level is explained in
the same record.

## 3. Remediation rules

| Rule | Policy | What changes | Verification |
| --- | --- | --- | --- |
| `generated_paths_regenerated` | automatic | Dockyard regenerates its own Dockerfile with context-relative paths. | rebuild + digest |
| `build_root_corrected` | automatic | `build_config.build_root` moves to the one directory proven to contain the file; validated inside the checkout. | rebuild + digest |
| `dockerfile_path_resolved` | automatic | `build_config.dockerfile` points at the Dockerfile that exists. | rebuild + digest |
| `port_corrected`, `health_path_corrected` | automatic | probe configuration follows the application's own output. | health check |
| `transient_retry` | automatic | nothing; retried with backoff, bounded. | next step completes |
| `dockerignore_exception` | approval | an `!pattern` line is appended to the context's `.dockerignore` **in the build workspace only**. | rebuild + digest |
| `generated_configuration` | approval | one image serves a static frontend and a backend. | health + assets |
| everything else | manual | nothing. The diagnosis names the file, the instruction and what to change. | — |

A rule is never applied twice to the same failure: the budget and the per-rule
count are read from the `remediations` table, so a worker restart cannot reset
them. Limits stay at three automatic attempts per deployment and two transient
retries.

## 4. Build log parsing

Input is `docker build --progress=plain`. The parser understands step ids
(`#6`), stage headers (`[3/7]`, `[builder 2/5]`), `ERROR:` lines, error
continuations, the `Dockerfile:N` summary block, `>>>` fences and program output
inside a step. It extracts the instruction type, its text, source and destination
paths, `--from=<stage>`, the exit code, an error class and a bounded excerpt.

`CACHED` steps are ignored: BuildKit caches steps whose inputs are missing, so
the last line of output is not the failing instruction. Multiple failing `COPY`
steps are all reported, because each names a path Docker could not see.

## 5. Repository inspection and the build context

* The context is resolved inside the checkout; `..` in a Dockerfile source is
  reported as traversal and never resolved.
* Files, directories, symlinks and broken symlinks are distinguished. A symlink
  that leaves the checkout is a security finding.
* A path outside the context is looked up in the checkout index, so
  `outside_build_context` is measured, not assumed.
* A capitalisation difference is found by a case-insensitive lookup and the real
  path is recorded.
* `.dockerignore` is read **only** from the context root, which is what Docker
  does. A `.dockerignore` elsewhere, or at the repository root when the context
  is a subdirectory, has no effect.

## 6. `.dockerignore` interpretation

The matcher was written against measured Docker behaviour, not memory. For a
context holding `src/app.js` and `deep/node_modules/x.js`:

| Rule | `src/app.js` | `deep/node_modules/x.js` |
| --- | --- | --- |
| `src` | excluded | included |
| `src/` | excluded | included |
| `src/app.js` | excluded | included |
| `/src/app.js` | excluded | included |
| `*.js` | included | included |
| `**/*.js` | excluded | included |
| `node_modules` | — | excluded at the root only |
| `**/node_modules` | — | excluded |
| `src` + `!src/app.js` | included | — |

A rule matches the path or one of its parent directories; the last matching rule
wins; `**` spans segments. Escaped spaces and per-pattern anchors are not
modelled and are reported as uncertain rather than guessed.

## 7. Security restrictions

* Repository content is untrusted input. The investigator reads files and never
  executes a command, path or instruction from a log or a Dockerfile.
* Only paths inside `RepoRoot` are examined. Traversal is detected before any
  resolution. Symlinks are resolved and rejected when they leave the checkout.
* Absolute host paths are recorded as findings, never read.
* No path outside the checkout is ever recorded in a diagnosis: evidence is
  repository-relative or context-relative.
* A repair never edits the repository. The generated Dockerfile and the
  `.dockerignore` exception are written to the build workspace copy only.
* No new privileges: the existing container hardening is untouched.

## 8. API and data

No new endpoints and no migration were needed. The diagnosis payload is JSONB,
so `root_cause_code`, `confidence`, `repair_policy`, `next_action` and the
`investigation` evidence document travel with the existing
`GET /api/deployments/{id}/intelligence` response and are decoded by the existing
handler. Approval and rejection keep using
`POST /api/deployments/{id}/remediations/{rid}/approve|reject`, which validate
the change and queue a new deployment; the failed deployment record is not
rewritten.

`BuildConfig` gained two additive JSON fields:

| Field | Purpose |
| --- | --- |
| `build_root` | The repository-relative context a proven repair selected. |
| `dockerignore_exceptions` | Operator-approved `!pattern` lines. |

## 9. UI

The failure card now shows the symptom, the root cause, the explanation, the
phase, the affected service, the confidence with its reason, and the repair
policy with its verification. A build-evidence panel shows the Dockerfile and
line, the instruction, the effective context, every referenced path with its
measured status, the `.dockerignore` rules in force and any security finding.
When no repair is permitted, a "what to do next" panel states the action instead
of a generic refusal. Approval and rejection still call the real endpoints.

## 10. Fixtures and results

Fixtures live in `tests/fixtures/dir/`. Every row was built with real Docker; the
output is stored in `internal/buildlog/testdata/` and replayed by the unit tests,
while `tests/integration/dir_build_test.go` builds each fixture again and
diagnoses the live output.

| Fixture | Expected | Actual | Repair | Result |
| --- | --- | --- | --- | --- |
| A correct context | builds | builds | none | pass |
| B wrong context | `build_context_mismatch` / `service_root_mismatch` | `service_root_mismatch` (verified) | automatic `build_root_corrected`; rebuilt with `app/` and passed | pass |
| C missing file | `missing_source_file` | `missing_source_file` (verified) | manual, names the path | pass |
| D dockerignore | `dockerignore_exclusion` | `dockerignore_exclusion` (verified) | approval `dockerignore_exception`; rebuilt with `!src/app.js` and passed | pass |
| E case mismatch | `case_sensitive_path_mismatch` | `case_sensitive_path_mismatch` (verified) | manual with the real path (repository Dockerfile) | pass |
| F generated error | `generated_dockerfile_invalid` | `generated_dockerfile_invalid` (verified) | automatic regeneration | pass |
| G nested roots | `service_root_mismatch` | `service_root_mismatch` (verified) | automatic context change | pass |
| H multi-stage | builds | builds; failing stage copy is `build_stage_failure`, not a missing file | manual | pass |
| I multiple sources | names the missing one | `missing_source_file` for `b.txt` | manual | pass |
| J traversal | rejected, security finding | `unsafe_build_path` (security) | manual | pass |
| K invalid command | `invalid_build_command` | `invalid_build_command` (verified) | approval-policy; no script invented | pass |
| L registry | transient vs deterministic | `base_image_unavailable`, not retried | manual | pass |

## 11. Known limitations

* Case mismatch and repository Dockerfile `COPY` corrections are diagnosed but
  not executed: Dockyard does not rewrite a repository Dockerfile. The operator
  gets the exact path and instruction.
* A `.dockerignore` exception is applied to the build workspace, not committed,
  so it must be approved for each deployment that needs it.
* Automatic repair inside an **application** (multi-service) build records the
  diagnosis but does not retry one service in place; approval queues a new
  deployment.
* `.dockerignore` parsing covers the measured cases; escaped spaces and `^`
  anchoring are not modelled.
* The transient-retry path is proven for network conditions in unit tests, not
  by provoking a real registry outage.
* No new database migration was needed, so historical diagnoses keep their old
  shape and simply have no root cause.
