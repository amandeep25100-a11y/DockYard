package compose

import (
	"strings"
	"testing"
)

const safeFile = `
version: "3.9"
services:
  db:
    image: postgres:16-alpine
    environment:
      POSTGRES_USER: app
      POSTGRES_PASSWORD: secret
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U app"]
  backend:
    build:
      context: ./backend
      dockerfile: Dockerfile
    environment:
      - DATABASE_URL=postgres://app@db:5432/app
      - CACHE_URL=redis://cache:6379
    depends_on:
      - db
    ports:
      - "8000:8000"
    healthcheck:
      test: ["CMD", "curl", "-f", "http://localhost:8000/api/health"]
  worker:
    build: ./worker
    command: python worker.py
    depends_on:
      db: {condition: service_healthy}
  cache:
    image: redis:7-alpine
`

func TestParsesSafeSubset(t *testing.T) {
	res, err := Parse(safeFile)
	if err != nil {
		t.Fatal(err)
	}
	if res.Rejected() {
		t.Fatalf("safe file rejected: %v", res.RejectionReasons())
	}
	if len(res.Services) != 4 {
		t.Fatalf("expected 4 services, got %d", len(res.Services))
	}
	byName := map[string]Service{}
	for _, s := range res.Services {
		byName[s.Name] = s
	}
	if got := byName["backend"].BuildRoot; got != "backend" {
		t.Fatalf("build context = %q", got)
	}
	if got := byName["backend"].Dockerfile; got != "Dockerfile" {
		t.Fatalf("dockerfile = %q", got)
	}
	if got := byName["backend"].HealthPath; got != "/api/health" {
		t.Fatalf("health path = %q", got)
	}
	if got := byName["backend"].Ports; len(got) != 1 || got[0] != 8000 {
		t.Fatalf("ports = %v", got)
	}
	if got := strings.Join(byName["backend"].Environment, ","); got != "CACHE_URL,DATABASE_URL" {
		t.Fatalf("environment names = %q", got)
	}
	if got := strings.Join(byName["worker"].DependsOn, ","); got != "db" {
		t.Fatalf("worker depends_on = %q", got)
	}

	services := res.Convert()
	if len(services) != 4 {
		t.Fatalf("converted %d services", len(services))
	}
	// Only the service that publishes a port is routed publicly.
	public := 0
	for _, s := range services {
		if s.Public {
			public++
			if s.Name != "backend" {
				t.Fatalf("unexpected public service %q", s.Name)
			}
		}
	}
	if public != 1 {
		t.Fatalf("exactly one service must be public, got %d", public)
	}
	byServiceName := map[string]struct {
		Type   string
		Public bool
	}{}
	for _, s := range services {
		byServiceName[s.Name] = struct {
			Type   string
			Public bool
		}{s.Type, s.Public}
	}
	if got := byServiceName["db"]; got.Type != "database" || got.Public {
		t.Fatalf("postgres service = %+v, want type database and not public", got)
	}
	if got := byServiceName["cache"]; got.Type != "cache" || got.Public {
		t.Fatalf("redis service = %+v, want type cache and not public", got)
	}
	if got := byServiceName["worker"]; got.Type != "worker" || got.Public {
		t.Fatalf("worker service = %+v, want type worker and not public", got)
	}
}

func TestRejectsUnsafeConfigurations(t *testing.T) {
	cases := map[string]string{
		"privileged": `services:
  app:
    image: alpine
    privileged: true
`,
		"host network": `services:
  app:
    image: alpine
    network_mode: host
`,
		"docker socket": `services:
  app:
    image: alpine
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
`,
		"host mount": `services:
  app:
    image: alpine
    volumes:
      - /etc:/host-etc
`,
		"capabilities": `services:
  app:
    image: alpine
    cap_add:
      - SYS_ADMIN
`,
		"devices": `services:
  app:
    image: alpine
    devices:
      - /dev/kvm
`,
	}
	for name, src := range cases {
		res, err := Parse(src)
		if err != nil {
			t.Fatalf("%s: parse error: %v", name, err)
		}
		if !res.Rejected() {
			t.Fatalf("%s: expected rejection, got %+v", name, res.Diagnostics)
		}
		if len(res.Convert()) != 0 {
			t.Fatalf("%s: a rejected file must import nothing", name)
		}
		if len(res.RejectionReasons()) == 0 {
			t.Fatalf("%s: rejection must explain itself", name)
		}
	}
}

func TestReportsUnknownAndUnsupportedKeys(t *testing.T) {
	res, err := Parse(`services:
  app:
    image: alpine
    made_up_option: 1
    deploy:
      replicas: 3
`)
	if err != nil {
		t.Fatal(err)
	}
	if res.Rejected() {
		t.Fatal("unknown options must warn, not reject")
	}
	if len(res.Diagnostics) < 2 {
		t.Fatalf("expected diagnostics for unknown and unsupported keys, got %+v", res.Diagnostics)
	}
}

func TestDependencyOutsideFileIsRejected(t *testing.T) {
	res, err := Parse(`services:
  app:
    image: alpine
    depends_on:
      - missing
`)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Rejected() {
		t.Fatal("a dependency the file does not define must be rejected")
	}
}

func TestSyntaxErrorsAreNamed(t *testing.T) {
	if _, err := Parse("services:\n\tapp: {}\n"); err == nil {
		t.Fatal("tabs must be refused")
	}
	if _, err := Parse("not-a-service"); err == nil {
		t.Fatal("a file without a services mapping must be refused")
	}
}
