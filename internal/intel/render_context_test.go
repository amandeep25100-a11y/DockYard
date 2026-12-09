package intel

import (
	"strings"
	"testing"

	"github.com/dockyard/dockyard/internal/store"
)

// TestGeneratedDockerfileIsContextRelative is the regression test for the
// original failure: a repository whose only application lives in `frontend/`
// generated `COPY frontend/package.json` while the build context was already
// `frontend/`, so Docker reported `missing_source_file`.
func TestGeneratedDockerfileIsContextRelative(t *testing.T) {
	cases := []struct {
		name string
		svc  Service
	}{
		{
			name: "node with a lockfile",
			svc: Service{Language: "node", Kind: "fullstack", Path: "frontend", Server: true,
				InstallCmd: "npm ci", BuildCmd: "npm run build", StartCmd: "next start",
				Lockfile: "frontend/package-lock.json", Manifest: "frontend/package.json", Port: 3000},
		},
		{
			name: "python",
			svc: Service{Language: "python", Kind: "backend", Path: "backend", Server: true,
				InstallCmd: "pip install -r requirements.txt", StartCmd: "uvicorn app:app --port $PORT",
				Manifest: "backend/requirements.txt", Port: 8000},
		},
		{
			name: "static",
			svc:  Service{Language: "static", Kind: "static", Path: "site", Server: true, Port: StaticPort},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := RenderSingle(tc.svc, 3000)
			for _, line := range strings.Split(body, "\n") {
				trimmed := strings.TrimSpace(line)
				if !strings.HasPrefix(trimmed, "COPY ") {
					continue
				}
				for _, field := range strings.Fields(trimmed) {
					// The context is the service directory itself; naming it
					// again asks Docker for a path the context cannot hold.
					if strings.HasPrefix(field, tc.svc.Path+"/") || field == tc.svc.Path {
						t.Fatalf("COPY names the build context again: %q\n%s", trimmed, body)
					}
				}
			}
			if tc.svc.Lockfile != "" && !strings.Contains(body, "COPY package-lock.json ./package-lock.json") {
				t.Fatalf("the lockfile must be copied by its base name:\n%s", body)
			}
		})
	}
}

// A plan for a nested service must build from that service's directory, and the
// generated body must agree with it.
func TestNestedServicePlanAgreesWithItsContext(t *testing.T) {
	rep := &Report{
		Mode: ModeSingle, Port: 3000, BuildRoot: "frontend",
		Primary: &Service{Language: "node", Kind: "fullstack", Path: "frontend", Server: true,
			InstallCmd: "npm install", StartCmd: "next start", Manifest: "frontend/package.json"},
	}
	root := t.TempDir()
	plan, err := rep.Plan(root, store.BuildConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Generated {
		t.Fatal("expected generated configuration")
	}
	if !strings.HasSuffix(plan.ContextDir, "/frontend") {
		t.Fatalf("context should be the service directory, got %q", plan.ContextDir)
	}
	if strings.Contains(plan.Body, "COPY frontend/") {
		t.Fatalf("generated body repeats the context directory:\n%s", plan.Body)
	}
}
