// Package remediate implements Dockyard's repair policy.
//
// It is deliberately a policy engine, not an agent: repairs are chosen from a
// closed set of rules, each with a deterministic precondition, a bounded number
// of attempts and a verification step. Anything that could change application
// behaviour, security boundaries or persistent configuration is proposed and
// requires an explicit operator decision; anything outside the rule set is
// refused with the reason.
package remediate

import (
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/dockyard/dockyard/internal/diagnose"
	"github.com/dockyard/dockyard/internal/intel"
	"github.com/dockyard/dockyard/internal/store"
)

// Limits are the safety bounds from the deployment policy. They are constants
// rather than configuration on purpose: a deployment must not be able to raise
// its own retry budget.
const (
	// MaxAttempts is the total number of automatic remediation attempts
	// allowed for one deployment.
	MaxAttempts = 3
	// MaxTransientRetries bounds retries of a condition that may pass on its
	// own (a registry blip, a Docker daemon restart).
	MaxTransientRetries = 2
	// BackoffBase is the first retry delay; it doubles per attempt.
	BackoffBase = 3 * time.Second
)

// Change is one field-level modification Dockyard would make.
type Change struct {
	Field string `json:"field"`
	From  string `json:"from"`
	To    string `json:"to"`
}

// Proposal is an auditable repair plan. Every field is persisted so the UI can
// show what was detected, what Dockyard wanted to change, why, and how it would
// be verified.
type Proposal struct {
	Rule             string   `json:"rule"`
	IssueID          string   `json:"issue_id"`
	Reason           string   `json:"reason"`
	Evidence         []string `json:"evidence"`
	Automated        bool     `json:"automated"`
	RequiresApproval bool     `json:"requires_approval"`
	Verification     string   `json:"verification"`
	Changes          []Change `json:"changes"`
	// Dockerfile is the generated configuration, when the repair is a build
	// definition. It is applied in the build workspace, never in the repository.
	Dockerfile string        `json:"dockerfile,omitempty"`
	Backoff    time.Duration `json:"-"`
	Port       int           `json:"port,omitempty"`
	HealthPath string        `json:"health_path,omitempty"`
}

// Input is the state a decision is made from.
type Input struct {
	Diagnosis diagnose.Diagnosis
	Report    *intel.Report
	Config    store.BuildConfig
	// Attempts is how many automatic repairs this deployment has already made.
	Attempts int
	// RuleAttempts counts attempts per rule, so the same repair is never
	// applied twice.
	RuleAttempts map[string]int
}

// automatedRules is the closed set of repairs Dockyard may apply on its own.
// Every entry is deterministic (the evidence proves the change is correct),
// bounded and reversible: it changes only how Dockyard builds or probes the
// application, never the application's source or its behaviour.
var automatedRules = map[string]bool{
	"dockerfile_path_resolved":     true,
	"nested_service_configuration": true,
	"health_path_corrected":        true,
	"port_corrected":               true,
	"transient_retry":              true,
	// A generated Dockerfile is Dockyard's own output, so regenerating it is
	// always inside Dockyard's authority.
	"generated_paths_regenerated": true,
	// Changing the build context is a configuration change proven by repository
	// evidence, and the new context is validated inside the checkout.
	"build_root_corrected": true,
}

// approvalRules change deployment architecture and therefore always require an
// operator decision, recorded in the project configuration.
var approvalRules = map[string]bool{
	"generated_configuration": true,
	// An exception to .dockerignore changes which files the build sees. It is
	// applied to the build workspace only, and only after approval.
	"dockerignore_exception": true,
}

// prohibited lists failure classes Dockyard refuses to repair automatically,
// with the operator-facing reason. This is the security boundary: no rule may
// override it.
var prohibited = map[string]string{
	diagnose.CodeCompilationFailed:       "application source code is not modified by Dockyard",
	diagnose.CodeDependencyNotFound:      "inventing or pinning a dependency version could change application behaviour",
	diagnose.CodeSecretExposed:           "credentials are never handled by the repair engine; rotate and configure them yourself",
	diagnose.CodeMissingEnvVar:           "environment variable values are never invented",
	diagnose.CodeMemoryExhausted:         "raising resource limits changes cost and capacity policy",
	diagnose.CodeDiskExhausted:           "freeing host disk space requires an operator decision",
	diagnose.CodeUnsafeContainer:         "security controls are never disabled to make a deployment pass",
	diagnose.CodeUnauthorized:            "authorisation failures are not repaired",
	diagnose.CodeDependencyDown:          "an external dependency cannot be repaired from here",
	diagnose.CodeDependencyInstallFailed: "the dependency manifest is application configuration",
}

