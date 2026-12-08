// Package preflight validates a repository inspection result before any build
// starts. Every finding carries the evidence it was derived from, a probable
// cause, a proposed resolution and whether Dockyard is permitted to apply that
// resolution automatically.
//
// Preflight never blocks a deployment for an informational finding, and it never
// silently repairs anything: it produces a report and a policy decision.
package preflight

import (
	"fmt"
	"sort"
	"strings"

	"github.com/dockyard/dockyard/internal/intel"
	"github.com/dockyard/dockyard/internal/store"
)

// Severity orders findings by what the operator has to do about them.
type Severity string

const (
	// SeverityInfo never blocks anything.
	SeverityInfo Severity = "info"
	// SeverityWarning is worth knowing but the deployment may proceed.
	SeverityWarning Severity = "warning"
	// SeverityRecoverable can be repaired deterministically and safely.
	SeverityRecoverable Severity = "recoverable"
	// SeverityUserAction needs a human decision.
	SeverityUserAction Severity = "requires_user_action"
	// SeveritySecurity is a critical security condition.
	SeveritySecurity Severity = "critical_security"
)

// Finding is one structured preflight result.
type Finding struct {
	ID               string   `json:"id"`
	Rule             string   `json:"rule"`
	Severity         Severity `json:"severity"`
	Component        string   `json:"component"`
	Evidence         []string `json:"evidence"`
	RootCause        string   `json:"root_cause"`
	Resolution       string   `json:"proposed_resolution"`
	AutoRemediable   bool     `json:"auto_remediable"`
	RequiresApproval bool     `json:"requires_approval"`
	Verification     string   `json:"verification"`
}

// Report is the preflight verdict for one deployment.
type Report struct {
	Ready    bool      `json:"build_ready"`
	Blocked  bool      `json:"blocked"`
	Findings []Finding `json:"findings"`
	Summary  string    `json:"summary"`
	// Generation records whether a configuration was generated and from which
	// evidence, so provenance is visible next to the findings.
	Generated     bool     `json:"configuration_generated"`
	GeneratedFrom []string `json:"generated_from,omitempty"`
}

// Input is everything preflight needs. It is deliberately small: preflight does
// not touch the network or Docker.
type Input struct {
	Report   *intel.Report
	Config   store.BuildConfig
	EnvKeys  []string
	Language string
}

var ruleTitles = map[string]string{
	"dockerfile_path_invalid":     "Configured Dockerfile path is not present",
	"configured_language_missing": "Configured language has no project files",
	"missing_build_definition":    "No build definition found",
	"nested_service_root":         "Application lives in a nested directory",
	"multi_service_repository":    "Repository contains several services",
	"ambiguous_root_build":        "Several build definitions share the repository root",
	"missing_lockfile":            "Dependency installation is not reproducible",
	"missing_start_command":       "No start command could be determined",
	"health_path_unverified":      "Configured health path is not backed by a route",
	"port_mismatch":               "Configured port differs from the detected application port",
	"required_env_missing":        "Required environment variable is not configured",
	"secret_in_repository":        "Credential material is committed to the repository",
	"missing_asgi_server":         "ASGI application without a declared server",
	"django_dev_server":           "Framework development server selected",
	"missing_main_package":        "No executable entry point found",
	"generated_system_packages":   "System libraries required by Python dependencies",
	"generated_configuration":     "Configuration generated from repository evidence",
}

func id(rule, component string) string {
	comp := strings.ReplaceAll(strings.Trim(component, "/"), "/", ".")
	if comp == "" {
		comp = "repository"
	}
	return rule + ":" + comp
}

func newFinding(rule, component string, sev Severity, cause, resolution string) Finding {
	title := ruleTitles[rule]
	if title == "" {
		title = rule
	}
	return Finding{
		ID:         id(rule, component),
		Rule:       rule,
		Severity:   sev,
		Component:  component,
		RootCause:  cause,
		Resolution: resolution,
	}
}

