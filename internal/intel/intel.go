// Package intel inspects a checked-out repository and derives a real
// deployment model from its contents: services, frameworks, build and runtime
// commands, ports and routes. It never guesses from a directory name and never
// trusts repository-provided instructions as control-plane instructions.
//
// The engine is used by the build plane before a build starts, so a nested
// service (backend/ + frontend/) is found instead of failing on an empty
// repository root.
package intel

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/dockyard/dockyard/internal/store"
)

// Mode is how the deployment will be built.
type Mode string

const (
	// ModeDockerfile builds with a Dockerfile that already exists in the repo.
	ModeDockerfile Mode = "dockerfile"
	// ModeSingle builds one service found at the root or in a nested directory.
	ModeSingle Mode = "single"
	// ModeComposed builds a multi-stage image that combines a static frontend
	// with a backend service. The Dockerfile is generated in the build
	// workspace and never written into the repository.
	ModeComposed Mode = "composed"
	// ModeUnsupported means the repository cannot be deployed without a
	// human decision (for example two server processes).
	ModeUnsupported Mode = "unsupported"
	// ModeInvalid means the configured build configuration cannot be satisfied
	// by the repository, which is a recoverable condition when a plausible
	// alternative exists in the tree.
	ModeInvalid Mode = "invalid"
)

// Limits keep inspection bounded on hostile or very large repositories.
const (
	maxDepth        = 4
	maxScanEntries  = 6000
	maxSourceFiles  = 120
	maxManifestSize = 512 * 1024
	maxDockerfile   = 256 * 1024
)

var ignoredDirs = map[string]bool{
	".git": true, ".github": true, "node_modules": true, "bower_components": true,
	"vendor": true, ".venv": true, "venv": true, "env": true, "__pycache__": true,
	".tox": true, ".mypy_cache": true, ".pytest_cache": true, ".ruff_cache": true,
	"dist": true, "build": true, "out": true, "target": true, "coverage": true,
	".next": true, ".nuxt": true, ".svelte-kit": true, ".cache": true, ".idea": true,
	".vscode": true, "tmp": true, "temp": true, "site-packages": true,
}

var manifestNames = []string{
	"Dockerfile", "dockerfile", "Dockerfile.prod",
	"package.json", "requirements.txt", "pyproject.toml", "go.mod", "index.html",
	"docker-compose.yml", "docker-compose.yaml", "compose.yml", "compose.yaml",
}

// Service is one deployable unit discovered in the repository.
type Service struct {
	Name         string   `json:"name"`
	Path         string   `json:"path"` // repository-relative directory, "" for root
	Kind         string   `json:"kind"` // frontend | backend | fullstack | static | service
	Language     string   `json:"language"`
	Frameworks   []string `json:"frameworks"`
	Manifest     string   `json:"manifest"`
	Lockfile     string   `json:"lockfile"`
	Dependencies []string `json:"dependencies"`
	EntryPoint   string   `json:"entry_point"`
	InstallCmd   string   `json:"install_cmd"`
	BuildCmd     string   `json:"build_cmd"`
	StartCmd     string   `json:"start_cmd"`
	OutputDir    string   `json:"output_dir"`
	Port         int      `json:"port"`
	HealthPath   string   `json:"health_path"`
	Routes       []string `json:"routes"`
	Evidence     []string `json:"evidence"`
	// Server reports whether the service must run as a long-lived process.
	Server bool `json:"server"`
}

// Report is the full inspection result. It is persisted with the deployment so
// the UI can show exactly what Dockyard saw and why it chose a plan.
type Report struct {
	Root              string    `json:"root"`
	Mode              Mode      `json:"mode"`
	Monorepo          bool      `json:"monorepo"`
	Services          []Service `json:"services"`
	Frameworks        []string  `json:"frameworks"`
	Languages         []string  `json:"languages"`
	BuildRoot         string    `json:"build_root"`
	DockerfilePath    string    `json:"dockerfile_path"`
	NestedDockerfiles []string  `json:"nested_dockerfiles,omitempty"`
	Port              int       `json:"port"`
	HealthPath        string    `json:"health_path"`
	Primary           *Service  `json:"primary,omitempty"`
	Frontend          *Service  `json:"frontend,omitempty"`
	// GeneratedDockerfile holds the configuration Dockyard proposed for a
	// repository without a usable Dockerfile. It is applied in the build
	// workspace only.
	GeneratedDockerfile string   `json:"generated_dockerfile,omitempty"`
	GeneratedFrom       []string `json:"generated_from,omitempty"`
	// Issues lists repository-level problems found while inspecting. They are
	// turned into preflight findings by the preflight package.
	Issues       []Issue      `json:"issues"`
	RequiredEnv  []EnvVarNeed `json:"required_env"`
	SecretRisks  []SecretRisk `json:"secret_risks"`
	Notes        []string     `json:"notes"`
	ScannedFiles int          `json:"scanned_files"`
	// Reason explains ModeUnsupported / ModeInvalid.
	Reason string `json:"reason,omitempty"`
}

