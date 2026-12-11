package worker

import (
	"context"
	"fmt"

	"github.com/dockyard/dockyard/internal/storage"
	"github.com/dockyard/dockyard/internal/store"
)

// volumeBinds resolves a service's managed volume mounts into Docker bind
// specifications.
//
// Safety rules, all enforced before a container is created:
//   - the mount path must pass the platform rules (absolute, clean, not reserved);
//   - the volume row must belong to this project;
//   - the Docker volume must exist and carry labels naming this instance, this
//     project and this row.
//
// A missing or unlabelled Docker volume is an error, never a reason to create an
// empty one: recreating it would silently present an empty directory where the
// application expects its data.
func (w *Worker) volumeBinds(ctx context.Context, projectID string, cfg store.BuildConfig) ([]string, error) {
	if len(cfg.Volumes) == 0 {
		return nil, nil
	}
	mounts := make([]storage.Mount, 0, len(cfg.Volumes))
	for _, m := range cfg.Volumes {
		mounts = append(mounts, storage.Mount{VolumeID: m.VolumeID, MountPath: m.MountPath, ReadOnly: m.ReadOnly})
	}
	if err := storage.ValidateMounts(mounts); err != nil {
		return nil, fmt.Errorf("invalid volume mount: %w", err)
	}
	instance, err := w.st.InstanceID(ctx)
	if err != nil {
		return nil, fmt.Errorf("could not read the instance identity: %w", err)
	}
	binds := make([]string, 0, len(cfg.Volumes))
	for _, m := range cfg.Volumes {
		vol, err := w.st.ManagedVolumeForProject(ctx, projectID, m.VolumeID)
		if err != nil {
			return nil, fmt.Errorf("volume %s is not available in this project", m.VolumeID)
		}
		if vol.Status != "active" {
			return nil, fmt.Errorf("volume %q is %s and cannot be mounted", vol.Name, vol.Status)
		}
		info, err := w.dk.InspectVolume(ctx, vol.DockerName)
		if err != nil {
			return nil, fmt.Errorf("volume %q is missing from Docker; refusing to start with an empty volume", vol.Name)
		}
		if info.Labels[storage.LabelInstance] != instance ||
			info.Labels[storage.LabelProject] != projectID ||
			info.Labels[storage.LabelVolume] != vol.ID {
			return nil, fmt.Errorf("volume %q is not owned by this Dockyard instance", vol.Name)
		}
		bind := vol.DockerName + ":" + m.MountPath
		if m.ReadOnly {
			bind += ":ro"
		}
		binds = append(binds, bind)
		_ = w.st.TouchVolumeAttached(ctx, vol.ID)
	}
	return binds, nil
}
