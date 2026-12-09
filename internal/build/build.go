// Package build implements Dockyard's build plane: clone a repository, inspect
// it, resolve a commit, derive (or generate) a build definition, and build an
// image with BuildKit while streaming every line of output.
//
// Detection is delegated to the intel package, which inspects the whole tree
// rather than only the repository root. When the repository is genuinely
// ambiguous the build stops with a structured failure code instead of guessing;
// a project owner can always set an explicit build configuration.
package build

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dockyard/dockyard/internal/diagnose"
	"github.com/dockyard/dockyard/internal/docker"
	"github.com/dockyard/dockyard/internal/intel"
	"github.com/dockyard/dockyard/internal/investigate"
	"github.com/dockyard/dockyard/internal/store"
)

type Request struct {
	DeploymentID string
	RepoURL      string
	Ref          string
	CommitSHA    string
	BuildConfig  store.BuildConfig
	ImageTag     string
	Logf         func(stream, line string)
	// OnInspect is called after the repository has been inspected and before
	// the build definition is resolved. Returning an error stops the build with
	// that error as the reason, which is how a blocking preflight finding is
	// enforced inside the build plane.
	OnInspect func(rep *intel.Report) error
	// OnBuildStart is called after detection and before the image build. The
	// worker uses it to move the deployment into BUILDING, so the state always
	// reflects what is actually happening.
	OnBuildStart func() error
	// OnCommit reports the commit that was actually checked out, before the
	// build starts. A failed build must still record which code it tried to
	// build, otherwise its history cannot be audited.
	OnCommit func(sha, message, author string)
}

type Result struct {
	CommitSHA     string
	CommitMessage string
	CommitAuthor  string
	Language      string
	Dockerfile    string
	ImageTag      string
	ImageDigest   string
	SizeBytes     int64
	Duration      time.Duration
	Report        *intel.Report
	Plan          intel.BuildRequest
}

type Builder struct {
	Root       string
	Timeout    time.Duration
	DockerHost string
	Docker     *docker.Client
	Log        *slog.Logger
}

var ErrAmbiguous = errors.New("ambiguous build configuration")

// Plan is the legacy single-service build plan kept for compatibility with the
// project API and the Dockerfile renderer. New code uses intel.BuildRequest.
type Plan struct {
	Language       string
	DockerfilePath string
	InstallCmd     string
	BuildCmd       string
	StartCmd       string
	Port           int
}

// Detect inspects a checked-out repository and returns the legacy build plan.
// It is a thin adapter over the intel engine: there is exactly one detector.
func Detect(dir string, cfg store.BuildConfig) (Plan, error) {
	rep, err := intel.Analyze(dir, cfg)
	if err != nil {
		return Plan{}, err
	}
	if rep.Mode == intel.ModeDockerfile {
		return Plan{Language: "dockerfile", DockerfilePath: rep.DockerfilePath,
			Port: portOr(cfg.Port, portOr(rep.Port, 8080))}, nil
	}
	if rep.Mode != intel.ModeSingle || rep.Primary == nil {
		reason := rep.Reason
		if reason == "" {
			reason = "ambiguous build configuration: the repository needs an explicit build configuration"
		}
		return Plan{}, fmt.Errorf("%w: %s", ErrAmbiguous, reason)
	}
	svc := *rep.Primary
	if svc.Server && svc.StartCmd == "" && cfg.StartCmd == "" {
		return Plan{}, fmt.Errorf("%w: no start command could be determined for the %s service in %s/",
			ErrAmbiguous, svc.Language, orRoot(svc.Path))
	}
	plan := Plan{
		Language: svc.Language, Port: portOr(cfg.Port, 8080),
		InstallCmd: firstOr(cfg.InstallCmd, svc.InstallCmd),
		BuildCmd:   firstOr(cfg.BuildCmd, svc.BuildCmd),
		StartCmd:   firstOr(cfg.StartCmd, svc.StartCmd),
	}
	// Preserve the historical package-script semantics of this adapter:
	// `npm run build --if-present` is optional by construction.
	if svc.Language == "node" && plan.BuildCmd != "" {
		plan.BuildCmd = "npm run build --if-present"
	}
	return plan, nil
}

