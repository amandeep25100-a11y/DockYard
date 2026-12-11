package worker

import (
	"context"
	"time"

	"github.com/dockyard/dockyard/internal/docker"
	"github.com/dockyard/dockyard/internal/storage"
	"github.com/dockyard/dockyard/internal/store"
)

// ReconcileOnce is one complete pass: containers, volumes, routes, then a
// recorded result. It is idempotent; running it twice changes nothing the
// second time because every finding is keyed by kind and resource.
func (w *Worker) ReconcileOnce(ctx context.Context) store.ReconcileRun {
	started := time.Now()
	run := store.ReconcileRun{StartedAt: started, OK: true}

	// Containers and routes: the existing pass. It repairs a stale route and
	// retires containers of finished deployments; it never deletes a volume and
	// never touches an unlabelled container.
	w.reconcile(ctx)

	checked, missing, orphan, mismatch, err := w.reconcileVolumes(ctx)
	run.VolumesChecked, run.VolumesMissing = checked, missing
	run.VolumesOrphan, run.VolumesMismatch = orphan, mismatch
	if err != nil {
		run.OK = false
		run.Error = err.Error()
		w.log.Warn("reconcile: volumes", "error", err)
	}

	if live, err := w.st.AllLiveContainers(ctx); err == nil {
		run.ContainersChecked = len(live)
	}
	if n, err := w.st.OpenDriftCount(ctx); err == nil {
		run.DriftsOpen = n
	}
	run.FinishedAt = time.Now()
	run.DurationMS = int(run.FinishedAt.Sub(run.StartedAt).Milliseconds())
	if err := w.st.RecordReconcileRun(ctx, run); err != nil {
		w.log.Warn("record reconcile run", "error", err)
	}
	if run.VolumesMissing > 0 || run.VolumesMismatch > 0 {
		w.log.Warn("reconcile found volume differences",
			"missing", run.VolumesMissing, "mismatch", run.VolumesMismatch,
			"orphan", run.VolumesOrphan)
	}
	return run
}

// reconcileVolumes compares the managed volume rows (desired) with the Docker
// volumes that carry this installation's managed label (observed).
//
// It never deletes, creates or reattaches anything. A missing volume is a data
// loss event: creating an empty replacement would hide it, so it is reported and
// left for an operator. An unexpected volume is reported, not removed.
func (w *Worker) reconcileVolumes(ctx context.Context) (checked, missing, orphan, mismatch int, err error) {
	rows, err := w.st.AllManagedVolumes(ctx)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	instance, err := w.st.InstanceID(ctx)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	vols, err := w.dk.ListVolumes(ctx, map[string]string{storage.LabelManaged: "true"})
	if err != nil {
		return 0, 0, 0, 0, err
	}
	byName := make(map[string]docker.VolumeInfo, len(vols))
	observed := make([]string, 0, len(vols))
	for _, v := range vols {
		byName[v.Name] = v
		observed = append(observed, v.Name)
	}

	known := make(map[string]bool, len(rows))
	for _, row := range rows {
		checked++
		known[row.DockerName] = true
		v, ok := byName[row.DockerName]
		if !ok {
			missing++
			_ = w.st.InsertDrift(ctx, "volume_missing", row.DockerName, map[string]any{
				"volume_id":  row.ID,
				"project_id": row.ProjectID,
				"detail":     "the Docker volume that holds this data is not on the engine; no empty replacement was created",
			})
			continue
		}
		_ = w.st.ResolveDrift(ctx, "volume_missing", row.DockerName)
		if v.Labels[storage.LabelInstance] != instance ||
			v.Labels[storage.LabelProject] != row.ProjectID ||
			v.Labels[storage.LabelVolume] != row.ID {
			mismatch++
			_ = w.st.InsertDrift(ctx, "volume_mismatch", row.DockerName, map[string]any{
				"volume_id":      row.ID,
				"project_id":     row.ProjectID,
				"instance_label": v.Labels[storage.LabelInstance],
				"project_label":  v.Labels[storage.LabelProject],
				"volume_label":   v.Labels[storage.LabelVolume],
				"detail":         "the volume labels do not prove ownership by this row; Dockyard will not mount or remove it",
			})
			continue
		}
		_ = w.st.ResolveDrift(ctx, "volume_mismatch", row.DockerName)
	}

	for name, v := range byName {
		if known[name] {
			continue
		}
		orphan++
		_ = w.st.InsertDrift(ctx, "volume_orphan", name, map[string]any{
			"labels": v.Labels,
			"detail": "a managed volume exists on the engine with no database row; it is reported, never removed automatically",
		})
	}
	// A volume that is gone can no longer be an orphan.
	_ = w.st.ResolveDriftsNotIn(ctx, "volume_orphan", observed)
	return checked, missing, orphan, mismatch, nil
}
