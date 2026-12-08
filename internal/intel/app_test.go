package intel

import (
	"path/filepath"
	"testing"

	"github.com/dockyard/dockyard/internal/store"
)

// A frontend + API repository must become two services, with the frontend routed
// and depending on the API, and neither sharing a build context.
func TestAppServicesFromSplitRepository(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", "..", "examples", "monorepo-split"))
	if err != nil {
		t.Fatal(err)
	}
	rep, err := Analyze(root, store.BuildConfig{})
	if err != nil {
		t.Fatal(err)
	}
	services := AppServices(rep, root)
	if len(services) != 2 {
		t.Fatalf("expected two services, got %d: %+v", len(services), services)
	}
	byName := map[string]store.Service{}
	for _, s := range services {
		byName[s.Name] = s
	}
	fe, ok := byName["frontend"]
	if !ok {
		t.Fatalf("frontend service missing: %+v", services)
	}
	be, ok := byName["backend"]
	if !ok {
		t.Fatalf("backend service missing: %+v", services)
	}
	if !fe.Public || fe.Type != "frontend" || fe.InternalPort != 0 {
		t.Fatalf("frontend must be the routed static service: %+v", fe)
	}
	if be.Public || be.Type != "backend" || be.InternalPort != 8000 || be.HealthPath != "/api/health" {
		t.Fatalf("backend must be internal with its declared port: %+v", be)
	}
	if len(fe.DependsOn) != 1 || fe.DependsOn[0] != "backend" {
		t.Fatalf("the frontend must depend on the API it is served with: %v", fe.DependsOn)
	}
	if fe.BuildRoot != "frontend" || be.BuildRoot != "backend" {
		t.Fatalf("build roots: %q %q", fe.BuildRoot, be.BuildRoot)
	}
}

func TestAppServicesNeverRoutesADatabase(t *testing.T) {
	// A backend-only repository has one public service; a worker never is.
	rep := &Report{Services: []Service{
		{Name: "worker", Path: "worker", Kind: "worker", Language: "python", StartCmd: "python worker.py"},
		{Name: "api", Path: "api", Kind: "backend", Language: "python", Server: true, Port: 8000, StartCmd: "uvicorn app:app"},
	}}
	services := AppServices(rep, ".")
	public := 0
	for _, s := range services {
		if s.Public {
			public++
			if s.Name != "api" {
				t.Fatalf("unexpected public service %q", s.Name)
			}
		}
	}
	if public != 1 {
		t.Fatalf("exactly one service must be public, got %d", public)
	}
}