// DockerfileFor renders the Dockerfile for a legacy plan. The renderer lives in
// the intel package so generated configuration has exactly one implementation.
func DockerfileFor(plan Plan) string {
	return intel.RenderSingle(intel.Service{
		Path:       "",
		Language:   plan.Language,
		InstallCmd: plan.InstallCmd,
		BuildCmd:   plan.BuildCmd,
		StartCmd:   plan.StartCmd,
		Server:     plan.StartCmd != "",
	}, plan.Port)
}

func portOr(p, def int) int {
	if p > 0 {
		return p
	}
	return def
}

func firstOr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func orRoot(p string) string {
	if p == "" {
		return "the repository root"
	}
	return p
}

// Run performs the whole build. It is blocking and must be called from a worker
// goroutine: the control plane never executes builds in-process.
func (b *Builder) Run(ctx context.Context, req Request) (*Result, error) {
	started := time.Now()
	logf := req.Logf
	if logf == nil {
		logf = func(string, string) {}
	}
	// Keep the tail of the output in memory so a failure can be investigated
	// against the checkout that is still on disk.
	ring := newLogRing(400)
	stream := logf
	logf = func(s, line string) {
		ring.add(line)
		stream(s, line)
	}
	if b.Root == "" {
		b.Root = os.TempDir()
	}
	workDir, err := os.MkdirTemp(b.Root, "dockyard-"+req.DeploymentID+"-")
	if err != nil {
		return nil, &diagnose.Failure{Code: diagnose.CodeBuildContextInvalid, Stage: "build",
			Message: "the build workspace could not be created", Err: err}
	}
	defer os.RemoveAll(workDir)

	timeout := b.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	repoDir := filepath.Join(workDir, "src")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		return nil, err
	}

	logf("system", "cloning "+redactRepo(req.RepoURL)+" (ref "+orDefault(req.Ref, "default")+")")
	sha, msg, author, err := cloneAndCheckout(ctx, repoDir, req.RepoURL, req.Ref, req.CommitSHA, logf)
	if err != nil {
		code := diagnose.CodeGitCloneFailed
		if isTransientNetwork(err) {
			code = diagnose.CodeNetworkTransient
		}
		return nil, &diagnose.Failure{Code: code, Stage: "clone",
			Message: "the repository could not be checked out", Err: err}
	}
	short := sha
	if len(short) > 12 {
		short = short[:12]
	}
	logf("system", "checked out "+short+" by "+author)
	if req.OnCommit != nil {
		req.OnCommit(sha, msg, author)
	}

	// ---- repository inspection ----
	// An approved build root narrows the context to a directory that was proven
	// to contain the files the build needs.
	analysisRoot, err := analysisDir(repoDir, req.BuildConfig)
	if err != nil {
		return nil, &diagnose.Failure{Code: diagnose.CodeBuildContextInvalid, Stage: "inspect",
			Message: "the configured build root is outside the checkout", Err: err}
	}
	rep, err := intel.Analyze(analysisRoot, req.BuildConfig)
	if err != nil {
		return nil, &diagnose.Failure{Code: diagnose.CodeBuildContextInvalid, Stage: "inspect",
			Message: "the repository could not be inspected", Err: err}
	}
	logInspection(logf, rep)
	if req.OnInspect != nil {
		if err := req.OnInspect(rep); err != nil {
			if _, ok := err.(*diagnose.Failure); ok {
				return nil, err
			}
			return nil, &diagnose.Failure{Code: diagnose.CodePreflightBlocked, Stage: "preflight",
				Message: err.Error(), Evidence: rep.Notes}
		}
	}

	plan, err := rep.Plan(analysisRoot, req.BuildConfig)
	if err != nil {
		// Name the failure precisely: a wrong Dockerfile path is a different
		// problem from a repository that has no build definition at all.
		code := diagnose.CodeBuildDefinitionMissing
		switch {
		case strings.Contains(err.Error(), "start command"):
			code = diagnose.CodeInvalidStartCommand
		case rep.Mode == intel.ModeInvalid && req.BuildConfig.Dockerfile != "":
			code = diagnose.CodeDockerfileInvalid
		case rep.Mode == intel.ModeInvalid:
			code = diagnose.CodeUnsupportedRuntime
		}
		evidence := append([]string{}, rep.Notes...)
		if rep.Reason != "" {
			evidence = append([]string{rep.Reason}, evidence...)
		}
		return nil, &diagnose.Failure{Code: code, Stage: "preflight",
			Message: err.Error(), Evidence: evidence}
	}

	dockerfile := plan.DockerfileAt
	if plan.Generated {
		// Generated configuration is written into the build workspace, never
		// into the checkout.
		dockerfile = filepath.Join(workDir, "Dockerfile.dockyard")
		if err := os.WriteFile(dockerfile, []byte(plan.Body), 0o644); err != nil {
			return nil, &diagnose.Failure{Code: diagnose.CodeBuildContextInvalid, Stage: "preflight",
				Message: "the generated configuration could not be written", Err: err}
		}
		for _, line := range strings.Split(plan.Body, "\n") {
			if strings.TrimSpace(line) != "" {
				logf("system", "generated> "+line)
			}
		}
	}
	logf("system", fmt.Sprintf("build plan: mode=%s language=%s context=%s port=%d",
		rep.Mode, plan.Language, displayPath(repoDir, plan.ContextDir), plan.Port))

	if req.OnBuildStart != nil {
		if err := req.OnBuildStart(); err != nil {
			return nil, fmt.Errorf("state transition refused: %w", err)
		}
	}
	if err := applyIgnoreExceptions(plan.ContextDir, req.BuildConfig.DockerignoreExceptions, logf); err != nil {
		return nil, &diagnose.Failure{Code: diagnose.CodeBuildContextInvalid, Stage: "preflight",
			Message: "the approved .dockerignore exception could not be applied", Err: err}
	}

	if err := b.dockerBuild(ctx, workDir, plan.ContextDir, dockerfile, req.ImageTag, req.DeploymentID, logf); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return nil, &diagnose.Failure{Code: diagnose.CodeBuildTimeout, Stage: "build",
				Message: fmt.Sprintf("the build exceeded the configured timeout (%s) and was terminated", b.Timeout)}
		}
		// Investigate while the checkout still exists: the failure is explained
		// from the repository, not from the log alone.
		inv := investigate.Run(investigate.Options{
			RepoRoot:      repoDir,
			ContextRel:    displayPath(repoDir, plan.ContextDir),
			DockerfileRel: displayPath(repoDir, dockerfile),
			Generated:     plan.Generated,
			KnownRoots:    serviceRoots(rep),
			Logs:          ring.lines(),
		})
		return nil, &diagnose.Failure{Stage: "build", Message: "docker build failed", Err: err, Investigation: inv}
	}

	res := &Result{
		CommitSHA: sha, CommitMessage: msg, CommitAuthor: author,
		Language: plan.Language, Dockerfile: displayPath(repoDir, dockerfile),
		ImageTag: req.ImageTag, Duration: time.Since(started),
		Report: rep, Plan: plan,
	}
	if b.Docker != nil {
		info, err := b.Docker.ImageInspect(ctx, req.ImageTag)
		if err != nil {
			return nil, &diagnose.Failure{Code: diagnose.CodeImageMissing, Stage: "verify_image",
				Message: "the built image could not be verified", Err: err}
		}
		res.ImageDigest = info.ID
		res.SizeBytes = info.Size
		if info.ID == "" {
			return nil, &diagnose.Failure{Code: diagnose.CodeImageMissing, Stage: "verify_image",
				Message: "the build reported success but no image was produced"}
		}
	}
	logf("system", fmt.Sprintf("build succeeded in %.1fs", res.Duration.Seconds()))
	return res, nil
}

