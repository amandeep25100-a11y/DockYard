package investigate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dockyard/dockyard/internal/buildlog"
	"github.com/dockyard/dockyard/internal/diagnose"
)

const fixtureRoot = "../../tests/fixtures/dir"

func logsFrom(t *testing.T, name string) []string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "buildlog", "testdata", "buildkit-"+name+".txt"))
	if err != nil {
		t.Fatalf("read build log %s: %v", name, err)
	}
	return strings.Split(strings.TrimRight(string(body), "\n"), "\n")
}

// TestFixtureDiagnoses is the fixture suite. Every case uses the real Docker
// BuildKit output that `docker build` produced for that fixture, and asserts the
// symptom, the root cause, the confidence and the repair policy.
func TestFixtureDiagnoses(t *testing.T) {
	cases := []struct {
		name       string
		dir        string
		context    string
		dockerfile string
		generated  bool
		roots      []string
		log        string
		// succeeded marks a fixture whose expected result is a successful build:
		// no failure may be invented for it.
		succeeded  bool
		symptom    string
		root       string
		confidence string
		policy     string
	}{
		{
			name: "A correct context builds", dir: "a-correct-context", context: "",
			dockerfile: "Dockerfile", log: "a-correct", // a successful build
			symptom: "", root: "", confidence: diagnose.ConfidenceUnknown, policy: diagnose.PolicyManual,
			succeeded: true,
		},
		{
			name: "B file outside the selected context", dir: "b-wrong-context", context: "",
			dockerfile: "Dockerfile", roots: []string{"app"}, log: "b-root",
			symptom: diagnose.CodeMissingSourceFile, root: diagnose.RootServiceRootMismatch,
			confidence: diagnose.ConfidenceVerified, policy: diagnose.PolicyAutomatic,
		},
		{
			name: "C genuine missing file", dir: "c-missing-file", context: "",
			dockerfile: "Dockerfile", log: "c-missing",
			symptom: diagnose.CodeMissingSourceFile, root: diagnose.RootMissingSourceFile,
			confidence: diagnose.ConfidenceVerified, policy: diagnose.PolicyManual,
		},
		{
			name: "D dockerignore exclusion", dir: "d-dockerignore", context: "",
			dockerfile: "Dockerfile", log: "d-ignored",
			symptom: diagnose.CodeMissingSourceFile, root: diagnose.RootDockerignoreExclude,
			confidence: diagnose.ConfidenceVerified, policy: diagnose.PolicyApproval,
		},
		{
			name: "E case mismatch", dir: "e-case-mismatch", context: "",
			dockerfile: "Dockerfile", log: "e-case",
			symptom: diagnose.CodeMissingSourceFile, root: diagnose.RootCaseMismatch,
			confidence: diagnose.ConfidenceVerified, policy: diagnose.PolicyApproval,
		},
		{
			name: "F generated Dockerfile repeats the context", dir: "f-generated-error", context: "frontend",
			dockerfile: "frontend/Dockerfile.dockyard", generated: true, log: "f-generated",
			symptom: diagnose.CodeMissingSourceFile, root: diagnose.RootGeneratedDockerfile,
			confidence: diagnose.ConfidenceVerified, policy: diagnose.PolicyAutomatic,
		},
		{
			name: "G service root mismatch", dir: "g-nested-service-root", context: "",
			dockerfile: "frontend/Dockerfile", roots: []string{"frontend", "backend"}, log: "g-root",
			symptom: diagnose.CodeMissingSourceFile, root: diagnose.RootServiceRootMismatch,
			confidence: diagnose.ConfidenceVerified, policy: diagnose.PolicyAutomatic,
		},
		{
			name: "H stage-to-stage copy builds", dir: "h-multi-stage", context: "",
			dockerfile: "Dockerfile", log: "h-multistage",
			symptom: "", root: "", confidence: diagnose.ConfidenceUnknown, policy: diagnose.PolicyManual,
			succeeded: true,
		},
		{
			name: "H2 failing stage copy is a stage error, not a missing file", dir: "h-multi-stage", context: "",
			dockerfile: "Dockerfile", log: "h-stage-missing",
			symptom: diagnose.CodeMissingSourceFile, root: diagnose.RootBuildStageFailure,
			confidence: diagnose.ConfidenceLikely, policy: diagnose.PolicyManual,
		},
		{
			name: "I multiple sources name the missing one", dir: "i-multi-source", context: "",
			dockerfile: "Dockerfile", log: "i-multisource",
			symptom: diagnose.CodeMissingSourceFile, root: diagnose.RootMissingSourceFile,
			confidence: diagnose.ConfidenceVerified, policy: diagnose.PolicyManual,
		},
		{
			name: "J path traversal", dir: "j-traversal", context: "",
			dockerfile: "Dockerfile", log: "j-traversal",
			symptom: diagnose.CodeUnsafeContainer, root: diagnose.RootUnsafePath,
			confidence: diagnose.ConfidenceVerified, policy: diagnose.PolicyManual,
		},
		{
			name: "K invalid build command", dir: "k-invalid-build-cmd", context: "",
			dockerfile: "Dockerfile", log: "k-badcmd",
			symptom: diagnose.CodeBuildFailed, root: diagnose.RootInvalidBuildCommand,
			confidence: diagnose.ConfidenceVerified, policy: diagnose.PolicyApproval,
		},
		{
			name: "L unresolvable base image is not transient", dir: "l-transient-registry", context: "",
			dockerfile: "Dockerfile", log: "l-registry",
			symptom: diagnose.CodeImageMissing, root: diagnose.RootBaseImageUnavailable,
			confidence: diagnose.ConfidenceVerified, policy: diagnose.PolicyManual,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(fixtureRoot, tc.dir)
			if _, err := os.Stat(root); err != nil {
				t.Skipf("fixture %s is not present: %v", tc.dir, err)
			}
			logs := logsFrom(t, tc.log)
			if tc.succeeded {
				if ev := buildlog.Parse(logs); ev.Symptom != "" {
					t.Fatalf("a successful build must not produce failure evidence: %+v", ev)
				}
				return
			}
			d := Run(Options{
				RepoRoot: root, ContextRel: tc.context, DockerfileRel: tc.dockerfile,
				Generated: tc.generated, KnownRoots: tc.roots, Logs: logs,
			})
			if d.RootCauseCode != tc.root {
				t.Fatalf("root cause: got %q want %q (symptom %q, summary %q)", d.RootCauseCode, tc.root, d.Code, d.Summary)
			}
			if tc.symptom != "" && d.Code != tc.symptom {
				t.Fatalf("symptom: got %q want %q", d.Code, tc.symptom)
			}
			if d.Confidence != tc.confidence {
				t.Fatalf("confidence: got %q want %q", d.Confidence, tc.confidence)
			}
			if d.RepairPolicy != tc.policy {
				t.Fatalf("policy: got %q want %q", d.RepairPolicy, tc.policy)
			}
			if d.RootCauseCode != "" && d.RootCause == "" {
				t.Fatal("a classified diagnosis must explain the cause")
			}
			if d.Investigation == nil {
				t.Fatal("a diagnosis must carry its evidence")
			}
		})
	}
}