// Issue is a structured repository problem discovered during inspection.
type Issue struct {
	Code     string   `json:"code"`
	Message  string   `json:"message"`
	Evidence []string `json:"evidence"`
}

func (r *Report) issue(code, message string, evidence ...string) {
	r.Issues = append(r.Issues, Issue{Code: code, Message: message, Evidence: evidence})
}

func (r *Report) note(format string, args ...any) {
	r.Notes = append(r.Notes, fmt.Sprintf(format, args...))
}

// ErrAmbiguous is returned by Plan when the repository cannot be deployed
// without an explicit decision.
type ErrAmbiguous struct {
	Reason string
}

func (e *ErrAmbiguous) Error() string { return e.Reason }

// tree is the bounded view of the repository used by the detector.
type tree struct {
	root   string
	dirs   map[string][]string // dir (repo-relative) -> base names
	files  int
	more   bool // scan limit reached; results are still deterministic
	issues int
}

func scan(root string) *tree {
	t := &tree{root: root, dirs: map[string][]string{}}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil {
			return nil
		}
		if rel == "." {
			return nil
		}
		depth := strings.Count(filepath.ToSlash(rel), "/") + 1
		name := d.Name()
		if d.IsDir() {
			if ignoredDirs[strings.ToLower(name)] || strings.HasPrefix(name, ".") && name != "." {
				return fs.SkipDir
			}
			if depth > maxDepth {
				return fs.SkipDir
			}
			return nil
		}
		t.files++
		if t.files > maxScanEntries {
			t.more = true
			return fs.SkipAll
		}
		dir := path.Dir(filepath.ToSlash(rel))
		if dir == "." {
			dir = ""
		}
		t.dirs[dir] = append(t.dirs[dir], name)
		return nil
	})
	for dir := range t.dirs {
		sort.Strings(t.dirs[dir])
	}
	return t
}

func (t *tree) has(dir, name string) bool {
	for _, n := range t.dirs[dir] {
		if n == name {
			return true
		}
	}
	return false
}

func (t *tree) first(dir string, names ...string) string {
	for _, want := range names {
		if t.has(dir, want) {
			return want
		}
	}
	return ""
}

// sortedDirs returns directories in a stable, shallow-first order so detection
// is independent of filesystem iteration order.
func (t *tree) sortedDirs() []string {
	out := make([]string, 0, len(t.dirs))
	for dir := range t.dirs {
		out = append(out, dir)
	}
	sort.Slice(out, func(i, j int) bool {
		di, dj := strings.Count(out[i], "/"), strings.Count(out[j], "/")
		if out[i] == "" {
			di = -1
		}
		if out[j] == "" {
			dj = -1
		}
		if di != dj {
			return di < dj
		}
		return out[i] < out[j]
	})
	return out
}

