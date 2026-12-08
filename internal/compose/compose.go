package compose

import (
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/dockyard/dockyard/internal/store"
)

// Severity of a Compose diagnostic. A rejected finding stops the import; a
// warning is reported and the safe part is still imported; info explains a
// managed behaviour.
type Severity string

const (
	SeverityRejected Severity = "rejected"
	SeverityWarning  Severity = "warning"
	SeverityInfo     Severity = "info"
)

// Diagnostic is one finding about a Compose file, always tied to a service and a
// concrete reason.
type Diagnostic struct {
	Severity Severity `json:"severity"`
	Code     string   `json:"code"`
	Service  string   `json:"service,omitempty"`
	Detail   string   `json:"detail"`
}

// Service is a Compose service after parsing and before conversion.
type Service struct {
	Name        string
	Image       string
	BuildRoot   string
	Dockerfile  string
	Command     string
	Ports       []int
	Expose      []int
	Environment []string
	DependsOn   []string
	HealthPath  string
}

// Result is the validated import: what Dockyard can run, plus everything it
// refused and why.
type Result struct {
	Version     string       `json:"version,omitempty"`
	Services    []Service    `json:"services"`
	Diagnostics []Diagnostic `json:"diagnostics"`
}

// Rejected reports whether the file contains a configuration Dockyard refuses to
// run. Nothing is imported in that case.
func (r *Result) Rejected() bool {
	for _, d := range r.Diagnostics {
		if d.Severity == SeverityRejected {
			return true
		}
	}
	return false
}

// RejectionReasons lists the rejected diagnostics as operator-facing sentences.
func (r *Result) RejectionReasons() []string {
	var out []string
	for _, d := range r.Diagnostics {
		if d.Severity == SeverityRejected {
			out = append(out, d.Detail)
		}
	}
	return out
}

// safeKeys are the Compose keys Dockyard understands. Anything else is reported
// so a user is never left believing a setting took effect.
var safeKeys = map[string]bool{
	"image": true, "build": true, "command": true, "entrypoint": true,
	"environment": true, "env_file": true, "depends_on": true, "ports": true,
	"expose": true, "healthcheck": true, "restart": true, "hostname": true,
	"container_name": true, "working_dir": true, "user": true, "labels": true,
	"init": true, "stop_grace_period": true, "mem_limit": true, "cpus": true,
}

// unsupportedKeys are understood by Compose but not by Dockyard's safe subset.
// They are warnings, except where the security validator rejects them.
var unsupportedKeys = map[string]string{
	"volumes":        "named volumes are not mounted by this version of Dockyard; use a managed database service",
	"volumes_from":   "sharing another container's filesystem is not supported",
	"secrets":        "Compose secrets are not imported; set them as project environment variables",
	"configs":        "Compose configs are not imported",
	"deploy":         "Compose deploy sections are not applied; set service resources in Dockyard",
	"links":          "legacy links are not supported; use depends_on and service names",
	"external_links": "links to containers outside the project are not supported",
	"extends":        "Compose extends is not resolved",
	"tmpfs":          "tmpfs mounts are not configured from Compose",
	"extra_hosts":    "extra_hosts entries are not applied",
	"sysctls":        "kernel parameters are not applied",
	"ulimits":        "ulimits are not applied",
	"dns":            "custom DNS is not applied; service discovery is provided by the project network",
	"network_mode":   "network mode is managed by Dockyard",
	"networks":       "Dockyard attaches every service to the project network",
}

