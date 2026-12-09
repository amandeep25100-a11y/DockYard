package remediate

import (
	"reflect"
	"strings"
	"testing"

	"github.com/dockyard/dockyard/internal/diagnose"
	"github.com/dockyard/dockyard/internal/intel"
	"github.com/dockyard/dockyard/internal/store"
)

func rep(mode intel.Mode) *intel.Report {
	return &intel.Report{
		Mode: mode, BuildRoot: "backend",
		Services: []intel.Service{{Path: "backend", Manifest: "backend/requirements.txt"}},
	}
}

func TestComposedConfigurationNeedsApproval(t *testing.T) {
	report := &intel.Report{
		Mode: intel.ModeComposed, Port: 8000, HealthPath: "/api/health",
		GeneratedDockerfile: "FROM python:3.11-slim\n",
		GeneratedFrom:       []string{"frontend/package.json", "backend/requirements.txt"},
		Primary:             &intel.Service{Path: "backend", Frameworks: []string{"FastAPI"}},
		Frontend:            &intel.Service{Path: "frontend", Frameworks: []string{"Vite"}},
	}
	p, reason := ProposeForRepository(report, store.BuildConfig{})
	if p == nil {
		t.Fatalf("expected a proposal, got refusal %q", reason)
	}
	if !p.RequiresApproval || p.Automated {
		t.Fatalf("merging two services into one image must require approval: %+v", p)
	}
	allowed, needsApproval, _ := Authorize(p)
	if !allowed || !needsApproval {
		t.Fatalf("policy must allow the repair only with approval: allowed=%t approval=%t", allowed, needsApproval)
	}
	if p.Dockerfile == "" {
		t.Fatal("the proposal must include the configuration it would build")
	}
	if len(p.Changes) != 1 || p.Changes[0].Field != "build_config.architecture" {
		t.Fatalf("the approval must be recorded in the project configuration: %+v", p.Changes)
	}

	// Once approved, nothing is proposed again.
	report.Mode = intel.ModeComposed
	if p, _ := ProposeForRepository(report, store.BuildConfig{Architecture: "generated"}); p != nil {
		t.Fatal("an approved architecture must not be proposed again")
	}
}

func TestNestedServiceConfigurationIsAutomatic(t *testing.T) {
	p, reason := ProposeForRepository(rep(intel.ModeSingle), store.BuildConfig{})
	if p == nil {
		t.Fatalf("expected a proposal, got %q", reason)
	}
	if !p.Automated || p.RequiresApproval {
		t.Fatalf("using a nested build root is deterministic and reversible: %+v", p)
	}
	if allowed, needsApproval, _ := Authorize(p); !allowed || needsApproval {
		t.Fatal("a nested build root must be allowed without approval")
	}
}

func TestDockerfilePathRepairUsesRealEvidence(t *testing.T) {
	report := &intel.Report{
		Mode: intel.ModeInvalid, NestedDockerfiles: []string{"deploy/Dockerfile"},
	}
	in := Input{
		Diagnosis: diagnose.Diagnosis{Code: diagnose.CodeDockerfileInvalid},
		Report:    report, Config: store.BuildConfig{Dockerfile: "Dockerfile"},
	}
	p, reason := Propose(in)
	if p == nil {
		t.Fatalf("expected a dockerfile path repair, got %q", reason)
	}
	if p.Rule != "dockerfile_path_resolved" || !p.Automated {
		t.Fatalf("unexpected proposal: %+v", p)
	}
	if p.Changes[0].To != "deploy/Dockerfile" {
		t.Fatalf("the repair must point at the file that exists: %+v", p.Changes)
	}
	if !strings.Contains(p.Reason, "deploy/Dockerfile") {
		t.Fatalf("the reason must name the evidence: %q", p.Reason)
	}

	// Without a concrete alternative, the same failure is not repairable.
	in.Report.NestedDockerfiles = nil
	if p, _ := Propose(in); p != nil {
		t.Fatal("the path must not be invented")
	}
}

