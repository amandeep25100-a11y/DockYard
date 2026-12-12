package repair

import (
	"testing"

	"github.com/dockyard/dockyard/internal/proposals"
)

func TestBuildNetworkPlanRequiresTheProjectNetwork(t *testing.T) {
	if _, _, _, err := BuildNetworkPlan("demo", NetworkName("demo")); err != nil {
		t.Fatalf("the project network was refused: %v", err)
	}
	if _, _, _, err := BuildNetworkPlan("demo", "dockyard-project-other"); err == nil {
		t.Fatal("a plan was built for a network of another project")
	}
	if _, _, _, err := BuildNetworkPlan("", "dockyard-project-"); err == nil {
		t.Fatal("a plan was built without a project")
	}
}

func TestNetworkFingerprintTracksObservedState(t *testing.T) {
	absent := NetworkFingerprint("n", "demo", false, false)
	present := NetworkFingerprint("n", "demo", true, true)
	foreign := NetworkFingerprint("n", "demo", true, false)
	if absent == present || absent == foreign || present == foreign {
		t.Fatal("different observed states produced the same fingerprint")
	}
	if absent != NetworkFingerprint("n", "demo", false, false) {
		t.Fatal("the same observed state produced different fingerprints")
	}
}

func TestPlanRefusesAChangeThatDoesNotMatchItsSymptom(t *testing.T) {
	p := proposals.Proposal{SymptomCode: "container_missing",
		ProposedChange: []byte(`{"action":"recreate_network","network":"dockyard-project-demo","project_slug":"demo"}`)}
	if _, err := Plan(p); err == nil {
		t.Fatal("an executor accepted a change it does not implement")
	}
}