// TestGeneratedPrefixFixIsNotAppliedToRepositoryDockerfiles makes sure Dockyard
// never blames its own generator for a Dockerfile the user wrote.
func TestGeneratedPrefixFixIsNotAppliedToRepositoryDockerfiles(t *testing.T) {
	root := filepath.Join(fixtureRoot, "f-generated-error")
	d := Run(Options{RepoRoot: root, ContextRel: "frontend", DockerfileRel: "frontend/Dockerfile.dockyard",
		Generated: false, Logs: logsFrom(t, "f-generated")})
	if d.RootCauseCode == diagnose.RootGeneratedDockerfile {
		t.Fatalf("a repository Dockerfile must not be classified as a generated one")
	}
}

func TestIgnoreSemanticsMatchDocker(t *testing.T) {
	// Each row is a real `docker build` result for the d-dockerignore fixture.
	cases := []struct {
		rules []string
		path  string
		want  bool
	}{
		{[]string{"src"}, "src/app.js", true},
		{[]string{"src/"}, "src/app.js", true},
		{[]string{"src/app.js"}, "src/app.js", true},
		{[]string{"/src/app.js"}, "src/app.js", true},
		{[]string{"*.js"}, "src/app.js", false},
		{[]string{"**/*.js"}, "src/app.js", true},
		{[]string{"node_modules"}, "deep/node_modules/x.js", false},
		{[]string{"**/node_modules"}, "deep/node_modules/x.js", true},
		{[]string{"src", "!src/app.js"}, "src/app.js", false},
		{[]string{"!src"}, "src/app.js", false},
		{[]string{"node_modules/*", "!deep/node_modules/x.js"}, "deep/node_modules/x.js", false},
		{[]string{"node_modules"}, "node_modules/x.js", true},
	}
	for _, tc := range cases {
		_, got := Excluded(tc.rules, tc.path, "")
		if got != tc.want {
			t.Errorf("rules %v path %s: got excluded=%v want %v", tc.rules, tc.path, got, tc.want)
		}
	}
}

