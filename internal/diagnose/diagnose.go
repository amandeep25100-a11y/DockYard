// Package diagnose turns a deployment failure into a structured diagnosis.
//
// Classification is code-first: the build and runtime planes return typed
// failures with stable codes, and log scanning is only the fallback for
// failures that arrive as raw process output. A diagnosis always names the
// stage, the evidence it used and whether a retry is plausible, so remediation
// can be decided by policy instead of by string matching in the control plane.
package diagnose

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Category groups failure codes for metrics and the UI.
type Category string

const (
	CategoryBuild          Category = "build"
	CategoryRuntime        Category = "runtime"
	CategoryHealth         Category = "health_check"
	CategoryInfrastructure Category = "infrastructure"
	CategorySecurity       Category = "security"
)

// Severity is how much the failure threatens the platform or the data.
type Severity string

const (
	SeverityLow      Severity = "low"
	SeverityMedium   Severity = "medium"
	SeverityHigh     Severity = "high"
	SeverityCritical Severity = "critical"
)

// Failure codes. These are stable identifiers: they appear in the database, in
// metrics and in the API, so they must not be renamed casually.
const (
	CodeBuildDefinitionMissing  = "build_definition_missing"
	CodeDockerfileInvalid       = "dockerfile_invalid"
	CodeBuildContextInvalid     = "build_context_invalid"
	CodeDependencyInstallFailed = "dependency_install_failed"
	CodeDependencyNotFound      = "dependency_not_found"
	CodeCompilationFailed       = "compilation_failed"
	CodeMissingSourceFile       = "missing_source_file"
	CodeUnsupportedRuntime      = "unsupported_runtime"
	CodeBuildTimeout            = "build_timeout"
	CodeDiskExhausted           = "disk_exhausted"
	CodeNetworkTransient        = "network_transient"
	CodeGitCloneFailed          = "git_clone_failed"
	CodeBuildFailed             = "build_failed"

	CodeProcessExited       = "process_exited"
	CodeInvalidStartCommand = "invalid_start_command"
	CodeMissingEnvVar       = "missing_environment_variable"
	CodePortNotListening    = "port_not_listening"
	CodeAppCrash            = "application_crash"
	CodeDependencyDown      = "dependency_connection_failed"
	CodeMemoryExhausted     = "memory_exhausted"
	CodeContainerStartFail  = "container_start_failed"

	CodeHealthEndpointWrong = "health_endpoint_incorrect"
	CodeAppNotReady         = "application_not_ready"
	CodeConnectionRefused   = "connection_refused"
	CodeHealthHTTPError     = "health_http_error"
	CodeStartupTimeout      = "startup_timeout"

	CodeDockerUnavailable  = "docker_unavailable"
	CodeContainerMissing   = "container_missing"
	CodeLeaseExpired       = "worker_lease_expired"
	CodeImageMissing       = "image_unavailable"
	CodeRouteStale         = "stale_route"
	CodeStateDivergence    = "desired_observed_divergence"
	CodePromotionConflict  = "promotion_conflict"
	CodePreflightBlocked   = "preflight_blocked"
	CodeRemediationExhaust = "remediation_exhausted"

	CodeUnsafeContainer = "unsafe_container_configuration"
	CodeSecretExposed   = "secret_exposure"
	CodeUnauthorized    = "unauthorized_action"
)

// Failure is a structured error raised by the build plane. Wrapping errors in
// this type is what makes classification deterministic instead of heuristic.
type Failure struct {
	Code     string
	Stage    string
	Message  string
	Evidence []string
	Err      error
	// Investigation is the repository-aware diagnosis, produced while the
	// checkout still exists. The worker persists it instead of classifying the
	// same output a second time.
	Investigation *Diagnosis
}

func (f *Failure) Error() string {
	if f.Err != nil && f.Message == "" {
		return f.Err.Error()
	}
	if f.Err != nil {
		return f.Message + ": " + f.Err.Error()
	}
	return f.Message
}

func (f *Failure) Unwrap() error { return f.Err }

// UnwrapFailure extracts a structured failure code from an error chain.
func UnwrapFailure(err error) *Failure {
	var f *Failure
	if errors.As(err, &f) {
		return f
	}
	return nil
}