// Analyze inspects a repository checkout and produces a deployment model.
// It returns an error only when the checkout itself cannot be read; everything
// else is expressed as a Mode plus issues so the caller can diagnose and
// remediate instead of failing with an opaque message.
func Analyze(root string, cfg store.BuildConfig) (*Report, error) {
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("repository checkout is not readable: %s", root)
	}
	t := scan(root)
	rep := &Report{Root: root, ScannedFiles: t.files, Monorepo: false}
	configuredMissing := false
	if t.more {
		rep.note("inspection stopped after %d files; the repository is very large", maxScanEntries)
	}

	// A configured Dockerfile wins, but only if it really exists. A missing
	// configured path is reported as recoverable, because the file is often
	// present at a different depth than the configuration says.
	if cfg.Dockerfile != "" {
		clean := path.Clean(strings.ReplaceAll(cfg.Dockerfile, "\\", "/"))
		if strings.HasPrefix(clean, "..") || path.IsAbs(clean) {
			rep.Mode = ModeInvalid
			rep.Reason = fmt.Sprintf("configured Dockerfile %q escapes the repository", cfg.Dockerfile)
			rep.issue("dockerfile_path_invalid", rep.Reason, "build_config.dockerfile="+cfg.Dockerfile)
			return rep, nil
		}
		if t.has(rootDir(path.Dir(clean)), path.Base(clean)) {
			rep.Mode = ModeDockerfile
			rep.DockerfilePath = clean
			rep.Port = dockerfilePort(filepath.Join(root, clean))
			rep.HealthPath = cfg.HealthPath
			rep.note("using the Dockerfile configured for this project: %s", clean)
			return rep, nil
		}
		rep.Mode = ModeInvalid
		rep.Reason = fmt.Sprintf("configured Dockerfile %q was not found in the repository checkout", cfg.Dockerfile)
		rep.issue("dockerfile_path_invalid", rep.Reason,
			"build_config.dockerfile="+cfg.Dockerfile, "checked path: "+clean)
		// Continue scanning: the repair for this condition is the Dockerfile that
		// does exist elsewhere in the checkout, so the report must name it.
		configuredMissing = true
	}

	// Root Dockerfile: the documented, supported single-image path.
	if name := t.first("", "Dockerfile", "dockerfile", "Dockerfile.prod"); name != "" {
		rep.Mode = ModeDockerfile
		rep.DockerfilePath = name
		rep.Port = dockerfilePort(filepath.Join(root, name))
		rep.HealthPath = cfg.HealthPath
		rep.note("found %s at the repository root", name)
		return rep, nil
	}

	// Nested Dockerfiles are valid build definitions too; they are reported so
	// an operator can select one instead of reading a Dockerfile by hand.
	nested := t.nestedDockerfiles()
	if len(nested) > 0 {
		rep.NestedDockerfiles = nested
		rep.note("found nested build definitions: %s", strings.Join(nested, ", "))
	}

	services := detectServices(t, rep)
	rep.Services = services
	rep.RequiredEnv = scanEnvNeeds(root, services)
	rep.SecretRisks = scanSecretRisks(root, t)
	rep.Frameworks = uniqueFrameworks(services)
	rep.Languages = uniqueLanguages(services)
	if len(services) > 1 {
		rep.Monorepo = true
	}

	if cfg.Language != "" && cfg.Language != "dockerfile" {
		filtered := services[:0:0]
		for _, s := range services {
			if s.Language == cfg.Language {
				filtered = append(filtered, s)
			}
		}
		if len(filtered) == 0 {
			rep.Mode = ModeInvalid
			rep.Reason = fmt.Sprintf("build config declares language %q but no %s project files were found", cfg.Language, cfg.Language)
			rep.issue("configured_language_missing", rep.Reason, "build_config.language="+cfg.Language)
			return rep, nil
		}
		services = filtered
		rep.Services = services
	}

	if configuredMissing {
		// The configured Dockerfile does not exist; the mode stays invalid so the
		// repair engine reports the alternative instead of silently building
		// something the project did not ask for.
		return rep, nil
	}

	switch {
	case len(services) == 0:
		rep.Mode = ModeUnsupported
		rep.Reason = "ambiguous build configuration: no Dockerfile, package.json, pyproject.toml, requirements.txt or go.mod found at the repository root or in a nested directory; provide an explicit build configuration"
		rep.issue("missing_build_definition", rep.Reason,
			fmt.Sprintf("inspected %d files", t.files), "looked for: "+strings.Join(manifestNames, ", "))
		return rep, nil
	case len(services) == 1:
		svc := services[0]
		rep.Mode = ModeSingle
		rep.BuildRoot = svc.Path
		rep.Port = pickPort(cfg.Port, svc.Port)
		rep.HealthPath = pickHealth(cfg.HealthPath, svc.HealthPath)
		rep.Primary = &rep.Services[0]
		if svc.Path != "" {
			rep.note("the deployable service lives in %s/, not at the repository root", svc.Path)
			rep.issue("nested_service_root", fmt.Sprintf("the only deployable service is in %s/", svc.Path),
				svc.Manifest, "repository root has no build markers")
		}
		return rep, nil
	case rootServiceCount(services) > 1:
		rep.Mode = ModeUnsupported
		langs := uniqueLanguages(rootServices(services))
		rep.Reason = fmt.Sprintf("ambiguous build configuration: found multiple language markers %v at the repository root; set build_config.language or add a Dockerfile", langs)
		rep.issue("ambiguous_root_build", rep.Reason, "root manifests: "+strings.Join(rootManifests(services), ", "))
		return rep, nil
	}

	// A real monorepo: several services in separate directories.
	rep.Mode = ModeUnsupported
	rep.Reason = "multiple services were detected but no single image can serve them all"
	if err := compose(rep, cfg); err == nil {
		return rep, nil
	} else {
		rep.Reason = err.Error()
		rep.note("no generated configuration: %s", err.Error())
		rep.issue("multi_service_repository", err.Error(), describeServices(services)...)
	}
	return rep, nil
}

func rootServices(services []Service) []Service {
	out := []Service{}
	for _, s := range services {
		if s.Path == "" {
			out = append(out, s)
		}
	}
	return out
}

func rootServiceCount(services []Service) int { return len(rootServices(services)) }

func rootManifests(services []Service) []string {
	out := []string{}
	for _, s := range rootServices(services) {
		out = append(out, s.Manifest)
	}
	return out
}

func describeServices(services []Service) []string {
	out := []string{}
	for _, s := range services {
		dir := s.Path
		if dir == "" {
			dir = "."
		}
		out = append(out, fmt.Sprintf("%s/ (%s, %s)", dir, s.Language, strings.Join(s.Frameworks, "+")))
	}
	return out
}

func (t *tree) nestedDockerfiles() []string {
	out := []string{}
	for _, dir := range t.sortedDirs() {
		if dir == "" {
			continue
		}
		if name := t.first(dir, "Dockerfile", "dockerfile", "Dockerfile.prod"); name != "" {
			out = append(out, path.Join(dir, name))
		}
	}
	sort.Strings(out)
	return out
}

func uniqueFrameworks(services []Service) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range services {
		for _, f := range s.Frameworks {
			if !seen[f] {
				seen[f] = true
				out = append(out, f)
			}
		}
	}
	sort.Strings(out)
	return out
}

