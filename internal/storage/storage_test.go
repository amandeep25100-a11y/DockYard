package storage

import "testing"

func TestValidateMountPath(t *testing.T) {
	valid := []string{"/data", "/var/lib/app/data", "/srv/db"}
	for _, p := range valid {
		if err := ValidateMountPath(p); err != nil {
			t.Errorf("%q should be valid: %v", p, err)
		}
	}
	invalid := []string{
		"", "data", "./data", "/data/../etc", "/data//x", "/", "/proc",
		"/proc/self", "/sys/fs", "/dev/shm", "/tmp", "/run/docker.sock",
		"/var/run/docker.sock", "/data\n", "/data/",
	}
	for _, p := range invalid {
		if err := ValidateMountPath(p); err == nil {
			t.Errorf("%q should be refused", p)
		}
	}
}

func TestValidateName(t *testing.T) {
	for _, n := range []string{"data", "app-data", "db1"} {
		if err := ValidateName(n); err != nil {
			t.Errorf("%q should be valid: %v", n, err)
		}
	}
	for _, n := range []string{"", "Data", "-data", "data_1", "data/x", "a2345678901234567890123456789012345678901234"} {
		if err := ValidateName(n); err == nil {
			t.Errorf("%q should be refused", n)
		}
	}
}

func TestValidateMountsRejectsDuplicatesAndNesting(t *testing.T) {
	dup := []Mount{{VolumeID: "a", MountPath: "/data"}, {VolumeID: "b", MountPath: "/data"}}
	if err := ValidateMounts(dup); err == nil {
		t.Fatal("duplicate mount paths must be refused")
	}
	nested := []Mount{{VolumeID: "a", MountPath: "/data"}, {VolumeID: "b", MountPath: "/data/sub"}}
	if err := ValidateMounts(nested); err == nil {
		t.Fatal("nested mount paths must be refused")
	}
	ok := []Mount{{VolumeID: "a", MountPath: "/data"}, {VolumeID: "b", MountPath: "/logs"}}
	if err := ValidateMounts(ok); err != nil {
		t.Fatalf("distinct mounts should be valid: %v", err)
	}
}

func TestDockerNameIsStableAndBounded(t *testing.T) {
	if got := DockerName("my-app", "data"); got != "dockyard-vol-my-app-data" {
		t.Fatalf("unexpected name %q", got)
	}
	long := DockerName("a-very-long-project-slug-that-goes-on-and-on-and-on", "data")
	if len(long) > 120 {
		t.Fatalf("docker name too long: %d", len(long))
	}
	if got := DockerName("My App!", "data"); got != "dockyard-vol-my-app-data" {
		t.Fatalf("slug was not sanitised: %q", got)
	}
}
