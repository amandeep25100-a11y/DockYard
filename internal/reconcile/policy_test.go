package reconcile

import "testing"

// The policy table must be internally consistent: every automatic claim needs
// an executor, and no stateful change may be classified as automatic.
func TestPolicyTableIsConsistent(t *testing.T) {
	if err := Validate(); err != nil {
		t.Fatalf("policy table invalid: %v", err)
	}
	codes := Codes()
	if len(codes) < 20 {
		t.Fatalf("only %d codes; the taxonomy is incomplete", len(codes))
	}
}

func TestUnknownCodeIsNeverRepaired(t *testing.T) {
	d := Decide(Code("something_new"))
	if d.Automatic || d.NeedsApproval {
		t.Fatalf("an unknown code was given a repair permission: %+v", d)
	}
	if !d.Manual {
		t.Fatalf("an unknown code is not manual-only: %+v", d)
	}
	if d.Recommended == "" {
		t.Fatal("an unknown code has no recommendation for the operator")
	}
}

func TestDestructiveCodesAreManualOnly(t *testing.T) {
	for _, code := range []Code{VolumeMissing, VolumeOrphan, VolumeMismatch, ContainerDuplicate,
		ContainerWrongImage, ContainerWrongNetwork, DeploymentStalled, JobLeaseExpired} {
		d := Decide(code)
		if d.Automatic || d.NeedsApproval {
			t.Fatalf("%s may be repaired without a person: %+v", code, d)
		}
		if d.Action == ActionDeleteVolume || d.Action == ActionReplaceVolume {
			if !d.Manual {
				t.Fatalf("%s can destroy data and is not manual-only", code)
			}
		}
	}
}

func TestAutomaticCodesHaveExecutors(t *testing.T) {
	for _, code := range Codes() {
		d := Decide(code)
		if d.Automatic && !Executor(d.Action) {
			t.Fatalf("%s is automatic with action %q but no executor exists", code, d.Action)
		}
	}
}

func TestSafeAutomaticSetIsSmall(t *testing.T) {
	// A wide automatic set is a sign that the policy drifted. The current set is
	// exactly the three actions the worker can verify by re-observation.
	want := map[Code]bool{RouteStale: true, ContainerRetired: true, RouteUnbound: true}
	for _, code := range Codes() {
		d := Decide(code)
		if d.Automatic && !want[code] {
			t.Fatalf("%s became automatic; review that change against the policy", code)
		}
		if want[code] && !d.Automatic {
			t.Fatalf("%s must stay automatic", code)
		}
	}
}
