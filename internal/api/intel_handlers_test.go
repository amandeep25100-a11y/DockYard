package api

import (
	"testing"

	"github.com/dockyard/dockyard/internal/state"
	"github.com/dockyard/dockyard/internal/store"
)

// TestRecoveryFor covers the operator-facing recovery status. The failed
// deployment record is never rewritten when an approved repair queues a new
// deployment, so a verified follow-up must be reported as recovered.
func TestRecoveryFor(t *testing.T) {
	followUp := "11111111-1111-1111-1111-111111111111"
	cases := []struct {
		name string
		dep  store.Deployment
		rows []remediationView
		want string
	}{
		{
			name: "failed deployment with a verified follow-up is recovered",
			dep:  store.Deployment{State: string(state.Failed)},
			rows: []remediationView{{RemediationRow: store.RemediationRow{
				Status: "verified", ResolvedDeploymentID: &followUp,
			}}},
			want: "recovered",
		},
		{
			name: "a verified in-place repair does not make a failed deployment recovered",
			dep:  store.Deployment{State: string(state.Failed)},
			rows: []remediationView{{RemediationRow: store.RemediationRow{Status: "verified"}}},
			want: "manual_intervention",
		},
		{
			name: "failed deployment with a pending proposal awaits approval",
			dep:  store.Deployment{State: string(state.Failed)},
			rows: []remediationView{{RemediationRow: store.RemediationRow{
				Status: "proposed", RequiresApproval: true,
			}}},
			want: "awaiting_approval",
		},
		{
			name: "failed deployment with a rejected proposal needs a person",
			dep:  store.Deployment{State: string(state.Failed)},
			rows: []remediationView{{RemediationRow: store.RemediationRow{Status: "rejected"}}},
			want: "manual_intervention",
		},
		{
			name: "failed deployment with no repair needs a person",
			dep:  store.Deployment{State: string(state.Failed)},
			want: "manual_intervention",
		},
		{
			name: "running deployment with a verified repair is recovered",
			dep:  store.Deployment{State: string(state.Running)},
			rows: []remediationView{{RemediationRow: store.RemediationRow{Status: "verified"}}},
			want: "recovered",
		},
		{
			name: "running deployment without repairs is healthy",
			dep:  store.Deployment{State: string(state.Running)},
			want: "none",
		},
		{
			name: "diagnosing deployment is reported as diagnosing",
			dep:  store.Deployment{State: string(state.Diagnosing)},
			want: "diagnosing",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := recoveryFor(tc.dep, tc.rows)
			if got.Status != tc.want {
				t.Fatalf("status = %q, want %q (label %q, detail %q)", got.Status, tc.want, got.Label, got.Detail)
			}
			if got.Label == "" || got.Detail == "" {
				t.Fatalf("recovery view must explain itself: %+v", got)
			}
		})
	}
}
