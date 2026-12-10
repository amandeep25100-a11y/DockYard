# Repair proposals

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
| `scope`, `permission` | `project`, `service` or `build_workspace`; `automatic`, `approval` or `manual` |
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
