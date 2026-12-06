// Package build implements Dockyard's build plane: clone a repository, resolve
// a commit, detect (or generate) a Dockerfile, and build an image with
// BuildKit while streaming every line of output.
//
// Detection is deliberately conservative. If the repository is ambiguous (for
// example a Go module and a requirements.txt at the root), the build fails with
// an actionable error instead of guessing; a project owner can always set an
// explicit build configuration.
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
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dockyard/dockyard/internal/docker"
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
	// OnBuildStart is called after detection and before the image build. The
	// worker uses it to move the deployment CLONING → BUILDING, so the state
	// always reflects what is actually happening.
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
}

type Builder struct {
	Root       string
	Timeout    time.Duration
	DockerHost string
	Docker     *docker.Client
	Log        *slog.Logger
}

var ErrAmbiguous = errors.New("ambiguous build configuration")

// Detect inspects a checked-out repository and returns the build plan.
func Detect(dir string, cfg store.BuildConfig) (plan Plan, err error) {
	if cfg.Dockerfile != "" {
		p := filepath.Join(dir, cfg.Dockerfile)
		if _, statErr := os.Stat(p); statErr != nil {
			return Plan{}, fmt.Errorf("configured Dockerfile %q not found", cfg.Dockerfile)
		}
		return Plan{Language: "dockerfile", DockerfilePath: cfg.Dockerfile, Port: portOr(cfg.Port, 8080)}, nil
	}
	for _, name := range []string{"Dockerfile", "dockerfile", "Dockerfile.prod"} {
		if _, statErr := os.Stat(filepath.Join(dir, name)); statErr == nil {
			port := cfg.Port
			if port == 0 {
				port = portFromDockerfile(filepath.Join(dir, name))
			}
			return Plan{Language: "dockerfile", DockerfilePath: name, Port: portOr(port, 8080)}, nil
		}
	}

	has := func(rel string) bool {
		_, statErr := os.Stat(filepath.Join(dir, rel))
		return statErr == nil
	}
	candidates := []string{}
	if has("package.json") {
		candidates = append(candidates, "node")
	}
	if has("pyproject.toml") || has("requirements.txt") {
		candidates = append(candidates, "python")
	}
	if has("go.mod") {
		candidates = append(candidates, "go")
	}
	if cfg.Language != "" {
		if cfg.Language != "dockerfile" {
			found := false
			for _, c := range candidates {
				if c == cfg.Language {
					found = true
				}
			}
			if !found {
				return Plan{}, fmt.Errorf("build config declares language %q but no %s project files were found", cfg.Language, cfg.Language)
			}
		}
		candidates = []string{cfg.Language}
	}
	switch len(candidates) {
	case 0:
		return Plan{}, fmt.Errorf("%w: no Dockerfile, package.json, pyproject.toml, requirements.txt or go.mod found at the repository root; provide an explicit build configuration", ErrAmbiguous)
	case 1:
	default:
		return Plan{}, fmt.Errorf("%w: found multiple language markers %v; set build_config.language or add a Dockerfile", ErrAmbiguous, candidates)
	}

	lang := candidates[0]
	plan = Plan{Language: lang, Port: portOr(cfg.Port, 8080), InstallCmd: cfg.InstallCmd, BuildCmd: cfg.BuildCmd, StartCmd: cfg.StartCmd}
	switch lang {
	case "node":
		if plan.InstallCmd == "" {
			if has("package-lock.json") {
				plan.InstallCmd = "npm ci"
			} else {
				plan.InstallCmd = "npm install"
			}
		}
		if plan.BuildCmd == "" {
			plan.BuildCmd = "npm run build --if-present"
		}
		if plan.StartCmd == "" {
			start, ok := packageJSONStart(dir)
			if !ok {
				return Plan{}, fmt.Errorf("%w: package.json has no scripts.start; set build_config.start_cmd", ErrAmbiguous)
			}
			plan.StartCmd = start
		}
	case "python":
		if plan.InstallCmd == "" {
			if has("requirements.txt") {
				plan.InstallCmd = "pip install --no-cache-dir -r requirements.txt"
			} else {
				plan.InstallCmd = "pip install --no-cache-dir ."
			}
		}
		if plan.StartCmd == "" {
			if start, ok := procfileWeb(dir); ok {
				plan.StartCmd = start
			} else {
				return Plan{}, fmt.Errorf("%w: no Procfile web: entry; set build_config.start_cmd", ErrAmbiguous)
			}
		}
	case "go":
		if plan.BuildCmd == "" {
			plan.BuildCmd = "go build -trimpath -o /app/server ."
		}
		if plan.StartCmd == "" {
			plan.StartCmd = "/app/server"
		}
	}
	if plan.StartCmd == "" {
		return Plan{}, fmt.Errorf("%w: start command could not be determined", ErrAmbiguous)
	}
	return plan, nil
}