// Root-cause codes. A symptom says what Docker reported; a root cause says why
// it happened, after Dockyard inspected the repository. They are separate
// vocabularies on purpose: `missing_source_file` is a symptom that several
// different faults produce.
const (
	RootMissingSourceFile    = "missing_source_file"
	RootBuildContextMismatch = "build_context_mismatch"
	RootDockerignoreExclude  = "dockerignore_exclusion"
	RootDockerfilePath       = "dockerfile_path_mismatch"
	RootServiceRootMismatch  = "service_root_mismatch"
	RootCaseMismatch         = "case_sensitive_path_mismatch"
	RootGeneratedDockerfile  = "generated_dockerfile_invalid"
	RootDependencyManifest   = "dependency_manifest_missing"
	RootInvalidBuildCommand  = "invalid_build_command"
	RootBuildStageFailure    = "build_stage_failure"
	RootUnsafePath           = "unsafe_build_path"
	RootBaseImageUnavailable = "base_image_unavailable"
	RootUnknown              = "unknown_root_cause"
)

// Confidence levels. Each one has a fixed meaning, so a score is never shown
// without the evidence that produced it.
//
//	verified — the evidence directly proves the cause (the path was resolved
//	           and measured: it exists here and not there).
//	likely   — strong indirect evidence; one named alternative remains.
//	possible — the evidence is consistent with the cause but not sufficient.
//	unknown  — the failure could not be investigated.
const (
	ConfidenceVerified = "verified"
	ConfidenceLikely   = "likely"
	ConfidencePossible = "possible"
	ConfidenceUnknown  = "unknown"
)

// Repair policies, in increasing order of operator involvement.
const (
	PolicyAutomatic = "automatic"
	PolicyApproval  = "approval"
	PolicyManual    = "manual"
)

// Diagnosis is the persisted result of classification.
type Diagnosis struct {
	Code      string   `json:"code"`
	Category  Category `json:"category"`
	Severity  Severity `json:"severity"`
	Stage     string   `json:"stage"`
	Summary   string   `json:"summary"`
	RootCause string   `json:"root_cause"`
	Evidence  []string `json:"evidence"`
	LogLines  []string `json:"log_lines"`
	// RootCauseCode is the investigated cause; Code stays the observed symptom.
	RootCauseCode string `json:"root_cause_code,omitempty"`
	Confidence    string `json:"confidence,omitempty"`
	ConfidenceWhy string `json:"confidence_reason,omitempty"`
	Service       string `json:"service,omitempty"`
	Phase         string `json:"phase,omitempty"`
	RepairPolicy  string `json:"repair_policy,omitempty"`
	// Verification states how a repair would be proven to work.
	Verification string   `json:"verification,omitempty"`
	NextAction   string   `json:"next_action,omitempty"`
	Alternatives []string `json:"alternatives,omitempty"`
	// Investigation is the build evidence the cause was derived from.
	Investigation *BuildEvidence `json:"investigation,omitempty"`
	// Retryable means the same inputs may succeed unchanged (a transient
	// condition). Retrying a deterministic failure is prohibited.
	Retryable bool `json:"retryable"`
	// DetectedPort is a port the application reported it listens on, when the
	// failure was a port mismatch.
	DetectedPort int    `json:"detected_port,omitempty"`
	ExitCode     *int   `json:"exit_code,omitempty"`
	Signal       string `json:"signal,omitempty"`
}

// BuildEvidence is what Dockyard measured about a failed build: the instruction,
// the resolved build context and whether each referenced path is visible to
// Docker. Every path is repository-relative or context-relative; an absolute host
// path is never recorded.
type BuildEvidence struct {
	DockerfilePath    string         `json:"dockerfile_path,omitempty"`
	DockerfileLine    int            `json:"dockerfile_line,omitempty"`
	Instruction       string         `json:"instruction,omitempty"`
	InstructionType   string         `json:"instruction_type,omitempty"`
	BuildStage        string         `json:"build_stage,omitempty"`
	SourcePaths       []string       `json:"source_paths,omitempty"`
	Destination       string         `json:"destination,omitempty"`
	FromStage         string         `json:"from_stage,omitempty"`
	BuildContext      string         `json:"build_context"`
	DockerfileOutside bool           `json:"dockerfile_outside_context,omitempty"`
	FilesInContext    int            `json:"files_in_context,omitempty"`
	Paths             []PathEvidence `json:"paths,omitempty"`
	IgnoreRules       []string       `json:"dockerignore_rules,omitempty"`
	SecurityFindings  []string       `json:"security_findings,omitempty"`
	ExitCode          int            `json:"exit_code,omitempty"`
	ErrorExcerpt      string         `json:"error_excerpt,omitempty"`
	Generated         bool           `json:"generated_dockerfile,omitempty"`
	// SuggestedContext is the alternative build context that would contain the
	// referenced path, when exactly one candidate exists.
	SuggestedContext string `json:"suggested_context,omitempty"`
}

