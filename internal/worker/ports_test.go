package worker

import (
	"testing"

	"github.com/dockyard/dockyard/internal/docker"
)

// publishedPort is the only bridge between the container port a service
// listens on and the loopback port Dockyard probes and the edge forwards to.
// A wrong key here is a silent connection refusal, so it is pinned by a test.
func TestPublishedPortFollowsInternalPort(t *testing.T) {
	insp := &docker.Inspection{}
	insp.NetworkSettings.Ports = map[string][]docker.PortBinding{
		"80/tcp":   {{HostIP: "127.0.0.1", HostPort: "32768"}},
		"8000/tcp": {{HostIP: "127.0.0.1", HostPort: "32769"}},
	}
	if got := publishedPort(insp, 80); got != 32768 {
		t.Fatalf("port 80 must resolve to its own binding, got %d", got)
	}
	if got := publishedPort(insp, 8000); got != 32769 {
		t.Fatalf("port 8000 must resolve to its own binding, got %d", got)
	}
	if got := publishedPort(insp, 8080); got != 0 {
		t.Fatalf("an unmapped container port must not resolve to another service's port, got %d", got)
	}
}

func TestPublishedPortRefusesEmptyBinding(t *testing.T) {
	insp := &docker.Inspection{}
	insp.NetworkSettings.Ports = map[string][]docker.PortBinding{
		"80/tcp": {{HostIP: "127.0.0.1", HostPort: ""}},
	}
	if got := publishedPort(insp, 80); got != 0 {
		t.Fatalf("an unassigned host port must not be treated as published, got %d", got)
	}
}
