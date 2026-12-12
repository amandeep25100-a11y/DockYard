// Package proposals defines Dockyard's immutable repair proposals.
//
// A proposal is the object an operator approves. It is bound to one deployment,
// one diagnosis and one configuration version, and its content is hashed. The
// database rejects any change to those fields, so an approval can never be
// applied to a change the operator did not see. The state machine below is the
// only legal way for a proposal to move.
package proposals

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Status is the lifecycle state of a proposal.
type Status string

const (
	PendingApproval    Status = "pending_approval"
	Approved           Status = "approved"
	Rejected           Status = "rejected"
	Expired            Status = "expired"
	Queued             Status = "queued"
	Executing          Status = "executing"
	Succeeded          Status = "succeeded"
	Failed             Status = "failed"
	VerificationFailed Status = "verification_failed"
	Superseded         Status = "superseded"
)

// transitions is the complete state machine. A transition not listed here is
// refused, including any move out of a terminal state.
var transitions = map[Status][]Status{
	PendingApproval: {Approved, Rejected, Expired, Superseded},
	Approved:        {Queued, Executing, Superseded},
	Queued:          {Executing, Failed, Superseded},
	Executing:       {Succeeded, Failed, VerificationFailed},
	// A queued deployment that fails verification is a failed repair, not a
	// successful one; both terminal outcomes are recorded.
	Succeeded:          {},
	Failed:             {},
	VerificationFailed: {},
	Rejected:           {},
	Expired:            {},
	Superseded:         {},
}

// CanTransition reports whether from → to is legal.
func CanTransition(from, to Status) bool {
	for _, allowed := range transitions[from] {
		if allowed == to {
			return true
		}
	}
	return false
}

// SubjectType names the kind of object a proposal applies to. The existing
// deployment proposal is the default; the other values let one approval system
// cover infrastructure repairs without a second workflow.
type SubjectType string

const (
	SubjectDeployment SubjectType = "deployment"
	SubjectService    SubjectType = "service"
	SubjectContainer  SubjectType = "container"
	SubjectNetwork    SubjectType = "network"
	SubjectRoute      SubjectType = "route"
	SubjectVolume     SubjectType = "volume"
)

// Transition validates a move and returns the new status.
func Transition(from, to Status) (Status, error) {
	if !CanTransition(from, to) {
		return from, fmt.Errorf("repair proposal cannot move from %s to %s", from, to)
	}
	return to, nil
}

// Terminal reports whether a status is final.
func Terminal(s Status) bool {
	return len(transitions[s]) == 0
}

// Open reports whether a proposal still waits for or follows a decision.
func Open(s Status) bool {
	switch s {
	case PendingApproval, Approved, Queued, Executing:
		return true
	}
	return false
}

// Proposal is the durable record. The fields above the status line are
// immutable once inserted.
type Proposal struct {
	ID            string  `json:"id"`
	ProjectID     string  `json:"project_id"`
	DeploymentID  string  `json:"deployment_id"`
	ServiceID     *string `json:"service_id,omitempty"`
	FailureID     *int64  `json:"failure_id,omitempty"`
	RemediationID *int64  `json:"remediation_id,omitempty"`

	SymptomCode      string          `json:"symptom_code"`
	RootCauseCode    string          `json:"root_cause_code"`
	EvidenceSnapshot json.RawMessage `json:"evidence_snapshot"`
	ProposedChange   json.RawMessage `json:"proposed_change"`

	// OrgID is the tenant scope. An empty value is resolved from the project
	// when the proposal is stored.
	OrgID string `json:"org_id,omitempty"`
	// SubjectType and SubjectID name the object the change applies to. They are
	// empty on proposals created before this field existed; Subject() then
	// reports a deployment proposal.
	SubjectType string `json:"subject_type,omitempty"`
	SubjectID   string `json:"subject_id,omitempty"`
	// ObservedFingerprint is the identity of the observed state the proposal was
	// computed from. Execution refuses when the resource no longer matches it.
	ObservedFingerprint string          `json:"observed_fingerprint,omitempty"`
	Preconditions       json.RawMessage `json:"preconditions,omitempty"`
	Risk                string          `json:"risk,omitempty"`
	ExecutionAttempts   int             `json:"execution_attempts"`
	IdempotencyKey      string          `json:"idempotency_key,omitempty"`
	LastError           string          `json:"last_error,omitempty"`

	Scope            string `json:"scope"`
	Permission       string `json:"permission"`
	Status           Status `json:"status"`
	ApprovalRequired bool   `json:"approval_required"`

	ConfigurationVersion string `json:"configuration_version"`
	ProposalHash         string `json:"proposal_hash"`

	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	ApprovedAt *time.Time `json:"approved_at,omitempty"`
	ApprovedBy *string    `json:"approved_by,omitempty"`
	RejectedAt *time.Time `json:"rejected_at,omitempty"`
	RejectedBy *string    `json:"rejected_by,omitempty"`
	ExecutedAt *time.Time `json:"executed_at,omitempty"`
	VerifiedAt *time.Time `json:"verified_at,omitempty"`

	Result               json.RawMessage `json:"result"`
	ResolvedDeploymentID *string         `json:"resolved_deployment_id,omitempty"`
}

// Input is everything a proposal is computed from.
type Input struct {
	ProjectID            string
	DeploymentID         string
	ServiceID            *string
	FailureID            *int64
	RemediationID        *int64
	SymptomCode          string
	RootCauseCode        string
	Evidence             any
	Change               any
	Scope                string
	Permission           string
	ApprovalRequired     bool
	ConfigurationVersion string
	TTL                  time.Duration

	// Infrastructure subjects. They are optional so an existing caller keeps
	// producing a deployment proposal.
	OrgID               string
	SubjectType         SubjectType
	SubjectID           string
	ObservedFingerprint string
	Preconditions       any
	Risk                string
}

