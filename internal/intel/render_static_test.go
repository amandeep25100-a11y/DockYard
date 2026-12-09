package intel

import (
	"strings"
	"testing"

	"github.com/dockyard/dockyard/internal/store"
)

// A generated static service must be servable under Dockyard's container
// restrictions: read-only root filesystem and every capability dropped. The
// stock nginx image cannot do that (it needs a writable cache directory and
// root to chown it), which made every static deployment candidate exit before
// its health probe. This test pins the configuration that fixes it.
func TestStaticImageServesAsUnprivilegedNginx(t *testing.T) {
	svc := Service{Language: "static", Kind: "static", Path: "frontend", Server: true, Port: StaticPort}
	body := RenderSingle(svc, 8080)

	for _, want := range []string{
		"FROM nginx:1.27-alpine",
		// The build context is the service directory, so the COPY source must be
		// relative to it. `COPY frontend/ ...` would be a missing path.
		"COPY ./ /usr/share/nginx/html/",
		"listen 80;",
		"client_body_temp_path /tmp/client_temp;",
		"pid /tmp/nginx.pid;",
		"EXPOSE 80",
		"USER 101",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("generated static Dockerfile is missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "EXPOSE 8080") {
		t.Errorf("static image must not advertise a port it does not listen on:\n%s", body)
	}
	if strings.Contains(body, "user nginx;") || strings.Contains(body, "user root;") {
		t.Errorf("static image must not switch users at runtime:\n%s", body)
	}
}

func TestStaticPlanUsesContainerPort80(t *testing.T) {
	rep := &Report{
		Mode:    ModeSingle,
		Port:    StaticPort,
		Primary: &Service{Language: "static", Kind: "static", Path: "", Server: true, Port: StaticPort},
	}
	plan, err := rep.Plan(t.TempDir(), store.BuildConfig{Port: 8080})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Port != StaticPort {
		t.Fatalf("a static service must keep its container port at %d, got %d", StaticPort, plan.Port)
	}
}
