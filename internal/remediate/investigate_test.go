package remediate

import (
	"strings"
	"testing"

	"github.com/dockyard/dockyard/internal/diagnose"
	"github.com/dockyard/dockyard/internal/store"
)

func evidence(paths ...diagnose.PathEvidence) *diagnose.BuildEvidence {
	return &diagnose.BuildEvidence{BuildContext: "frontend", Paths: paths}
}

// A Dockerfile Dockyard generated is Dockyard's own output, so regenerating it
// is an automatic repair.
func TestGeneratedDockerfileRepairIsAutomatic(t *testing.T) {
	d := diagnose.Diagnosis{
		Code: diagnose.CodeMissingSourceFile, RootCauseCode: diagnose.RootGeneratedDockerfile,
		Summary: "generated", RootCause: "generated Dockerfile repeats the context",
		Confidence: diagnose.ConfidenceVerified, RepairPolicy: diagnose.PolicyAutomatic,
		Investigation: &diagnose.BuildEvidence{BuildContext: "frontend", Generated: true,
			SourcePaths: []string{"frontend/package.json"}},
	}
	p, refusal := Propose(Input{Diagnosis: d, Config: store.BuildConfig{}})
	if p == nil {
		t.Fatalf("expected a proposal, got refusal %q", refusal)
	}
	if p.Rule != "generated_paths_regenerated" {
		t.Fatalf("rule: %s", p.Rule)
	}
	allowed, approval, _ := Authorize(p)
	if !allowed || approval {
		t.Fatalf("a generated Dockerfile repair must be automatic: allowed=%v approval=%v", allowed, approval)
	}
}

// Changing the build context is automatic only when the investigation named one
// alternative context.
func TestBuildRootRepairIsAutomaticAndBounded(t *testing.T) {
	d := diagnose.Diagnosis{
		Code: diagnose.CodeMissingSourceFile, RootCauseCode: diagnose.RootServiceRootMismatch,
		Confidence: diagnose.ConfidenceVerified, RepairPolicy: diagnose.PolicyAutomatic,
		Investigation: &diagnose.BuildEvidence{BuildContext: ".", SuggestedContext: "app",
			Paths: []diagnose.PathEvidence{{Path: "server.js", Status: diagnose.StatusOutsideCtx, ActualPath: "app/server.js"}}},
	}
	p, refusal := Propose(Input{Diagnosis: d, Config: store.BuildConfig{}})
	if p == nil {
		t.Fatalf("expected a proposal, got %q", refusal)
	}
	if p.Rule != "build_root_corrected" || len(p.Changes) != 1 {
		t.Fatalf("unexpected proposal: %+v", p)
	}
	next := Apply(store.BuildConfig{}, p.Changes, 0, "")
	if next.BuildRoot != "app" {
		t.Fatalf("build root not applied: %q", next.BuildRoot)
	}
	// The same repair is not proposed twice.
	again, refusal := Propose(Input{Diagnosis: d, Config: next})
	if again != nil {
		t.Fatalf("the same context repair was proposed twice: %+v", again)
	}
	if refusal == "" {
		t.Fatal("a repeated repair must explain why it is not proposed")
	}
}

// A .dockerignore change requires approval and carries the exact rule.
func TestDockerignoreExceptionNeedsApproval(t *testing.T) {
	d := diagnose.Diagnosis{
		Code: diagnose.CodeMissingSourceFile, RootCauseCode: diagnose.RootDockerignoreExclude,
		Confidence: diagnose.ConfidenceVerified, RepairPolicy: diagnose.PolicyApproval,
		Investigation: evidence(diagnose.PathEvidence{Path: "src/app.js", Resolved: "src/app.js",
			Status: diagnose.StatusIgnored, IgnoreRule: "src"}),
	}
	p, refusal := Propose(Input{Diagnosis: d, Config: store.BuildConfig{}})
	if p == nil {
		t.Fatalf("expected a proposal, got %q", refusal)
	}
	if p.Rule != "dockerignore_exception" || !p.RequiresApproval {
		t.Fatalf("a dockerignore change must require approval: %+v", p)
	}
	if p.Changes[0].To != "!src/app.js" {
		t.Fatalf("exception must name the file: %+v", p.Changes)
	}
	allowed, approval, _ := Authorize(p)
	if !allowed || !approval {
		t.Fatalf("authorisation: allowed=%v approval=%v", allowed, approval)
	}
	next := Apply(store.BuildConfig{}, p.Changes, 0, "")
	if len(next.DockerignoreExceptions) != 1 || next.DockerignoreExceptions[0] != "!src/app.js" {
		t.Fatalf("exception not recorded: %+v", next.DockerignoreExceptions)
	}
}

// A cause Dockyard cannot repair safely returns the operator's next action, not
// a generic "no repair exists".
func TestManualCauseExplainsWhatToDo(t *testing.T) {
	d := diagnose.Diagnosis{
		Code: diagnose.CodeMissingSourceFile, RootCauseCode: diagnose.RootMissingSourceFile,
		Confidence: diagnose.ConfidenceVerified, RepairPolicy: diagnose.PolicyManual,
		NextAction:    "Commit the file at src/missing.ts, or remove the instruction that copies it.",
		Investigation: evidence(diagnose.PathEvidence{Path: "src/missing.ts", Status: diagnose.StatusMissing}),
	}
	p, refusal := Propose(Input{Diagnosis: d, Config: store.BuildConfig{}})
	if p != nil {
		t.Fatalf("a genuinely missing file must not be repaired: %+v", p)
	}
	if !strings.Contains(refusal, "Commit the file") {
		t.Fatalf("refusal must be actionable: %q", refusal)
	}
}

// A cause that the evidence did not prove produces no proposal at all.
func TestUnknownCauseIsNotRepaired(t *testing.T) {
	d := diagnose.Diagnosis{Code: diagnose.CodeBuildFailed, RootCauseCode: diagnose.RootUnknown,
		Confidence: diagnose.ConfidenceUnknown, RepairPolicy: diagnose.PolicyManual}
	if p, _ := Propose(Input{Diagnosis: d}); p != nil {
		t.Fatalf("an unknown cause was repaired: %+v", p)
	}
}
