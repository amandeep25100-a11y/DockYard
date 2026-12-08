package preflight

import (
	"strings"
	"testing"

	"github.com/dockyard/dockyard/internal/intel"
	"github.com/dockyard/dockyard/internal/store"
)

func report(mode intel.Mode, issues ...intel.Issue) *intel.Report {
	return &intel.Report{
		Mode:     mode,
		Issues:   issues,
		Services: []intel.Service{},
	}
}

func findingWith(rep Report, rule string) (Finding, bool) {
	for _, f := range rep.Findings {
		if f.Rule == rule {
			return f, true
		}
	}
	return Finding{}, false
}

func TestMissingBuildDefinitionBlocks(t *testing.T) {
	rep := report(intel.ModeUnsupported, intel.Issue{
		Code: "missing_build_definition", Message: "no Dockerfile ...", Evidence: []string{"inspected 1 files"},
	})
	out := Assess(Input{Report: rep, Config: store.BuildConfig{}})
	if !out.Blocked || out.Ready {
		t.Fatalf("a repository with no build definition must block: %+v", out)
	}
	f, ok := findingWith(out, "missing_build_definition")
	if !ok || f.Severity != SeverityUserAction {
		t.Fatalf("expected a requires_user_action finding: %+v", out.Findings)
	}
	if f.AutoRemediable {
		t.Fatal("a missing build definition must not be auto-remediable")
	}
	if f.RootCause == "" || f.Resolution == "" || f.Verification == "" {
		t.Fatalf("findings must carry cause, resolution and verification: %+v", f)
	}
}

func TestInfoFindingsDoNotBlock(t *testing.T) {
	rep := report(intel.ModeDockerfile, intel.Issue{
		Code: "nested_service_root", Message: "the only deployable service is in backend/",
		Evidence: []string{"backend/package.json"},
	})
	out := Assess(Input{Report: rep, Config: store.BuildConfig{}})
	if out.Blocked {
		t.Fatalf("informational findings must not block: %+v", out.Findings)
	}
	if !out.Ready {
		t.Fatal("expected the build to be ready")
	}
	f, ok := findingWith(out, "nested_service_root")
	if !ok || f.Severity != SeverityInfo {
		t.Fatalf("expected an info finding: %+v", out.Findings)
	}
}

func TestMissingRequiredEnvIsBlocking(t *testing.T) {
	rep := report(intel.ModeSingle)
	rep.RequiredEnv = []intel.EnvVarNeed{{Name: "SIGNING_SECRET", Evidence: `app/main.py: os.environ["SIGNING_SECRET"]`}}
	out := Assess(Input{Report: rep, Config: store.BuildConfig{}})
	if !out.Blocked {
		t.Fatal("an unset, hard-required environment variable must block")
	}
	f, ok := findingWith(out, "required_env_missing")
	if !ok || f.Severity != SeverityUserAction {
		t.Fatalf("expected a requires_user_action finding: %+v", out.Findings)
	}

	// With the variable configured, the finding disappears.
	out = Assess(Input{Report: rep, Config: store.BuildConfig{}, EnvKeys: []string{"SIGNING_SECRET"}})
	if _, ok := findingWith(out, "required_env_missing"); ok {
		t.Fatal("a configured variable must not be reported as missing")
	}
}

func TestCommittedSecretIsCritical(t *testing.T) {
	rep := report(intel.ModeSingle)
	rep.SecretRisks = []intel.SecretRisk{{Path: ".env", Kind: "env_file_with_values"}}
	out := Assess(Input{Report: rep, Config: store.BuildConfig{}})
	f, ok := findingWith(out, "secret_in_repository")
	if !ok || f.Severity != SeveritySecurity {
		t.Fatalf("expected a critical security finding: %+v", out.Findings)
	}
	if !out.Blocked {
		t.Fatal("a committed credential must block the build")
	}
	if f.AutoRemediable {
		t.Fatal("credential material must never be handled automatically")
	}
	// The value is never part of the finding.
	if strings.Contains(f.Evidence[0], "secret@") {
		t.Fatalf("evidence must not contain secret values: %+v", f.Evidence)
	}
}

func TestMissingLockfileIsAWarning(t *testing.T) {
	rep := report(intel.ModeSingle)
	rep.Services = []intel.Service{{
		Path: "frontend", Language: "node", Manifest: "frontend/package.json",
		InstallCmd: "npm install", HealthPath: "/", Routes: []string{"/"},
	}}
	out := Assess(Input{Report: rep, Config: store.BuildConfig{}})
	f, ok := findingWith(out, "missing_lockfile")
	if !ok || f.Severity != SeverityWarning {
		t.Fatalf("expected a reproducibility warning: %+v", out.Findings)
	}
	if out.Blocked {
		t.Fatal("a missing lockfile must not block a deployment")
	}
}

func TestDockerfilePathFindingIsAutoRemediableWhenEvidenceExists(t *testing.T) {
	rep := report(intel.ModeInvalid, intel.Issue{
		Code: "dockerfile_path_invalid", Message: "configured Dockerfile not found",
		Evidence: []string{"build_config.dockerfile=Dockerfile", "checked path: Dockerfile"},
	})
	// No nested Dockerfile hint: the repair is not available.
	out := Assess(Input{Report: rep, Config: store.BuildConfig{Dockerfile: "Dockerfile"}})
	f, _ := findingWith(out, "dockerfile_path_invalid")
	if f.AutoRemediable {
		t.Fatal("without a concrete alternative the path cannot be repaired")
	}

	rep.Notes = []string{"found nested build definitions: deploy/Dockerfile"}
	out = Assess(Input{Report: rep, Config: store.BuildConfig{Dockerfile: "Dockerfile"}})
	f, _ = findingWith(out, "dockerfile_path_invalid")
	if !f.AutoRemediable {
		t.Fatal("a Dockerfile that exists elsewhere in the checkout is a deterministic repair")
	}
	if f.Severity != SeverityRecoverable {
		t.Fatalf("expected a recoverable finding: %+v", f)
	}
}

func TestPortMismatchIsReportedFromDockerfile(t *testing.T) {
	rep := report(intel.ModeDockerfile)
	rep.Port = 8000
	rep.DockerfilePath = "Dockerfile"
	out := Assess(Input{Report: rep, Config: store.BuildConfig{Port: 3000}})
	f, ok := findingWith(out, "port_mismatch")
	if !ok {
		t.Fatalf("expected a port mismatch finding: %+v", out.Findings)
	}
	if !f.AutoRemediable || strings.TrimSpace(f.Verification) == "" {
		t.Fatalf("a port mismatch verified by EXPOSE is repairable: %+v", f)
	}
}
