package integration

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/dockyard/dockyard/internal/config"
	"github.com/dockyard/dockyard/internal/docker"
	"github.com/dockyard/dockyard/internal/storage"
	"github.com/dockyard/dockyard/internal/store"
	"github.com/dockyard/dockyard/internal/worker"
)

// Reconciliation against a real Docker engine and a real PostgreSQL database.
// These tests prove the two rules that protect data: a missing volume is
// reported rather than replaced, and repeating the pass changes nothing.

func reconcileWorker(t *testing.T, st *store.Store, dk *docker.Client) *worker.Worker {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return worker.New(cfg, st, dk, log)
}

func volumeLabels(instance, projectID, volumeID string) map[string]string {
	return map[string]string{
		storage.LabelManaged:  "true",
		storage.LabelInstance: instance,
		storage.LabelProject:  projectID,
		storage.LabelVolume:   volumeID,
		storage.LabelRole:     storage.RoleAppData,
	}
}

func openDriftCount(t *testing.T, st *store.Store, kind, resource string) int {
	t.Helper()
	var n int
	if err := st.Pool().QueryRow(context.Background(),
		`SELECT count(*) FROM drift_reports WHERE kind=$1 AND resolved_at IS NULL AND detail->>'resource'=$2`,
		kind, resource).Scan(&n); err != nil {
		t.Fatalf("count drift: %v", err)
	}
	return n
}

func TestReconcileVolumesReportsMissingVolumeAndIsIdempotent(t *testing.T) {
	st := openStore(t)
	dk := dockerClient(t)
	ctx := context.Background()
	w := reconcileWorker(t, st, dk)

	ns := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	owner, org := user(t, st, ns, "rec")
	p := project(t, st, org, owner, ns, "rec")

	instance, err := st.InstanceID(ctx)
	if err != nil {
		t.Fatalf("instance id: %v", err)
	}
	id := store.NewID()
	name := "data"
	dockerName := storage.DockerName(p.Slug, name)
	labels := volumeLabels(instance, p.ID, id)

	if _, err := st.CreateManagedVolume(ctx, store.ManagedVolume{
		ID: id, ProjectID: p.ID, Name: name, DockerName: dockerName, Labels: labels,
	}); err != nil {
		t.Fatalf("record volume: %v", err)
	}
	if _, err := dk.CreateVolume(ctx, dockerName, labels); err != nil {
		t.Fatalf("create docker volume: %v", err)
	}
	defer func() {
		_ = dk.RemoveVolume(ctx, dockerName, false)
		_, _ = st.Pool().Exec(ctx, `DELETE FROM drift_reports WHERE detail->>'resource'=$1`, dockerName)
	}()

	// A healthy pass finds the volume and reports nothing.
	run := w.ReconcileOnce(ctx)
	if !run.OK {
		t.Fatalf("reconcile failed: %s", run.Error)
	}
	if run.VolumesChecked < 1 {
		t.Fatalf("volumes checked = %d, want at least 1", run.VolumesChecked)
	}
	if run.VolumesMissing != 0 {
		t.Fatalf("missing = %d on a healthy volume", run.VolumesMissing)
	}
	if n := openDriftCount(t, st, "volume_missing", dockerName); n != 0 {
		t.Fatalf("%d open volume_missing reports on a healthy volume", n)
	}

	// Remove the Docker volume behind Dockyard's back.
	if err := dk.RemoveVolume(ctx, dockerName, false); err != nil {
		t.Fatalf("remove docker volume: %v", err)
	}
	run = w.ReconcileOnce(ctx)
	if run.VolumesMissing < 1 {
		t.Fatalf("missing = %d after deleting the volume", run.VolumesMissing)
	}
	if n := openDriftCount(t, st, "volume_missing", dockerName); n != 1 {
		t.Fatalf("%d open volume_missing reports, want 1", n)
	}
	// The row must survive: reconciliation reports, it does not forget data.
	if _, err := st.ManagedVolumeForProject(ctx, p.ID, id); err != nil {
		t.Fatalf("volume row disappeared after reconciliation: %v", err)
	}
	// No empty replacement may be created.
	if _, err := dk.InspectVolume(ctx, dockerName); err == nil {
		t.Fatal("reconciliation created an empty replacement volume")
	}

	// Idempotence: two more passes keep one report and one row.
	w.ReconcileOnce(ctx)
	w.ReconcileOnce(ctx)
	if n := openDriftCount(t, st, "volume_missing", dockerName); n != 1 {
		t.Fatalf("%d open volume_missing reports after three passes, want 1", n)
	}

	// Restoring the volume (with its labels) resolves the report.
	if _, err := dk.CreateVolume(ctx, dockerName, labels); err != nil {
		t.Fatalf("recreate docker volume: %v", err)
	}
	run = w.ReconcileOnce(ctx)
	if run.VolumesMissing != 0 {
		t.Fatalf("missing = %d after the volume was restored", run.VolumesMissing)
	}
	if n := openDriftCount(t, st, "volume_missing", dockerName); n != 0 {
		t.Fatalf("%d open volume_missing reports after restore, want 0", n)
	}
}