// After the build-context bug was fixed, the original repository reached its
// real problem: the frontend imports a package its manifest does not declare.
// That is a dependency fault in the repository, not Dockyard's, and Dockyard
// must not invent a version for it.
func TestDependencyFailureFromRealBuild(t *testing.T) {
	d := Run(Options{
		RepoRoot: filepath.Join(fixtureRoot, "a-correct-context"),
		Logs:     logsFrom(t, "stellar-npm-build"),
	})
	if d.RootCauseCode != diagnose.RootDependencyManifest {
		t.Fatalf("root cause: got %q (%s)", d.RootCauseCode, d.Summary)
	}
	if d.Code != diagnose.CodeDependencyInstallFailed {
		t.Fatalf("symptom: got %q", d.Code)
	}
	if d.RepairPolicy != diagnose.PolicyManual {
		t.Fatalf("policy: got %q", d.RepairPolicy)
	}
	if d.NextAction == "" {
		t.Fatal("an unrepaired dependency fault must tell the operator what to do")
	}
}

func TestCheckPathRejectsTraversalAndEscape(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "ctx"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ctx", "ok.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	o := Options{RepoRoot: dir, ContextRel: "ctx"}
	if p := CheckPath(o, nil, "../../etc/passwd"); p.Status != diagnose.StatusTraversal {
		t.Fatalf("traversal: got %s", p.Status)
	}
	if p := CheckPath(o, nil, "/etc/passwd"); p.Status != diagnose.StatusMissing {
		// Docker strips the leading slash, so this resolves inside the context
		// and is simply absent. It must never read the host file.
		t.Fatalf("leading slash: got %s", p.Status)
	}
	if p := CheckPath(o, nil, "ok.txt"); p.Status != diagnose.StatusPresent {
		t.Fatalf("present: got %s", p.Status)
	}
	// A symlink that leaves the checkout is refused.
	other := t.TempDir()
	outside := filepath.Join(other, "secret.txt")
	if err := os.WriteFile(outside, []byte("s"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "ctx", "link.txt")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if p := CheckPath(o, nil, "link.txt"); p.Status != diagnose.StatusSymlinkEscape {
		t.Fatalf("symlink escape: got %s", p.Status)
	}
	// A broken symlink is reported as such, not as a missing file.
	if err := os.Symlink(filepath.Join(dir, "gone.txt"), filepath.Join(dir, "ctx", "broken.txt")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if p := CheckPath(o, nil, "broken.txt"); p.Status != diagnose.StatusBrokenSymlink {
		t.Fatalf("broken symlink: got %s", p.Status)
	}
}

// TestFilenamesWithSpaces keeps the instruction parser and the path resolver in
// agreement for a path that contains spaces.
func TestFilenamesWithSpaces(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "my file.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	o := Options{RepoRoot: dir}
	p := CheckPath(o, nil, "my file.txt")
	if p.Status != diagnose.StatusPresent {
		t.Fatalf("spaces: got %s (%s)", p.Status, p.Detail)
	}
}