// PathStatus is the measured state of one referenced path.
type PathStatus string

const (
	StatusPresent       PathStatus = "present"
	StatusPresentDir    PathStatus = "present_directory"
	StatusMissing       PathStatus = "missing"
	StatusOutsideCtx    PathStatus = "outside_build_context"
	StatusIgnored       PathStatus = "excluded_by_dockerignore"
	StatusCaseMismatch  PathStatus = "case_mismatch"
	StatusBrokenSymlink PathStatus = "broken_symlink"
	StatusSymlinkEscape PathStatus = "symlink_escape"
	StatusTraversal     PathStatus = "path_traversal"
	StatusAbsolute      PathStatus = "absolute_path"
)

// PathEvidence is the result of checking one referenced source path.
type PathEvidence struct {
	Path       string     `json:"path"`
	Resolved   string     `json:"resolved,omitempty"`
	Status     PathStatus `json:"status"`
	Detail     string     `json:"detail,omitempty"`
	IgnoreRule string     `json:"ignore_rule,omitempty"`
	ActualPath string     `json:"actual_path,omitempty"`
}

// Input is everything available at failure time.
type Input struct {
	Stage    string
	Err      error
	Logs     []string
	ExitCode *int
}

type meta struct {
	category  Category
	severity  Severity
	summary   string
	cause     string
	retryable bool
}

