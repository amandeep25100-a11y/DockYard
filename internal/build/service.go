package build

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dockyard/dockyard/internal/diagnose"
	"github.com/dockyard/dockyard/internal/intel"
	"github.com/dockyard/dockyard/internal/investigate"
	"github.com/dockyard/dockyard/internal/store"
)

// CloneRepo checks out a repository once, so a multi-service deployment can build
// every service from the same immutable commit.
func (b *Builder) CloneRepo(ctx context.Context, dir, repoURL, ref, sha string, logf func(string, string)) (string, string, string, error) {
	if logf == nil {
		logf = func(string, string) {}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", "", err
	}
	logf("system", "cloning "+redactRepo(repoURL)+" (ref "+orDefault(ref, "default")+")")
	commit, msg, author, err := cloneAndCheckout(ctx, dir, repoURL, ref, sha, logf)
	if err != nil {
		code := diagnose.CodeGitCloneFailed
		if isTransientNetwork(err) {
			code = diagnose.CodeNetworkTransient
		}
		return "", "", "", &diagnose.Failure{Code: code, Stage: "clone",
			Message: "the repository could not be checked out", Err: err}
	}
	short := commit
	if len(short) > 12 {
		short = short[:12]
	}
	logf("system", "checked out "+short+" by "+author)
	return commit, msg, author, nil
}

// ServiceRequest builds one service image from an existing checkout. The build
// context is the service's own directory, so two services never see each other's
// files and a service's generated Dockerfile is written outside the checkout.
type ServiceRequest struct {
	DeploymentID string
	RepoDir      string
	ServiceName  string
	BuildRoot    string
	Dockerfile   string
	BuildConfig  store.BuildConfig
	ImageTag     string
	// Portless marks a service that intentionally has no network port (a
	// worker). Its image must not advertise a port or a health check: Dockyard
	// would otherwise probe a socket the process never needs to open.
	Portless bool
	Logf     func(stream, line string)
}

type ServiceResult struct {
	ImageTag    string
	ImageDigest string
	SizeBytes   int64
	Duration    time.Duration
	Dockerfile  string
	Port        int
	HealthPath  string
	Language    string
	Generated   bool
}