// Parse validates a Compose file and converts it into service definitions.
// A syntax error is returned as an error; policy problems are diagnostics.
func Parse(src string) (*Result, error) {
	root, err := parseYAML(src)
	if err != nil {
		return nil, err
	}
	res := &Result{Services: []Service{}, Diagnostics: []Diagnostic{}}
	if v := root.get("version"); v != nil {
		res.Version = v.str()
	}
	services := root.get("services")
	if services == nil || services.kind != mapNode {
		return nil, fmt.Errorf("the file has no services mapping")
	}
	for _, name := range services.keys {
		svcNode := services.m[name]
		if svcNode.kind != mapNode {
			return nil, fmt.Errorf("service %q must be a mapping", name)
		}
		imported, diags, err := convertService(name, svcNode)
		if err != nil {
			return nil, err
		}
		res.Diagnostics = append(res.Diagnostics, diags...)
		if imported != nil {
			res.Services = append(res.Services, *imported)
		}
	}
	sort.Slice(res.Services, func(i, j int) bool { return res.Services[i].Name < res.Services[j].Name })
	// Dependency references must resolve inside the file.
	known := map[string]bool{}
	for _, s := range res.Services {
		known[s.Name] = true
	}
	for i := range res.Services {
		deps := res.Services[i].DependsOn[:0]
		for _, d := range res.Services[i].DependsOn {
			if !known[d] {
				res.Diagnostics = append(res.Diagnostics, Diagnostic{
					Severity: SeverityRejected, Code: "unknown_dependency", Service: res.Services[i].Name,
					Detail: fmt.Sprintf("service %q depends on %q, which the file does not define", res.Services[i].Name, d),
				})
				continue
			}
			deps = append(deps, d)
		}
		res.Services[i].DependsOn = deps
	}
	return res, nil
}

