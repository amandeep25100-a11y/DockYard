package intel

import (
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dockyard/dockyard/internal/store"
)

// AppServices converts what inspection found into Dockyard service definitions.
//
// It only proposes services the repository actually declares (a manifest, a
// Dockerfile or a static site), and it never invents a service type it has no
// evidence for. The result is stored with source "detected": a user-owned
// definition always wins over it.
func AppServices(rep *Report, root string) []store.Service {
	if rep == nil {
		return nil
	}
	candidates := make([]Service, 0, len(rep.Services))
	for _, svc := range rep.Services {
		if svc.Language == "" && svc.StartCmd == "" && svc.BuildCmd == "" {
			continue
		}
		if svc.Kind == "static" && svc.BuildCmd == "" && svc.Path == "" {
			// A single static page at the root is served as a one-service
			// application; it still needs a build step to be a service.
			continue
		}
		candidates = append(candidates, svc)
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].Path < candidates[j].Path })

	used := map[string]int{}
	out := make([]store.Service, 0, len(candidates))
	for _, svc := range candidates {
		name := serviceNameFor(svc, used)
		typ := serviceTypeOf(svc)
		dockerfile := ""
		if svc.Path != "" {
			if _, err := os.Stat(filepath.Join(root, svc.Path, "Dockerfile")); err == nil {
				dockerfile = "Dockerfile"
			}
		} else if _, err := os.Stat(filepath.Join(root, "Dockerfile")); err == nil {
			dockerfile = "Dockerfile"
		}
		internalPort := svc.Port
		healthPath := svc.HealthPath
		if typ == "worker" || (!svc.Server && typ == "frontend") {
			internalPort = 0
			healthPath = ""
		}
		out = append(out, store.Service{
			Name:         name,
			Type:         typ,
			Source:       "detected",
			BuildRoot:    svc.Path,
			Dockerfile:   dockerfile,
			InternalPort: internalPort,
			HealthPath:   healthPath,
			BuildConfig: store.BuildConfig{
				Language:   svc.Language,
				InstallCmd: svc.InstallCmd,
				BuildCmd:   svc.BuildCmd,
				StartCmd:   svc.StartCmd,
				Port:       internalPort,
				HealthPath: healthPath,
			},
		})
	}

	// Exactly one service can own the project's hostname. Prefer a static
	// frontend, then a server that declares a port; a database or worker is never
	// routed.
	public := -1
	for i, svc := range out {
		if svc.Type == "frontend" {
			public = i
			break
		}
	}
	if public < 0 {
		for i, svc := range out {
			if svc.Type == "backend" && svc.InternalPort > 0 {
				public = i
				break
			}
		}
	}
	if public >= 0 {
		out[public].Public = true
	}

	// A frontend that is only static assets needs the API it talks to: the edge
	// serves one origin, so the API must be reachable inside the application
	// network. The dependency is recorded so startup ordering is explicit and the
	// UI can show it.
	if public >= 0 && out[public].Type == "frontend" {
		for i := range out {
			if out[i].Type == "backend" {
				out[public].DependsOn = append(out[public].DependsOn, out[i].Name)
			}
		}
	}
	return out
}

func serviceNameFor(svc Service, used map[string]int) string {
	// The directory a service lives in is the most predictable name: a package
	// name may be anything, while "frontend/", "backend/" and "worker/" are what
	// people (and other services) refer to.
	base := ""
	if svc.Path == "" {
		base = "app"
	} else {
		base = path.Base(svc.Path)
	}
	if base == "" {
		base = svc.Name
	}
	name := sanitizeServiceName(base)
	if name == "" {
		name = "service"
	}
	if _, exists := used[name]; exists {
		used[name]++
		name = name + "-" + itoa(used[name])
	}
	used[name] = 1
	if len(name) > 31 {
		name = name[:31]
	}
	return name
}

func serviceTypeOf(svc Service) string {
	switch {
	case svc.Kind == "worker" || strings.Contains(strings.ToLower(svc.Name), "worker"):
		return "worker"
	case svc.Kind == "frontend" && !svc.Server:
		return "frontend"
	case svc.Kind == "static":
		return "frontend"
	default:
		return "backend"
	}
}

func sanitizeServiceName(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	lastDash := false
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastDash = false
		case r == '-' || r == '_' || r == '.':
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return ""
	}
	if out[0] < 'a' || out[0] > 'z' {
		out = "s" + out
	}
	return out
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}
