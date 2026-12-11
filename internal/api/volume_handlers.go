package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/dockyard/dockyard/internal/storage"
	"github.com/dockyard/dockyard/internal/store"
)

// volumeView adds the facts the UI must not invent. Docker does not report the
// size of a volume, so usage is reported as unavailable with a reason instead of
// a made-up number.
type volumeView struct {
	store.ManagedVolume
	UsageAvailable bool   `json:"usage_available"`
	UsageNote      string `json:"usage_note"`
}

func volumeViewOf(v store.ManagedVolume) volumeView {
	return volumeView{
		ManagedVolume:  v,
		UsageAvailable: false,
		UsageNote:      "Docker does not report the size of a volume; measure it on the host if you need it",
	}
}

// validateVolumeMounts checks that every mount is safe and that every volume
// belongs to the project. It is called when a service definition is written, so
// a cross-project mount is refused at configuration time as well as at deploy
// time.
func (s *Server) validateVolumeMounts(ctx context.Context, projectID, serviceID string, mounts []store.VolumeMount) error {
	if len(mounts) > 10 {
		return fmt.Errorf("a service can mount at most 10 volumes")
	}
	view := make([]storage.Mount, 0, len(mounts))
	for _, m := range mounts {
		if m.VolumeID == "" {
			return fmt.Errorf("every volume mount needs a volume_id")
		}
		view = append(view, storage.Mount{VolumeID: m.VolumeID, MountPath: m.MountPath, ReadOnly: m.ReadOnly})
	}
	if err := storage.ValidateMounts(view); err != nil {
		return err
	}
	for _, m := range mounts {
		if _, err := s.St.ManagedVolumeForProject(ctx, projectID, m.VolumeID); err != nil {
			return fmt.Errorf("volume %s is not available in this project", m.VolumeID)
		}
		if m.ReadOnly {
			continue
		}
		writers, err := s.St.VolumeWriters(ctx, projectID, m.VolumeID, serviceID)
		if err != nil {
			return err
		}
		if len(writers) > 0 {
			return fmt.Errorf("volume %s is already mounted read-write by %s; two services must not write to the same volume",
				m.VolumeID, strings.Join(writers, ", "))
		}
	}
	return nil
}

func (s *Server) listProjectVolumes(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.project(w, r)
	if !ok {
		return
	}
	vols, err := s.St.ManagedVolumes(r.Context(), p.ID)
	if err != nil {
		serverErr(w, s.Log, "list managed volumes", err)
		return
	}
	out := make([]volumeView, 0, len(vols))
	for _, v := range vols {
		out = append(out, volumeViewOf(v))
	}
	writeJSON(w, http.StatusOK, map[string]any{"volumes": out})
}

func (s *Server) getVolume(w http.ResponseWriter, r *http.Request) {
	orgID, _, err := s.orgFor(r)
	if err != nil {
		forbidden(w, "forbidden", "no workspace available for this account")
		return
	}
	v, err := s.St.ManagedVolume(r.Context(), orgID, r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		notFound(w, "volume_not_found", "no such volume")
		return
	}
	if err != nil {
		serverErr(w, s.Log, "load managed volume", err)
		return
	}
	writeJSON(w, http.StatusOK, volumeViewOf(v))
}