var codes = map[string]meta{
	CodeBuildDefinitionMissing:  {CategoryBuild, SeverityMedium, "no build definition could be used", "the repository does not declare how it should be built", false},
	CodeDockerfileInvalid:       {CategoryBuild, SeverityMedium, "the Dockerfile could not be read", "the configured Dockerfile path does not exist in the checkout, or the file is invalid", false},
	CodeBuildContextInvalid:     {CategoryBuild, SeverityMedium, "the build context is wrong", "Docker could not see the files the Dockerfile copies", false},
	CodeDependencyInstallFailed: {CategoryBuild, SeverityMedium, "dependency installation failed", "the package manager rejected the dependency manifest, lockfile or registry response", false},
	CodeDependencyNotFound:      {CategoryBuild, SeverityMedium, "a declared dependency does not exist", "the registry has no distribution matching the declared version", false},
	CodeCompilationFailed:       {CategoryBuild, SeverityMedium, "the application failed to compile", "source code or build script errored", false},
	CodeMissingSourceFile:       {CategoryBuild, SeverityMedium, "the build needs a file that is not in the repository", "a COPY or build step references a path that the checkout does not contain", false},
	CodeUnsupportedRuntime:      {CategoryBuild, SeverityMedium, "the requested runtime is not supported", "the image's language runtime cannot build this project version", false},
	CodeBuildTimeout:            {CategoryBuild, SeverityHigh, "the build exceeded its time budget", "a build step did not finish within the configured timeout", true},
	CodeDiskExhausted:           {CategoryInfrastructure, SeverityCritical, "the build host ran out of disk space", "image layers and build cache exhausted the Docker storage", false},
	CodeNetworkTransient:        {CategoryInfrastructure, SeverityLow, "a network operation failed temporarily", "the registry or the repository was briefly unreachable", true},
	CodeGitCloneFailed:          {CategoryInfrastructure, SeverityMedium, "the repository could not be cloned", "the checkout failed, usually because of credentials or a missing ref", false},
	CodeBuildFailed:             {CategoryBuild, SeverityMedium, "the image build failed", "docker build returned a non-zero status", false},

	CodeProcessExited:       {CategoryRuntime, SeverityHigh, "the application process exited", "the start command terminated instead of staying in the foreground", false},
	CodeInvalidStartCommand: {CategoryRuntime, SeverityHigh, "the start command is invalid", "the container entrypoint could not be executed", false},
	CodeMissingEnvVar:       {CategoryRuntime, SeverityHigh, "the application requires an environment variable that is not set", "the process read a variable that was not provided", false},
	CodePortNotListening:    {CategoryRuntime, SeverityHigh, "the application is not listening on the published port", "the process bound a different port than the one Dockyard probes", false},
	CodeAppCrash:            {CategoryRuntime, SeverityHigh, "the application crashed during startup", "an unhandled error terminated the process", false},
	CodeDependencyDown:      {CategoryRuntime, SeverityHigh, "a dependency the application needs is unavailable", "a database, cache or upstream service could not be reached", false},
	CodeMemoryExhausted:     {CategoryRuntime, SeverityCritical, "the container exceeded its memory limit", "the process was killed by the kernel OOM killer", false},
	CodeContainerStartFail:  {CategoryInfrastructure, SeverityHigh, "the container could not start", "the Docker engine rejected the container configuration or the runtime failed", false},

	CodeHealthEndpointWrong: {CategoryHealth, SeverityMedium, "the health check path does not exist", "the application answered but not with a successful status for the probe path", false},
	CodeAppNotReady:         {CategoryHealth, SeverityMedium, "the application was not ready in time", "startup took longer than the health-check window", true},
	CodeConnectionRefused:   {CategoryHealth, SeverityHigh, "the health check was refused", "nothing was listening on the published port", false},
	CodeHealthHTTPError:     {CategoryHealth, SeverityHigh, "the health check returned an error status", "the application answered 5xx", false},
	CodeStartupTimeout:      {CategoryHealth, SeverityHigh, "startup did not complete before the deadline", "the health endpoint never answered within the timeout", true},

	CodeDockerUnavailable:  {CategoryInfrastructure, SeverityCritical, "the Docker engine is unavailable", "the build or container runtime could not be reached", true},
	CodeContainerMissing:   {CategoryInfrastructure, SeverityHigh, "the container disappeared", "the container no longer exists in the Docker engine", false},
	CodeLeaseExpired:       {CategoryInfrastructure, SeverityHigh, "the worker lease expired", "the worker stopped renewing its lease mid-deployment", true},
	CodeImageMissing:       {CategoryInfrastructure, SeverityHigh, "the image is no longer available", "the image referenced by this deployment was removed", false},
	CodeRouteStale:         {CategoryInfrastructure, SeverityMedium, "the proxy route is stale", "the route points at a deployment that is not serving", false},
	CodeStateDivergence:    {CategoryInfrastructure, SeverityMedium, "desired and observed state differ", "the database and the Docker engine disagree", false},
	CodePromotionConflict:  {CategoryInfrastructure, SeverityLow, "another deployment won the traffic switch", "a newer deployment was already serving traffic", false},
	CodePreflightBlocked:   {CategoryInfrastructure, SeverityMedium, "preflight checks stopped the build", "a blocking finding was reported before building", false},
	CodeRemediationExhaust: {CategoryInfrastructure, SeverityHigh, "no further safe repair is available", "the remediation budget for this deployment was exhausted", false},

	CodeUnsafeContainer: {CategorySecurity, SeverityCritical, "the container configuration is unsafe", "a security control would have to be disabled to continue", false},
	CodeSecretExposed:   {CategorySecurity, SeverityCritical, "credential material is present in the repository", "a secret was committed to the repository", false},
	CodeUnauthorized:    {CategorySecurity, SeverityCritical, "the action was not authorised", "the caller is not allowed to perform this deployment action", false},
}