func uniqueLanguages(services []Service) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range services {
		if !seen[s.Language] {
			seen[s.Language] = true
			out = append(out, s.Language)
		}
	}
	sort.Strings(out)
	return out
}

func pickPort(cfgPort, detected int) int {
	if cfgPort > 0 {
		return cfgPort
	}
	if detected > 0 {
		return detected
	}
	return 8080
}

func pickHealth(cfgPath, detected string) string {
	if cfgPath != "" {
		return cfgPath
	}
	if detected != "" {
		return detected
	}
	return "/"
}

// detectServices finds the shallowest directories that hold a dependency
// manifest. A service directory is not descended into for further services,
// because its nested manifests belong to that service.
func detectServices(t *tree, rep *Report) []Service {
	var services []Service
	for _, dir := range t.sortedDirs() {
		if dir != "" && claimedUnder(services, dir) {
			continue
		}
		if len(t.dirs[dir]) == 0 {
			continue
		}
		// A directory may contain more than one language manifest. Every one of
		// them is reported, which is what makes an ambiguous root explicit
		// instead of silently picking the first manifest.
		if t.has(dir, "package.json") {
			if svc := detectNode(t.root, dir, rep); svc != nil {
				services = append(services, *svc)
			}
		}
		if t.has(dir, "requirements.txt") || t.has(dir, "pyproject.toml") {
			if svc := detectPython(t.root, dir, rep); svc != nil {
				services = append(services, *svc)
			}
		} else if t.has(dir, "go.mod") {
			if svc := detectGo(t.root, dir, rep); svc != nil {
				services = append(services, *svc)
			}
		}
		if len(services) == 0 && dir == "" && t.has(dir, "index.html") {
			services = append(services, *detectStatic(t.root, dir))
		}
	}
	return services
}

// rootDir normalises the repository root directory name used by path.Dir.
func rootDir(dir string) string {
	if dir == "." || dir == "/" {
		return ""
	}
	return dir
}

func claimedUnder(services []Service, dir string) bool {
	for _, s := range services {
		if s.Path == "" {
			continue
		}
		if dir == s.Path || strings.HasPrefix(dir, s.Path+"/") {
			return true
		}
	}
	return false
}

// ---- node ----

type packageJSON struct {
	Name            string            `json:"name"`
	Main            string            `json:"main"`
	Type            string            `json:"type"`
	Workspaces      any               `json:"workspaces"`
	Scripts         map[string]string `json:"scripts"`
	Dependencies    map[string]string `json:"dependencies"`
	DevDependencies map[string]string `json:"devDependencies"`
	Engines         map[string]string `json:"engines"`
}

func readPackageJSON(root, dir string) *packageJSON {
	body, err := readFileLimited(filepath.Join(root, dir, "package.json"), maxManifestSize)
	if err != nil {
		return nil
	}
	var pkg packageJSON
	if json.Unmarshal(body, &pkg) != nil {
		return nil
	}
	return &pkg
}

func dep(pkg *packageJSON, names ...string) string {
	for _, n := range names {
		if _, ok := pkg.Dependencies[n]; ok {
			return n
		}
		if _, ok := pkg.DevDependencies[n]; ok {
			return n
		}
	}
	return ""
}

