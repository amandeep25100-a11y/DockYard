// Package storage defines the rules for Dockyard-managed persistent volumes:
// names, mount destinations and the ownership labels that prove a Docker volume
// belongs to this installation.
//
// The rules live here, not in the API or the worker, so a mount that the API
// accepted is exactly the mount the worker will create. Nothing in this package
// touches Docker or the database.
package storage

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

// Ownership labels. A Docker volume is Dockyard's only when all of these match
// the database row and the running instance. A name alone proves nothing.
const (
	LabelManaged  = "dockyard.managed"
	LabelInstance = "dockyard.instance"
	LabelProject  = "dockyard.project"
	LabelVolume   = "dockyard.volume"
	LabelRole     = "dockyard.volume.role"
	RoleAppData   = "application-data"
)

// NamePattern is the operator-facing volume name. It is deliberately narrow so
// it can be used in a Docker name, a URL and an archive file name.
var NamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,40}$`)

// reservedPrefixes are paths a container must not receive as a data mount.
// /tmp is already a tmpfs, and the others are kernel or platform paths.
var reservedPrefixes = []string{
	"/proc", "/sys", "/dev", "/tmp", "/run", "/etc/dockyard", "/var/run/docker.sock",
}

// ValidateName checks an operator-supplied volume name.
func ValidateName(name string) error {
	if !NamePattern.MatchString(name) {
		return fmt.Errorf("volume name must be 1-41 characters of a-z, 0-9 and '-', starting with a letter")
	}
	return nil
}

// ValidateMountPath checks a container mount destination. It must be absolute,
// clean, inside the container filesystem, and not a reserved path. A relative
// path, a traversal segment or a host path is refused.
func ValidateMountPath(p string) error {
	if p == "" {
		return fmt.Errorf("mount path is required")
	}
	if len(p) > 200 {
		return fmt.Errorf("mount path must be at most 200 characters")
	}
	if strings.ContainsAny(p, "\x00\r\n\t") {
		return fmt.Errorf("mount path contains control characters")
	}
	if !strings.HasPrefix(p, "/") {
		return fmt.Errorf("mount path must be absolute (start with /)")
	}
	if strings.Contains(p, "..") {
		return fmt.Errorf("mount path must not contain '..'")
	}
	if strings.Contains(p, "//") {
		return fmt.Errorf("mount path must not contain '//'")
	}
	clean := path.Clean(p)
	if clean != p {
		return fmt.Errorf("mount path must be clean (use %q)", clean)
	}
	if clean == "/" {
		return fmt.Errorf("mount path must not be the container root")
	}
	for _, reserved := range reservedPrefixes {
		if clean == reserved || strings.HasPrefix(clean, reserved+"/") {
			return fmt.Errorf("mount path %q is reserved by the platform", clean)
		}
	}
	return nil
}

// DockerName builds the Docker volume name for a project and volume. The name is
// readable for an operator, and the database row plus labels are the identity.
func DockerName(projectSlug, name string) string {
	slug := sanitizeSlug(projectSlug)
	full := "dockyard-vol-" + slug + "-" + name
	if len(full) <= 120 {
		return full
	}
	// Keep the readable prefix and cut the middle, never the volume name.
	keep := 120 - len("dockyard-vol--") - len(name)
	if keep < 8 {
		keep = 8
	}
	if len(slug) > keep {
		slug = slug[:keep]
	}
	return "dockyard-vol-" + strings.Trim(slug, "-") + "-" + name
}

func sanitizeSlug(slug string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(slug) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
			continue
		}
		if !lastDash {
			b.WriteRune('-')
			lastDash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "project"
	}
	return out
}

// ValidateMounts checks a whole mount list: every path valid, no duplicates and
// no nested destinations (a mount inside another mount is ambiguous).
func ValidateMounts(mounts []Mount) error {
	seen := map[string]bool{}
	for _, m := range mounts {
		if err := ValidateMountPath(m.MountPath); err != nil {
			return err
		}
		if seen[m.MountPath] {
			return fmt.Errorf("mount path %q is used twice", m.MountPath)
		}
		seen[m.MountPath] = true
	}
	paths := make([]string, 0, len(mounts))
	for _, m := range mounts {
		paths = append(paths, m.MountPath)
	}
	for i := range paths {
		for j := range paths {
			if i == j {
				continue
			}
			if strings.HasPrefix(paths[j], paths[i]+"/") {
				return fmt.Errorf("mount path %q is inside mount path %q", paths[j], paths[i])
			}
		}
	}
	return nil
}

// Mount is the validation view of a service volume mount. The store type has the
// same shape; this keeps the package free of store imports.
type Mount struct {
	VolumeID  string
	MountPath string
	ReadOnly  bool
}
