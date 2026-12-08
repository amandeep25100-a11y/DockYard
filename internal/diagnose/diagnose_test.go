package diagnose

import (
	"errors"
	"strings"
	"testing"
)

func codesOf(d Diagnosis) string { return d.Code + "/" + string(d.Category) }

func TestStructuredCodeBeatsLogMatching(t *testing.T) {
	err := &Failure{Code: CodeBuildTimeout, Stage: "build",
		Message: "the build exceeded the configured timeout", Evidence: []string{"15m"}}
	d := Classify(Input{Stage: "build", Err: err,
		Logs: []string{"npm ERR! something unrelated"}})
	if d.Code != CodeBuildTimeout {
		t.Fatalf("structured code was overridden by log text: %s", d.Code)
	}
	if d.Category != CategoryBuild || d.Stage != "build" {
		t.Fatalf("unexpected classification: %+v", d)
	}
	if !d.Retryable {
		t.Fatal("a timeout is retryable")
	}
}

func TestDependencyNotFoundIsClassifiedFromOutput(t *testing.T) {
	logs := []string{
		"#9 [ 3/10] RUN npm ci",
		"npm ERR! notarget No matching version found for left-pad@99.0.0",
		"npm ERR! A complete log of this run can be found in:",
	}
	d := Classify(Input{Stage: "build", Err: errors.New("exit status 1"), Logs: logs})
	if d.Code != CodeDependencyNotFound {
		t.Fatalf("expected dependency_not_found, got %s", d.Code)
	}
	if d.Retryable {
		t.Fatal("a missing version is deterministic, not retryable")
	}
	if len(d.LogLines) == 0 {
		t.Fatal("the diagnosis must keep the log evidence")
	}
}

func TestTransientNetworkIsRetryable(t *testing.T) {
	d := Classify(Input{Stage: "build", Logs: []string{"npm ERR! network request failed: ETIMEDOUT"}})
	if d.Code != CodeNetworkTransient {
		t.Fatalf("expected network_transient, got %s", d.Code)
	}
	if !d.Retryable || d.Severity != SeverityLow {
		t.Fatalf("expected a low-severity retryable diagnosis: %+v", d)
	}
}

func TestDiskExhaustionIsCritical(t *testing.T) {
	d := Classify(Input{Stage: "build", Logs: []string{"write /var/lib/docker: no space left on device"}})
	if d.Code != CodeDiskExhausted || d.Severity != SeverityCritical {
		t.Fatalf("expected a critical disk diagnosis: %+v", d)
	}
	if d.Retryable {
		t.Fatal("disk exhaustion must not be retried automatically")
	}
}

func TestListeningPortIsExtractedFromApplicationOutput(t *testing.T) {
	logs := []string{
		"INFO:     Started server process [1]",
		"INFO:     Uvicorn running on http://0.0.0.0:8000 (Press CTRL+C to quit)",
	}
	if p := DetectListeningPort(logs); p != 8000 {
		t.Fatalf("expected port 8000, got %d", p)
	}
	logs = []string{"info  - ready started server on 0.0.0.0:3000, url: http://localhost:3000"}
	if p := DetectListeningPort(logs); p != 3000 {
		t.Fatalf("Next.js port not detected, got %d", p)
	}
}

func TestConnectionRefusedWithKnownPortBecomesPortMismatch(t *testing.T) {
	logs := []string{"INFO:     Uvicorn running on http://0.0.0.0:8000"}
	code := 0
	d := Classify(Input{Stage: "health", Logs: logs, ExitCode: &code})
	// No log pattern matches "connection refused" here, so the port evidence is
	// the only actionable signal: the classifier reports the detected port.
	if d.DetectedPort != 8000 {
		t.Fatalf("detected port lost: %+v", d)
	}
	// With an explicit refusal in the logs, the code must become a port mismatch.
	d = Classify(Input{Stage: "health", Logs: append(logs, "connect: connection refused")})
	if d.Code != CodePortNotListening {
		t.Fatalf("expected port_not_listening, got %s (%s)", d.Code, codesOf(d))
	}
	if d.DetectedPort != 8000 {
		t.Fatalf("port evidence lost: %+v", d)
	}
}

func TestMissingEnvironmentVariableIsClassified(t *testing.T) {
	d := Classify(Input{Stage: "runtime",
		Logs: []string{"Traceback (most recent call last):", "KeyError: 'DATABASE_URL'"}})
	if d.Code != CodeMissingEnvVar {
		t.Fatalf("expected missing_environment_variable, got %s", d.Code)
	}
	if d.Category != CategoryRuntime {
		t.Fatalf("unexpected category %s", d.Category)
	}
}

func TestOOMKillIsMemoryExhaustion(t *testing.T) {
	d := Classify(Input{Stage: "runtime", Logs: []string{"exit code: 137", "Killed"}})
	if d.Code != CodeMemoryExhausted || d.Severity != SeverityCritical {
		t.Fatalf("expected memory_exhausted, got %+v", d)
	}
}

func TestEveryCodeHasMetadata(t *testing.T) {
	for _, code := range AllCodes() {
		m, ok := codes[code]
		if !ok {
			t.Fatalf("code %s has no metadata", code)
		}
		if m.summary == "" || m.cause == "" || m.category == "" || m.severity == "" {
			t.Fatalf("code %s has incomplete metadata: %+v", code, m)
		}
		if !Known(code) {
			t.Fatalf("Known() disagrees for %s", code)
		}
	}
	if strings.TrimSpace(string(CategoryOf("nonexistent"))) == "" {
		t.Fatal("unknown codes must still map to a category")
	}
}