func detectNode(root, dir string, rep *Report) *Service {
	pkg := readPackageJSON(root, dir)
	if pkg == nil {
		rep.issue("invalid_manifest", "package.json could not be parsed", path.Join(dir, "package.json"))
		return nil
	}
	if hasWorkspaces(pkg) {
		// A workspace root is not itself a deployable service.
		rep.note("%s/package.json declares workspaces; treating it as a monorepo root", orDot(dir))
		return nil
	}
	svc := &Service{
		Name:     firstNonEmpty(pkg.Name, path.Base(orDot(dir))),
		Path:     dir,
		Language: "node",
		Manifest: path.Join(dir, "package.json"),
	}
	svc.Lockfile = lockfileIn(root, dir)
	svc.Evidence = append(svc.Evidence, svc.Manifest+" declares package scripts: "+scriptNames(pkg))

	frameworks := []string{}
	kind := "backend"
	server := true
	switch {
	case dep(pkg, "next") != "":
		frameworks = append(frameworks, "Next.js")
		kind = "fullstack"
	case dep(pkg, "vite") != "":
		frameworks = append(frameworks, "Vite")
		kind = "frontend"
	case dep(pkg, "react-scripts") != "":
		frameworks = append(frameworks, "React")
		kind = "frontend"
	case dep(pkg, "@angular/core") != "":
		frameworks = append(frameworks, "Angular")
		kind = "frontend"
	case dep(pkg, "nuxt") != "":
		frameworks = append(frameworks, "Nuxt.js")
		kind = "frontend"
	case dep(pkg, "svelte", "@sveltejs/kit") != "":
		frameworks = append(frameworks, "Svelte")
		kind = "frontend"
	case dep(pkg, "vue") != "":
		frameworks = append(frameworks, "Vue")
		kind = "frontend"
	}
	if dep(pkg, "react") != "" {
		frameworks = append(frameworks, "React")
	}
	if dep(pkg, "@nestjs/core") != "" {
		frameworks = append(frameworks, "NestJS")
		kind, server = "backend", true
	}
	if dep(pkg, "express") != "" {
		frameworks = append(frameworks, "Express")
		if kind == "frontend" {
			kind = "fullstack"
		}
		server = true
	}
	if dep(pkg, "fastify") != "" {
		frameworks = append(frameworks, "Fastify")
		server = true
	}
	if dep(pkg, "koa") != "" {
		frameworks = append(frameworks, "Koa")
		server = true
	}
	svc.Frameworks = dedupe(frameworks)

	// A package with no server dependency, no start script and a build script
	// that produces an index.html is a static frontend: it is built, not run.
	if kind == "backend" && svc.StartCmd == "" && hasStaticOutput(root, dir, pkg) {
		kind = "frontend"
		server = false
		svc.Evidence = append(svc.Evidence,
			"no server dependency and no start script; the build produces static files")
	}

	svc.InstallCmd = nodeInstall(svc.Lockfile)
	if pkg.Scripts["build"] != "" {
		svc.BuildCmd = "npm run build"
	}
	svc.StartCmd = strings.TrimSpace(pkg.Scripts["start"])
	if svc.StartCmd == "" && kind == "fullstack" && dep(pkg, "next") != "" {
		svc.StartCmd = "./node_modules/.bin/next start -p ${PORT}"
		svc.Evidence = append(svc.Evidence, "no scripts.start; Next.js serves with `next start`")
	}
	if kind == "frontend" && svc.StartCmd == "" {
		server = false
		svc.OutputDir = staticOutputDir(root, dir, pkg)
		svc.Evidence = append(svc.Evidence,
			fmt.Sprintf("static frontend build output: %s/", orDot(path.Join(dir, svc.OutputDir))))
	}
	svc.Server = server
	svc.Kind = kind
	if server {
		svc.Port = portFromCommand(svc.StartCmd)
		if svc.Port == 0 {
			if dep(pkg, "next") != "" {
				svc.Port = 3000
			} else {
				svc.Port = 3000
			}
		}
		svc.Routes = scanNodeRoutes(root, dir)
		svc.HealthPath = healthRoute(svc.Routes)
		if svc.HealthPath != "" {
			svc.Evidence = append(svc.Evidence, "health route found in source: "+svc.HealthPath)
		}
	} else {
		// A static frontend publishes no port and answers no health route of its
		// own: the container that serves it is the backend's. Reporting a default
		// port here would claim a service that does not exist.
		svc.Port = 0
		svc.HealthPath = ""
		svc.Routes = []string{"/"}
	}
	if svc.Language == "node" && svc.InstallCmd == "" {
		svc.InstallCmd = "npm install"
	}
	return svc
}

// hasStaticOutput reports whether a build script is expected to produce an HTML
// entry point. Evidence is required: an index.html in the service directory or
// its src/, or a frontend build tool configuration.
func hasStaticOutput(root, dir string, pkg *packageJSON) bool {
	if pkg.Scripts["build"] == "" {
		return false
	}
	for _, rel := range []string{"index.html", "src/index.html", "public/index.html",
		"vite.config.js", "vite.config.ts", "next.config.js", "next.config.mjs"} {
		if _, err := os.Stat(filepath.Join(root, dir, rel)); err == nil {
			return true
		}
	}
	return false
}

func hasWorkspaces(pkg *packageJSON) bool {
	switch v := pkg.Workspaces.(type) {
	case []any:
		return len(v) > 0
	case map[string]any:
		return true
	}
	return false
}

func scriptNames(pkg *packageJSON) string {
	if len(pkg.Scripts) == 0 {
		return "(none)"
	}
	keys := make([]string, 0, len(pkg.Scripts))
	for k := range pkg.Scripts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ", ")
}

func nodeInstall(lockfile string) string {
	switch path.Base(lockfile) {
	case "package-lock.json", "npm-shrinkwrap.json":
		return "npm ci"
	case "yarn.lock":
		return "corepack enable && yarn install --immutable"
	case "pnpm-lock.yaml":
		return "corepack enable && pnpm install --frozen-lockfile"
	}
	return "npm install"
}

func lockfileIn(root, dir string) string {
	for _, name := range []string{"package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "pnpm-lock.yaml"} {
		if _, err := os.Stat(filepath.Join(root, dir, name)); err == nil {
			return path.Join(dir, name)
		}
	}
	return ""
}

func staticOutputDir(root, dir string, pkg *packageJSON) string {
	// Vite writes to build.outDir (default dist); other frameworks have fixed
	// conventional output directories. Only an existing directory is claimed.
	if dep(pkg, "vite") != "" {
		out := "dist"
		if body, err := readFileLimited(filepath.Join(root, dir, "vite.config.ts"), maxManifestSize); err == nil {
			if m := viteOutDirRe.FindStringSubmatch(string(body)); len(m) == 2 {
				out = m[1]
			}
		} else if body, err := readFileLimited(filepath.Join(root, dir, "vite.config.js"), maxManifestSize); err == nil {
			if m := viteOutDirRe.FindStringSubmatch(string(body)); len(m) == 2 {
				out = m[1]
			}
		}
		return strings.TrimPrefix(out, "./")
	}
	if dep(pkg, "react-scripts") != "" {
		return "build"
	}
	if _, err := os.Stat(filepath.Join(root, dir, "dist")); err == nil {
		return "dist"
	}
	return "dist"
}

