package proposals

import (
	"encoding/json"
	"testing"
)

func TestStateMachineRejectsIllegalTransitions(t *testing.T) {
	legal := [][2]Status{
		{PendingApproval, Approved},
		{PendingApproval, Rejected},
		{PendingApproval, Expired},
		{PendingApproval, Superseded},
		{Approved, Queued},
		{Queued, Executing},
		{Executing, Succeeded},
		{Executing, VerificationFailed},
	}
	for _, pair := range legal {
		if _, err := Transition(pair[0], pair[1]); err != nil {
			t.Fatalf("%s -> %s must be legal: %v", pair[0], pair[1], err)
		}
	}
	illegal := [][2]Status{
		{PendingApproval, Succeeded},
		{Approved, Succeeded},
		{Rejected, Approved},
		{Succeeded, Failed},
		{Expired, Approved},
		{VerificationFailed, Succeeded},
	}
	for _, pair := range illegal {
		if _, err := Transition(pair[0], pair[1]); err == nil {
			t.Fatalf("%s -> %s must be refused", pair[0], pair[1])
		}
	}
}

func TestTerminalStatesAreFinal(t *testing.T) {
	for _, s := range []Status{Succeeded, Failed, VerificationFailed, Rejected, Expired, Superseded} {
		if !Terminal(s) {
			t.Fatalf("%s must be terminal", s)
		}
		if Open(s) {
			t.Fatalf("%s must not be open", s)
		}
	}
	for _, s := range []Status{PendingApproval, Approved, Queued, Executing} {
		if Terminal(s) || !Open(s) {
			t.Fatalf("%s must be open and not terminal", s)
		}
	}
}

func TestHashCoversEveryBoundField(t *testing.T) {
	base := Proposal{
		ProjectID: "p", DeploymentID: "d", SymptomCode: "missing_source_file",
		RootCauseCode: "dockerignore_exclusion", Scope: "project", Permission: "approval",
		ConfigurationVersion: "v1",
		EvidenceSnapshot:     json.RawMessage(`{"a":1}`),
		ProposedChange:       json.RawMessage(`[{"field":"build_config.dockerignore_exception"}]`),
	}
	base.ProposalHash = Hash(base)
	if err := Verify(base); err != nil {
		t.Fatalf("a freshly hashed proposal must verify: %v", err)
	}

	mutations := map[string]func(*Proposal){
		"project":       func(p *Proposal) { p.ProjectID = "other" },
		"deployment":    func(p *Proposal) { p.DeploymentID = "other" },
		"root cause":    func(p *Proposal) { p.RootCauseCode = "build_context_mismatch" },
		"evidence":      func(p *Proposal) { p.EvidenceSnapshot = json.RawMessage(`{"a":2}`) },
		"change":        func(p *Proposal) { p.ProposedChange = json.RawMessage(`[]`) },
		"scope":         func(p *Proposal) { p.Scope = "service" },
		"configuration": func(p *Proposal) { p.ConfigurationVersion = "v2" },
	}
	for name, mutate := range mutations {
		changed := base
		mutate(&changed)
		if Verify(changed) == nil {
			t.Fatalf("changing the %s must invalidate the hash", name)
		}
	}
}

// TestHashSurvivesJSONBNormalization pins the defect that made every stored
// proposal look tampered with: PostgreSQL rewrites jsonb, so the hash must be
// computed over a canonical form, not over the stored bytes.
func TestHashSurvivesJSONBNormalization(t *testing.T) {
	p := Proposal{
		ProjectID: "p", DeploymentID: "d", SymptomCode: "missing_source_file",
		RootCauseCode: "dockerignore_exclusion", Scope: "project", Permission: "approval",
		ConfigurationVersion: "v1",
		EvidenceSnapshot:     json.RawMessage(`{"b":2,"a":{"z":true,"y":[1,2]}}`),
		ProposedChange:       json.RawMessage(`[{"to":"!src/app.js","field":"build_config.dockerignore_exception"}]`),
	}
	p.ProposalHash = Hash(p)

	// Simulate a jsonb round-trip: decode and re-encode with a different order.
	var evidence, change any
	if err := json.Unmarshal(p.EvidenceSnapshot, &evidence); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(p.ProposedChange, &change); err != nil {
		t.Fatal(err)
	}
	stored := p
	stored.EvidenceSnapshot, _ = json.Marshal(evidence)
	stored.ProposedChange, _ = json.Marshal(change)
	if err := Verify(stored); err != nil {
		t.Fatalf("a normalized proposal must still verify: %v", err)
	}
}

func TestBuildSetsPendingApprovalAndExpiry(t *testing.T) {
	p, err := Build(Input{
		ProjectID: "p", DeploymentID: "d", SymptomCode: "missing_source_file",
		RootCauseCode:        "dockerignore_exclusion",
		Evidence:             map[string]any{"paths": []string{"src/app.js"}},
		Change:               []map[string]string{{"field": "build_config.dockerignore_exception"}},
		ConfigurationVersion: "v1", TTL: 3600e9,
	})
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != PendingApproval {
		t.Fatalf("status = %s, want pending_approval", p.Status)
	}
	if p.ProposalHash == "" || p.ExpiresAt == nil {
		t.Fatalf("proposal must have a hash and an expiry: %+v", p)
	}
	if err := Verify(p); err != nil {
		t.Fatalf("built proposal must verify: %v", err)
	}
}

func TestConfigVersionChangesWithConfiguration(t *testing.T) {
	a := ConfigVersion(map[string]any{"port": 8080})
	b := ConfigVersion(map[string]any{"port": 8081})
	if a == b || a == "" {
		t.Fatalf("different configurations must have different versions: %q %q", a, b)
	}
	if a != ConfigVersion(map[string]any{"port": 8080}) {
		t.Fatal("the same configuration must have the same version")
	}
}