// Classify produces the diagnosis for one failure.
func Classify(in Input) Diagnosis {
	d := Diagnosis{Stage: in.Stage, Evidence: []string{}, LogLines: []string{}}
	if f := UnwrapFailure(in.Err); f != nil {
		d.Code = f.Code
		if f.Stage != "" {
			d.Stage = f.Stage
		}
		if f.Message != "" {
			d.Evidence = append(d.Evidence, f.Message)
		}
		d.Evidence = append(d.Evidence, f.Evidence...)
	}
	if d.Code == "" {
		d.Code = scanLogs(in.Stage, in.Logs)
	}
	if d.Code == "" {
		if in.Err != nil {
			d.Code = CodeBuildFailed
			d.Evidence = append(d.Evidence, truncate(in.Err.Error(), 400))
		} else {
			d.Code = CodeBuildFailed
			d.Evidence = append(d.Evidence, "no error detail was captured")
		}
	}
	m, ok := codes[d.Code]
	if !ok {
		m = meta{CategoryBuild, SeverityMedium, "the build failed", "an unclassified error was reported", false}
	}
	d.Category, d.Severity, d.Retryable = m.category, m.severity, m.retryable
	d.Summary = m.summary
	d.RootCause = m.cause
	if in.Err != nil && d.Code != CodeBuildDefinitionMissing {
		d.Evidence = append(d.Evidence, truncate(in.Err.Error(), 400))
	}
	d.Evidence = dedupe(d.Evidence)
	d.LogLines = relevantLines(in.Logs, 12)

	// Structured signals that make a diagnosis actionable.
	if p := DetectListeningPort(in.Logs); p > 0 {
		d.DetectedPort = p
	}
	if in.ExitCode != nil {
		d.ExitCode = in.ExitCode
	}
	if sig := detectSignal(in.Logs); sig != "" {
		d.Signal = sig
	}
	if d.DetectedPort > 0 && d.Code == CodeConnectionRefused {
		// The app is up but on another port: this is a port mismatch, and the
		// evidence (its own startup line) is enough to repair it.
		d.Code = CodePortNotListening
		d.Summary = "the application is listening on a different port than the deployment publishes"
		d.RootCause = fmt.Sprintf("the process bound port %d while Dockyard probes the configured port", d.DetectedPort)
	}
	if d.Code == CodeHealthEndpointWrong {
		if status := lastStatus(in.Logs); status == 404 || status == 405 {
			d.Evidence = append(d.Evidence, fmt.Sprintf("health probe returned %d", status))
		}
	}
	return d
}

var (
	logPatterns = []struct {
		code    string
		pattern *regexp.Regexp
	}{
		{CodeDiskExhausted, regexp.MustCompile(`(?i)no space left on device|cannot allocate disk space|disk quota exceeded`)},
		{CodeNetworkTransient, regexp.MustCompile(`(?i)temporary failure in name resolution|ECONNRESET|ETIMEDOUT|EAI_AGAIN|connection reset by peer|TLS handshake timeout|502 Bad Gateway|429 Too Many Requests`)},
		{CodeDependencyNotFound, regexp.MustCompile(`(?i)Could not find a version that satisfies|No matching distribution found|notarget No matching version|ETARGET|404 Not Found - GET .*/[^ ]+\.tgz`)},
		{CodeDependencyInstallFailed, regexp.MustCompile(`(?i)npm ERR!|pnpm ERR|yarn install .*failed|ERROR: Could not install packages|ResolutionImpossible|failed to solve: process`)},
		{CodeMissingSourceFile, regexp.MustCompile(`(?i)failed to compute cache key|not found in build context|COPY failed|stat [^ ]+: no such file or directory|No such file or directory`)},
		{CodeDockerfileInvalid, regexp.MustCompile(`(?i)failed to read dockerfile|dockerfile parse error|unknown instruction|no such file or directory.*Dockerfile`)},
		{CodeUnsupportedRuntime, regexp.MustCompile(`(?i)unsupported engine|requires Node\.js|python version .* not supported|no matching manifest for`)},
		{CodeCompilationFailed, regexp.MustCompile(`(?i)error TS\d+|SyntaxError|error: could not compile|Module not found: Error|undefined reference to`)},
		{CodeMemoryExhausted, regexp.MustCompile(`(?i)exit code: 137|OOMKilled|JavaScript heap out of memory|Killed`)},
		{CodeMissingEnvVar, regexp.MustCompile(`(?i)KeyError: '([A-Z0-9_]+)'|Missing required environment variable|is not set$`)},
		{CodeConnectionRefused, regexp.MustCompile(`(?i)connection refused|ECONNREFUSED`)},
		{CodePortNotListening, regexp.MustCompile(`(?i)address already in use|EADDRINUSE|bind: permission denied`)},
		{CodeInvalidStartCommand, regexp.MustCompile(`(?i)exec format error|permission denied.*(entrypoint|start)|exec: "[^"]*": stat|executable file not found`)},
		{CodeProcessExited, regexp.MustCompile(`(?i)exited with code|process exited|application startup failed`)},
		{CodeDockerUnavailable, regexp.MustCompile(`(?i)cannot connect to the Docker daemon|docker: command not found|Is the docker daemon running`)},
	}
	listenRes = []*regexp.Regexp{
		regexp.MustCompile(`(?i)Uvicorn running on https?://[^:]+:(\d{2,5})`),
		regexp.MustCompile(`(?i)Listening (?:at|on) https?://[^:]+:(\d{2,5})`),
		regexp.MustCompile(`(?i)(?:server|app)(?:lication)? (?:is )?(?:running|listening) (?:at|on) (?:https?://[^:]+:|port )(\d{2,5})`),
		regexp.MustCompile(`(?i)Server started on port (\d{2,5})`),
		regexp.MustCompile(`(?i)started server on [^:]+:(\d{2,5})`),
		regexp.MustCompile(`(?i)listening on (?:port )?(\d{2,5})`),
	}
	signalRe = regexp.MustCompile(`(?i)signal: (killed|segmentation fault|terminated|aborted)`)
	statusRe = regexp.MustCompile(`status (\d{3})`)
)