// createProjectVolume creates a Docker named volume and its record. The Docker
// volume is created first with ownership labels, so a failure to record it can
// remove exactly the volume that was just made. An existing Docker volume is
// never adopted.
func (s *Server) createProjectVolume(w http.ResponseWriter, r *http.Request) {
	p, orgID, ok := s.project(w, r)
	if !ok {
		return
	}
	if _, _, err := s.requireWriter(r); err != nil {
		forbidden(w, "forbidden", "read-only role cannot create volumes")
		return
	}
	var body struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		ServiceID   string `json:"service_id"`
	}
	if err := decodeJSON(w, r, &body, 16<<10); err != nil {
		badRequest(w, "invalid_body", err.Error())
		return
	}
	name := strings.ToLower(strings.TrimSpace(body.Name))
	if err := storage.ValidateName(name); err != nil {
		badRequest(w, "invalid_volume_name", err.Error())
		return
	}
	if len(body.Description) > 500 {
		badRequest(w, "invalid_description", "description must be at most 500 characters")
		return
	}
	if body.ServiceID != "" {
		svc, err := s.St.ServiceByID(r.Context(), orgID, body.ServiceID)
		if err != nil || svc.ProjectID != p.ID {
			badRequest(w, "invalid_service", "service does not belong to this project")
			return
		}
	}
	instance, err := s.St.InstanceID(r.Context())
	if err != nil {
		serverErr(w, s.Log, "instance identity", err)
		return
	}
	id := store.NewID()
	dockerName := storage.DockerName(p.Slug, name)
	if _, err := s.DK.InspectVolume(r.Context(), dockerName); err == nil {
		conflict(w, "volume_name_taken", "a Docker volume with that name already exists; choose another name")
		return
	}
	labels := map[string]string{
		storage.LabelManaged:  "true",
		storage.LabelInstance: instance,
		storage.LabelProject:  p.ID,
		storage.LabelVolume:   id,
		storage.LabelRole:     storage.RoleAppData,
	}
	if _, err := s.DK.CreateVolume(r.Context(), dockerName, labels); err != nil {
		serverErr(w, s.Log, "create docker volume", err)
		return
	}
	var serviceID *string
	if body.ServiceID != "" {
		serviceID = &body.ServiceID
	}
	createdBy := userID(r)
	vol, err := s.St.CreateManagedVolume(r.Context(), store.ManagedVolume{
		ID: id, ProjectID: p.ID, ServiceID: serviceID, Name: name,
		DockerName: dockerName, Description: strings.TrimSpace(body.Description),
		Labels: labels, CreatedBy: &createdBy,
	})
	if err != nil {
		// Remove exactly the volume created above; it carries this row's id.
		_ = s.DK.RemoveVolume(r.Context(), dockerName, false)
		serverErr(w, s.Log, "record managed volume", err)
		return
	}
	s.St.Audit(r.Context(), orgID, userID(r), "volume.created", "volume", vol.ID,
		map[string]any{"project": p.Slug, "name": vol.Name, "docker_name": vol.DockerName}, clientIP(r))
	writeJSON(w, http.StatusCreated, volumeViewOf(vol))
}

// deleteVolume removes an unattached managed volume. It requires the volume name
// as confirmation, refuses while any service mounts it, and verifies the Docker
// ownership labels before removing anything.
func (s *Server) deleteVolume(w http.ResponseWriter, r *http.Request) {
	orgID, _, err := s.orgFor(r)
	if err != nil {
		forbidden(w, "forbidden", "no workspace available for this account")
		return
	}
	if _, _, err := s.requireWriter(r); err != nil {
		forbidden(w, "forbidden", "read-only role cannot delete volumes")
		return
	}
	vol, err := s.St.ManagedVolume(r.Context(), orgID, r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		notFound(w, "volume_not_found", "no such volume")
		return
	}
	if err != nil {
		serverErr(w, s.Log, "load managed volume", err)
		return
	}
	if confirm := r.URL.Query().Get("confirm"); confirm != vol.Name {
		badRequest(w, "confirmation_required",
			"pass ?confirm="+vol.Name+" to delete this volume; the data cannot be recovered")
		return
	}
	if vol.Attached {
		conflict(w, "volume_attached",
			"a service still mounts this volume; detach it from every service first")
		return
	}
	if vol.Live {
		conflict(w, "volume_in_use", "a running container mounts this volume")
		return
	}
	instance, err := s.St.InstanceID(r.Context())
	if err != nil {
		serverErr(w, s.Log, "instance identity", err)
		return
	}
	info, err := s.DK.InspectVolume(r.Context(), vol.DockerName)
	if err != nil {
		// The Docker volume is already gone. Record that, but do not pretend a
		// deletion happened.
		_ = s.St.MarkVolumeDeleted(r.Context(), vol.ID)
		writeJSON(w, http.StatusOK, map[string]any{
			"deleted": true, "docker_volume_present": false,
			"detail": "the Docker volume was already absent; the record was closed",
		})
		return
	}
	if info.Labels[storage.LabelInstance] != instance ||
		info.Labels[storage.LabelProject] != vol.ProjectID ||
		info.Labels[storage.LabelVolume] != vol.ID {
		conflict(w, "volume_not_owned",
			"the Docker volume does not carry this installation's ownership labels; it was not removed")
		return
	}
	if err := s.DK.RemoveVolume(r.Context(), vol.DockerName, false); err != nil {
		conflict(w, "volume_remove_failed", "Docker refused to remove the volume: "+err.Error())
		return
	}
	if err := s.St.MarkVolumeDeleted(r.Context(), vol.ID); err != nil {
		serverErr(w, s.Log, "close volume record", err)
		return
	}
	s.St.Audit(r.Context(), orgID, userID(r), "volume.deleted", "volume", vol.ID,
		map[string]any{"name": vol.Name, "docker_name": vol.DockerName}, clientIP(r))
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "docker_volume_present": true})
}