// applyIgnoreExceptions appends operator-approved `!pattern` lines to the build
// context's .dockerignore. It writes to the checkout of the build workspace, so
// the repository is never modified.
func applyIgnoreExceptions(contextDir string, exceptions []string, logf func(string, string)) error {
	if len(exceptions) == 0 {
		return nil
	}
	name := filepath.Join(contextDir, ".dockerignore")
	body := ""
	if existing, err := os.ReadFile(name); err == nil {
		body = string(existing)
	}
	applied := 0
	for _, line := range exceptions {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "!") || len(line) > 200 {
			continue
		}
		body = strings.TrimRight(body, "\n")
		if body != "" {
			body += "\n"
		}
		body += line + "\n"
		applied++
		logf("system", "dockerignore> approved exception "+line)
	}
	if applied == 0 {
		return nil
	}
	return os.WriteFile(name, []byte(body), 0o644)
}

// analysisDir returns the directory inspection starts from. A configured build
// root is validated inside the checkout before it is used.
func analysisDir(repoDir string, bc store.BuildConfig) (string, error) {
	if strings.TrimSpace(bc.BuildRoot) == "" {
		return repoDir, nil
	}
	return resolveInside(repoDir, bc.BuildRoot)
}

// serviceRoots lists the directories that could be a correct build context.
func serviceRoots(rep *intel.Report) []string {
	out := []string{}
	if rep == nil {
		return out
	}
	for _, svc := range rep.Services {
		if svc.Path != "" {
			out = append(out, svc.Path)
		}
	}
	if rep.BuildRoot != "" {
		out = append(out, rep.BuildRoot)
	}
	return out
}