// Propose chooses at most one repair. It returns a nil proposal and a reason
// when no safe automatic repair exists.
func Propose(in Input) (*Proposal, string) {
	if in.Attempts >= MaxAttempts {
		return nil, fmt.Sprintf("the automatic repair budget for this deployment is exhausted (%d attempts)", in.Attempts)
	}
	if reason, denied := prohibited[in.Diagnosis.Code]; denied {
		return nil, reason
	}

	if p := investigateRepair(in); p != nil {
		return p, ""
	}
	if p := dockerfilePathRepair(in); p != nil {
		return p, ""
	}
	if p := portRepair(in); p != nil {
		return p, ""
	}
	if p := healthPathRepair(in); p != nil {
		return p, ""
	}
	if p := transientRepair(in); p != nil {
		return p, ""
	}
	switch in.Diagnosis.Code {
	case diagnose.CodeBuildDefinitionMissing, diagnose.CodeBuildContextInvalid:
		return nil, "the repository does not declare a buildable service; add a Dockerfile or a dependency manifest"
	case diagnose.CodeHealthEndpointWrong:
		return nil, "the probe path is wrong, but no alternative route could be verified from the application source"
	case diagnose.CodeInvalidStartCommand:
		return nil, "the start command must be corrected by a person; it defines how the application runs"
	case diagnose.CodeProcessExited, diagnose.CodeAppCrash:
		return nil, "the application exited during startup; its own log output is the evidence a developer needs"
	}
	// Never answer with a bare "no repair exists": say what to inspect and
	// change, from the evidence Dockyard collected.
	if in.Diagnosis.NextAction != "" {
		return nil, in.Diagnosis.NextAction
	}
	return nil, "no deterministic repair exists for " + in.Diagnosis.Code +
		"; inspect the build output and the referenced paths, then change the build configuration"
}

// investigateRepair maps a repository-aware root cause to a repair. Only a cause
// that the evidence proves reaches a rule; an ambiguous cause returns nil so the
// caller reports manual intervention instead of guessing.
func investigateRepair(in Input) *Proposal {
	d := in.Diagnosis
	bx := d.Investigation
	switch d.RootCauseCode {
	case diagnose.RootGeneratedDockerfile:
		reason := "Dockyard generated this Dockerfile and it copies paths the build context cannot contain"
		evidence := append([]string{}, d.Evidence...)
		if bx != nil {
			reason = "the generated Dockerfile copies " + strings.Join(bx.SourcePaths, ", ") +
				" while the build context is " + orDot(bx.BuildContext)
		}
		return &Proposal{
			Rule:         "generated_paths_regenerated",
			IssueID:      "generated_dockerfile_invalid:" + orDot(d.Service),
			Reason:       reason,
			Evidence:     evidence,
			Automated:    true,
			Verification: "the regenerated Dockerfile copies paths relative to the build context and the image builds",
			Changes:      []Change{},
		}
	case diagnose.RootServiceRootMismatch, diagnose.RootBuildContextMismatch:
		if bx == nil || bx.SuggestedContext == "" || in.Config.BuildRoot == bx.SuggestedContext {
			return nil
		}
		return &Proposal{
			Rule:    "build_root_corrected",
			IssueID: "build_context_mismatch:" + orDot(in.Config.BuildRoot),
			Reason: "the referenced file exists at " + path.Dir(firstActual(bx)) +
				", so the build context must be " + orDot(bx.SuggestedContext) + "/",
			Evidence:     append([]string{}, d.Evidence...),
			Automated:    true,
			Verification: "the image builds from the corrected context and copies the file the instruction names",
			Changes: []Change{{
				Field: "build_config.build_root", From: orDot(in.Config.BuildRoot), To: bx.SuggestedContext,
			}},
		}
	case diagnose.RootDockerignoreExclude:
		if bx == nil {
			return nil
		}
		for _, p := range bx.Paths {
			if p.Status != diagnose.StatusIgnored {
				continue
			}
			exception := "!" + contextRelative(p.Resolved, in.Config.BuildRoot)
			for _, existing := range in.Config.DockerignoreExceptions {
				if existing == exception {
					return nil // already approved and applied
				}
			}
			return &Proposal{
				Rule:             "dockerignore_exception",
				IssueID:          "dockerignore_exclusion:" + p.Resolved,
				Reason:           fmt.Sprintf("%q is excluded by the .dockerignore rule %q, so Docker never receives it", p.Path, p.IgnoreRule),
				Evidence:         append([]string{"rule: " + p.IgnoreRule}, d.Evidence...),
				Automated:        false,
				RequiresApproval: true,
				Verification:     "the file is part of the build context and the COPY step finds it",
				Changes: []Change{{
					Field: "build_config.dockerignore_exception", From: p.IgnoreRule, To: exception,
				}},
			}
		}
	}
	return nil
}