type Plan struct {
	Language       string
	DockerfilePath string
	InstallCmd     string
	BuildCmd       string
	StartCmd       string
	Port           int
}

func portOr(p, def int) int {
	if p > 0 {
		return p
	}
	return def
}

// resolveDockerfilePath makes a repository Dockerfile absolute inside the
// checkout. docker build runs from the workspace directory, so a relative path
// would be resolved there and BuildKit would fail to load the file.
func resolveDockerfilePath(repoDir, name string) string {
	if name == "" || filepath.IsAbs(name) {
		return name
	}
	return filepath.Join(repoDir, name)
}

var exposeRe = regexp.MustCompile(`(?im)^\s*EXPOSE\s+([0-9]{1,5})`)

func portFromDockerfile(path string) int {
	body, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	matches := exposeRe.FindAllStringSubmatch(string(body), -1)
	if len(matches) == 0 {
		return 0
	}
	last := matches[len(matches)-1][1]
	port, err := strconv.Atoi(last)
	if err != nil || port <= 0 || port > 65535 {
		return 0
	}
	return port
}

func packageJSONStart(dir string) (string, bool) {
	body, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return "", false
	}
	// Minimal, dependency-free read of scripts.start. A malformed file simply
	// yields no start command and an explicit error upstream.
	re := regexp.MustCompile(`(?s)"scripts"\s*:\s*\{(.*?)\}`)
	m := re.FindStringSubmatch(string(body))
	if m == nil {
		return "", false
	}
	start := regexp.MustCompile(`"start"\s*:\s*"([^"]+)"`).FindStringSubmatch(m[1])
	if start == nil || strings.TrimSpace(start[1]) == "" {
		return "", false
	}
	return start[1], true
}

func procfileWeb(dir string) (string, bool) {
	body, err := os.ReadFile(filepath.Join(dir, "Procfile"))
	if err != nil {
		return "", false
	}
	sc := bufio.NewScanner(strings.NewReader(string(body)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "web:") {
			cmd := strings.TrimSpace(strings.TrimPrefix(line, "web:"))
			if cmd != "" {
				return cmd, true
			}
		}
	}
	return "", false
}

