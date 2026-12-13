package cache

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dockyard/dockyard/internal/docker"
)

func sample() *docker.DiskUsage {
	return &docker.DiskUsage{
		BuildCache: []docker.BuildCacheRecord{
			{ID: "a", Type: "regular", InUse: true, Size: 100, LastUsedAt: "2026-01-02T00:00:00Z"},
			{ID: "b", Type: "regular", Size: 200, UsageCount: 2, LastUsedAt: "2026-01-01T00:00:00Z"},
			{ID: "c", Type: "source.local", Size: 300, Shared: true, LastUsedAt: "2026-01-03T00:00:00Z"},
			{ID: "d", Type: "regular", Size: 400},
		},
		Images:     []docker.DiskImage{{ID: "img1"}},
		Containers: []docker.ContainerSummary{{ID: "c1"}},
		Volumes:    []docker.VolumeInfo{{Name: "v1"}},
	}
}

func TestMeasureCountsEngineFields(t *testing.T) {
	inv := Measure(sample())
	if !inv.Available {
		t.Fatal("inventory should be available")
	}
	if inv.Records != 4 || inv.TotalBytes != 1000 {
		t.Fatalf("records/total = %d/%d", inv.Records, inv.TotalBytes)
	}
	if inv.InUseRecords != 1 || inv.ReclaimableBytes != 900 {
		t.Fatalf("in-use/reclaimable = %d/%d", inv.InUseRecords, inv.ReclaimableBytes)
	}
	if inv.SharedRecords != 1 {
		t.Fatalf("shared = %d", inv.SharedRecords)
	}
	// Record d has no LastUsedAt and must be counted as unknown, not as recent.
	if inv.UnknownLastUsed != 1 {
		t.Fatalf("unknown last used = %d", inv.UnknownLastUsed)
	}
	if inv.OldestLastUsed == nil || inv.OldestLastUsed.Format(time.RFC3339) != "2026-01-01T00:00:00Z" {
		t.Fatalf("oldest = %v", inv.OldestLastUsed)
	}
}

func TestMeasureOnUnavailableEngineDoesNotFabricate(t *testing.T) {
	inv := Measure(nil)
	if inv.Available {
		t.Fatal("a missing document must not be reported as an available measurement")
	}
	if inv.TotalBytes != 0 || inv.Records != 0 {
		t.Fatalf("fabricated numbers: %+v", inv)
	}
}

func TestPlanProtectsInUseRecordsAndReportsNoOwnership(t *testing.T) {
	plan := BuildPlan(sample(), 0, 0, 2)
	if plan.ProjectScoped {
		t.Fatal("cache must not be described as project-scoped")
	}
	if plan.Ownership == "" {
		t.Fatal("the plan must state the ownership limitation")
	}
	if plan.ProtectedInUse != 1 {
		t.Fatalf("protected = %d", plan.ProtectedInUse)
	}
	if plan.EligibleRecords != 3 || plan.EligibleBytes != 900 {
		t.Fatalf("eligible = %d/%d", plan.EligibleRecords, plan.EligibleBytes)
	}
	if len(plan.Records) != 2 || !plan.Truncated {
		t.Fatalf("preview limit not applied: %d truncated=%v", len(plan.Records), plan.Truncated)
	}
	for _, r := range plan.Records {
		if r.ID == "a" {
			t.Fatal("an in-use record appeared in the eligible preview")
		}
	}
	// Newest first.
	if plan.Records[0].ID != "c" {
		t.Fatalf("preview is not ordered by last use: first=%s", plan.Records[0].ID)
	}
}

type fakeEngine struct {
	df        *docker.DiskUsage
	pruneErr  error
	dfErr     error
	dfCalls   int
	keep      int64
	all       bool
	pruneCall int
	after     *docker.DiskUsage
}

func (f *fakeEngine) DiskUsage(ctx context.Context) (*docker.DiskUsage, error) {
	f.dfCalls++
	if f.dfErr != nil {
		return nil, f.dfErr
	}
	if f.dfCalls > 1 && f.after != nil {
		return f.after, nil
	}
	return f.df, nil
}

func (f *fakeEngine) PruneBuildCache(ctx context.Context, keepStorage int64, all bool) (*docker.BuildPruneReport, error) {
	f.pruneCall++
	f.keep, f.all = keepStorage, all
	if f.pruneErr != nil {
		return nil, f.pruneErr
	}
	return &docker.BuildPruneReport{SpaceReclaimed: 900, CachesDeleted: []string{"b", "c", "d"}}, nil
}

func TestExecuteMeasuresBeforeAndAfterAndNeverPrunesEverything(t *testing.T) {
	after := sample()
	after.BuildCache = after.BuildCache[:1] // only the in-use record remains
	f := &fakeEngine{df: sample(), after: after}
	res := Execute(context.Background(), f, 4096, 900)
	if f.pruneCall != 1 {
		t.Fatalf("prune calls = %d", f.pruneCall)
	}
	if f.all {
		t.Fatal("reclamation asked the engine to prune all cache, including records in use")
	}
	if f.keep != 4096 {
		t.Fatalf("keep budget not passed to the engine: %d", f.keep)
	}
	if res.Status != StatusSucceeded {
		t.Fatalf("status = %s (%s)", res.Status, res.Error)
	}
	if res.ReclaimedBytes != 900 {
		t.Fatalf("reclaimed = %d, want 900 measured from before/after", res.ReclaimedBytes)
	}
	if !res.VolumesIntact || !res.ContainersIntact || !res.ImagesIntact {
		t.Fatalf("protected resources reported as changed: %+v", res)
	}
}

func TestExecuteRefusesWhenNothingIsEligible(t *testing.T) {
	df := sample()
	df.BuildCache = df.BuildCache[:1] // the only record is in use
	f := &fakeEngine{df: df}
	res := Execute(context.Background(), f, 0, 0)
	if f.pruneCall != 0 {
		t.Fatal("the engine was asked to prune with nothing eligible")
	}
	if !res.NoEligibleCache || res.Status != StatusSucceeded || res.Executed {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestExecuteDoesNotReportSuccessWhenVerificationFails(t *testing.T) {
	after := sample()
	after.Volumes = []docker.VolumeInfo{} // a volume disappeared
	f := &fakeEngine{df: sample(), after: after}
	res := Execute(context.Background(), f, 0, 0)
	if res.Status != StatusVerificationFailed {
		t.Fatalf("status = %s", res.Status)
	}
	if res.VolumesIntact {
		t.Fatal("a lost volume was reported as intact")
	}
}

func TestExecuteDoesNotReportSuccessWhenTheSecondInventoryFails(t *testing.T) {
	f := &fakeEngine{df: sample(), pruneErr: errors.New("daemon went away")}
	res := Execute(context.Background(), f, 0, 0)
	if res.Status != StatusFailed || res.ReclaimedBytes != 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestExecuteFailsClosedWhenTheEngineIsUnavailable(t *testing.T) {
	f := &fakeEngine{dfErr: errors.New("no socket")}
	res := Execute(context.Background(), f, 0, 0)
	if res.Status != StatusFailed || res.Executed {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.BeforeInventoryError == "" {
		t.Fatal("the inventory error was not recorded")
	}
}