// Assess runs every preflight rule against the inspection result.
func Assess(in Input) Report {
	rep := in.Report
	out := Report{Findings: []Finding{}, Summary: "no findings"}
	if rep == nil {
		out.Blocked = true
		f := newFinding("missing_build_definition", "repository", SeverityUserAction,
			"the repository could not be inspected", "check that the repository is reachable and contains a project")
		out.Findings = append(out.Findings, f)
		out.Summary = "inspection failed"
		return out
	}
	env := map[string]bool{}
	for _, k := range in.EnvKeys {
		env[strings.ToUpper(k)] = true
	}
	// PORT is always injected by the runtime, so it is never "missing".
	env["PORT"] = true

	for _, issue := range rep.Issues {
		f := findingForIssue(rep, issue, in)
		out.Findings = append(out.Findings, f)
	}

	if rep.Mode == intel.ModeDockerfile {
		if port := in.Config.Port; port > 0 && rep.Port > 0 && port != rep.Port {
			f := newFinding("port_mismatch", "Dockerfile", SeverityWarning,
				fmt.Sprintf("build_config.port is %d but the Dockerfile exposes %d", port, rep.Port),
				fmt.Sprintf("set build_config.port to %d", rep.Port))
			f.Evidence = []string{"build_config.port=" + fmt.Sprint(port), "EXPOSE " + fmt.Sprint(rep.Port), rep.DockerfilePath}
			f.AutoRemediable = true
			f.Verification = "the container publishes the configured port and answers its health path"
			out.Findings = append(out.Findings, f)
		}
	}

	// Lockfiles: only required when a dependency manifest exists.
	for _, svc := range rep.Services {
		if svc.Language == "node" && svc.Lockfile == "" {
			f := newFinding("missing_lockfile", svc.Path, SeverityWarning,
				"package.json has no package-lock.json / yarn.lock / pnpm-lock.yaml, so installs are not reproducible",
				"commit a lockfile; Dockyard falls back to `npm install` until then")
			f.Evidence = []string{svc.Manifest, "install command: " + svc.InstallCmd}
			f.Verification = "`npm ci` is used for the next build"
			out.Findings = append(out.Findings, f)
		}
		if svc.Language == "python" && strings.HasSuffix(svc.Manifest, "pyproject.toml") {
			f := newFinding("missing_lockfile", svc.Path, SeverityInfo,
				"pyproject.toml has no lockfile; dependency versions are resolved at build time",
				"pin versions or commit a lockfile for reproducible builds")
			f.Evidence = []string{svc.Manifest}
			out.Findings = append(out.Findings, f)
		}
		if svc.Server && svc.StartCmd == "" {
			f := newFinding("missing_start_command", svc.Path, SeverityUserAction,
				"no start command could be derived from the repository",
				"set build_config.start_cmd to the command that starts the application")
			f.Evidence = append([]string{svc.Manifest}, svc.Evidence...)
			f.Verification = "the built image starts and answers its health path"
			out.Findings = append(out.Findings, f)
		}
		if svc.HealthPath == "" && in.Config.HealthPath == "" {
			f := newFinding("health_path_unverified", svc.Path, SeverityWarning,
				"no health route was found in the application source",
				"the deployment is verified against `/`; set build_config.health_path if the application exposes a health endpoint")
			f.Evidence = append([]string{svc.Manifest}, svc.Evidence...)
			f.Verification = "GET / returns a non-error status"
			out.Findings = append(out.Findings, f)
		}
		if svc.Language == "python" {
			if pkgs := svc.SystemPackages(); len(pkgs) > 0 {
				f := newFinding("generated_system_packages", svc.Path, SeverityInfo,
					"declared Python dependencies need operating-system libraries",
					"the generated image installs "+strings.Join(pkgs, ", "))
				f.Evidence = []string{svc.Manifest + ": " + strings.Join(svc.Dependencies, ", ")}
				out.Findings = append(out.Findings, f)
			}
		}
	}

	// Required environment variables, verified against the project's real set.
	for _, need := range rep.RequiredEnv {
		if env[strings.ToUpper(need.Name)] {
			continue
		}
		f := newFinding("required_env_missing", need.Name, SeverityUserAction,
			"the application reads this variable with bracket access, which raises when it is unset",
			"add "+need.Name+" to the project environment variables")
		f.Evidence = []string{need.Evidence}
		f.Verification = "the deployment records a health check after " + need.Name + " is configured"
		out.Findings = append(out.Findings, f)
	}

	// Committed credentials: never repaired automatically, never displayed.
	for _, risk := range rep.SecretRisks {
		f := newFinding("secret_in_repository", risk.Path, SeveritySecurity,
			"the repository contains credential material ("+risk.Kind+")",
			"rotate the credential, remove it from the repository and load it from the project environment")
		f.Evidence = []string{risk.Path + " (" + risk.Kind + ")"}
		f.Verification = "the file no longer exists in the checked-out commit"
		out.Findings = append(out.Findings, f)
	}

	if rep.Mode == intel.ModeComposed || rep.Mode == intel.ModeSingle {
		if rep.GeneratedDockerfile != "" || rep.Mode == intel.ModeSingle {
			f := newFinding("generated_configuration", orRoot(rep.BuildRoot), SeverityInfo,
				"the repository has no Dockerfile, so Dockyard derived one from its manifests",
				"configuration is generated in the build workspace only; the repository is never modified")
			f.Evidence = append([]string{}, rep.GeneratedFrom...)
			if rep.GeneratedDockerfile != "" {
				f.Evidence = append(f.Evidence, "generated from: "+strings.Join(rep.GeneratedFrom, ", "))
			}
			out.Generated = true
			out.GeneratedFrom = rep.GeneratedFrom
			out.Findings = append(out.Findings, f)
		}
	}

	sortFindings(out.Findings)
	out.Blocked, out.Ready, out.Summary = summarise(out.Findings)
	return out
}