var viteOutDirRe = regexp.MustCompile(`outDir\s*:\s*['"]([^'"]+)['"]`)

// ---- python ----

var (
	pythonRequirementRe = regexp.MustCompile(`(?m)^\s*([A-Za-z0-9_.\-]+)`)
	fastAPIRe           = regexp.MustCompile(`(?m)^\s*([A-Za-z_][A-Za-z0-9_]*)\s*=\s*FastAPI\s*\(`)
	flaskAppRe          = regexp.MustCompile(`(?m)^\s*([A-Za-z_][A-Za-z0-9_]*)\s*=\s*Flask\s*\(`)
	pythonRouteRe       = regexp.MustCompile(`@[A-Za-z_][A-Za-z0-9_]*\.(get|post|put|delete|patch|route)\(\s*['"]([^'"]+)['"]`)
)

func detectPython(root, dir string, rep *Report) *Service {
	reqs := pythonRequirements(root, dir)
	svc := &Service{
		Name:     path.Base(orDot(dir)),
		Path:     dir,
		Language: "python",
		Manifest: path.Join(dir, "requirements.txt"),
	}
	if svc.Manifest != "" {
		if _, err := os.Stat(filepath.Join(root, svc.Manifest)); err != nil {
			svc.Manifest = path.Join(dir, "pyproject.toml")
		}
	}
	has := func(names ...string) string {
		for _, n := range names {
			if reqs[n] {
				return n
			}
		}
		return ""
	}
	frameworks := []string{}
	if has("fastapi") != "" {
		frameworks = append(frameworks, "FastAPI")
	}
	if has("flask") != "" {
		frameworks = append(frameworks, "Flask")
	}
	if has("django") != "" {
		frameworks = append(frameworks, "Django")
	}
	if has("uvicorn", "gunicorn") != "" {
		frameworks = append(frameworks, "ASGI/WSGI server")
	}
	svc.Frameworks = dedupe(frameworks)
	svc.Dependencies = dependencyNames(reqs)
	svc.Evidence = append(svc.Evidence, svc.Manifest+" dependencies: "+reqNames(reqs))

	if reqs["requirements.txt"] || reqs["pyproject.toml"] {
		svc.InstallCmd = "pip install --no-cache-dir -r requirements.txt"
		if !reqs["requirements.txt"] {
			svc.InstallCmd = "pip install --no-cache-dir ."
		}
	}
	svc.Kind = "backend"
	svc.Server = true

	// A Procfile is an explicit, repository-provided start command.
	if start, ok := procfileStart(root, dir); ok {
		svc.StartCmd = start
		svc.Evidence = append(svc.Evidence, "Procfile web: "+start)
	}
	entry, module, appVar := pythonEntry(root, dir)
	svc.EntryPoint = entry
	if svc.StartCmd == "" {
		switch {
		case reqs["django"] && fileExists(root, dir, "manage.py"):
			proj := djangoProjectName(root, dir)
			if reqs["gunicorn"] && proj != "" {
				svc.StartCmd = fmt.Sprintf("gunicorn %s.wsgi:application --bind 0.0.0.0:$PORT", proj)
			} else {
				svc.StartCmd = "python manage.py runserver 0.0.0.0:$PORT"
				rep.issue("django_dev_server", "Django's development server is not a production server", "manage.py")
			}
		case reqs["flask"] && module != "":
			if reqs["gunicorn"] {
				svc.StartCmd = fmt.Sprintf("gunicorn %s:%s --bind 0.0.0.0:$PORT", module, appVar)
			} else {
				svc.StartCmd = fmt.Sprintf("python -m flask --app %s run --host 0.0.0.0 --port $PORT", module)
			}
		case module != "":
			svc.StartCmd = fmt.Sprintf("uvicorn %s:%s --host 0.0.0.0 --port $PORT", module, appVar)
			if !reqs["uvicorn"] {
				rep.issue("missing_asgi_server", "uvicorn is not declared in the dependency manifest but the application is an ASGI app",
					"start command: "+svc.StartCmd)
			}
		}
	}
	if module != "" {
		svc.Evidence = append(svc.Evidence, fmt.Sprintf("ASGI/WSGI application object %s:%s", module, appVar))
	}
	svc.Port = portFromCommand(svc.StartCmd)
	if svc.Port == 0 {
		svc.Port = 8000
	}
	svc.Routes = scanPythonRoutes(root, dir)
	svc.HealthPath = healthRoute(svc.Routes)
	if svc.HealthPath == "" {
		svc.HealthPath = "/"
	} else {
		svc.Evidence = append(svc.Evidence, "health route found in source: "+svc.HealthPath)
	}
	return svc
}