func firstActual(bx *diagnose.BuildEvidence) string {
	for _, p := range bx.Paths {
		if p.ActualPath != "" {
			return p.ActualPath
		}
	}
	return "the repository"
}

// contextRelative turns a repository-relative path into a path relative to the
// build context, which is what a .dockerignore pattern matches against.
func contextRelative(resolved, buildRoot string) string {
	root := strings.Trim(buildRoot, "/")
	if root != "" {
		return strings.TrimPrefix(strings.TrimPrefix(resolved, root), "/")
	}
	return strings.TrimPrefix(resolved, "/")
}

// ProposeForRepository produces a repair for a repository-level blocking
// finding (before any build has failed), for example a monorepo that can be
// combined into one image.
func ProposeForRepository(rep *intel.Report, cfg store.BuildConfig) (*Proposal, string) {
	if rep == nil {
		return nil, "the repository could not be inspected"
	}
	switch rep.Mode {
	case intel.ModeComposed:
		if cfg.Architecture == "generated" && rep.GeneratedDockerfile != "" {
			return nil, "" // already approved; nothing to propose
		}
		p := &Proposal{
			Rule:             "generated_configuration",
			IssueID:          "multi_service_repository:repository",
			Reason:           "the repository has no Dockerfile and contains more than one service; Dockyard can build one image that serves the API and the compiled frontend, but that changes the deployment architecture",
			Automated:        false,
			RequiresApproval: true,
			Verification:     "the built image answers the API health path and serves the compiled frontend index",
			Dockerfile:       rep.GeneratedDockerfile,
			Port:             rep.Port,
			HealthPath:       rep.HealthPath,
			Evidence:         append([]string{}, rep.GeneratedFrom...),
			Changes: []Change{{
				Field: "build_config.architecture",
				From:  cfg.Architecture,
				To:    "generated",
			}},
		}
		if rep.Primary != nil {
			p.Evidence = append(p.Evidence,
				"application service: "+orDot(rep.Primary.Path)+"/ ("+strings.Join(rep.Primary.Frameworks, ", ")+")",
				"static frontend: "+orDot(rep.Frontend.Path)+"/ ("+strings.Join(rep.Frontend.Frameworks, ", ")+")")
		}
		return p, ""
	case intel.ModeSingle:
		if rep.BuildRoot == "" {
			return nil, ""
		}
		return &Proposal{
			Rule:         "nested_service_configuration",
			IssueID:      "nested_service_root:" + rep.BuildRoot,
			Reason:       "the only deployable service is in " + rep.BuildRoot + "/, so the build context is that directory",
			Automated:    true,
			Verification: "the image is built from the directory that contains the dependency manifest",
			Evidence:     []string{rep.Services[0].Manifest},
			Changes: []Change{{
				Field: "build_config.dockerfile",
				From:  cfg.Dockerfile,
				To:    "(generated in " + rep.BuildRoot + "/)",
			}},
			Dockerfile: rep.GeneratedDockerfile,
			Port:       rep.Port,
		}, ""
	}
	return nil, ""
}

func dockerfilePathRepair(in Input) *Proposal {
	if in.Config.Dockerfile == "" || in.Report == nil || len(in.Report.NestedDockerfiles) == 0 {
		return nil
	}
	if in.Diagnosis.Code != diagnose.CodeDockerfileInvalid && in.Diagnosis.Code != diagnose.CodeBuildDefinitionMissing {
		return nil
	}
	candidate := in.Report.NestedDockerfiles[0]
	if candidate == in.Config.Dockerfile {
		return nil
	}
	return &Proposal{
		Rule:         "dockerfile_path_resolved",
		IssueID:      "dockerfile_path_invalid:repository",
		Reason:       fmt.Sprintf("the configured Dockerfile %q does not exist, and %q does in the same checkout", in.Config.Dockerfile, candidate),
		Automated:    true,
		Verification: "docker build loads the resolved Dockerfile from inside the checkout",
		Evidence:     []string{"build_config.dockerfile=" + in.Config.Dockerfile, "found: " + candidate},
		Changes:      []Change{{Field: "build_config.dockerfile", From: in.Config.Dockerfile, To: candidate}},
	}
}

func portRepair(in Input) *Proposal {
	if in.Diagnosis.Code != diagnose.CodePortNotListening || in.Diagnosis.DetectedPort == 0 {
		return nil
	}
	if in.Config.Port == in.Diagnosis.DetectedPort {
		return nil
	}
	return &Proposal{
		Rule:         "port_corrected",
		IssueID:      "port_mismatch:container",
		Reason:       fmt.Sprintf("the application reported that it listens on port %d, while the deployment published %d", in.Diagnosis.DetectedPort, in.Config.Port),
		Automated:    true,
		Verification: "the replacement container publishes the detected port and answers its health path",
		Evidence:     append([]string{fmt.Sprintf("detected listening port: %d", in.Diagnosis.DetectedPort)}, in.Diagnosis.Evidence...),
		Changes:      []Change{{Field: "build_config.port", From: fmt.Sprint(in.Config.Port), To: fmt.Sprint(in.Diagnosis.DetectedPort)}},
		Port:         in.Diagnosis.DetectedPort,
	}
}

