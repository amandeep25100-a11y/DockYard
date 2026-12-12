package proposals

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"
)

// A proposal created before infrastructure subjects existed must still verify:
// the subject fields are omitted from the hash when they are empty.
func TestLegacyProposalHashIsUnchangedBySubjectFields(t *testing.T) {
	p := Proposal{
		ProjectID: "p", DeploymentID: "d",
		SymptomCode: "s", RootCauseCode: "r",
		EvidenceSnapshot: json.RawMessage(`{"a":1}`),
		ProposedChange:   json.RawMessage(`[]`),
		Scope:            "project", Permission: "approval",
		ConfigurationVersion: "v1",
		Preconditions:        nil,
	}
	p.ProposalHash = Hash(p)
	want := `{"project":"p","deployment":"d","service":"","symptom":"s","root_cause":"r",` +
		`"evidence":{"a":1},"change":[],"scope":"project","permission":"approval",` +
		`"configuration_version":"v1"}`
	sum := sha256.Sum256([]byte(want))
	if p.ProposalHash != hex.EncodeToString(sum[:]) {
		t.Fatalf("legacy hash changed; stored proposals would stop verifying\n got %s\nwant %s\nform %s",
			p.ProposalHash, hex.EncodeToString(sum[:]), want)
	}
	if err := Verify(p); err != nil {
		t.Fatalf("legacy proposal does not verify: %v", err)
	}
}

// A different subject, fingerprint or risk is a different proposal, so an
// approval can never be applied to a state the operator did not see.
func TestInfrastructureFieldsChangeTheHash(t *testing.T) {
	base := Proposal{
		ProjectID: "p", SymptomCode: "network_missing", RootCauseCode: "r",
		EvidenceSnapshot: json.RawMessage(`{}`), ProposedChange: json.RawMessage(`{}`),
		Scope: "infrastructure", Permission: "approval", ConfigurationVersion: "",
		SubjectType: "network", SubjectID: "n", ObservedFingerprint: "f1",
		Preconditions: json.RawMessage(`{"network_absent":true}`), Risk: "low",
	}
	base.ProposalHash = Hash(base)

	changedSubject := base
	changedSubject.SubjectID = "n2"
	changedSubject.ProposalHash = Hash(changedSubject)
	if changedSubject.ProposalHash == base.ProposalHash {
		t.Fatal("a different subject produced the same hash")
	}

	changedState := base
	changedState.ObservedFingerprint = "f2"
	changedState.ProposalHash = Hash(changedState)
	if changedState.ProposalHash == base.ProposalHash {
		t.Fatal("a changed observed-state fingerprint produced the same hash")
	}

	// Reordering the preconditions must not change the hash.
	reordered := base
	reordered.Preconditions = json.RawMessage(`{ "network_absent" : true }`)
	if Hash(reordered) != base.ProposalHash {
		t.Fatal("whitespace in preconditions changed the proposal hash")
	}
}

func TestBuildRecordsTheSubjectAndDefaults(t *testing.T) {
	p, err := Build(Input{
		ProjectID: "p", DeploymentID: "d", SymptomCode: "s", RootCauseCode: "r",
		Evidence: map[string]any{}, Change: map[string]any{},
		TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if p.Subject() != SubjectDeployment || p.IsInfrastructure() {
		t.Fatalf("a deployment proposal reported subject %q", p.Subject())
	}
	if p.SubjectID != "d" {
		t.Fatalf("subject id = %q, want the deployment id", p.SubjectID)
	}
	if p.Risk == "" {
		t.Fatal("a proposal has no risk classification")
	}
	if err := Verify(p); err != nil {
		t.Fatalf("fresh proposal does not verify: %v", err)
	}

	infra, err := Build(Input{
		ProjectID: "p", SymptomCode: "network_missing", RootCauseCode: "r",
		Evidence: map[string]any{}, Change: map[string]any{},
		SubjectType: SubjectNetwork, SubjectID: "n", ObservedFingerprint: "f",
		Scope: "infrastructure", TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("build infrastructure: %v", err)
	}
	if !infra.IsInfrastructure() || infra.Subject() != SubjectNetwork {
		t.Fatalf("infrastructure proposal reported subject %q", infra.Subject())
	}
	if err := Verify(infra); err != nil {
		t.Fatalf("infrastructure proposal does not verify: %v", err)
	}
}

// Tampering with a stored field is detected: this is what refuses an approval
// of a change that was altered in the database.
func TestTamperedProposalFailsVerification(t *testing.T) {
	p, err := Build(Input{
		ProjectID: "p", DeploymentID: "d", SymptomCode: "s", RootCauseCode: "r",
		Evidence: map[string]any{"a": 1}, Change: map[string]any{}, TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	p.ProposedChange = json.RawMessage(`[{"field":"port","to":9999}]`)
	if Verify(p) == nil {
		t.Fatal("a modified proposal still verifies")
	}
}
