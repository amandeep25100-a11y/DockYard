# Repair proposals

Two subject families share this one system:

- **Deployment repairs** change the project build configuration and are
  verified by the follow-up deployment. This is the original behaviour.
- **Infrastructure repairs** change one live resource (here: a missing project
  network). Approval records the decision; a separate, explicit execution call
  revalidates and performs it. See *Infrastructure subjects* at the end.

A **repair proposal** is the object an operator approves. It is immutable: once
created, its evidence, its change, its target configuration version and its hash
cannot change. A database trigger enforces this, not only the application.

## Why it exists

A remediation row answers "what did Dockyard decide?". A proposal answers the
question an approval actually asks: "what exact change, to what exact
configuration, against what evidence?". Without that binding, an approval could
be applied to a configuration the operator never saw.

## Record

| Field | Meaning |
|---|---|
| `project_id`, `deployment_id`, `service_id` | What the proposal is scoped to |
| `symptom_code`, `root_cause_code` | The diagnosis it came from |
| `evidence_snapshot` | The investigation, as JSON, at creation time |
| `proposed_change` | Field-level changes (`field`, `from`, `to`) |
| `scope`, `permission` | `project`, `service`, `build_workspace` or `infrastructure`; `automatic`, `approval` or `manual` |
| `org_id` | Tenant scope, resolved from the project when the proposal is stored |
| `subject_type`, `subject_id` | The object the change applies to (see *Infrastructure subjects*) |
| `observed_fingerprint` | Identity of the observed state; execution must still match it |
| `preconditions`, `risk` | What must still be true, and how risky the change is |
| `execution_attempts`, `idempotency_key`, `last_error` | The execution attempt and its outcome |
| `configuration_version` | Hash of the project build configuration the change was computed against |
| `proposal_hash` | Hash of every field above |
| `status` | See the state machine |
| `expires_at` | Seven days after creation |

`evidence_snapshot` and `proposed_change` are hashed in a canonical JSON form,
because PostgreSQL rewrites `jsonb` (key order, whitespace, number text). Hashing
the stored bytes would make every stored proposal look tampered with.

## State machine

```text
pending_approval ──> approved ──> queued ──> executing ──> succeeded
        │              │                         └──────> failed
        │              └──> superseded           └──────> verification_failed
        ├──> rejected
        ├──> expired
        └──> superseded
```

- `superseded`: the project configuration changed after creation, or a newer
  proposal replaced this one. It is never applied.
- `queued`: a follow-up deployment exists and will verify the change.
- `succeeded`: that deployment is serving traffic.
- `verification_failed`: that deployment failed. The repair is recorded as
  attempted and failed, not as applied.

Any transition not listed is refused. Terminal states are final.

## Approval

`POST /api/repair-proposals/{id}/approve`:

1. Requires a writer role in the proposal's workspace.
2. Recomputes the hash from the stored fields. A mismatch is `409 proposal_tampered`.
3. Recomputes the configuration version. A mismatch is `409 stale_configuration`,
   and the proposal becomes `superseded`.
4. Refuses an overdue proposal: the conditional `UPDATE` also requires
   `expires_at IS NULL OR expires_at > now()`, so the database clock decides,
   not the API process. An expired proposal gets `409 proposal_expired`.
5. Moves `pending_approval → approved` with a conditional
   `UPDATE ... WHERE status='pending_approval' AND approval_required`. A second
   approval gets `409`, so one change cannot be applied twice.
6. Applies the change to the project configuration, queues a new deployment from
   the same ref, and moves `approved → queued` with the deployment id.
7. Writes an audit event with the rule, the root cause, the hash and the new
   deployment number.

Rejection changes no configuration and queues nothing.

## One approval authority

The legacy routes are kept for API compatibility only:

- `POST /api/deployments/{id}/remediations/{rid}/approve`
- `POST /api/deployments/{id}/remediations/{rid}/reject`

They do not decide anything. Each one resolves the remediation to its repair
proposal with `remediation_id` and delegates to the same function the proposal
route uses. If no proposal is linked, the answer is `409 proposal_required` and
nothing changes. A delegating response carries `Deprecation: true` and a `Link`
header that names the proposal route, and the audit event records
`via=legacy_remediation_endpoint`. The remediation row is history: its status is
mirrored from the proposal decision (`applied`, `rejected`, `expired`) and is
never set by a request.

The legacy endpoint deliberately does not guess a proposal from the deployment.
A deployment can have more than one proposal, so guessing could apply a change
the operator did not select.

## Expiration

| Question | Answer |
|---|---|
| Duration | 7 days (`proposalTTL` in `internal/worker/proposal.go`) |
| Timestamp | `expires_at`, written at creation |
| Configurable | No; it is a constant in the worker |
| Time authority | PostgreSQL `now()`, in the same statement that changes the status |
| Approved as it expires | The conditional update decides. Exactly one of `approved` and `expired` can win |

Expiry is performed by the worker's 30-second maintenance loop. The statement is
idempotent, writes one `repair_proposal.expired` audit row per proposal, and
mirrors `expired` onto the linked remediation. A worker restart is safe: the
next run finds the overdue rows.

A new diagnosis can create a new proposal for the same deployment. The unique
index only covers open states, so an expired proposal does not block it.

## Audit trail

The proposal row keeps `created_at`, `approved_at`/`approved_by`,
`rejected_at`/`rejected_by`, `executed_at`, `verified_at`, `result` and
`resolved_deployment_id`. `audit_logs` records `repair_proposal.approved` and
`repair_proposal.rejected`. Together they reconstruct what was proposed, who
decided, and what the deployment did.

