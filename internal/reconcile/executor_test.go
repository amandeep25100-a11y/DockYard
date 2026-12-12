package reconcile

import "testing"

// An approval-required action may only be offered to an operator when a
// verified executor exists. A policy that names an action without an executor
// must stay manual in practice, and this test records which actions exist.
func TestExecutorCoverage(t *testing.T) {
	if !Executor(ActionRecreateNetwork) {
		t.Fatal("network recreation has a verified executor but is reported as missing")
	}
	for _, missing := range []Action{ActionRecreateContainer, ActionRestartContainer,
		ActionRetargetRoute, ActionReattachVolume} {
		if Executor(missing) {
			t.Fatalf("%q is reported as executable but has no verified executor", missing)
		}
	}
}

// Network drift is detection only. It must never be automatic, and a missing
// network must require approval before anything is created.
func TestNetworkCodesNeedApprovalOrManualReview(t *testing.T) {
	missing := Decide(NetworkMissing)
	if missing.Automatic || !missing.NeedsApproval {
		t.Fatalf("network_missing policy = %+v", missing)
	}
	if !Executor(missing.Action) {
		t.Fatalf("network_missing names action %q with no executor", missing.Action)
	}
	mismatch := Decide(NetworkMismatch)
	if !mismatch.Manual || mismatch.NeedsApproval || mismatch.Automatic {
		t.Fatalf("network_mismatch policy = %+v", mismatch)
	}
}
