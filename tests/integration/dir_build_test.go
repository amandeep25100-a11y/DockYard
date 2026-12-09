package integration

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dockyard/dockyard/internal/diagnose"
	"github.com/dockyard/dockyard/internal/investigate"
)

// These tests run real `docker build` commands against the DIR fixture suite.
// Nothing here mocks Docker output: the diagnosis is produced from the output
// the local Docker engine actually printed. The tests skip when Docker is not
// available, and they never touch a project or a database.
func requireDocker(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker is not installed")
	}
	if err := exec.Command("docker", "version", "--format", "{{.Server.Version}}").Run(); err != nil {
		t.Skip("docker daemon is not reachable")
	}
}

type fixtureCase struct {
	name       string
	dir        string
	context    string
	dockerfile string
	generated  bool
	roots      []string
	// wantErr is false for a fixture that must build.
	wantBuild bool
	wantRoot  string
	wantCode  string
}

func TestDIRFixturesWithRealDocker(t *testing.T) {
	requireDocker(t)
	base := filepath.Join("..", "fixtures", "dir")
	cases := []fixtureCase{
		{name: "A-correct-context", dir: "a-correct-context", context: "",
			dockerfile: "Dockerfile", wantBuild: true},
		{name: "B-wrong-context", dir: "b-wrong-context", context: "",
			dockerfile: "Dockerfile", roots: []string{"app"},
			wantRoot: diagnose.RootServiceRootMismatch, wantCode: diagnose.CodeMissingSourceFile},
		{name: "C-missing-file", dir: "c-missing-file", context: "",
			dockerfile: "Dockerfile",
			wantRoot:   diagnose.RootMissingSourceFile, wantCode: diagnose.CodeMissingSourceFile},
		{name: "D-dockerignore", dir: "d-dockerignore", context: "",
			dockerfile: "Dockerfile",
			wantRoot:   diagnose.RootDockerignoreExclude, wantCode: diagnose.CodeMissingSourceFile},
		{name: "E-case-mismatch", dir: "e-case-mismatch", context: "",
			dockerfile: "Dockerfile",
			wantRoot:   diagnose.RootCaseMismatch, wantCode: diagnose.CodeMissingSourceFile},
		{name: "F-generated-context", dir: "f-generated-error", context: "frontend",
			dockerfile: "frontend/Dockerfile.dockyard", generated: true,
			wantRoot: diagnose.RootGeneratedDockerfile, wantCode: diagnose.CodeMissingSourceFile},
		{name: "G-service-root", dir: "g-nested-service-root", context: "",
			dockerfile: "frontend/Dockerfile", roots: []string{"frontend", "backend"},
			wantRoot: diagnose.RootServiceRootMismatch, wantCode: diagnose.CodeMissingSourceFile},
		{name: "H-multi-stage", dir: "h-multi-stage", context: "",
			dockerfile: "Dockerfile", wantBuild: true},
		{name: "I-multiple-sources", dir: "i-multi-source", context: "",
			dockerfile: "Dockerfile",
			wantRoot:   diagnose.RootMissingSourceFile, wantCode: diagnose.CodeMissingSourceFile},
		{name: "J-traversal", dir: "j-traversal", context: "",
			dockerfile: "Dockerfile",
			wantRoot:   diagnose.RootUnsafePath, wantCode: diagnose.CodeUnsafeContainer},
		{name: "K-invalid-build-command", dir: "k-invalid-build-cmd", context: "",
			dockerfile: "Dockerfile",
			wantRoot:   diagnose.RootInvalidBuildCommand, wantCode: diagnose.CodeBuildFailed},
		{name: "L-unresolvable-registry", dir: "l-transient-registry", context: "",
			dockerfile: "Dockerfile",
			wantRoot:   diagnose.RootBaseImageUnavailable, wantCode: diagnose.CodeImageMissing},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := filepath.Join(base, tc.dir)
			ctx := filepath.Join(repo, filepath.FromSlash(tc.context))
			df := filepath.Join(repo, filepath.FromSlash(tc.dockerfile))
			cmd := exec.Command("docker", "build", "--progress=plain", "-f", df, "-t", "dir-it-"+strings.ToLower(tc.name), ctx)
			out, err := cmd.CombinedOutput()
			logs := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
			if tc.wantBuild {
				if err != nil {
					t.Fatalf("fixture should build but failed: %v\n%s", err, tail(logs, 12))
				}
				if d := investigate.Run(investigate.Options{RepoRoot: repo, ContextRel: tc.context,
					DockerfileRel: tc.dockerfile, Generated: tc.generated, Logs: logs}); d.Code != diagnose.CodeBuildFailed {
					// A successful build must not produce a missing-file cause.
					t.Fatalf("successful build produced a failure cause: %s (%s)", d.RootCauseCode, d.Summary)
				}
				return
			}
			if err == nil {
				t.Fatalf("fixture should fail but built successfully")
			}
			d := investigate.Run(investigate.Options{
				RepoRoot: repo, ContextRel: tc.context, DockerfileRel: tc.dockerfile,
				Generated: tc.generated, KnownRoots: tc.roots, Logs: logs,
			})
			if d.RootCauseCode != tc.wantRoot {
				t.Fatalf("root cause: got %q want %q\nsummary: %s\nevidence: %v\nlog tail:\n%s",
					d.RootCauseCode, tc.wantRoot, d.Summary, d.Evidence, tail(logs, 8))
			}
			if d.Code != tc.wantCode {
				t.Fatalf("symptom: got %q want %q", d.Code, tc.wantCode)
			}
			if d.Confidence == diagnose.ConfidenceUnknown {
				t.Fatalf("evidence was sufficient but confidence is unknown")
			}
		})
	}
}

// TestRepairsWorkAgainstRealDocker proves the two safe repairs: rebuilding with
// the corrected context, and re-including a file that .dockerignore excluded.
func TestRepairsWorkAgainstRealDocker(t *testing.T) {
	requireDocker(t)
	base := filepath.Join("..", "fixtures", "dir")

	// Fix B: the context becomes app/, the Dockerfile stays where it is.
	repoB := filepath.Join(base, "b-wrong-context")
	if out, err := exec.Command("docker", "build", "--progress=plain", "-f",
		filepath.Join(repoB, "Dockerfile"), "-t", "dir-it-b-fixed", filepath.Join(repoB, "app")).CombinedOutput(); err != nil {
		t.Fatalf("corrected context did not build: %v\n%s", err, tail(strings.Split(string(out), "\n"), 10))
	}

	// Fix D: the approved exception re-includes the excluded file.
	repoD := filepath.Join(base, "d-dockerignore")
	out, err := exec.Command("sh", "-c",
		"cd "+repoD+" && cp .dockerignore .dockerignore.bak && printf '!src/app.js\\n' >> .dockerignore && "+
			"(docker build --progress=plain -f Dockerfile -t dir-it-d-fixed . ; mv .dockerignore.bak .dockerignore) 2>&1").CombinedOutput()
	if strings.Contains(string(out), "ERROR: failed to solve") {
		t.Fatalf("approved dockerignore exception did not build:\n%s", tail(strings.Split(string(out), "\n"), 10))
	}
	if err != nil {
		t.Fatalf("dockerignore repair harness failed: %v\n%s", err, tail(strings.Split(string(out), "\n"), 10))
	}
}

func tail(lines []string, n int) string {
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