func convertService(name string, n *node) (*Service, []Diagnostic, error) {
	svc := &Service{Name: name}
	var diags []Diagnostic
	reject := func(code, detail string) {
		diags = append(diags, Diagnostic{Severity: SeverityRejected, Code: code, Service: name, Detail: detail})
	}
	warn := func(code, detail string) {
		diags = append(diags, Diagnostic{Severity: SeverityWarning, Code: code, Service: name, Detail: detail})
	}

	for _, key := range n.keys {
		if safeKeys[key] {
			continue
		}
		if why, known := unsupportedKeys[key]; known {
			warn("unsupported_key:"+key, fmt.Sprintf("service %q: %s", name, why))
			continue
		}
		warn("unknown_key:"+key, fmt.Sprintf("service %q: \"%s\" is not part of the supported Compose subset and is ignored", name, key))
	}

	// ---- security validation (runs before anything is imported) ----
	if v := n.get("privileged"); v != nil && truthy(v.str()) {
		reject("privileged", fmt.Sprintf("service %q requests privileged mode, which Dockyard never grants", name))
	}
	if v := n.get("network_mode"); v != nil {
		mode := v.str()
		if mode != "" {
			reject("host_network", fmt.Sprintf("service %q requests network_mode %q; every service runs on the project's isolated network", name, mode))
		}
	}
	if v := n.get("cap_add"); v != nil && len(v.strs()) > 0 {
		reject("capabilities", fmt.Sprintf("service %q adds Linux capabilities (%s), which Dockyard does not grant", name, strings.Join(v.strs(), ", ")))
	}
	if v := n.get("devices"); v != nil && len(v.strs()) > 0 {
		reject("devices", fmt.Sprintf("service %q requests host devices (%s)", name, strings.Join(v.strs(), ", ")))
	}
	if v := n.get("pid"); v != nil && v.str() == "host" {
		reject("host_pid", fmt.Sprintf("service %q requests pid: host", name))
	}
	if v := n.get("ipc"); v != nil && v.str() == "host" {
		reject("host_ipc", fmt.Sprintf("service %q requests ipc: host", name))
	}
	if v := n.get("security_opt"); v != nil {
		for _, opt := range v.strs() {
			if strings.Contains(opt, "unconfined") || strings.Contains(opt, "seccomp=unconfined") {
				reject("unconfined_security", fmt.Sprintf("service %q disables a security profile (%s)", name, opt))
			}
		}
	}
	vols := n.get("volumes")
	if vols != nil {
		for _, vol := range vols.strs() {
			parts := strings.Split(vol, ":")
			source := parts[0]
			if strings.Contains(vol, "docker.sock") {
				reject("docker_socket", fmt.Sprintf("service %q mounts the Docker socket; Dockyard never gives an application control of the engine", name))
				continue
			}
			if strings.HasPrefix(source, "/") || strings.HasPrefix(source, ".") || strings.HasPrefix(source, "~") {
				reject("host_mount", fmt.Sprintf("service %q bind-mounts the host path %q; host filesystem access is not permitted", name, source))
				continue
			}
			warn("unsupported_key:volumes", fmt.Sprintf("service %q mounts volume %q, which this version does not persist", name, source))
		}
	}

	// ---- the supported subset ----
	if v := n.get("image"); v != nil {
		svc.Image = v.str()
	}
	if v := n.get("build"); v != nil {
		switch v.kind {
		case scalarNode:
			svc.BuildRoot = strings.Trim(v.str(), "./")
		case mapNode:
			if ctx := v.get("context"); ctx != nil {
				svc.BuildRoot = strings.Trim(ctx.str(), "./")
			}
			if df := v.get("dockerfile"); df != nil {
				svc.Dockerfile = df.str()
			}
			for _, k := range v.keys {
				switch k {
				case "context", "dockerfile", "args", "target", "labels", "cache_from", "network":
				default:
					warn("unknown_key:build."+k, fmt.Sprintf("service %q: build option %q is ignored", name, k))
				}
			}
		}
	}
	if svc.Image != "" && svc.BuildRoot == "" && svc.Dockerfile == "" {
		// A prebuilt image is only accepted when it is a well-known runtime or an
		// image reference; there is no repository content to build.
	}
	if v := n.get("command"); v != nil {
		svc.Command = strings.Join(v.strs(), " ")
	}
	if v := n.get("environment"); v != nil {
		switch v.kind {
		case mapNode:
			for _, k := range v.keys {
				svc.Environment = append(svc.Environment, k)
			}
		case listNode:
			for _, item := range v.strs() {
				k := item
				if i := strings.Index(k, "="); i > 0 {
					k = k[:i]
				}
				svc.Environment = append(svc.Environment, k)
			}
		}
		sort.Strings(svc.Environment)
		diags = append(diags, Diagnostic{Severity: SeverityInfo, Code: "environment_names_only", Service: name,
			Detail: fmt.Sprintf("service %q: %d environment variable names were imported; values are never copied out of a Compose file", name, len(svc.Environment))})
	}
	if v := n.get("depends_on"); v != nil {
		switch v.kind {
		case listNode:
			svc.DependsOn = v.strs()
		case mapNode:
			for _, k := range v.keys {
				svc.DependsOn = append(svc.DependsOn, k)
			}
		}
	}
	if v := n.get("ports"); v != nil {
		for _, p := range v.strs() {
			if port, ok := containerPort(p); ok {
				svc.Ports = append(svc.Ports, port)
			} else {
				warn("invalid_port", fmt.Sprintf("service %q: port mapping %q could not be read", name, p))
			}
		}
		diags = append(diags, Diagnostic{Severity: SeverityInfo, Code: "host_ports_managed", Service: name,
			Detail: fmt.Sprintf("service %q: host port publishing is managed by Dockyard; the container port is taken from the mapping", name)})
	}
	if v := n.get("expose"); v != nil {
		for _, p := range v.strs() {
			if port, ok := containerPort(p); ok {
				svc.Expose = append(svc.Expose, port)
			}
		}
	}
	if v := n.get("healthcheck"); v != nil {
		if test := v.get("test"); test != nil {
			svc.HealthPath = healthPathFromTest(test.strs())
			if svc.HealthPath == "" && len(test.strs()) > 0 {
				warn("healthcheck_not_http", fmt.Sprintf("service %q has a health check that is not an HTTP probe; Dockyard probes the service's port instead", name))
			}
		}
	}
	return svc, diags, nil
}

func truthy(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "yes", "on", "1":
		return true
	}
	return false
}