// BuildService performs the build for one service.
func (b *Builder) BuildService(ctx context.Context, req ServiceRequest) (*ServiceResult, error) {
	started := time.Now()
	logf := req.Logf
	if logf == nil {
		logf = func(string, string) {}
	}
	ring := newLogRing(400)
	stream := logf
	logf = func(s, line string) {
		ring.add(line)
		stream(s, line)
	}
	if b.Root == "" {
		b.Root = os.TempDir()
	}
	workDir, err := os.MkdirTemp(b.Root, "dockyard-svc-"+req.DeploymentID+"-"+sanitizeName(req.ServiceName)+"-")
	if err != nil {
		return nil, &diagnose.Failure{Code: diagnose.CodeBuildContextInvalid, Stage: "build",
			Message: "the build workspace could not be created", Err: err}
	}
	defer os.RemoveAll(workDir)

	serviceDir, err := resolveInside(req.RepoDir, req.BuildRoot)
	if err != nil {
		return nil, &diagnose.Failure{Code: diagnose.CodeBuildContextInvalid, Stage: "preflight",
			Message: "the service build context is outside the checkout: " + req.BuildRoot, Err: err}
	}
	if st, err := os.Stat(serviceDir); err != nil || !st.IsDir() {
		return nil, &diagnose.Failure{Code: diagnose.CodeMissingSourceFile, Stage: "preflight",
			Message: fmt.Sprintf("service %q build root %q does not exist in the repository", req.ServiceName, req.BuildRoot)}
	}

	cfg := req.BuildConfig
	if req.Dockerfile != "" {
		cfg.Dockerfile = serviceDockerfilePath(req.BuildRoot, req.Dockerfile)
	}
	rep, err := intel.Analyze(serviceDir, cfg)
	if err != nil {
		return nil, &diagnose.Failure{Code: diagnose.CodeBuildContextInvalid, Stage: "inspect",
			Message: "the service could not be inspected", Err: err}
	}
	for _, note := range rep.Notes {
		logf("system", "note: "+note)
	}
	plan, err := rep.Plan(serviceDir, cfg)
	if err != nil {
		code := diagnose.CodeBuildDefinitionMissing
		switch {
		case strings.Contains(err.Error(), "start command"):
			code = diagnose.CodeInvalidStartCommand
		case rep.Mode == intel.ModeInvalid && cfg.Dockerfile != "":
			code = diagnose.CodeDockerfileInvalid
		}
		evidence := append([]string{}, rep.Notes...)
		if rep.Reason != "" {
			evidence = append([]string{rep.Reason}, evidence...)
		}
		return nil, &diagnose.Failure{Code: code, Stage: "preflight", Message: err.Error(), Evidence: evidence}
	}

	if req.Portless && plan.Generated {
		// The generated image of a portless service keeps no port contract. The
		// operator's definition is the authority: a worker has no port, so its
		// image must not expose or health-check one.
		plan.Body = stripPortContract(plan.Body)
		plan.Port = 0
		plan.HealthPath = ""
		logf("system", "service "+req.ServiceName+" is portless: the image exposes no port and no HTTP health check")
	}
	dockerfile := plan.DockerfileAt
	if plan.Generated {
		// Never write generated configuration into the checkout: the repository is
		// the user's, and a stale generated file must not be mistaken for theirs.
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
	} else {
		dockerfile = resolveDockerfilePath(plan.ContextDir, plan.Dockerfile)
	}
	logf("system", fmt.Sprintf("build plan: service=%s mode=%s language=%s context=%s port=%d",
		req.ServiceName, rep.Mode, plan.Language, displayPath(req.RepoDir, plan.ContextDir), plan.Port))

	if err := applyIgnoreExceptions(plan.ContextDir, cfg.DockerignoreExceptions, logf); err != nil {
		return nil, &diagnose.Failure{Code: diagnose.CodeBuildContextInvalid, Stage: "preflight",
			Message: "the approved .dockerignore exception could not be applied", Err: err}
	}
	if err := b.dockerBuild(ctx, workDir, plan.ContextDir, dockerfile, req.ImageTag, req.DeploymentID, logf); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return nil, &diagnose.Failure{Code: diagnose.CodeBuildTimeout, Stage: "build",
				Message: fmt.Sprintf("the build exceeded the configured timeout (%s) and was terminated", b.Timeout)}
		}
		inv := investigate.Run(investigate.Options{
			RepoRoot:      req.RepoDir,
			ContextRel:    displayPath(req.RepoDir, plan.ContextDir),
			DockerfileRel: displayPath(req.RepoDir, dockerfile),
			Generated:     plan.Generated,
			Service:       req.ServiceName,
			KnownRoots:    []string{req.BuildRoot},
			Logs:          ring.lines(),
		})
		return nil, &diagnose.Failure{Stage: "build", Message: "docker build failed for service " + req.ServiceName, Err: err, Investigation: inv}
	}

	res := &ServiceResult{
		ImageTag: req.ImageTag, Duration: time.Since(started), Dockerfile: displayPath(req.RepoDir, dockerfile),
		Port: plan.Port, HealthPath: plan.HealthPath, Language: plan.Language, Generated: plan.Generated,
	}
	if b.Docker != nil {
		info, err := b.Docker.ImageInspect(ctx, req.ImageTag)
		if err != nil {
			return nil, &diagnose.Failure{Code: diagnose.CodeImageMissing, Stage: "verify_image",
				Message: "the built image for service " + req.ServiceName + " could not be verified", Err: err}
		}
		res.ImageDigest, res.SizeBytes = info.ID, info.Size
		if info.ID == "" {
			return nil, &diagnose.Failure{Code: diagnose.CodeImageMissing, Stage: "verify_image",
				Message: "the build of service " + req.ServiceName + " reported success but produced no image"}
		}
	}
	logf("system", fmt.Sprintf("service %s built in %.1fs (%s)", req.ServiceName, res.Duration.Seconds(), shortDigest(res.ImageDigest)))
	return res, nil
}

// resolveInside joins a repository-relative subdirectory and refuses anything
// that escapes the checkout.
func resolveInside(root, sub string) (string, error) {
	clean := filepath.Clean("/" + sub)
	target := filepath.Join(root, clean)
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes the repository", sub)
	}
	return target, nil
}

// serviceDockerfilePath makes a Dockerfile reference relative to the service
// directory. Compose files and people naturally write the path relative to the
// repository root, so a leading build root is stripped when it matches.
func serviceDockerfilePath(buildRoot, dockerfile string) string {
	root := strings.Trim(filepath.Clean("/"+buildRoot), "/")
	df := strings.TrimPrefix(filepath.Clean("/"+dockerfile), "/")
	if root != "" && strings.HasPrefix(df, root+"/") {
		return strings.TrimPrefix(df, root+"/")
	}
	return df
}

// stripPortContract removes EXPOSE and HEALTHCHECK instructions from a generated
// Dockerfile. They describe an HTTP contract that a portless service does not
// have, and a health check against a closed port would fail every deployment.
func stripPortContract(body string) string {
	lines := strings.Split(body, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "EXPOSE ") || strings.HasPrefix(trimmed, "HEALTHCHECK ") {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func sanitizeName(s string) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			out = append(out, r)
		case r >= 'A' && r <= 'Z':
			out = append(out, r+32)
		default:
			out = append(out, '-')
		}
	}
	if len(out) == 0 {
		return "service"
	}
	return string(out)
}

func shortDigest(d string) string {
	d = strings.TrimPrefix(d, "sha256:")
	if len(d) > 12 {
		return d[:12]
	}
	return d
}