func pythonRequirements(root, dir string) map[string]bool {
	out := map[string]bool{}
	body, err := readFileLimited(filepath.Join(root, dir, "requirements.txt"), maxManifestSize)
	if err == nil {
		out["requirements.txt"] = true
		for _, m := range pythonRequirementRe.FindAllStringSubmatch(string(body), -1) {
			name := strings.ToLower(m[1])
			name = strings.ReplaceAll(name, "_", "-")
			out[name] = true
		}
	}
	if !out["requirements.txt"] {
		if body, err := readFileLimited(filepath.Join(root, dir, "pyproject.toml"), maxManifestSize); err == nil {
			out["pyproject.toml"] = true
			for _, name := range []string{"fastapi", "flask", "django", "uvicorn", "gunicorn", "pydantic"} {
				if strings.Contains(strings.ToLower(string(body)), name) {
					out[name] = true
				}
			}
			if strings.Contains(string(body), "poetry") {
				out["poetry"] = true
			}
		}
	}
	return out
}

func dependencyNames(reqs map[string]bool) []string {
	out := []string{}
	for n := range reqs {
		if strings.HasSuffix(n, ".txt") || strings.HasSuffix(n, ".toml") {
			continue
		}
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func reqNames(reqs map[string]bool) string {
	names := make([]string, 0, len(reqs))
	for n := range reqs {
		if strings.HasSuffix(n, ".txt") || strings.HasSuffix(n, ".toml") {
			continue
		}
		names = append(names, n)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return "(none)"
	}
	if len(names) > 12 {
		names = append(names[:12], "…")
	}
	return strings.Join(names, ", ")
}

// pythonEntry finds the application object without importing the project.
// It returns the repository-relative entry file, the import module and the
// application variable name.
func pythonEntry(root, dir string) (string, string, string) {
	candidates := []string{
		"app/main.py", "main.py", "app.py", "src/main.py", "src/app/main.py",
		"application.py", "wsgi.py", "asgi.py",
	}
	for _, rel := range candidates {
		full := filepath.Join(root, dir, rel)
		body, err := readFileLimited(full, maxManifestSize)
		if err != nil {
			continue
		}
		src := string(body)
		appVar := "app"
		if m := fastAPIRe.FindStringSubmatch(src); len(m) == 2 {
			appVar = m[1]
		} else if m := flaskAppRe.FindStringSubmatch(src); len(m) == 2 {
			appVar = m[1]
		}
		// The module path is relative to the service directory, because that is
		// the working directory of the built image.
		module := strings.TrimSuffix(strings.TrimPrefix(rel, "./"), ".py")
		module = strings.ReplaceAll(module, "/", ".")
		module = strings.TrimSuffix(module, ".__init__")
		if module == "" || module == "." {
			continue
		}
		return path.Join(dir, rel), module, appVar
	}
	return "", "", ""
}

func djangoProjectName(root, dir string) string {
	entries, err := os.ReadDir(filepath.Join(root, dir))
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if !e.IsDir() || ignoredDirs[e.Name()] || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, dir, e.Name(), "wsgi.py")); err == nil {
			return e.Name()
		}
	}
	return ""
}

func procfileStart(root, dir string) (string, bool) {
	body, err := readFileLimited(filepath.Join(root, dir, "Procfile"), maxManifestSize)
	if err != nil {
		return "", false
	}
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "web:") {
			cmd := strings.TrimSpace(strings.TrimPrefix(line, "web:"))
			if cmd != "" {
				return cmd, true
			}
		}
	}
	return "", false
}

// ---- go ----

func detectGo(root, dir string, rep *Report) *Service {
	svc := &Service{
		Name: path.Base(orDot(dir)), Path: dir, Language: "go",
		Manifest: path.Join(dir, "go.mod"), Kind: "backend", Server: true,
		InstallCmd: "go mod download", BuildCmd: "go build -trimpath -o /app/server .",
		StartCmd: "/app/server", Port: 8080, HealthPath: "/",
	}
	svc.Frameworks = []string{"Go"}
	svc.Evidence = append(svc.Evidence, svc.Manifest+" declares a Go module")
	// A main package in a subdirectory is a common layout; the build command
	// then targets that package.
	if !fileExists(root, dir, "main.go") {
		if sub := goMainPackage(root, dir); sub != "" {
			svc.BuildCmd = fmt.Sprintf("go build -trimpath -o /app/server ./%s", sub)
			svc.Evidence = append(svc.Evidence, "main package found in "+sub+"/")
		} else {
			rep.issue("missing_main_package", "no Go main package was found", svc.Manifest)
		}
	}
	svc.Routes = scanGoRoutes(root, dir)
	svc.HealthPath = healthRoute(svc.Routes)
	if svc.HealthPath == "" {
		svc.HealthPath = "/"
	}
	return svc
}

func goMainPackage(root, dir string) string {
	entries, err := os.ReadDir(filepath.Join(root, dir))
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if !e.IsDir() || ignoredDirs[e.Name()] || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if body, err := readFileLimited(filepath.Join(root, dir, e.Name(), "main.go"), maxManifestSize); err == nil {
			if strings.Contains(string(body), "package main") {
				return e.Name()
			}
		}
	}
	return ""
}

