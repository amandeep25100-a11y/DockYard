package buildlog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func load(t *testing.T, name string) []string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", "buildkit-"+name+".txt"))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return strings.Split(strings.TrimRight(string(body), "\n"), "\n")
}

// TestParseRealBuildKitOutput uses output captured from real `docker build`
// runs, not hand-written samples.
func TestParseRealBuildKitOutput(t *testing.T) {
	cases := []struct {
		log         string
		instruction Instruction
		sources     []string
		dest        string
		line        int
		kind        ErrorKind
		symptom     string
		excerpt     string
	}{
		{
			log: "copy-context", instruction: COPY,
			sources: []string{"frontend/package.json", "frontend/package-lock.json", "frontend/"},
			dest:    "./package.json", line: 6, kind: KindSourceMissing, symptom: "missing_source_file",
			excerpt: `"/frontend/package.json": not found`,
		},
		{
			log: "b-root", instruction: COPY, sources: []string{"package.json", "server.js"},
			dest: "./", kind: KindSourceMissing, symptom: "missing_source_file",
			excerpt: `"/package.json": not found`,
		},
		{
			log: "d-ignored", instruction: COPY, sources: []string{"src/app.js"},
			dest: "./src/", kind: KindSourceMissing, symptom: "missing_source_file",
		},
		{
			log: "e-case", instruction: COPY, sources: []string{"Src/App.jsx"},
			dest: "./src/", kind: KindSourceMissing, symptom: "missing_source_file",
		},
		{
			log: "i-multisource", instruction: COPY, sources: []string{"a.txt", "b.txt", "c.txt"},
			dest: "./", kind: KindSourceMissing, symptom: "missing_source_file",
			excerpt: `"/b.txt": not found`,
		},
		{
			log: "f-generated", instruction: COPY, sources: []string{"frontend/"},
			dest: "./", line: 4, kind: KindSourceMissing, symptom: "missing_source_file",
		},
		{
			log: "j-traversal", instruction: COPY, sources: []string{"../secret.txt"},
			dest: "./secret.txt", kind: KindSourceMissing, symptom: "missing_source_file",
		},
		{
			log: "k-badcmd", instruction: RUN, kind: KindRunFailed, symptom: "",
			excerpt: `npm error Missing script: "build:prod"`,
		},
		{
			log: "l-registry", kind: KindBaseImage, symptom: "image_unavailable",
			excerpt: "no such host",
		},
	}
	for _, tc := range cases {
		t.Run(tc.log, func(t *testing.T) {
			ev := Parse(load(t, tc.log))
			if ev.Instruction != tc.instruction {
				t.Fatalf("instruction: got %q want %q (%q)", ev.Instruction, tc.instruction, ev.InstructionText)
			}
			if tc.sources != nil {
				if strings.Join(ev.SourcePaths, ",") != strings.Join(tc.sources, ",") {
					t.Fatalf("sources: got %v want %v", ev.SourcePaths, tc.sources)
				}
			}
			if tc.dest != "" && ev.DestinationPath != tc.dest {
				t.Fatalf("destination: got %q want %q", ev.DestinationPath, tc.dest)
			}
			if tc.line != 0 && ev.DockerfileLine != tc.line {
				t.Fatalf("line: got %d want %d", ev.DockerfileLine, tc.line)
			}
			if ev.ErrorKind != tc.kind {
				t.Fatalf("kind: got %q want %q (%q)", ev.ErrorKind, tc.kind, ev.ErrorExcerpt)
			}
			if tc.symptom != "" && ev.Symptom != tc.symptom {
				t.Fatalf("symptom: got %q want %q", ev.Symptom, tc.symptom)
			}
			if tc.excerpt != "" && !strings.Contains(ev.ErrorExcerpt, tc.excerpt) {
				t.Fatalf("excerpt %q does not contain %q", ev.ErrorExcerpt, tc.excerpt)
			}
		})
	}
}

func TestExitCodeIsParsed(t *testing.T) {
	ev := Parse(load(t, "k-badcmd"))
	if ev.ExitCode != 1 {
		t.Fatalf("exit code: got %d", ev.ExitCode)
	}
}

// A CACHED step must never be picked as the failed instruction: BuildKit marks
// steps with missing inputs as CACHED, so the last error line is not the answer.
func TestCachedStepsAreNotTheFailure(t *testing.T) {
	ev := Parse(load(t, "copy-context"))
	if ev.Step == "#8" {
		t.Fatalf("chose the CACHED RUN step: %+v", ev)
	}
	if ev.DockerfilePath != "Dockerfile.dockyard" {
		t.Fatalf("dockerfile: got %q", ev.DockerfilePath)
	}
}

func TestSuccessfulBuildHasNoFailure(t *testing.T) {
	ev := Parse(load(t, "h-multistage"))
	if ev.Symptom != "" || ev.ErrorKind != KindUnknown {
		t.Fatalf("a successful build must not produce a failure: %+v", ev)
	}
}

// A stage-to-stage copy is not a repository path.
func TestStageCopyIsIdentified(t *testing.T) {
	ev := Parse(load(t, "h-stage-missing"))
	if ev.FromStage != "builder" {
		t.Fatalf("from stage: got %q want builder (%q)", ev.FromStage, ev.InstructionText)
	}
}

func TestQuotedAndSpacedPaths(t *testing.T) {
	lines := []string{
		`#5 [3/4] COPY "my file.txt" ./dest/`,
		`#5 ERROR: failed to calculate checksum of ref abc: "/my file.txt": not found`,
	}
	ev := Parse(lines)
	if len(ev.SourcePaths) != 1 || ev.SourcePaths[0] != "my file.txt" {
		t.Fatalf("spaced path: got %v", ev.SourcePaths)
	}
	if ev.DestinationPath != "./dest/" {
		t.Fatalf("destination: got %q", ev.DestinationPath)
	}
}

// Malformed and hostile output must not panic or be interpreted.
func TestMalformedAndHostileOutput(t *testing.T) {
	lines := []string{
		``,
		`#`,
		`#x [3/4] COPY`,
		`#9 ERROR:`,
		`RUN rm -rf / && echo "COPY a b"`,
		`"; rm -rf /; "`,
		strings.Repeat("A", 5000),
	}
	ev := Parse(lines)
	if ev.ErrorKind == "" {
		t.Fatal("a kind is always reported")
	}
	if len(ev.ErrorExcerpt) > 401 {
		t.Fatalf("excerpt is not bounded: %d bytes", len(ev.ErrorExcerpt))
	}
}

func TestLargeLogIsReadInFull(t *testing.T) {
	lines := []string{}
	for i := 0; i < 20000; i++ {
		lines = append(lines, "#1 [2/3] RUN echo step")
	}
	lines = append(lines, `#7 [3/4] COPY missing.txt ./`, `#7 ERROR: failed to calculate checksum of ref x: "/missing.txt": not found`)
	ev := Parse(lines)
	if ev.Instruction != COPY || ev.SourcePaths[0] != "missing.txt" {
		t.Fatalf("large log: %+v", ev)
	}
}