// DockerfileFor renders a deterministic Dockerfile for a detected language.
func DockerfileFor(plan Plan) string {
	port := plan.Port
	var b strings.Builder
	switch plan.Language {
	case "node":
		fmt.Fprintf(&b, "FROM node:22-alpine\nWORKDIR /app\nCOPY . .\n")
		fmt.Fprintf(&b, "RUN %s\n", plan.InstallCmd)
		if plan.BuildCmd != "" {
			fmt.Fprintf(&b, "RUN %s\n", plan.BuildCmd)
		}
		fmt.Fprintf(&b, "ENV NODE_ENV=production PORT=%d\nEXPOSE %d\n", port, port)
		fmt.Fprintf(&b, "CMD sh -c %q\n", plan.StartCmd)
	case "python":
		fmt.Fprintf(&b, "FROM python:3.12-slim\nENV PYTHONUNBUFFERED=1 PIP_DISABLE_PIP_VERSION_CHECK=1\nWORKDIR /app\nCOPY . .\n")
		fmt.Fprintf(&b, "RUN %s\n", plan.InstallCmd)
		if plan.BuildCmd != "" {
			fmt.Fprintf(&b, "RUN %s\n", plan.BuildCmd)
		}
		fmt.Fprintf(&b, "ENV PORT=%d\nEXPOSE %d\n", port, port)
		fmt.Fprintf(&b, "CMD sh -c %q\n", plan.StartCmd)
	case "go":
		fmt.Fprintf(&b, "FROM golang:1.23-alpine AS build\nWORKDIR /src\nCOPY . .\nRUN %s\n\n", plan.BuildCmd)
		fmt.Fprintf(&b, "FROM alpine:3.20\nRUN adduser -D -u 10001 app\nWORKDIR /app\nCOPY --from=build /app/server /app/server\nUSER app\n")
		fmt.Fprintf(&b, "ENV PORT=%d\nEXPOSE %d\n", port, port)
		fmt.Fprintf(&b, "CMD [%q]\n", plan.StartCmd)
	default:
		b.WriteString("FROM scratch\n")
	}
	return b.String()
}

// Run performs the whole build. It is blocking and must be called from a worker
// goroutine: the control plane never executes builds in-process.
func (b *Builder) Run(ctx context.Context, req Request) (*Result, error) {
	started := time.Now()
	logf := req.Logf
	if logf == nil {
		logf = func(string, string) {}
	}
	if b.Root == "" {
		b.Root = os.TempDir()
	}
	workDir, err := os.MkdirTemp(b.Root, "dockyard-"+req.DeploymentID+"-")
	if err != nil {
		return nil, fmt.Errorf("create build workspace: %w", err)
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
		return nil, fmt.Errorf("clone: %w", err)
	}
	short := sha
	if len(short) > 12 {
		short = short[:12]
	}
	logf("system", "checked out "+short+" by "+author)
	if req.OnCommit != nil {
		req.OnCommit(sha, msg, author)
	}

	plan, err := Detect(repoDir, req.BuildConfig)
	if err != nil {
		return nil, err
	}
	logf("system", "detected language: "+plan.Language+", internal port: "+strconv.Itoa(plan.Port))

	dockerfile := plan.DockerfilePath
	if dockerfile == "" {
		dockerfile = filepath.Join(repoDir, "Dockerfile.dockyard")
		if err := os.WriteFile(dockerfile, []byte(DockerfileFor(plan)), 0o644); err != nil {
			return nil, err
		}
		for _, line := range strings.Split(DockerfileFor(plan), "\n") {
			if strings.TrimSpace(line) != "" {
				logf("system", "generated> "+line)
			}
		}
	} else {
		dockerfile = resolveDockerfilePath(repoDir, dockerfile)
	}

	if req.OnBuildStart != nil {
		if err := req.OnBuildStart(); err != nil {
			return nil, fmt.Errorf("state transition refused: %w", err)
		}
	}

	if err := b.dockerBuild(ctx, workDir, repoDir, dockerfile, req.ImageTag, req.DeploymentID, logf); err != nil {
		return nil, err
	}

	res := &Result{
		CommitSHA: sha, CommitMessage: msg, CommitAuthor: author,
		Language: plan.Language, Dockerfile: dockerfile,
		ImageTag: req.ImageTag, Duration: time.Since(started),
	}
	if b.Docker != nil {
		info, err := b.Docker.ImageInspect(ctx, req.ImageTag)
		if err != nil {
			return nil, fmt.Errorf("inspect built image: %w", err)
		}
		res.ImageDigest = info.ID
		res.SizeBytes = info.Size
	}
	logf("system", fmt.Sprintf("build succeeded in %.1fs", res.Duration.Seconds()))
	return res, nil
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
		return fmt.Errorf("build exceeded the configured timeout (%s) and was terminated", b.Timeout)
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