// attachVolume adds a mount to one service definition. The path is validated
// with the same rules the worker enforces, so an accepted attach cannot fail at
// deploy time for a path reason.
func (s *Server) attachVolume(w http.ResponseWriter, r *http.Request) {
	orgID, _, err := s.orgFor(r)
	if err != nil {
		forbidden(w, "forbidden", "no workspace available for this account")
		return
	}
	if _, _, err := s.requireWriter(r); err != nil {
		forbidden(w, "forbidden", "read-only role cannot attach volumes")
		return
	}
	vol, err := s.St.ManagedVolume(r.Context(), orgID, r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		notFound(w, "volume_not_found", "no such volume")
		return
	}
	if err != nil {
		serverErr(w, s.Log, "load managed volume", err)
		return
	}
	var body struct {
		ServiceID string `json:"service_id"`
		MountPath string `json:"mount_path"`
		ReadOnly  bool   `json:"read_only"`
	}
	if err := decodeJSON(w, r, &body, 8<<10); err != nil {
		badRequest(w, "invalid_body", err.Error())
		return
	}
	svc, err := s.St.ServiceByID(r.Context(), orgID, body.ServiceID)
	if err != nil || svc.ProjectID != vol.ProjectID {
		badRequest(w, "invalid_service", "service does not belong to this volume's project")
		return
	}
	next := svc.BuildConfig
	for _, m := range next.Volumes {
		if m.VolumeID == vol.ID {
			conflict(w, "already_attached", "this service already mounts the volume")
			return
		}
	}
	next.Volumes = append(next.Volumes, store.VolumeMount{
		VolumeID: vol.ID, MountPath: body.MountPath, ReadOnly: body.ReadOnly,
	})
	if err := s.validateVolumeMounts(r.Context(), vol.ProjectID, svc.ID, next.Volumes); err != nil {
		badRequest(w, "invalid_volume_mount", err.Error())
		return
	}
	if _, err := s.St.UpdateService(r.Context(), orgID, svc.ID, store.ServicePatch{BuildConfig: &next}); err != nil {
		serverErr(w, s.Log, "attach volume", err)
		return
	}
	s.St.Audit(r.Context(), orgID, userID(r), "volume.attached", "volume", vol.ID,
		map[string]any{"service": svc.Name, "mount_path": body.MountPath, "read_only": body.ReadOnly}, clientIP(r))
	writeJSON(w, http.StatusOK, map[string]any{
		"attached": true, "service": svc.Name, "mount_path": body.MountPath,
		"note": "the mount takes effect on the next deployment of this service",
	})
}

// detachVolume removes a volume mount from one service definition. The volume and
// its data are untouched; the next deployment of that service simply does not
// mount it.
func (s *Server) detachVolume(w http.ResponseWriter, r *http.Request) {
	orgID, _, err := s.orgFor(r)
	if err != nil {
		forbidden(w, "forbidden", "no workspace available for this account")
		return
	}
	if _, _, err := s.requireWriter(r); err != nil {
		forbidden(w, "forbidden", "read-only role cannot detach volumes")
		return
	}
	vol, err := s.St.ManagedVolume(r.Context(), orgID, r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		notFound(w, "volume_not_found", "no such volume")
		return
	}
	if err != nil {
		serverErr(w, s.Log, "load managed volume", err)
		return
	}
	var body struct {
		ServiceID string `json:"service_id"`
	}
	if err := decodeJSON(w, r, &body, 8<<10); err != nil {
		badRequest(w, "invalid_body", err.Error())
		return
	}
	svc, err := s.St.ServiceByID(r.Context(), orgID, body.ServiceID)
	if err != nil || svc.ProjectID != vol.ProjectID {
		badRequest(w, "invalid_service", "service does not belong to this volume's project")
		return
	}
	next := svc.BuildConfig
	kept := make([]store.VolumeMount, 0, len(next.Volumes))
	removed := false
	for _, m := range next.Volumes {
		if m.VolumeID == vol.ID {
			removed = true
			continue
		}
		kept = append(kept, m)
	}
	if !removed {
		conflict(w, "not_attached", "this service does not mount the volume")
		return
	}
	next.Volumes = kept
	if _, err := s.St.UpdateService(r.Context(), orgID, svc.ID, store.ServicePatch{BuildConfig: &next}); err != nil {
		serverErr(w, s.Log, "detach volume", err)
		return
	}
	s.St.Audit(r.Context(), orgID, userID(r), "volume.detached", "volume", vol.ID,
		map[string]any{"service": svc.Name, "project_id": vol.ProjectID}, clientIP(r))
	writeJSON(w, http.StatusOK, map[string]any{"detached": true, "service": svc.Name})
}
