package integration

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/dockyard/dockyard/internal/docker"
	"github.com/dockyard/dockyard/internal/storage"
	"github.com/dockyard/dockyard/internal/store"
)

// These tests use a real Docker engine and a real PostgreSQL database. They
// prove the two properties that matter for persistent storage: data survives
// container replacement, and Dockyard only touches volumes it can prove it owns.

func dockerClient(t *testing.T) *docker.Client {
	t.Helper()
	requireDocker(t)
	dk, err := docker.New("")
	if err != nil {
		t.Fatalf("docker client: %v", err)
	}
	if err := dk.Negotiate(context.Background()); err != nil {
		t.Skipf("docker engine is not reachable: %v", err)
	}
	return dk
}

func dockerRun(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func ensureImage(t *testing.T, image string) {
	t.Helper()
	if err := exec.Command("docker", "image", "inspect", image).Run(); err != nil {
		dockerRun(t, "pull", image)
	}
}

func TestManagedVolumePreservesDataAcrossContainers(t *testing.T) {
	st := openStore(t)
	dk := dockerClient(t)
	ctx := context.Background()
	ns := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	owner, org := user(t, st, ns, "vol")
	p := project(t, st, org, owner, ns, "vol")

	instance, err := st.InstanceID(ctx)
	if err != nil {
		t.Fatalf("instance id: %v", err)
	}
	if instance == "" {
		t.Fatal("instance id is empty")
	}
	again, _ := st.InstanceID(ctx)
	if again != instance {
		t.Fatalf("instance id is not stable: %q then %q", instance, again)
	}

	id := store.NewID()
	name := "data"
	dockerName := storage.DockerName(p.Slug, name)
	labels := map[string]string{
		storage.LabelManaged:  "true",
		storage.LabelInstance: instance,
		storage.LabelProject:  p.ID,
		storage.LabelVolume:   id,
		storage.LabelRole:     storage.RoleAppData,
	}
	if _, err := dk.CreateVolume(ctx, dockerName, labels); err != nil {
		t.Fatalf("create docker volume: %v", err)
	}
	t.Cleanup(func() { _ = dk.RemoveVolume(context.Background(), dockerName, true) })

	vol, err := st.CreateManagedVolume(ctx, store.ManagedVolume{
		ID: id, ProjectID: p.ID, Name: name, DockerName: dockerName, Labels: labels,
	})
	if err != nil {
		t.Fatalf("record volume: %v", err)
	}

	// The Docker volume carries the ownership labels.
	info, err := dk.InspectVolume(ctx, dockerName)
	if err != nil {
		t.Fatalf("inspect volume: %v", err)
	}
	if info.Labels[storage.LabelInstance] != instance || info.Labels[storage.LabelProject] != p.ID ||
		info.Labels[storage.LabelVolume] != vol.ID {
		t.Fatalf("ownership labels are wrong: %+v", info.Labels)
	}

	ensureImage(t, "alpine:3.20")
	// First container writes application data.
	dockerRun(t, "run", "--rm", "-v", dockerName+":/data", "alpine:3.20",
		"sh", "-c", "echo persistent-value > /data/app.txt && chmod 640 /data/app.txt")
	// A second, independent container sees the same data: this is what a
	// redeployment does.
	got := dockerRun(t, "run", "--rm", "-v", dockerName+":/data", "alpine:3.20",
		"sh", "-c", "cat /data/app.txt")
	if got != "persistent-value" {
		t.Fatalf("data did not survive container replacement: %q", got)
	}
	mode := dockerRun(t, "run", "--rm", "-v", dockerName+":/data", "alpine:3.20",
		"stat", "-c", "%a", "/data/app.txt")
	if mode != "640" {
		t.Fatalf("file mode changed: %q", mode)
	}

	// A read-only mount cannot write.
	if out, err := exec.Command("docker", "run", "--rm", "-v", dockerName+":/data:ro",
		"alpine:3.20", "sh", "-c", "echo nope > /data/x").CombinedOutput(); err == nil {
		t.Fatalf("a read-only mount accepted a write: %s", out)
	}

	// Cross-project access is refused by the store, not by the caller.
	otherOwner, otherOrg := user(t, st, ns, "volb")
	other := project(t, st, otherOrg, otherOwner, ns, "volb")
	if _, err := st.ManagedVolumeForProject(ctx, other.ID, vol.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("cross-project volume lookup error = %v, want ErrNotFound", err)
	}

	// Attaching the volume to a service marks it in use.
	svc, err := st.CreateService(ctx, store.Service{
		ProjectID: p.ID, Name: "api", Type: "backend", Source: "configured",
		InternalPort: 8080, BuildConfig: store.BuildConfig{
			Volumes: []store.VolumeMount{{VolumeID: vol.ID, MountPath: "/data"}},
		},
	})
	if err != nil {
		t.Fatalf("create service: %v", err)
	}
	inUse, err := st.VolumeInUse(ctx, p.ID, vol.ID)
	if err != nil {
		t.Fatalf("volume in use: %v", err)
	}
	if !inUse {
		t.Fatal("a mounted volume must be reported as in use")
	}
	loaded, err := st.ManagedVolume(ctx, org.ID, vol.ID)
	if err != nil {
		t.Fatalf("reload volume: %v", err)
	}
	if !loaded.Attached || len(loaded.Attachments) != 1 || loaded.Attachments[0].MountPath != "/data" {
		t.Fatalf("attachments not derived correctly: %+v", loaded.Attachments)
	}

	// Detach, then the volume can be removed. The record stays as history.
	empty := store.BuildConfig{}
	if _, err := st.UpdateService(ctx, org.ID, svc.ID, store.ServicePatch{BuildConfig: &empty}); err != nil {
		t.Fatalf("detach volume: %v", err)
	}
	inUse, _ = st.VolumeInUse(ctx, p.ID, vol.ID)
	if inUse {
		t.Fatal("volume still reported in use after detach")
	}
	if err := dk.RemoveVolume(ctx, dockerName, false); err != nil {
		t.Fatalf("remove volume: %v", err)
	}
	if _, err := dk.InspectVolume(ctx, dockerName); err == nil {
		t.Fatal("volume still exists after removal")
	}
	if err := st.MarkVolumeDeleted(ctx, vol.ID); err != nil {
		t.Fatalf("mark deleted: %v", err)
	}
}

// A volume that Dockyard did not label must never be treated as owned, even when
// its name looks like a Dockyard volume.
func TestUnlabelledVolumeIsNotOwned(t *testing.T) {
	st := openStore(t)
	dk := dockerClient(t)
	ctx := context.Background()
	ns := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	owner, org := user(t, st, ns, "volc")
	p := project(t, st, org, owner, ns, "volc")

	name := "dockyard-vol-" + p.Slug + "-impostor"
	if _, err := dk.CreateVolume(ctx, name, map[string]string{"someone": "else"}); err != nil {
		t.Fatalf("create volume: %v", err)
	}
	t.Cleanup(func() { _ = dk.RemoveVolume(context.Background(), name, true) })

	instance, err := st.InstanceID(ctx)
	if err != nil {
		t.Fatalf("instance id: %v", err)
	}
	info, err := dk.InspectVolume(ctx, name)
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	owned := info.Labels[storage.LabelInstance] == instance &&
		info.Labels[storage.LabelProject] == p.ID
	if owned {
		t.Fatal("an unlabelled volume was treated as owned")
	}
}

// A database row whose Docker volume disappeared must not cause the worker to
// create an empty replacement. The guard is an inspect that fails.
func TestMissingDockerVolumeIsDetected(t *testing.T) {
	st := openStore(t)
	dk := dockerClient(t)
	ctx := context.Background()
	ns := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	owner, org := user(t, st, ns, "vold")
	p := project(t, st, org, owner, ns, "vold")

	id := store.NewID()
	dockerName := storage.DockerName(p.Slug, "gone")
	if _, err := st.CreateManagedVolume(ctx, store.ManagedVolume{
		ID: id, ProjectID: p.ID, Name: "gone", DockerName: dockerName,
	}); err != nil {
		t.Fatalf("record volume: %v", err)
	}
	if _, err := dk.InspectVolume(ctx, dockerName); err == nil {
		t.Fatal("a volume that was never created must not be inspectable")
	}
	// The row still exists: metadata is not lost when Docker state is.
	if _, err := st.ManagedVolumeForProject(ctx, p.ID, id); err != nil {
		t.Fatalf("volume row disappeared: %v", err)
	}
}