func scanLogs(stage string, logs []string) string {
	for _, line := range lastLines(logs, 200) {
		for _, p := range logPatterns {
			if p.pattern.MatchString(line) {
				return p.code
			}
		}
	}
	if stage == "build" && len(logs) > 0 {
		return CodeBuildFailed
	}
	return ""
}

// DetectListeningPort extracts the port an application reported on its own log
// output. This is real evidence: it comes from the application, not a guess.
func DetectListeningPort(logs []string) int {
	for _, line := range lastLines(logs, 200) {
		for _, re := range listenRes {
			if m := re.FindStringSubmatch(line); len(m) == 2 {
				if p, err := strconv.Atoi(m[1]); err == nil && p > 0 && p < 65536 {
					return p
				}
			}
		}
	}
	return 0
}

func detectSignal(logs []string) string {
	for _, line := range lastLines(logs, 200) {
		if m := signalRe.FindStringSubmatch(line); len(m) == 2 {
			return strings.ToLower(m[1])
		}
	}
	return ""
}

func lastStatus(logs []string) int {
	for _, line := range lastLines(logs, 200) {
		if m := statusRe.FindStringSubmatch(line); len(m) == 2 {
			if n, err := strconv.Atoi(m[1]); err == nil {
				return n
			}
		}
	}
	return 0
}

func lastLines(logs []string, n int) []string {
	if len(logs) <= n {
		return logs
	}
	return logs[len(logs)-n:]
}

// relevantLines selects the log lines that mention the failure, keeping the
// evidence short enough to store and read.
func relevantLines(logs []string, n int) []string {
	picked := []string{}
	for _, line := range lastLines(logs, 400) {
		lower := strings.ToLower(line)
		interesting := false
		for _, marker := range []string{"error", "err!", "failed", "failure", "exception", "traceback",
			"cannot", "denied", "refused", "not found", "no such file", "timeout", "killed", "exit code"} {
			if strings.Contains(lower, marker) {
				interesting = true
				break
			}
		}
		if !interesting || strings.TrimSpace(line) == "" {
			continue
		}
		picked = append(picked, truncate(line, 400))
		if len(picked) >= n {
			break
		}
	}
	// Always include the last few lines: the actual error is usually there.
	tail := lastLines(logs, 3)
	for _, line := range tail {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if len(picked) < n+3 {
			picked = append(picked, truncate(line, 400))
		}
	}
	return dedupe(picked)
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

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// AllCodes returns every known code, sorted. Used by the metrics endpoint so it
// reports the same vocabulary the classifier uses.
func AllCodes() []string {
	out := make([]string, 0, len(codes))
	for code := range codes {
		out = append(out, code)
	}
	sort.Strings(out)
	return out
}

// CategoryOf returns the category for a code, defaulting to build.
func CategoryOf(code string) Category {
	if m, ok := codes[code]; ok {
		return m.category
	}
	return CategoryBuild
}

// Known reports whether a code is part of the taxonomy.
func Known(code string) bool {
	_, ok := codes[code]
	return ok
}