// logRing keeps the tail of a build's output in memory.
type logRing struct {
	mu  sync.Mutex
	buf []string
	max int
}

func newLogRing(max int) *logRing { return &logRing{max: max} }

func (r *logRing) add(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.buf = append(r.buf, line)
	if len(r.buf) > r.max {
		r.buf = r.buf[len(r.buf)-r.max:]
	}
}

func (r *logRing) lines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.buf))
	copy(out, r.buf)
	return out
}

func logInspection(logf func(string, string), rep *intel.Report) {
	logf("system", fmt.Sprintf("inspected %d files: mode=%s monorepo=%t services=%d",
		rep.ScannedFiles, rep.Mode, rep.Monorepo, len(rep.Services)))
	for _, svc := range rep.Services {
		dir := svc.Path
		if dir == "" {
			dir = "."
		}
		frameworks := strings.Join(svc.Frameworks, "+")
		if frameworks == "" {
			frameworks = svc.Language
		}
		logf("system", fmt.Sprintf("service %s/ [%s] kind=%s frameworks=%s port=%d health=%s",
			dir, svc.Language, svc.Kind, frameworks, svc.Port, svc.HealthPath))
	}
	for _, issue := range rep.Issues {
		logf("system", "inspection finding "+issue.Code+": "+issue.Message)
	}
	for _, note := range rep.Notes {
		logf("system", "note: "+note)
	}
}

// displayPath makes a path relative to the checkout for logs and records, so a
// build log is identical on every machine.
func displayPath(root, p string) string {
	rel, err := filepath.Rel(root, p)
	if err != nil || strings.HasPrefix(rel, "..") {
		return filepath.Base(p)
	}
	if rel == "." {
		return "."
	}
	return rel
}