func TestReconcileVolumesReportsOrphanAndMismatchWithoutDeleting(t *testing.T) {
	st := openStore(t)
	dk := dockerClient(t)
	ctx := context.Background()
	w := reconcileWorker(t, st, dk)

	ns := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	owner, org := user(t, st, ns, "rec2")
	p := project(t, st, org, owner, ns, "rec2")
	instance, err := st.InstanceID(ctx)
	if err != nil {
		t.Fatalf("instance id: %v", err)
	}

	// 1. A labelled managed volume with no database row.
	orphanName := storage.DockerName(p.Slug, "orphan")
	orphanLabels := volumeLabels(instance, p.ID, store.NewID())
	if _, err := dk.CreateVolume(ctx, orphanName, orphanLabels); err != nil {
		t.Fatalf("create orphan: %v", err)
	}
	defer func() {
		_ = dk.RemoveVolume(ctx, orphanName, false)
		_, _ = st.Pool().Exec(ctx, `DELETE FROM drift_reports WHERE detail->>'resource'=$1`, orphanName)
	}()
	w.ReconcileOnce(ctx)
	w.ReconcileOnce(ctx)
	if n := openDriftCount(t, st, "volume_orphan", orphanName); n != 1 {
		t.Fatalf("%d open volume_orphan reports, want 1", n)
	}
	if _, err := dk.InspectVolume(ctx, orphanName); err != nil {
		t.Fatal("reconciliation deleted an orphan volume; it must only report it")
	}

	// 2. A row whose Docker volume carries another installation's labels.
	id := store.NewID()
	name := "mismatch"
	mismatchName := storage.DockerName(p.Slug, name)
	good := volumeLabels(instance, p.ID, id)
	bad := volumeLabels("another-installation", p.ID, id)
	if _, err := st.CreateManagedVolume(ctx, store.ManagedVolume{
		ID: id, ProjectID: p.ID, Name: name, DockerName: mismatchName, Labels: good,
	}); err != nil {
		t.Fatalf("record volume: %v", err)
	}
	if _, err := dk.CreateVolume(ctx, mismatchName, bad); err != nil {
		t.Fatalf("create mismatched volume: %v", err)
	}
	defer func() {
		_ = dk.RemoveVolume(ctx, mismatchName, false)
		_, _ = st.Pool().Exec(ctx, `DELETE FROM drift_reports WHERE detail->>'resource'=$1`, mismatchName)
	}()
	run := w.ReconcileOnce(ctx)
	if run.VolumesMismatch < 1 {
		t.Fatalf("mismatch = %d for a volume labelled by another installation", run.VolumesMismatch)
	}
	if n := openDriftCount(t, st, "volume_mismatch", mismatchName); n != 1 {
		t.Fatalf("%d open volume_mismatch reports, want 1", n)
	}
	if _, err := dk.InspectVolume(ctx, mismatchName); err != nil {
		t.Fatal("reconciliation removed a volume it could not prove it owns")
	}
}

func TestReconcileRunRecordIsPersisted(t *testing.T) {
	st := openStore(t)
	dk := dockerClient(t)
	ctx := context.Background()
	w := reconcileWorker(t, st, dk)

	before, err := st.LastReconcileRun(ctx)
	if err != nil && err != store.ErrNotFound {
		t.Fatalf("last run: %v", err)
	}
	run := w.ReconcileOnce(ctx)
	last, err := st.LastReconcileRun(ctx)
	if err != nil {
		t.Fatalf("last run after pass: %v", err)
	}
	if last.ID == 0 || last.DurationMS < 0 || last.FinishedAt.Before(last.StartedAt) {
		t.Fatalf("recorded run looks wrong: %+v", last)
	}
	if run.StartedAt.IsZero() {
		t.Fatal("returned run has no start time")
	}
	if before.ID != 0 && last.ID < before.ID {
		t.Fatal("recorded runs are not append-only")
	}
}