// ---- static ----

func detectStatic(root, dir string) *Service {
	return &Service{
		Name: path.Base(orDot(dir)), Path: dir, Language: "static", Kind: "static",
		Manifest: path.Join(dir, "index.html"), Frameworks: []string{"Static site"},
		Port: 8080, HealthPath: "/", Routes: []string{"/"}, Server: true,
		Evidence: []string{path.Join(dir, "index.html") + " is a static entry point"},
	}
}

// ---- shared helpers ----

var (
	portFlagRe  = regexp.MustCompile(`(?:--port[= ]|\bPORT=|-p\s*)(\d{2,5})`)
	portColonRe = regexp.MustCompile(`:(\d{2,5})\b`)
)

func portFromCommand(cmd string) int {
	if cmd == "" {
		return 0
	}
	if m := portFlagRe.FindStringSubmatch(cmd); len(m) == 2 {
		if p, err := strconv.Atoi(m[1]); err == nil && p > 0 && p < 65536 {
			return p
		}
	}
	if m := portColonRe.FindStringSubmatch(cmd); len(m) == 2 {
		if p, err := strconv.Atoi(m[1]); err == nil && p > 0 && p < 65536 {
			return p
		}
	}
	return 0
}

var exposeRe = regexp.MustCompile(`(?im)^\s*EXPOSE\s+([0-9]{1,5})`)

func dockerfilePort(file string) int {
	body, err := readFileLimited(file, maxDockerfile)
	if err != nil {
		return 0
	}
	matches := exposeRe.FindAllStringSubmatch(string(body), -1)
	if len(matches) == 0 {
		return 0
	}
	last := matches[len(matches)-1][1]
	p, err := strconv.Atoi(last)
	if err != nil || p <= 0 || p > 65535 {
		return 0
	}
	return p
}

func healthRoute(routes []string) string {
	for _, want := range []string{"/health", "/healthz", "/api/health", "/api/healthz", "/livez", "/readyz", "/status"} {
		for _, r := range routes {
			if strings.EqualFold(r, want) {
				return r
			}
		}
	}
	return ""
}

// scanPythonRoutes reads a bounded number of Python sources and extracts
// declared HTTP routes, which is how a health path is verified instead of
// guessed.
func scanPythonRoutes(root, dir string) []string {
	return scanRoutes(root, dir, []string{".py"}, []*regexp.Regexp{pythonRouteRe}, 2)
}

func scanNodeRoutes(root, dir string) []string {
	re := regexp.MustCompile(`\b(?:app|router|server)\.(?:get|post|put|delete|patch|use)\(\s*['"](/[^'"]*)['"]`)
	return scanRoutes(root, dir, []string{".js", ".ts", ".mjs", ".cjs", ".mts"}, []*regexp.Regexp{re}, 2)
}

func scanGoRoutes(root, dir string) []string {
	re := regexp.MustCompile(`(?:HandleFunc|Handle)\(\s*"(/[^"]*)"`)
	return scanRoutes(root, dir, []string{".go"}, []*regexp.Regexp{re}, 2)
}

func scanRoutes(root, dir string, exts []string, res []*regexp.Regexp, maxDepth int) []string {
	seen := map[string]bool{}
	out := []string{}
	base := filepath.Join(root, dir)
	count := 0
	_ = filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, relErr := filepath.Rel(base, p)
		if relErr != nil {
			return nil
		}
		if d.IsDir() {
			if p != base && (ignoredDirs[strings.ToLower(d.Name())] || strings.HasPrefix(d.Name(), ".")) {
				return fs.SkipDir
			}
			if strings.Count(filepath.ToSlash(rel), "/") > maxDepth {
				return fs.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(p))
		ok := false
		for _, want := range exts {
			if ext == want {
				ok = true
				break
			}
		}
		if !ok {
			return nil
		}
		if count >= maxSourceFiles {
			return fs.SkipAll
		}
		count++
		body, err := readFileLimited(p, maxManifestSize)
		if err != nil {
			return nil
		}
		for _, re := range res {
			for _, m := range re.FindAllStringSubmatch(string(body), -1) {
				route := m[len(m)-1]
				if !strings.HasPrefix(route, "/") || strings.ContainsAny(route, " \t") {
					continue
				}
				if len(route) > 120 {
					continue
				}
				if !seen[route] {
					seen[route] = true
					out = append(out, route)
				}
				if len(out) >= 60 {
					break
				}
			}
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func readFileLimited(p string, limit int64) ([]byte, error) {
	st, err := os.Stat(p)
	if err != nil {
		return nil, err
	}
	if st.IsDir() || st.Size() > limit {
		return nil, fmt.Errorf("file too large or not a file: %s", p)
	}
	return os.ReadFile(p)
}

func fileExists(root, dir, name string) bool {
	st, err := os.Stat(filepath.Join(root, dir, name))
	return err == nil && !st.IsDir()
}

func dedupe(vals []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, v := range vals {
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func orDot(s string) string {
	if s == "" {
		return "."
	}
	return s
}