func (b *Builder) dockerBuild(ctx context.Context, workDir, repoDir, dockerfile, tag, deploymentID string, logf func(string, string)) error {
	args := []string{"build", "--progress=plain", "--label", "dockyard.managed=true",
		"--label", "dockyard.deployment=" + deploymentID, "-t", tag, "-f", dockerfile, repoDir}
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(), "DOCKER_BUILDKIT=1")
	if b.DockerHost != "" {
		cmd.Env = append(cmd.Env, "DOCKER_HOST="+b.DockerHost)
	}
	if runtime.GOOS != "windows" {
		cmd.SysProcAttr = sysProcAttr()
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = cmd.Stdout
	lines := &lineSink{fn: logf}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start docker build: %w", err)
	}
	copyErr := copyLines(stdout, lines)
	waitErr := cmd.Wait()
	if ctx.Err() == context.DeadlineExceeded {
		return fmt.Errorf("build exceeded the configured timeout and was terminated")
	}
	if copyErr != nil && waitErr == nil {
		return copyErr
	}
	if waitErr != nil {
		return fmt.Errorf("docker build failed: %w", waitErr)
	}
	return nil
}

func copyLines(r io.Reader, sink *lineSink) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		sink.write(sc.Text())
	}
	return sc.Err()
}

type lineSink struct {
	mu sync.Mutex
	fn func(string, string)
}

func (s *lineSink) write(line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stream := "stdout"
	if strings.HasPrefix(line, "#") {
		stream = "buildkit"
	}
	s.fn(stream, line)
}

// cloneAndCheckout initialises a repository and fetches exactly the requested
// ref or commit. A full fetch is the fallback for servers that refuse to serve
// an arbitrary SHA.
func cloneAndCheckout(ctx context.Context, dir, repoURL, ref, sha string, logf func(string, string)) (string, string, string, error) {
	run := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=/bin/true")
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
		return strings.TrimSpace(string(out)), nil
	}
	if _, err := run("init", "-q"); err != nil {
		return "", "", "", err
	}
	if _, err := run("remote", "add", "origin", repoURL); err != nil {
		return "", "", "", err
	}
	target := sha
	if target == "" {
		target = ref
	}
	if target == "" {
		target = "HEAD"
	}
	if _, err := run("fetch", "--depth=1", "origin", target); err != nil {
		logf("system", "shallow fetch failed, retrying full fetch")
		if _, err := run("fetch", "origin", target); err != nil {
			return "", "", "", err
		}
	}
	if _, err := run("checkout", "-q", "FETCH_HEAD"); err != nil {
		return "", "", "", err
	}
	out, err := run("log", "-1", "--format=%H%x00%an%x00%s")
	if err != nil {
		return "", "", "", err
	}
	parts := strings.Split(out, "\x00")
	if len(parts) < 3 {
		return "", "", "", fmt.Errorf("unexpected git log output")
	}
	return parts[0], parts[2], parts[1], nil
}

// resolveDockerfilePath makes a repository Dockerfile absolute inside the
// checkout. It is the single place a repository-relative Dockerfile path becomes
// a filesystem path, which is what makes the historical "open Dockerfile: no such
// file or directory" failure impossible.
func resolveDockerfilePath(repoDir, name string) string {
	if name == "" || filepath.IsAbs(name) {
		return name
	}
	return filepath.Join(repoDir, name)
}

var transientNetworkMarkers = []string{
	"could not resolve host", "temporary failure in name resolution", "connection reset",
	"econnreset", "etimedout", "tls handshake timeout", "network is unreachable",
	"early eof", "rpc failed", "the remote end hung up",
}

func isTransientNetwork(err error) bool {
	msg := strings.ToLower(err.Error())
	for _, marker := range transientNetworkMarkers {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

func redactRepo(u string) string {
	if i := strings.Index(u, "@"); i > 0 && strings.Contains(u[:i], "://") {
		return "***" + u[i:]
	}
	return u
}

func orDefault(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

var _ = strconv.Itoa