func healthPathRepair(in Input) *Proposal {
	if in.Diagnosis.Code != diagnose.CodeHealthEndpointWrong || in.Report == nil || in.Report.Primary == nil {
		return nil
	}
	verified := ""
	for _, route := range in.Report.Primary.Routes {
		for _, want := range []string{"/health", "/healthz", "/api/health", "/api/healthz", "/livez", "/readyz", "/status"} {
			if strings.EqualFold(route, want) && !strings.EqualFold(route, in.Config.HealthPath) {
				verified = route
				break
			}
		}
		if verified != "" {
			break
		}
	}
	if verified == "" {
		return nil
	}
	return &Proposal{
		Rule:         "health_path_corrected",
		IssueID:      "health_path_unverified:application",
		Reason:       fmt.Sprintf("the probe path %q does not exist, but the application source declares %q", in.Config.HealthPath, verified),
		Automated:    true,
		Verification: "the health probe returns a 2xx/3xx status on the declared route",
		Evidence:     []string{"route declared in " + in.Report.Primary.Manifest, "probe path in use: " + in.Config.HealthPath},
		Changes:      []Change{{Field: "build_config.health_path", From: in.Config.HealthPath, To: verified}},
		HealthPath:   verified,
	}
}

func transientRepair(in Input) *Proposal {
	if !in.Diagnosis.Retryable {
		return nil
	}
	if in.RuleAttempts["transient_retry"] >= MaxTransientRetries {
		return nil
	}
	backoff := BackoffBase
	for i := 0; i < in.RuleAttempts["transient_retry"]; i++ {
		backoff *= 2
	}
	return &Proposal{
		Rule:         "transient_retry",
		IssueID:      in.Diagnosis.Code,
		Reason:       "the failure is transient (network, registry or engine availability), so the same inputs are retried with backoff",
		Automated:    true,
		Verification: "the retried step completes and the deployment reaches the next state",
		Evidence:     in.Diagnosis.Evidence,
		Changes:      []Change{},
		Backoff:      backoff,
	}
}

// Authorize is the deterministic policy gate. It ignores any instruction that
// originates in repository content; only the rule table decides.
func Authorize(p *Proposal) (allowed bool, requiresApproval bool, reason string) {
	if p == nil {
		return false, false, "no proposal"
	}
	if approvalRules[p.Rule] {
		return true, true, "this repair changes the deployment architecture"
	}
	if automatedRules[p.Rule] {
		return true, false, "this repair is deterministic, bounded and reversible"
	}
	return false, false, "rule " + p.Rule + " is not in the automatic repair allow-list"
}

// Apply returns the configuration a proposal produces. It is pure so the same
// change can be applied by the worker (mid-deployment) and by the API (when an
// operator approves a proposal), and the result is always identical.
func Apply(cfg store.BuildConfig, changes []Change, port int, healthPath string) store.BuildConfig {
	next := cfg
	for _, c := range changes {
		switch c.Field {
		case "build_config.dockerfile":
			next.Dockerfile = c.To
		case "build_config.health_path":
			next.HealthPath = c.To
		case "build_config.port":
			if v, err := strconv.Atoi(c.To); err == nil {
				next.Port = v
			}
		case "build_config.start_cmd":
			next.StartCmd = c.To
		case "build_config.architecture":
			next.Architecture = c.To
		case "build_config.build_root":
			next.BuildRoot = c.To
		case "build_config.dockerignore_exception":
			if strings.HasPrefix(c.To, "!") {
				found := false
				for _, existing := range next.DockerignoreExceptions {
					if existing == c.To {
						found = true
					}
				}
				if !found {
					next.DockerignoreExceptions = append(next.DockerignoreExceptions, c.To)
				}
			}
		}
	}
	if port > 0 {
		next.Port = port
	}
	if healthPath != "" {
		next.HealthPath = healthPath
	}
	return next
}

// NextAttempts computes the retry count after a failed verification, so a rule
// is never retried forever.
func NextAttempts(attempts int, rule string, ruleAttempts map[string]int) int {
	next := attempts + 1
	if ruleAttempts == nil {
		ruleAttempts = map[string]int{}
	}
	ruleAttempts[rule]++
	if next > MaxAttempts {
		return MaxAttempts
	}
	return next
}

func orDot(s string) string {
	if s == "" {
		return "."
	}
	return s
}