func orRoot(p string) string {
	if strings.TrimSpace(p) == "" {
		return "repository"
	}
	return p
}

func findingForIssue(rep *intel.Report, issue intel.Issue, in Input) Finding {
	switch issue.Code {
	case "dockerfile_path_invalid":
		f := newFinding("dockerfile_path_invalid", "repository", SeverityRecoverable,
			issue.Message,
			"select the Dockerfile that exists in the checkout instead of the configured path")
		f.Evidence = issue.Evidence
		f.AutoRemediable = hasNestedDockerfileHint(rep)
		f.Verification = "the configured path exists in the checkout before docker build runs"
		return f
	case "configured_language_missing":
		f := newFinding("configured_language_missing", "repository", SeverityUserAction,
			issue.Message, "clear build_config.language or point the project at a repository that matches it")
		f.Evidence = issue.Evidence
		return f
	case "missing_build_definition":
		f := newFinding("missing_build_definition", "repository", SeverityUserAction,
			issue.Message, "add a Dockerfile, a dependency manifest or an explicit build configuration")
		f.Evidence = issue.Evidence
		f.Verification = "inspection finds at least one build definition"
		return f
	case "nested_service_root":
		f := newFinding("nested_service_root", strings.TrimSuffix(issue.Evidence[0], "/package.json"), SeverityInfo,
			issue.Message,
			"the build uses that directory as its context automatically")
		f.Evidence = issue.Evidence
		f.AutoRemediable = true
		f.Verification = "the build context is the directory that contains the manifest"
		return f
	case "multi_service_repository":
		sev := SeverityUserAction
		f := newFinding("multi_service_repository", "repository", sev,
			issue.Message,
			"split the services into separate Dockyard projects, or add a Dockerfile that runs one process")
		f.Evidence = issue.Evidence
		f.Verification = "one image starts one process and answers its health path"
		return f
	case "ambiguous_root_build":
		f := newFinding("ambiguous_root_build", "repository", SeverityUserAction,
			issue.Message, "set build_config.language or add a Dockerfile so the build is unambiguous")
		f.Evidence = issue.Evidence
		return f
	case "missing_asgi_server":
		f := newFinding("missing_asgi_server", "application", SeverityWarning,
			issue.Message, "declare uvicorn (or gunicorn) in requirements.txt")
		f.Evidence = issue.Evidence
		f.Verification = "the start command is available in the built image"
		return f
	case "django_dev_server":
		f := newFinding("django_dev_server", "application", SeverityWarning,
			issue.Message, "add gunicorn to the dependencies so a production WSGI server is used")
		f.Evidence = issue.Evidence
		return f
	case "missing_main_package":
		f := newFinding("missing_main_package", "repository", SeverityUserAction,
			issue.Message, "add a main package or set build_config.build_cmd")
		f.Evidence = issue.Evidence
		return f
	case "configured_language_unsupported":
		f := newFinding("configured_language_missing", "repository", SeverityUserAction, issue.Message,
			"use node, python, go, dockerfile or leave the language empty for auto-detection")
		f.Evidence = issue.Evidence
		return f
	}
	f := newFinding(issue.Code, "repository", SeverityWarning, issue.Message, "review the repository configuration")
	f.Evidence = issue.Evidence
	return f
}

func hasNestedDockerfileHint(rep *intel.Report) bool {
	for _, n := range rep.Notes {
		if strings.Contains(n, "nested build definitions") {
			return true
		}
	}
	return false
}

func sortFindings(fs []Finding) {
	rank := func(s Severity) int {
		switch s {
		case SeveritySecurity:
			return 0
		case SeverityUserAction:
			return 1
		case SeverityRecoverable:
			return 2
		case SeverityWarning:
			return 3
		}
		return 4
	}
	sort.SliceStable(fs, func(i, j int) bool {
		if rank(fs[i].Severity) != rank(fs[j].Severity) {
			return rank(fs[i].Severity) < rank(fs[j].Severity)
		}
		return fs[i].ID < fs[j].ID
	})
}

func summarise(fs []Finding) (blocked, ready bool, summary string) {
	counts := map[Severity]int{}
	for _, f := range fs {
		counts[f.Severity]++
		switch f.Severity {
		case SeveritySecurity, SeverityUserAction:
			blocked = true
		}
	}
	ready = !blocked
	if len(fs) == 0 {
		return false, true, "no findings"
	}
	parts := []string{}
	for _, sev := range []Severity{SeveritySecurity, SeverityUserAction, SeverityRecoverable, SeverityWarning, SeverityInfo} {
		if counts[sev] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", counts[sev], sev))
		}
	}
	return blocked, ready, strings.Join(parts, ", ")
}

// Blocking returns the findings that prevent a build.
func (r Report) Blocking() []Finding {
	out := []Finding{}
	for _, f := range r.Findings {
		if f.Severity == SeverityUserAction || f.Severity == SeveritySecurity {
			out = append(out, f)
		}
	}
	return out
}
