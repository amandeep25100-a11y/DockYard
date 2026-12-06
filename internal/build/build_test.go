package build

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dockyard/dockyard/internal/store"
)

func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestDetectNodeFromPackageJSON(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"package.json": `{"name":"x","scripts":{"start":"node server.js"}}`,
	})
	plan, err := Detect(dir, store.BuildConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Language != "node" || plan.StartCmd != "node server.js" {
		t.Fatalf("unexpected plan %+v", plan)
	}
	df := DockerfileFor(plan)
	for _, want := range []string{"FROM node:22-alpine", "RUN npm install", "CMD sh -c \"node server.js\"", "EXPOSE 8080"} {
		if !strings.Contains(df, want) {
			t.Fatalf("generated Dockerfile missing %q:\n%s", want, df)
		}
	}
}

func TestDetectNodeUsesNpmCiWithLockfile(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"package.json":      `{"scripts":{"start":"node x.js","build":"tsc"}}`,
		"package-lock.json": `{}`,
	})
	plan, err := Detect(dir, store.BuildConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if plan.InstallCmd != "npm ci" || plan.BuildCmd != "npm run build --if-present" {
		t.Fatalf("unexpected commands %+v", plan)
	}
}

func TestDetectRejectsAmbiguousRepository(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"package.json": `{"scripts":{"start":"node x.js"}}`,
		"go.mod":       "module example.com/x\n",
	})
	if _, err := Detect(dir, store.BuildConfig{}); err == nil {
		t.Fatal("a repo with both node and go markers must be rejected")
	}
}

func TestDetectRejectsNoStartCommand(t *testing.T) {
	dir := writeFiles(t, map[string]string{"package.json": `{"scripts":{"test":"x"}}`})
	if _, err := Detect(dir, store.BuildConfig{}); err == nil {
		t.Fatal("node without scripts.start must fail instead of guessing")
	}
	plan, err := Detect(dir, store.BuildConfig{StartCmd: "node index.js"})
	if err != nil {
		t.Fatalf("explicit start command should resolve ambiguity: %v", err)
	}
	if plan.StartCmd != "node index.js" {
		t.Fatalf("explicit start command not honoured: %+v", plan)
	}
}

func TestDetectPythonProcfile(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"requirements.txt": "fastapi\n",
		"Procfile":         "web: uvicorn main:app --host 0.0.0.0 --port $PORT\n",
	})
	plan, err := Detect(dir, store.BuildConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Language != "python" || !strings.Contains(plan.StartCmd, "uvicorn") {
		t.Fatalf("unexpected plan %+v", plan)
	}
}

func TestDetectGoModule(t *testing.T) {
	dir := writeFiles(t, map[string]string{"go.mod": "module example.com/api\n\ngo 1.24\n"})
	plan, err := Detect(dir, store.BuildConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Language != "go" || plan.StartCmd != "/app/server" {
		t.Fatalf("unexpected plan %+v", plan)
	}
}

func TestDockerfileExposeIsHonoured(t *testing.T) {
	dir := writeFiles(t, map[string]string{"Dockerfile": "FROM nginx\nEXPOSE 3000\n"})
	plan, err := Detect(dir, store.BuildConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Language != "dockerfile" || plan.Port != 3000 {
		t.Fatalf("unexpected plan %+v", plan)
	}
}

func TestConfiguredDockerfileMustExist(t *testing.T) {
	dir := writeFiles(t, map[string]string{"package.json": `{"scripts":{"start":"node x.js"}}`})
	if _, err := Detect(dir, store.BuildConfig{Dockerfile: "deploy/Dockerfile"}); err == nil {
		t.Fatal("a missing configured Dockerfile must be an explicit error")
	}
}

func TestNoMarkersIsExplicitError(t *testing.T) {
	dir := writeFiles(t, map[string]string{"README.md": "hi"})
	_, err := Detect(dir, store.BuildConfig{})
	if err == nil || !strings.Contains(err.Error(), "no Dockerfile") {
		t.Fatalf("expected actionable ambiguity error, got %v", err)
	}
}

func TestRepositoryDockerfilePathIsResolvedInsideCheckout(t *testing.T) {
	dir := t.TempDir()
	if got, want := resolveDockerfilePath(dir, "Dockerfile"), filepath.Join(dir, "Dockerfile"); got != want {
		t.Fatalf("relative Dockerfile path = %q, want %q", got, want)
	}
	if got, want := resolveDockerfilePath(dir, "deploy/Dockerfile.prod"), filepath.Join(dir, "deploy/Dockerfile.prod"); got != want {
		t.Fatalf("nested Dockerfile path = %q, want %q", got, want)
	}
	abs := filepath.Join(dir, "Dockerfile")
	if got := resolveDockerfilePath(dir, abs); got != abs {
		t.Fatalf("absolute Dockerfile path = %q, want %q", got, abs)
	}
}
