package intel

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dockyard/dockyard/internal/store"
)

// The committed fixture is the shape that originally failed: no build markers at
// the repository root. This test keeps the fixture and the detector honest about
// each other.
func TestCommittedMonorepoFixtureIsDetected(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", "..", "examples", "monorepo-split"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); err != nil {
		t.Skipf("fixture is not present in this checkout: %v", err)
	}
	rep, err := Analyze(root, store.BuildConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Monorepo || len(rep.Services) != 2 {
		t.Fatalf("the fixture must be detected as a two-service monorepo: %+v", rep.Services)
	}
	if rep.Mode != ModeComposed {
		t.Fatalf("the fixture must produce a composed plan, got %s: %s", rep.Mode, rep.Reason)
	}
	if rep.Primary == nil || rep.Primary.Language != "python" || rep.Primary.Path != "backend" {
		t.Fatalf("unexpected primary service: %+v", rep.Primary)
	}
	if rep.Frontend == nil || rep.Frontend.Path != "frontend" || rep.Frontend.Server {
		t.Fatalf("unexpected frontend service: %+v", rep.Frontend)
	}
	if rep.Frontend.InstallCmd != "npm ci" {
		t.Fatalf("the fixture lockfile must be used: %q", rep.Frontend.InstallCmd)
	}
	// A static frontend runs no process of its own: it must not claim a port or a
	// health route that the container never serves.
	if rep.Frontend.Port != 0 || rep.Frontend.HealthPath != "" {
		t.Fatalf("a static frontend must not report a port or health path: %+v", rep.Frontend)
	}
	if rep.Port != 8000 {
		t.Fatalf("expected the API port, got %d", rep.Port)
	}
	if rep.HealthPath != "/api/health" {
		t.Fatalf("expected the declared health route, got %q", rep.HealthPath)
	}
	plan, err := rep.Plan(root, store.BuildConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Generated || plan.ContextDir != root {
		t.Fatalf("a composed plan must build from the repository root: %+v", plan)
	}
}

// Both historical defects are covered by the detector: a nested layout is
// understood, and a nested Dockerfile is reported inside the checkout.
func TestHistoricalDefectsAreDetected(t *testing.T) {
	// (1) root-only detection used to fail on this layout.
	nested := writeRepo(t, map[string]string{
		"backend/requirements.txt": "fastapi\nuvicorn\n",
		"backend/app/main.py":      "from fastapi import FastAPI\napp = FastAPI()\n",
	})
	rep, err := Analyze(nested, store.BuildConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Mode != ModeSingle || rep.BuildRoot != "backend" {
		t.Fatalf("nested layout not detected: %s %q", rep.Mode, rep.BuildRoot)
	}

	// (2) a Dockerfile below the repository root is discovered and reported with
	// a path relative to the checkout, which is then resolved inside it.
	withNested := writeRepo(t, map[string]string{
		"deploy/Dockerfile": "FROM python:3.11-slim\nEXPOSE 8000\n",
	})
	rep, err = Analyze(withNested, store.BuildConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.NestedDockerfiles) != 1 || rep.NestedDockerfiles[0] != "deploy/Dockerfile" {
		t.Fatalf("nested Dockerfile not reported: %v", rep.NestedDockerfiles)
	}
	rep.Mode = ModeDockerfile
	rep.DockerfilePath = "deploy/Dockerfile"
	plan, err := rep.Plan(withNested, store.BuildConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if plan.DockerfileAt != filepath.Join(withNested, "deploy", "Dockerfile") {
		t.Fatalf("Dockerfile must resolve inside the checkout, got %q", plan.DockerfileAt)
	}
}