## Verified behaviour

Exercised against a live API, worker, PostgreSQL and Docker on 10 December 2026:

| Scenario | Result |
|---|---|
| Build fails on a `.dockerignore` exclusion | Proposal created, `pending_approval`, change `src → !src/app.js` |
| Approve from the UI | Deployment queued, proposal `queued`, then `succeeded` when the app served traffic |
| Second approval | `409 not_pending` |
| Change the configuration, then approve | `409 stale_configuration`, proposal `superseded` |
| `UPDATE repair_proposals SET proposed_change=...` | `ERROR: repair proposal ... is immutable` |
| Follow-up deployment fails its health check | proposal `verification_failed`, previous deployment still serving, no further proposal |

Verified on 10 December 2026 against the running API and PostgreSQL:

| Scenario | Result |
|---|---|
| Legacy approve for a remediation with no linked proposal | `409 proposal_required`, remediation stays `proposed` |
| Legacy reject for the same remediation | `409 proposal_required`, nothing changes |
| Approve an already `succeeded` proposal | `409 not_pending` |
| Two concurrent approvals (real database) | Exactly one succeeds; the other gets a conflict |
| Approve racing reject (real database) | Exactly one status is stored |
| Approve racing expiry (real database) | Final status is `approved` or `expired`, never both, and no expiry audit row exists for an approved proposal |
| Expiry run twice | One status change, one audit row |
| Approval after expiry | Refused by the conditional update |

## Infrastructure subjects

An infrastructure proposal names a resource instead of a deployment. It uses
the same table, the same state machine, the same approval route and the same
audit trail. There is no second approval surface.

| Part | Value |
|---|---|
| `subject_type` | `network` today. The column accepts `service`, `container`, `route` and `volume`; each needs its own verified executor before a proposal for it can execute |
| `subject_id` | The resource identity: the Docker network name |
| `deployment_id` | `NULL`: the proposal is not bound to a deployment |
| `org_id` | The tenant scope, resolved from the project |
| `observed_fingerprint` | Hash of the observed state: subject, identity, existence and ownership |
| `preconditions` | The facts execution must still find, for example `network_absent` and the expected ownership labels |
| `proposed_change` | The immutable plan, for example `{"action":"recreate_network","network":…,"project_slug":…,"labels":…}` |
| `risk` | `low` for creating an empty network |

The hash covers the subject, the fingerprint, the preconditions and the risk.
A post-migration proposal created before these columns existed hashes exactly as
it did, because empty subject fields are omitted from the canonical form. Stored
hashes keep verifying.

### How one is produced

The reconciliation pass compares desired state with observed state. When a drift
needs approval **and** the policy names an action with a verified executor, the
worker records one proposal with the finding as evidence. It changes nothing.

- Repeated passes return the existing open proposal; the partial unique index on
  `(subject_type, subject_id, proposal_hash)` makes a duplicate impossible.
- A drift whose action has no executor stays `awaiting_approval` with no
  proposal. That is the honest state: there is nothing to approve that Dockyard
  could carry out.

### Approval is not execution

`POST /api/repair-proposals/{id}/approve` on an infrastructure proposal:

1. Requires a writer in the proposal's workspace and verifies the hash.
2. Moves `pending_approval → approved` with the same conditional update used for
   deployment proposals, so exactly one approval can win.
3. Applies **no** change: no configuration rewrite, no deployment, no Docker
   call. The response says `execution.started = false`.

### Execution

`POST /api/repair-proposals/{id}/execute`:

1. Requires a writer, the same tenant scope, an interruption-free hash and an
   `approved`, unexpired proposal. Anything else is `409`.
2. Revalidates the project in the caller's workspace. A moved or deleted project
   is `409 scope_changed`.
3. Reads the subject from the engine and recomputes the fingerprint.
   - already in the intended state → the proposal is `superseded` and the drift
     is resolved; nothing is executed or claimed as an execution.
   - exists but ownership cannot be proven → `409 ownership_unproven`, no change.
4. Claims the execution row with `UPDATE … WHERE status='approved' AND
   observed_fingerprint=$2 AND expires_at > now()`. This single statement is the
   concurrency guard and the staleness guard. The second caller gets `409`.
5. Runs the executor, re-reads the resource, and verifies the ownership labels.
6. Records `succeeded`, `failed` or `verification_failed`, the attempt count and
   the reason. Only `succeeded` sets `verified_at` and resolves the drift.

A failed or unverified execution is never recorded as a successful repair. A
succeeded, failed, rejected, expired or superseded proposal cannot execute again.

### Executors in this build

| Action | Executor | Verification |
|---|---|---|
| `recreate_network` | `internal/repair` creates the project's network with `dockyard.managed=true` and `dockyard.project=<slug>` | Inspect the network again and compare both labels and the id |
| `recreate_container`, `restart_container`, `retarget_route`, `reattach_volume` | none | Reported as not executable; these drifts stay manual |

`reconcile.Executor(action)` is the single source of truth, and a unit test locks
it. A policy cannot silently claim an executor it does not have.

### Residual risk

- Network creation runs in the control plane process, not the worker. It creates
  metadata only, never a container, and the worker remains the only component
  that starts or removes containers. Both processes use the same Docker host.
- An infrastructure proposal is not bound to a configuration version. Its
  equivalent binding is the observed fingerprint plus the ownership labels, which
  execution re-reads.
- A draft proposal cannot be executed by a read-only role, and the execute route
  is CSRF-protected like every other mutation.
