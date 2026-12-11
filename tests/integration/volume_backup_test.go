package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dockyard/dockyard/internal/docker"
	"github.com/dockyard/dockyard/internal/storage"
)

// These tests run the real backup and restore scripts against real Docker
// volumes. They prove the properties an operator depends on: the archive
// restores the data and its permissions, the original volume is untouched, and
// a corrupt or hostile archive is refused before it can write anything.

type volumeManifest struct {
	BackupID    string `json:"backup_id"`
	Volume      string `json:"volume"`
	SHA256      string `json:"sha256"`
	SizeBytes   int64  `json:"size_bytes"`
	Entries     int    `json:"entries"`
	Consistency string `json:"consistency"`
}

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatalf("repo root: %v", err)
	}
	return root
}

func runScript(t *testing.T, script string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("bash", append([]string{filepath.Join(repoRoot(t), "scripts", script)}, args...)...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func managedVolume(t *testing.T, dk *docker.Client, name string) {
	t.Helper()
	labels := map[string]string{
		storage.LabelManaged:  "true",
		storage.LabelInstance: "itest-instance",
		storage.LabelProject:  "itest-project",
		storage.LabelVolume:   name,
	}
	if _, err := dk.CreateVolume(context.Background(), name, labels); err != nil {
		t.Fatalf("create volume %s: %v", name, err)
	}
	t.Cleanup(func() { _ = dk.RemoveVolume(context.Background(), name, true) })
}

func volumeContents(t *testing.T, name string, script string) string {
	t.Helper()
	return dockerRun(t, "run", "--rm", "--network", "none", "-v", name+":/data:ro",
		"alpine:3.20", "sh", "-c", script)
}

func TestVolumeBackupAndRestore(t *testing.T) {
	dk := dockerClient(t)
	ensureImage(t, "alpine:3.20")
	ns := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	source := "dockyard-vol-itest-backup-" + ns
	target := "dockyard-vol-itest-restore-" + ns
	managedVolume(t, dk, source)
	managedVolume(t, dk, target)

	dockerRun(t, "run", "--rm", "--network", "none", "-v", source+":/data", "alpine:3.20",
		"sh", "-c", "mkdir -p /data/nested && echo hello > /data/a.txt && echo world > /data/nested/b.txt && chmod 640 /data/a.txt && ln -s a.txt /data/link")

	outDir := t.TempDir()
	out, err := runScript(t, "volume-backup.sh", "--volume", source, "--output", outDir)
	if err != nil {
		t.Fatalf("backup failed: %v\n%s", err, out)
	}
	archives, _ := filepath.Glob(filepath.Join(outDir, "*.tar.gz"))
	if len(archives) != 1 {
		t.Fatalf("expected one archive, got %v\n%s", archives, out)
	}
	archive := archives[0]
	manifestPath := strings.TrimSuffix(archive, ".tar.gz") + ".json"
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var m volumeManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("parse manifest: %v", err)
	}
	if m.Volume != source || len(m.SHA256) != 64 || m.SizeBytes <= 0 || m.Entries == 0 {
		t.Fatalf("manifest is incomplete: %+v", m)
	}
	if m.Consistency != "live" {
		t.Fatalf("consistency = %q, want live", m.Consistency)
	}

	// Restore into the new volume.
	out, err = runScript(t, "volume-restore.sh", "--backup", archive, "--target", target)
	if err != nil {
		t.Fatalf("restore failed: %v\n%s", err, out)
	}
	got := volumeContents(t, target, "cat /data/a.txt; stat -c %a /data/a.txt; cat /data/nested/b.txt; readlink /data/link")
	want := "hello\n640\nworld\na.txt"
	if got != want {
		t.Fatalf("restored contents = %q, want %q", got, want)
	}
	// The source is unchanged.
	still := volumeContents(t, source, "cat /data/a.txt")
	if still != "hello" {
		t.Fatalf("source volume changed: %q", still)
	}

	// A non-empty target is refused without --overwrite.
	if out, err := runScript(t, "volume-restore.sh", "--backup", archive, "--target", target); err == nil {
		t.Fatalf("restore into a non-empty volume should fail:\n%s", out)
	}

	// A corrupt archive is refused by the checksum.
	corrupt := filepath.Join(outDir, "corrupt.tar.gz")
	data, _ := os.ReadFile(archive)
	data[len(data)/2] ^= 0xff
	if err := os.WriteFile(corrupt, data, 0o600); err != nil {
		t.Fatalf("write corrupt archive: %v", err)
	}
	if out, err := runScript(t, "volume-restore.sh", "--backup", corrupt, "--target", target); err == nil ||
		!strings.Contains(out, "checksum") {
		t.Fatalf("corrupt archive was not rejected by checksum: %v\n%s", err, out)
	}
}

// A hostile archive must be refused before anything is extracted into a volume.
func TestVolumeRestoreRejectsUnsafeArchives(t *testing.T) {
	dk := dockerClient(t)
	ensureImage(t, "alpine:3.20")
	ns := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	target := "dockyard-vol-itest-hostile-" + ns
	managedVolume(t, dk, target)

	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "payload.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// ../payload.txt
	traversal := filepath.Join(work, "traversal.tar.gz")
	if out, err := exec.Command("tar", "-czf", traversal, "--transform", "s|^|../|", "-C", work, "payload.txt").CombinedOutput(); err != nil {
		t.Fatalf("build traversal archive: %v\n%s", err, out)
	}
	// A symlink to an absolute path.
	linkDir := filepath.Join(work, "link")
	if err := os.MkdirAll(linkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(linkDir, "escape")); err != nil {
		t.Fatal(err)
	}
	symlink := filepath.Join(work, "symlink.tar.gz")
	if out, err := exec.Command("tar", "-czf", symlink, "-C", linkDir, "escape").CombinedOutput(); err != nil {
		t.Fatalf("build symlink archive: %v\n%s", err, out)
	}

	for _, tc := range []struct{ archive, want string }{
		{traversal, "traversal"},
		{symlink, "symlink"},
	} {
		sum, err := exec.Command("sha256sum", tc.archive).Output()
		if err != nil {
			t.Fatalf("sha256: %v", err)
		}
		if err := os.WriteFile(tc.archive+".sha256", sum, 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := runScript(t, "volume-restore.sh", "--backup", tc.archive, "--target", target)
		if err == nil {
			t.Fatalf("%s archive was accepted:\n%s", tc.want, out)
		}
		if !strings.Contains(out, tc.want) {
			t.Fatalf("%s archive failed for the wrong reason:\n%s", tc.want, out)
		}
	}
	// Nothing was written into the target.
	if got := volumeContents(t, target, "find /data -mindepth 1 | wc -l"); got != "0" {
		t.Fatalf("hostile archive wrote %s entries into the volume", got)
	}
}