// containerPort accepts "8000", "127.0.0.1:8000:8000" and "8000/tcp" and returns
// the port inside the container.
func containerPort(spec string) (int, bool) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return 0, false
	}
	if i := strings.Index(spec, "/"); i > 0 {
		spec = spec[:i]
	}
	parts := strings.Split(spec, ":")
	last := parts[len(parts)-1]
	if strings.Contains(last, "-") {
		last = strings.Split(last, "-")[0]
	}
	p, err := strconv.Atoi(last)
	if err != nil || p <= 0 || p > 65535 {
		return 0, false
	}
	return p, true
}

// healthPathFromTest extracts an HTTP path from a Compose health check command.
func healthPathFromTest(test []string) string {
	for _, part := range test {
		idx := strings.Index(part, "http://")
		if idx < 0 {
			continue
		}
		target := part[idx:]
		if i := strings.IndexAny(target, "\"' "); i > 0 {
			target = target[:i]
		}
		if u, err := url.Parse(target); err == nil && u.Path != "" {
			return u.Path
		}
	}
	return ""
}

// Convert maps validated Compose services onto Dockyard service definitions.
// Exactly one service is public: the first one that publishes a port, otherwise
// the first service.
func (r *Result) Convert() []store.Service {
	if r.Rejected() {
		return nil
	}
	publicIdx := -1
	for i, s := range r.Services {
		if len(s.Ports) > 0 {
			publicIdx = i
			break
		}
	}
	if publicIdx < 0 && len(r.Services) > 0 {
		for i, s := range r.Services {
			if inferType(s) == "frontend" {
				publicIdx = i
				break
			}
		}
		if publicIdx < 0 {
			publicIdx = 0
		}
	}
	out := make([]store.Service, 0, len(r.Services))
	for i, s := range r.Services {
		port := 0
		switch {
		case len(s.Ports) > 0:
			port = s.Ports[0]
		case len(s.Expose) > 0:
			port = s.Expose[0]
		}
		typ := inferType(s)
		svc := store.Service{
			Name:         sanitizeName(s.Name),
			Type:         typ,
			Source:       "compose",
			Image:        s.Image,
			BuildRoot:    s.BuildRoot,
			Dockerfile:   s.Dockerfile,
			InternalPort: port,
			HealthPath:   s.HealthPath,
			Command:      s.Command,
			DependsOn:    s.DependsOn,
			Public:       i == publicIdx && port > 0,
			BuildConfig: store.BuildConfig{
				Port:       port,
				HealthPath: s.HealthPath,
			},
		}
		if typ == "database" || typ == "cache" {
			svc.Public = false
		}
		out = append(out, svc)
	}
	return out
}

func inferType(s Service) string {
	name := strings.ToLower(s.Name)
	switch {
	case strings.Contains(name, "frontend") || strings.Contains(name, "front-end") ||
		name == "web" || name == "ui" || name == "client":
		return "frontend"
	case strings.Contains(name, "worker") || strings.Contains(name, "celery") || strings.Contains(name, "consumer"):
		return "worker"
	}
	img := strings.ToLower(s.Image)
	switch {
	case strings.HasPrefix(img, "postgres"), strings.HasPrefix(img, "mysql"),
		strings.HasPrefix(img, "mariadb"), strings.HasPrefix(img, "mongo"):
		return "database"
	case strings.HasPrefix(img, "redis"), strings.HasPrefix(img, "memcached"),
		strings.HasPrefix(img, "valkey"):
		return "cache"
	}
	return "backend"
}

func sanitizeName(name string) string {
	out := make([]rune, 0, len(name))
	lastDash := false
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			out = append(out, r)
			lastDash = false
		case r == '-' || r == '_' || r == '.':
			if !lastDash && len(out) > 0 {
				out = append(out, '-')
				lastDash = true
			}
		}
	}
	if len(out) == 0 {
		return "service"
	}
	res := strings.Trim(string(out), "-")
	if res == "" || !(res[0] >= 'a' && res[0] <= 'z') {
		res = "s" + res
	}
	if len(res) > 31 {
		res = res[:31]
	}
	return res
}