// Build creates a proposal with its hash and expiry. It does not persist it.
func Build(in Input) (Proposal, error) {
	evidence, err := json.Marshal(in.Evidence)
	if err != nil {
		return Proposal{}, fmt.Errorf("encode evidence: %w", err)
	}
	change, err := json.Marshal(in.Change)
	if err != nil {
		return Proposal{}, fmt.Errorf("encode change: %w", err)
	}
	scope := in.Scope
	if scope == "" {
		scope = "project"
	}
	permission := in.Permission
	if permission == "" {
		permission = "approval"
	}
	subjectType := in.SubjectType
	if subjectType == "" {
		subjectType = SubjectDeployment
	}
	subjectID := in.SubjectID
	if subjectID == "" {
		subjectID = in.DeploymentID
	}
	preconditions := json.RawMessage(`{}`)
	if in.Preconditions != nil {
		if raw, err := json.Marshal(in.Preconditions); err == nil {
			preconditions = raw
		}
	}
	risk := in.Risk
	if risk == "" {
		risk = "medium"
	}
	p := Proposal{
		ProjectID: in.ProjectID, DeploymentID: in.DeploymentID,
		ServiceID: in.ServiceID, FailureID: in.FailureID, RemediationID: in.RemediationID,
		SymptomCode: in.SymptomCode, RootCauseCode: in.RootCauseCode,
		EvidenceSnapshot: evidence, ProposedChange: change,
		OrgID: in.OrgID, SubjectType: string(subjectType), SubjectID: subjectID,
		ObservedFingerprint: in.ObservedFingerprint, Preconditions: preconditions, Risk: risk,
		Scope: scope, Permission: permission, Status: PendingApproval,
		ApprovalRequired: in.ApprovalRequired, ConfigurationVersion: in.ConfigurationVersion,
		Result: json.RawMessage(`{}`),
	}
	p.ProposalHash = Hash(p)
	if in.TTL != 0 {
		// A non-positive TTL produces an already-overdue proposal. It is never
		// produced by the worker, but it keeps the expiry rule testable without
		// a fake clock.
		at := time.Now().Add(in.TTL)
		p.ExpiresAt = &at
	}
	return p, nil
}

// Hash is the stable identity of a proposal's content. It covers every field an
// approval is bound to, so a different change or a different configuration
// version produces a different hash.
func Hash(p Proposal) string {
	service := ""
	if p.ServiceID != nil {
		service = *p.ServiceID
	}
	// The infrastructure fields carry omitempty. A proposal created before they
	// existed therefore hashes exactly as it did, so stored hashes keep
	// verifying while a change to the subject or the fingerprint makes a
	// different proposal.
	canonicalForm := struct {
		Project      string          `json:"project"`
		Deployment   string          `json:"deployment"`
		Service      string          `json:"service"`
		Symptom      string          `json:"symptom"`
		RootCause    string          `json:"root_cause"`
		Evidence     json.RawMessage `json:"evidence"`
		Change       json.RawMessage `json:"change"`
		Scope        string          `json:"scope"`
		Permission   string          `json:"permission"`
		Config       string          `json:"configuration_version"`
		SubjectType  string          `json:"subject_type,omitempty"`
		SubjectID    string          `json:"subject_id,omitempty"`
		Fingerprint  string          `json:"observed_fingerprint,omitempty"`
		Precondition json.RawMessage `json:"preconditions,omitempty"`
		Risk         string          `json:"risk,omitempty"`
	}{
		Project: p.ProjectID, Deployment: p.DeploymentID, Service: service,
		Symptom: p.SymptomCode, RootCause: p.RootCauseCode,
		Evidence: canonicalJSON(p.EvidenceSnapshot), Change: canonicalJSON(p.ProposedChange),
		Scope: p.Scope, Permission: p.Permission, Config: p.ConfigurationVersion,
		SubjectType: p.SubjectType, SubjectID: p.SubjectID,
		Fingerprint: p.ObservedFingerprint, Precondition: canonicalPreconditions(p.Preconditions),
		Risk: p.Risk,
	}
	raw, _ := json.Marshal(canonicalForm)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// canonicalPreconditions normalizes the preconditions for hashing. An absent
// object is omitted instead of hashed as JSON null, so a legacy proposal keeps
// its original hash.
func canonicalPreconditions(raw json.RawMessage) json.RawMessage {
	c := canonicalJSON(raw)
	if string(c) == "null" {
		return nil
	}
	return c
}

// Subject reports the kind of object this proposal applies to. A proposal made
// before the subject existed is a deployment proposal.
func (p Proposal) Subject() SubjectType {
	if p.SubjectType == "" {
		return SubjectDeployment
	}
	return SubjectType(p.SubjectType)
}

// IsInfrastructure reports whether this proposal applies to something other
// than a deployment. Such a proposal is executed by its own verified executor,
// never by changing the project build configuration.
func (p Proposal) IsInfrastructure() bool { return p.Subject() != SubjectDeployment }

// canonicalJSON re-encodes JSON in a stable form. PostgreSQL normalizes jsonb
// (key order, whitespace, number text), so hashing the stored bytes directly
// would make every stored proposal look tampered with.
func canonicalJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage("null")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return raw
	}
	out, err := json.Marshal(v)
	if err != nil {
		return raw
	}
	return out
}

// Verify recomputes the hash and reports whether the stored proposal is intact.
func Verify(p Proposal) error {
	if want := Hash(p); want != p.ProposalHash {
		return errors.New("proposal hash does not match its content")
	}
	return nil
}

// ConfigVersion is the identity of a project build configuration. Approval is
// refused when the current configuration no longer matches it.
func ConfigVersion(cfg any) string {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])[:16]
}