func TestPortRepairRequiresTheApplicationToSayItsPort(t *testing.T) {
	in := Input{
		Diagnosis: diagnose.Diagnosis{Code: diagnose.CodePortNotListening, DetectedPort: 8000},
		Config:    store.BuildConfig{Port: 3000},
	}
	p, _ := Propose(in)
	if p == nil || p.Rule != "port_corrected" || p.Port != 8000 {
		t.Fatalf("expected a port repair from the application's own log: %+v", p)
	}
	in.Diagnosis.DetectedPort = 0
	if p, _ := Propose(in); p != nil {
		t.Fatal("a port must never be guessed")
	}
}

func TestHealthPathRepairNeedsAVerifiedRoute(t *testing.T) {
	report := &intel.Report{
		Mode:    intel.ModeSingle,
		Primary: &intel.Service{Manifest: "backend/requirements.txt", Routes: []string{"/api/items", "/api/health"}},
	}
	in := Input{
		Diagnosis: diagnose.Diagnosis{Code: diagnose.CodeHealthEndpointWrong},
		Report:    report, Config: store.BuildConfig{HealthPath: "/health"},
	}
	p, _ := Propose(in)
	if p == nil || p.Rule != "health_path_corrected" || p.HealthPath != "/api/health" {
		t.Fatalf("expected a health path repair from a declared route: %+v", p)
	}

	report.Primary.Routes = []string{"/api/items"}
	if p, reason := Propose(in); p != nil {
		t.Fatalf("without a declared health route the proposal must be refused: %q", reason)
	}
}

func TestProhibitedFailuresAreNeverRepaired(t *testing.T) {
	cases := []string{
		diagnose.CodeCompilationFailed,
		diagnose.CodeSecretExposed,
		diagnose.CodeMissingEnvVar,
		diagnose.CodeDependencyInstallFailed,
		diagnose.CodeUnsafeContainer,
		diagnose.CodeMemoryExhausted,
	}
	for _, code := range cases {
		p, reason := Propose(Input{Diagnosis: diagnose.Diagnosis{Code: code}})
		if p != nil {
			t.Fatalf("%s must never be repaired automatically (%+v)", code, p)
		}
		if reason == "" {
			t.Fatalf("%s must refuse with a reason", code)
		}
	}
}

func TestBudgetAndRetryLimits(t *testing.T) {
	transient := diagnose.Diagnosis{Code: diagnose.CodeNetworkTransient, Retryable: true}
	in := Input{Diagnosis: transient, Attempts: MaxAttempts}
	if p, reason := Propose(in); p != nil {
		t.Fatalf("the attempt budget must be enforced: %+v", p)
	} else if !strings.Contains(reason, "budget") {
		t.Fatalf("unexpected refusal: %q", reason)
	}

	in = Input{Diagnosis: transient, RuleAttempts: map[string]int{"transient_retry": MaxTransientRetries}}
	if p, _ := Propose(in); p != nil {
		t.Fatal("a transient retry must be bounded per rule")
	}

	in = Input{Diagnosis: transient}
	p, _ := Propose(in)
	if p == nil || p.Backoff != BackoffBase {
		t.Fatalf("first retry should use the base backoff: %+v", p)
	}
	in.RuleAttempts = map[string]int{"transient_retry": 1}
	p, _ = Propose(in)
	if p == nil || p.Backoff != 2*BackoffBase {
		t.Fatalf("retries must back off exponentially: %+v", p)
	}
}

func TestApplyIsDeterministic(t *testing.T) {
	cfg := store.BuildConfig{Port: 3000, HealthPath: "/health", Dockerfile: "Dockerfile"}
	p := Proposal{
		Changes: []Change{
			{Field: "build_config.dockerfile", From: "Dockerfile", To: "deploy/Dockerfile"},
			{Field: "build_config.port", From: "3000", To: "8000"},
			{Field: "build_config.health_path", From: "/health", To: "/api/health"},
		},
	}
	got := Apply(cfg, p.Changes, 0, "")
	if got.Dockerfile != "deploy/Dockerfile" || got.Port != 8000 || got.HealthPath != "/api/health" {
		t.Fatalf("unexpected applied configuration: %+v", got)
	}
	if cfg.Port != 3000 {
		t.Fatal("Apply must not mutate its input")
	}
	again := Apply(cfg, p.Changes, 0, "")
	if !reflect.DeepEqual(again, got) {
		t.Fatal("Apply must be deterministic")
	}
}
