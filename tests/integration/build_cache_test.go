package integration

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/dockyard/dockyard/internal/cache"
	"github.com/dockyard/dockyard/internal/docker"
)

// The build-cache inventory must come from the engine and must protect records
// the engine reports as in use. This test creates a real cache record with a
// real build, finds it in /system/df, and checks that it is accounted for and
// never offered as eligible while it is in use.
//
// It does not prune the host cache. A destructive prune is exercised only by the
// unit tests with a fake engine and by the documented procedure on a disposable
// host; removing the developer's shared cache would not be a safe test.
func TestBuildCacheInventoryUsesRealEngineData(t *testing.T) {
	dk := dockerClient(t)
	ctx := context.Background()

	before, err := dk.DiskUsage(ctx)
	if err != nil {
		t.Fatalf("disk usage: %v", err)
	}
	beforeInv := cache.Measure(before)
	if !beforeInv.Available {
		t.Fatal("a reachable engine must produce an available inventory")
	}

	ns := strconv.FormatInt(time.Now().UnixNano(), 10)
	image := "dockyard/cache-itest:" + ns
	dir := t.TempDir()
	dockerfile := "FROM alpine:3.20\nRUN echo cache-itest-" + ns + " > /marker\n"
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0o644); err != nil {
		t.Fatalf("write Dockerfile: %v", err)
	}
	ensureImage(t, "alpine:3.20")
	dockerRun(t, "build", "-q", "-t", image, dir)
	t.Cleanup(func() {
		_ = exec.Command("docker", "image", "rm", "-f", image).Run()
	})

	after, err := dk.DiskUsage(ctx)
	if err != nil {
		t.Fatalf("disk usage after build: %v", err)
	}
	afterInv := cache.Measure(after)
	if afterInv.Records <= beforeInv.Records {
		t.Fatalf("the build added no cache record (%d → %d); the inventory is not reading real records",
			beforeInv.Records, afterInv.Records)
	}

	known := map[string]bool{}
	for _, r := range before.BuildCache {
		known[r.ID] = true
	}
	newRecords := 0
	var newInUse []docker.BuildCacheRecord
	for _, r := range after.BuildCache {
		if known[r.ID] {
			continue
		}
		newRecords++
		if r.InUse {
			newInUse = append(newInUse, r)
		}
	}
	if newRecords == 0 {
		t.Fatal("the new build produced no new cache record")
	}

	// The inventory total is the record sum of the same document, so every new
	// record must be accounted for exactly.
	var newBytes int64
	for _, r := range after.BuildCache {
		if !known[r.ID] {
			newBytes += r.Size
		}
	}
	if got := afterInv.TotalBytes - beforeInv.TotalBytes; got != newBytes {
		t.Fatalf("inventory total moved by %d bytes but new records sum to %d", got, newBytes)
	}

	// Records the engine says are in use must never be offered for pruning.
	plan := cache.BuildPlan(after, 0, 0, 0)
	eligible := map[string]bool{}
	for _, r := range plan.Records {
		eligible[r.ID] = true
	}
	if plan.ProtectedInUse != afterInv.InUseRecords {
		t.Fatalf("plan protects %d records but the engine reports %d in use",
			plan.ProtectedInUse, afterInv.InUseRecords)
	}
	if len(newInUse) > 0 {
		for _, r := range newInUse {
			if eligible[r.ID] {
				t.Fatalf("an in-use cache record (%s) was offered as eligible", r.ID)
			}
		}
	}
	// The plan must never claim project ownership.
	if plan.ProjectScoped {
		t.Fatal("cache was reported as project-scoped")
	}

	// Inventory calls must not change volumes.
	if len(before.Volumes) != len(after.Volumes) {
		t.Fatalf("volume count changed during an inventory call: %d → %d", len(before.Volumes), len(after.Volumes))
	}
}

// A reclamation attempt is recorded before the engine runs and completed with
// the measured result, so an interrupted run is visible instead of missing.
func TestCacheReclaimRecordLifecycle(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	id, err := st.StartCacheReclaim(ctx, "", "", "itest@example.invalid",
		64<<20, 1<<30, 4096, 2, 4096, 1)
	if err != nil {
		t.Fatalf("start reclaim: %v", err)
	}
	t.Cleanup(func() {
		_, _ = st.Pool().Exec(context.Background(), `DELETE FROM cache_reclaims WHERE id=$1`, id)
	})
	running, err := st.CacheReclaim(ctx, id)
	if err != nil {
		t.Fatalf("read running reclaim: %v", err)
	}
	if running.Status != "running" || running.FinishedAt != nil {
		t.Fatalf("a started reclaim is not visible as running: %+v", running)
	}
	if err := st.FinishCacheReclaim(ctx, id, "succeeded", 4096, 1024, 3072, "",
		map[string]any{"volumes_intact": true}); err != nil {
		t.Fatalf("finish reclaim: %v", err)
	}
	done, err := st.CacheReclaim(ctx, id)
	if err != nil {
		t.Fatalf("read finished reclaim: %v", err)
	}
	if done.Status != "succeeded" || done.ReclaimedBytes == nil || *done.ReclaimedBytes != 3072 {
		t.Fatalf("measured result not stored: %+v", done)
	}
	list, err := st.CacheReclaims(ctx, 5)
	if err != nil || len(list) == 0 || list[0].ID != id {
		t.Fatalf("reclaim history: %v %+v", err, list)
	}
}
