package intel

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dockyard/dockyard/internal/store"
)

func writeRepo(t *testing.T, files map[string]string) string {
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

// The historical SigniFi layout: no build markers at the repository root, a
// FastAPI backend and a Vite frontend in nested directories.
func monorepoFixture(t *testing.T) string {
	return writeRepo(t, map[string]string{
		"README.md":                "# demo\n",
		"backend/requirements.txt": "fastapi==0.110.0\nuvicorn==0.27.1\nnumpy==1.26.4\nsoundfile==0.12.1\n",
		"backend/app/__init__.py":  "",
		"backend/app/main.py": `from fastapi import FastAPI
from pydantic import BaseModel
import os

app = FastAPI()


class Item(BaseModel):
    name: str


@app.get("/api/health")
def health():
    return {"status": "ok"}


@app.get("/api/items")
def items():
    return []


@app.post("/api/items")
def add(item: Item):
    return item
`,
		"frontend/package.json": `{
  "name": "demo-frontend",
  "private": true,
  "scripts": {"dev": "vite", "build": "tsc -b && vite build", "preview": "vite preview"},
  "dependencies": {"react": "^18.3.1", "react-dom": "^18.3.1"},
  "devDependencies": {"vite": "^5.4.0", "@vitejs/plugin-react": "^4.3.1"}
}`,
		"frontend/package-lock.json": "{}",
		"frontend/vite.config.ts":    `import { defineConfig } from "vite"; export default defineConfig({ build: { outDir: "dist" } });`,
		"frontend/index.html":        "<div id=root></div>",
		"frontend/src/main.tsx":      "console.log('x')",
	})
}

func TestDetectsMonorepoFrontendAndBackend(t *testing.T) {
	dir := monorepoFixture(t)
	rep, err := Analyze(dir, store.BuildConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Monorepo {
		t.Fatalf("monorepo was not detected: %+v", rep.Services)
	}
	if len(rep.Services) != 2 {
		t.Fatalf("expected two services, got %d: %+v", len(rep.Services), rep.Services)
	}
	var backend, frontend *Service
	for i := range rep.Services {
		switch rep.Services[i].Language {
		case "python":
			backend = &rep.Services[i]
		case "node":
			frontend = &rep.Services[i]
		}
	}
	if backend == nil || frontend == nil {
		t.Fatalf("expected one python and one node service: %+v", rep.Services)
	}
	if backend.Path != "backend" || backend.Kind != "backend" {
		t.Fatalf("backend service not classified: %+v", backend)
	}
	if !contains(backend.Frameworks, "FastAPI") {
		t.Fatalf("FastAPI not detected: %v", backend.Frameworks)
	}
	if backend.StartCmd != "uvicorn app.main:app --host 0.0.0.0 --port $PORT" {
		t.Fatalf("unexpected backend start command: %q", backend.StartCmd)
	}
	if backend.HealthPath != "/api/health" {
		t.Fatalf("health route not derived from source: %q", backend.HealthPath)
	}
	if frontend.Path != "frontend" || frontend.Kind != "frontend" {
		t.Fatalf("frontend service not classified: %+v", frontend)
	}
	if !contains(frontend.Frameworks, "Vite") || !contains(frontend.Frameworks, "React") {
		t.Fatalf("frontend frameworks not detected: %v", frontend.Frameworks)
	}
	if frontend.Lockfile != "frontend/package-lock.json" || frontend.InstallCmd != "npm ci" {
		t.Fatalf("lockfile not honoured: %+v", frontend)
	}
	if frontend.OutputDir != "dist" {
		t.Fatalf("vite output directory not detected: %q", frontend.OutputDir)
	}
	if pkgs := join(backend.SystemPackages()); !strings.Contains(pkgs, "libsndfile1") {
		t.Fatalf("system libraries for soundfile not derived: %v", pkgs)
	}

	if rep.Mode != ModeComposed {
		t.Fatalf("expected a composed plan, got %s (%s)", rep.Mode, rep.Reason)
	}
	df := rep.GeneratedDockerfile
	for _, want := range []string{
		"FROM node:22-alpine AS frontend",
		"COPY frontend/package.json ./",
		"RUN npm ci",
		"RUN npm run build",
		"COPY --from=frontend /src/dist ./static",
		"uvicorn app.main:app --host 0.0.0.0 --port $PORT",
		"USER app",
	} {
		if !strings.Contains(df, want) {
			t.Fatalf("generated Dockerfile missing %q:\n%s", want, df)
		}
	}
	if strings.Contains(df, "root") && strings.Contains(df, "USER root") {
		t.Fatal("generated Dockerfile must not run as root")
	}
	if len(rep.GeneratedFrom) == 0 {
		t.Fatal("generated configuration must record its provenance")
	}
}

func TestNestedSingleServiceBecomesBuildRoot(t *testing.T) {
	dir := writeRepo(t, map[string]string{
		"README.md":                "# only a backend\n",
		"service/requirements.txt": "flask==3.0.0\ngunicorn==21.2.0\n",
		"service/app.py":           "from flask import Flask\napp = Flask(__name__)\n",
		"service/wsgi.py":          "from app import app\n",
	})
	rep, err := Analyze(dir, store.BuildConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Mode != ModeSingle {
		t.Fatalf("expected ModeSingle, got %s: %s", rep.Mode, rep.Reason)
	}
	if rep.BuildRoot != "service" {
		t.Fatalf("build root should be the nested service directory, got %q", rep.BuildRoot)
	}
	if !strings.Contains(rep.Primary.StartCmd, "gunicorn") {
		t.Fatalf("expected a production WSGI command, got %q", rep.Primary.StartCmd)
	}
	found := false
	for _, issue := range rep.Issues {
		if issue.Code == "nested_service_root" {
			found = true
		}
	}
	if !found {
		t.Fatalf("a nested service must be reported, issues: %+v", rep.Issues)
	}
	plan, err := rep.Plan(dir, store.BuildConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if plan.ContextDir != filepath.Join(dir, "service") {
		t.Fatalf("build context should be the service directory, got %q", plan.ContextDir)
	}
	if !strings.HasPrefix(plan.DockerfileAt, filepath.Join(dir, "service")) {
		t.Fatalf("generated Dockerfile must live inside the build context, got %q", plan.DockerfileAt)
	}
}

func TestRootDockerfileIsUsedVerbatim(t *testing.T) {
	dir := writeRepo(t, map[string]string{
		"Dockerfile":   "FROM nginx:alpine\nEXPOSE 9000\n",
		"package.json": `{"scripts":{"start":"node x.js"}}`,
	})
	rep, err := Analyze(dir, store.BuildConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Mode != ModeDockerfile || rep.DockerfilePath != "Dockerfile" {
		t.Fatalf("root Dockerfile not selected: %+v", rep)
	}
	if rep.Port != 9000 {
		t.Fatalf("EXPOSE not honoured, port %d", rep.Port)
	}
	if rep.GeneratedDockerfile != "" {
		t.Fatal("an existing Dockerfile must never be replaced by a generated one")
	}
}

// The second historical defect: a configured Dockerfile path that does not
// match the checkout must be recoverable, and the real file must be reported.
func TestConfiguredDockerfilePathIsRecoverable(t *testing.T) {
	dir := writeRepo(t, map[string]string{
		"deploy/Dockerfile":        "FROM python:3.11-slim\nEXPOSE 8000\n",
		"backend/requirements.txt": "fastapi\nuvicorn\n",
	})
	rep, err := Analyze(dir, store.BuildConfig{Dockerfile: "Dockerfile"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Mode != ModeInvalid {
		t.Fatalf("a missing configured Dockerfile must be ModeInvalid, got %s", rep.Mode)
	}
	if len(rep.Issues) == 0 || rep.Issues[0].Code != "dockerfile_path_invalid" {
		t.Fatalf("expected a dockerfile_path_invalid issue: %+v", rep.Issues)
	}
	if len(rep.NestedDockerfiles) != 1 || rep.NestedDockerfiles[0] != "deploy/Dockerfile" {
		t.Fatalf("the real Dockerfile was not reported: %v", rep.NestedDockerfiles)
	}
}

func TestTwoServerServicesAreRefused(t *testing.T) {
	dir := writeRepo(t, map[string]string{
		"api/requirements.txt":    "fastapi\nuvicorn\n",
		"api/main.py":             "from fastapi import FastAPI\napp = FastAPI()\n",
		"worker/requirements.txt": "fastapi\nuvicorn\n",
		"worker/main.py":          "from fastapi import FastAPI\napp = FastAPI()\n",
	})
	rep, err := Analyze(dir, store.BuildConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Mode != ModeUnsupported {
		t.Fatalf("two server processes must not be combined, got %s", rep.Mode)
	}
	if !strings.Contains(rep.Reason, "two server processes") {
		t.Fatalf("unexpected reason: %s", rep.Reason)
	}
	if _, err := rep.Plan(dir, store.BuildConfig{}); err == nil {
		t.Fatal("Plan must refuse an unsupported repository")
	}
}

func TestAmbiguousRootMarkersAreRefused(t *testing.T) {
	dir := writeRepo(t, map[string]string{
		"package.json":     `{"scripts":{"start":"node x.js"}}`,
		"requirements.txt": "flask\n",
		"main.py":          "print('hi')\n",
	})
	rep, err := Analyze(dir, store.BuildConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Mode != ModeUnsupported || !strings.Contains(rep.Reason, "multiple language markers") {
		t.Fatalf("expected an ambiguity refusal, got %s: %s", rep.Mode, rep.Reason)
	}
}

func TestSecretRisksAndRequiredEnvAreDetected(t *testing.T) {
	dir := writeRepo(t, map[string]string{
		"backend/requirements.txt": "fastapi\nuvicorn\n",
		"backend/app/main.py": `import os
from fastapi import FastAPI
app = FastAPI()
KEY = os.environ["SIGNING_SECRET"]
OPTIONAL = os.getenv("OPTIONAL_THING", "x")
`,
		".env":               "DATABASE_URL=postgres://real:secret@db/app\n",
		"config/creds.json":  `{"key":"AKIAIOSFODNN7EXAMPLE"}`,
		"config/public.json": `{"key":"nothing"}`,
	})
	rep, err := Analyze(dir, store.BuildConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.RequiredEnv) != 1 || rep.RequiredEnv[0].Name != "SIGNING_SECRET" {
		t.Fatalf("hard environment reads not detected: %+v", rep.RequiredEnv)
	}
	kinds := map[string]string{}
	for _, risk := range rep.SecretRisks {
		kinds[risk.Path] = risk.Kind
	}
	if kinds[".env"] != "env_file_with_values" {
		t.Fatalf(".env with values not flagged: %+v", rep.SecretRisks)
	}
	if kinds["config/creds.json"] != "aws_access_key" {
		t.Fatalf("committed access key not flagged: %+v", rep.SecretRisks)
	}
	for path := range kinds {
		if path == "config/public.json" {
			t.Fatalf("a harmless file was flagged: %+v", rep.SecretRisks)
		}
	}
	// The value itself must never be recorded.
	for _, risk := range rep.SecretRisks {
		if strings.Contains(risk.Kind, "secret@db") {
			t.Fatal("secret values must never be captured")
		}
	}
}

func TestStaticSiteIsSupported(t *testing.T) {
	dir := writeRepo(t, map[string]string{"index.html": "<h1>hi</h1>", "style.css": "body{}"})
	rep, err := Analyze(dir, store.BuildConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Mode != ModeSingle || rep.Primary.Language != "static" {
		t.Fatalf("a static site must be deployable: %+v", rep)
	}
	if !strings.Contains(RenderSingle(*rep.Primary, 8080), "nginx") {
		t.Fatal("static sites must be served by a static web server")
	}
}

func TestDefaultPythonVersionIsCompatible(t *testing.T) {
	dir := writeRepo(t, map[string]string{
		"requirements.txt": "fastapi\nuvicorn\nnumpy==1.26.4\n",
		"main.py":          "from fastapi import FastAPI\napp = FastAPI()\n",
	})
	rep, err := Analyze(dir, store.BuildConfig{})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := rep.Plan(dir, store.BuildConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan.Body, "FROM python:3.11-slim") {
		t.Fatalf("expected a wheel-compatible runtime, got:\n%s", plan.Body)
	}
}

func contains(vals []string, want string) bool {
	for _, v := range vals {
		if v == want {
			return true
		}
	}
	return false
}

func join(vals []string) string { return strings.Join(vals, ",") }
