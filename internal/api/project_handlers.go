package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/dockyard/dockyard/internal/storage"
	"github.com/dockyard/dockyard/internal/store"
)

var slugRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,38}[a-z0-9])$`)

func slugifyName(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		default:
			if !dash && b.Len() > 0 {
				b.WriteByte('-')
				dash = true
			}
		}
	}
	s := strings.Trim(b.String(), "-")
	if len(s) > 39 {
		s = s[:39]
	}
	s = strings.Trim(s, "-")
	if len(s) < 3 {
		s = "app-" + s
	}
	return s
}

func validateBuildConfig(bc store.BuildConfig) error {
	switch bc.Language {
	case "", "node", "python", "go", "dockerfile":
	default:
		return fmt.Errorf("unsupported language %q", bc.Language)
	}
	if bc.Port < 0 || bc.Port > 65535 {
		return fmt.Errorf("port must be between 1 and 65535")
	}
	if bc.HealthPath != "" && !strings.HasPrefix(bc.HealthPath, "/") {
		return fmt.Errorf("health_path must start with /")
	}
	if len(bc.HealthPath) > 200 {
		return fmt.Errorf("health_path is too long")
	}
	if bc.Dockerfile != "" {
		if strings.HasPrefix(bc.Dockerfile, "/") || strings.Contains(bc.Dockerfile, "..") {
			return fmt.Errorf("dockerfile must be a relative path inside the repository")
		}
	}
	if bc.BuildRoot != "" {
		if strings.HasPrefix(bc.BuildRoot, "/") || strings.Contains(bc.BuildRoot, "..") {
			return fmt.Errorf("build_root must be a relative path inside the repository")
		}
	}
	if len(bc.Volumes) > 10 {
		return fmt.Errorf("a service can mount at most 10 volumes")
	}
	mounts := make([]storage.Mount, 0, len(bc.Volumes))
	for _, m := range bc.Volumes {
		if m.VolumeID == "" {
			return fmt.Errorf("every volume mount needs a volume_id")
		}
		mounts = append(mounts, storage.Mount{VolumeID: m.VolumeID, MountPath: m.MountPath, ReadOnly: m.ReadOnly})
	}
	if err := storage.ValidateMounts(mounts); err != nil {
		return err
	}
	if len(bc.DockerignoreExceptions) > 10 {
		return fmt.Errorf("too many dockerignore exceptions")
	}
	for _, line := range bc.DockerignoreExceptions {
		if !strings.HasPrefix(line, "!") || len(line) > 200 || strings.ContainsAny(line, "\r\n\x00") {
			return fmt.Errorf("dockerignore exceptions must be single !pattern lines")
		}
	}
	for name, cmd := range map[string]string{
		"install_cmd": bc.InstallCmd, "build_cmd": bc.BuildCmd, "start_cmd": bc.StartCmd,
	} {
		if len(cmd) > 1000 {
			return fmt.Errorf("%s is too long", name)
		}
		if strings.ContainsAny(cmd, "\r\x00") {
			return fmt.Errorf("%s contains control characters", name)
		}
	}
	if bc.MemoryMB != 0 && (bc.MemoryMB < 64 || bc.MemoryMB > 8192) {
		return fmt.Errorf("memory_mb must be between 64 and 8192")
	}
	if bc.CPUs != 0 && (bc.CPUs < 0.1 || bc.CPUs > 8) {
		return fmt.Errorf("cpus must be between 0.1 and 8")
	}
	return nil
}

var branchRe = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}$`)

func validateBranch(b string) error {
	if b == "" {
		return nil
	}
	if !branchRe.MatchString(b) || strings.Contains(b, "..") || strings.HasPrefix(b, "-") || strings.HasSuffix(b, "/") {
		return fmt.Errorf("invalid branch name")
	}
	return nil
}

func validateRepoURL(u string) error {
	if len(u) == 0 || len(u) > 500 {
		return fmt.Errorf("repository URL must be 1-500 characters")
	}
	if strings.ContainsAny(u, " \t\r\n\x00") {
		return fmt.Errorf("repository URL contains whitespace")
	}
	if strings.HasPrefix(u, "-") {
		return fmt.Errorf("repository URL must not start with a dash")
	}
	return nil
}

// verifyGitRepository performs a real reachability check (and branch check)
// before a project is created, so a project is never saved pointing at a
// repository that cannot be cloned.
func verifyGitRepository(ctx context.Context, repoURL, branch string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "ls-remote", "--heads", "--", repoURL)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("repository is not reachable: %s", strings.TrimSpace(stderr.String()))
	}
	if branch == "" {
		return nil
	}
	if !bytes.Contains(out, []byte("refs/heads/"+branch+"\n")) {
		return fmt.Errorf("branch %q was not found in the repository", branch)
	}
	return nil
}

type createProjectRequest struct {
	Name         string             `json:"name"`
	RepoProvider string             `json:"repo_provider"`
	RepoURL      string             `json:"repo_url"`
	RepoBranch   string             `json:"repo_branch"`
	RepoOwner    string             `json:"repo_owner"`
	RepoName     string             `json:"repo_name"`
	GitHubRepoID int64              `json:"github_repo_id"`
	BuildConfig  *store.BuildConfig `json:"build_config"`
	Verify       *bool              `json:"verify_repository"`
}

func (s *Server) createProject(w http.ResponseWriter, r *http.Request) {
	orgID, _, err := s.requireWriter(r)
	if err != nil {
		forbidden(w, "forbidden", "you do not have permission to create projects here")
		return
	}
	var body createProjectRequest
	if err := decodeJSON(w, r, &body, 256<<10); err != nil {
		badRequest(w, "invalid_body", err.Error())
		return
	}
	body.Name = strings.TrimSpace(body.Name)
	if l := len([]rune(body.Name)); l < 3 || l > 80 {
		badRequest(w, "invalid_name", "project name must be 3-80 characters")
		return
	}
	if body.RepoProvider == "" {
		body.RepoProvider = "git"
	}
	if body.RepoProvider != "git" && body.RepoProvider != "github" {
		badRequest(w, "invalid_provider", "repo_provider must be git or github")
		return
	}
	if err := validateRepoURL(body.RepoURL); err != nil {
		badRequest(w, "invalid_repository", err.Error())
		return
	}
	if err := validateBranch(body.RepoBranch); err != nil {
		badRequest(w, "invalid_branch", err.Error())
		return
	}
	if body.RepoProvider == "github" {
		if body.GitHubRepoID == 0 || body.RepoOwner == "" || body.RepoName == "" {
			badRequest(w, "invalid_repository", "github projects require github_repo_id, repo_owner and repo_name")
			return
		}
	}
	bc := store.BuildConfig{}
	if body.BuildConfig != nil {
		bc = *body.BuildConfig
	}
	if err := validateBuildConfig(bc); err != nil {
		badRequest(w, "invalid_build_config", err.Error())
		return
	}
	verify := true
	if body.Verify != nil {
		verify = *body.Verify
	}
	if body.RepoProvider == "git" && verify {
		if err := verifyGitRepository(r.Context(), body.RepoURL, body.RepoBranch); err != nil {
			badRequest(w, "repository_unreachable", err.Error())
			return
		}
	}

	base := slugifyName(body.Name)
	var project store.Project
	var lastErr error
	for attempt := 0; attempt < 6; attempt++ {
		slug := base
		if attempt > 0 {
			slug = fmt.Sprintf("%s-%d", base, attempt+1)
			if len(slug) > 39 {
				slug = slug[:39]
			}
		}
		var repoID *int64
		if body.GitHubRepoID != 0 {
			v := body.GitHubRepoID
			repoID = &v
		}
		project, lastErr = s.St.CreateProject(r.Context(), store.CreateProjectInput{
			OrgID: orgID, Name: body.Name, Slug: slug, Subdomain: slug,
			RepoProvider: body.RepoProvider, RepoURL: body.RepoURL,
			RepoBranch: firstNonEmptyStr(body.RepoBranch, "main"),
			RepoOwner:  body.RepoOwner, RepoName: body.RepoName,
			GitHubRepoID: repoID, BuildConfig: bc, CreatedBy: userID(r),
			AppURL: s.Cfg.AppURL(slug),
		})
		if lastErr == nil {
			break
		}
		if !errors.Is(lastErr, store.ErrConflict) {
			break
		}
	}
	if lastErr != nil {
		if errors.Is(lastErr, store.ErrConflict) {
			conflict(w, "project_exists", "a project with this name already exists in the workspace")
			return
		}
		serverErr(w, s.Log, "create project", lastErr)
		return
	}
	s.St.Audit(r.Context(), orgID, userID(r), "project.created", "project", project.ID,
		map[string]any{"slug": project.Slug, "repo": project.RepoURL}, clientIP(r))
	writeJSON(w, http.StatusCreated, project)
}

func (s *Server) listProjects(w http.ResponseWriter, r *http.Request) {
	orgID, _, err := s.orgFor(r)
	if err != nil {
		forbidden(w, "forbidden", "no workspace available for this account")
		return
	}
	projects, err := s.St.ListProjects(r.Context(), orgID, s.Cfg.AppURL)
	if err != nil {
		serverError(w, "could not list projects")
		return
	}
	for i := range projects {
		if live, err := s.St.LiveDeployment(r.Context(), projects[i].ID); err == nil {
			projects[i].Latest = &store.DeploymentInfo{
				ID: live.ID, Number: live.Number, State: live.State,
				CommitSHA: live.CommitSHA, CommitMessage: live.CommitMessage,
				CreatedAt: live.CreatedAt, ImageDigest: live.ImageDigest,
			}
			projects[i].LiveDeployment = projects[i].Latest
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"projects": projects})
}

func (s *Server) project(w http.ResponseWriter, r *http.Request) (store.Project, string, bool) {
	orgID, _, err := s.orgFor(r)
	if err != nil {
		forbidden(w, "forbidden", "no workspace available for this account")
		return store.Project{}, "", false
	}
	p, err := s.St.ProjectForOrg(r.Context(), orgID, r.PathValue("id"), s.Cfg.AppURL)
	if err != nil {
		notFound(w, "project_not_found", "project not found")
		return store.Project{}, "", false
	}
	return p, orgID, true
}

type projectDetail struct {
	Project        store.Project          `json:"project"`
	Deployments    []store.Deployment     `json:"deployments"`
	Env            []store.EnvVar         `json:"env"`
	LiveDeployment *store.Deployment      `json:"live_deployment,omitempty"`
	Container      *store.ContainerRecord `json:"container,omitempty"`
	Metrics        *store.MetricSample    `json:"metrics,omitempty"`
	Traffic        store.RequestSummary   `json:"traffic"`
	TrafficSeries  []store.TrafficPoint   `json:"traffic_series"`
	Health         []store.HealthCheck    `json:"health"`
	EnvPlaintext   bool                   `json:"env_values_hidden"`
	MetricSource   string                 `json:"metric_source"`
	MetricInterval int                    `json:"metric_interval_seconds"`
}

func (s *Server) getProject(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.project(w, r)
	if !ok {
		return
	}
	detail := projectDetail{
		Project:        p,
		Env:            []store.EnvVar{},
		TrafficSeries:  []store.TrafficPoint{},
		Health:         []store.HealthCheck{},
		EnvPlaintext:   true,
		MetricSource:   "docker-engine:/containers/{id}/stats",
		MetricInterval: int(s.Cfg.MetricsInterval.Seconds()),
	}
	deps, err := s.St.ListDeployments(r.Context(), p.OrgID, store.DeploymentFilter{ProjectID: p.ID, Limit: 20})
	if err != nil {
		serverError(w, "could not load deployments")
		return
	}
	detail.Deployments = deps
	if envs, err := s.St.ListEnvVars(r.Context(), p.ID, false); err == nil {
		detail.Env = envs
	}
	if live, err := s.St.LiveDeployment(r.Context(), p.ID); err == nil {
		detail.LiveDeployment = &live
		if c, cerr := s.St.LiveContainerForDeployment(r.Context(), live.ID); cerr == nil {
			detail.Container = &c
		}
		if m, merr := s.St.LatestMetrics(r.Context(), []string{live.ID}); merr == nil {
			if sample, ok := m[live.ID]; ok {
				detail.Metrics = &sample
			}
		}
		if hc, herr := s.St.HealthChecks(r.Context(), live.ID, 20); herr == nil {
			detail.Health = hc
		}
	}
	if sum, err := s.St.RequestSummaryProject(r.Context(), p.ID, time.Now().Add(-time.Hour)); err == nil {
		detail.Traffic = sum
	}
	if series, err := s.St.TrafficSeries(r.Context(), p.ID, time.Now().Add(-time.Hour)); err == nil {
		detail.TrafficSeries = series
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) updateProject(w http.ResponseWriter, r *http.Request) {
	p, orgID, ok := s.project(w, r)
	if !ok {
		return
	}
	if _, _, err := s.requireWriter(r); err != nil {
		forbidden(w, "forbidden", "read-only role cannot modify projects")
		return
	}
	var body struct {
		Name        string             `json:"name"`
		RepoBranch  string             `json:"repo_branch"`
		BuildConfig *store.BuildConfig `json:"build_config"`
	}
	if err := decodeJSON(w, r, &body, 256<<10); err != nil {
		badRequest(w, "invalid_body", err.Error())
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		name = p.Name
	}
	if l := len([]rune(name)); l < 3 || l > 80 {
		badRequest(w, "invalid_name", "project name must be 3-80 characters")
		return
	}
	if err := validateBranch(body.RepoBranch); err != nil {
		badRequest(w, "invalid_branch", err.Error())
		return
	}
	bc := p.BuildConfig
	if body.BuildConfig != nil {
		bc = *body.BuildConfig
	}
	if err := validateBuildConfig(bc); err != nil {
		badRequest(w, "invalid_build_config", err.Error())
		return
	}
	branch := firstNonEmptyStr(body.RepoBranch, p.RepoBranch)
	if err := s.St.UpdateProject(r.Context(), orgID, p.ID, name, branch, bc); err != nil {
		serverErr(w, s.Log, "update project", err)
		return
	}
	s.St.Audit(r.Context(), orgID, userID(r), "project.updated", "project", p.ID,
		map[string]any{"branch": branch}, clientIP(r))
	writeJSON(w, http.StatusOK, map[string]any{"updated": true})
}

func (s *Server) deleteProject(w http.ResponseWriter, r *http.Request) {
	p, orgID, ok := s.project(w, r)
	if !ok {
		return
	}
	if _, _, err := s.requireWriter(r); err != nil {
		forbidden(w, "forbidden", "read-only role cannot delete projects")
		return
	}
	if err := s.St.DeleteProject(r.Context(), orgID, p.ID); err != nil {
		serverErr(w, s.Log, "delete project", err)
		return
	}
	s.St.Audit(r.Context(), orgID, userID(r), "project.deleted", "project", p.ID,
		map[string]any{"slug": p.Slug}, clientIP(r))
	// Containers are removed by the worker's reconciliation pass, which records
	// each removal; the API never touches the Docker socket for this.
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listEnv(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.project(w, r)
	if !ok {
		return
	}
	reveal := r.URL.Query().Get("reveal") == "true"
	vars, err := s.St.ListEnvVars(r.Context(), p.ID, reveal)
	if err != nil {
		serverErr(w, s.Log, "list env", err)
		return
	}
	if !reveal {
		for i := range vars {
			vars[i].Value = ""
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"env": vars, "revealed": reveal})
}

func (s *Server) putEnv(w http.ResponseWriter, r *http.Request) {
	p, orgID, ok := s.project(w, r)
	if !ok {
		return
	}
	if _, _, err := s.requireWriter(r); err != nil {
		forbidden(w, "forbidden", "read-only role cannot change environment variables")
		return
	}
	var body struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}
	if err := decodeJSON(w, r, &body, 64<<10); err != nil {
		badRequest(w, "invalid_body", err.Error())
		return
	}
	key := strings.TrimSpace(body.Key)
	if !regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`).MatchString(key) {
		badRequest(w, "invalid_key", "key must match [A-Za-z_][A-Za-z0-9_]*")
		return
	}
	if len(body.Value) > 32<<10 {
		badRequest(w, "invalid_value", "value is too long")
		return
	}
	if err := s.St.UpsertEnvVar(r.Context(), p.ID, key, body.Value, userID(r)); err != nil {
		serverErr(w, s.Log, "save env", err)
		return
	}
	s.St.Audit(r.Context(), orgID, userID(r), "env.upserted", "project", p.ID,
		map[string]any{"key": key}, clientIP(r))
	writeJSON(w, http.StatusOK, map[string]any{"saved": true, "key": key})
}

func (s *Server) deleteEnv(w http.ResponseWriter, r *http.Request) {
	p, orgID, ok := s.project(w, r)
	if !ok {
		return
	}
	if _, _, err := s.requireWriter(r); err != nil {
		forbidden(w, "forbidden", "read-only role cannot change environment variables")
		return
	}
	key := r.PathValue("key")
	if err := s.St.DeleteEnvVar(r.Context(), p.ID, key); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			notFound(w, "env_not_found", "environment variable not found")
			return
		}
		serverErr(w, s.Log, "delete env", err)
		return
	}
	s.St.Audit(r.Context(), orgID, userID(r), "env.deleted", "project", p.ID, map[string]any{"key": key}, clientIP(r))
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) projectDeployments(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.project(w, r)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	deps, err := s.St.ListDeployments(r.Context(), p.OrgID, store.DeploymentFilter{
		ProjectID: p.ID, State: r.URL.Query().Get("state"), Limit: limit, Before: before,
	})
	if err != nil {
		serverErr(w, s.Log, "list deployments", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deployments": deps})
}

func (s *Server) projectMetrics(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.project(w, r)
	if !ok {
		return
	}
	live, err := s.St.LiveDeployment(r.Context(), p.ID)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"available": false,
			"reason": "no running deployment", "samples": []store.MetricSample{}})
		return
	}
	minutes, _ := strconv.Atoi(r.URL.Query().Get("minutes"))
	if minutes <= 0 || minutes > 1440 {
		minutes = 30
	}
	samples, err := s.St.Metrics(r.Context(), live.ID, time.Now().Add(-time.Duration(minutes)*time.Minute), 500)
	if err != nil {
		serverErr(w, s.Log, "load metrics", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"available": true, "deployment_id": live.ID, "samples": samples,
		"source":           "docker-engine:/containers/{id}/stats",
		"interval_seconds": int(s.Cfg.MetricsInterval.Seconds()),
	})
}

func (s *Server) projectTraffic(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.project(w, r)
	if !ok {
		return
	}
	minutes := 60
	if v, err := strconv.Atoi(r.URL.Query().Get("minutes")); err == nil && v > 0 && v <= 1440 {
		minutes = v
	}
	since := time.Now().Add(-time.Duration(minutes) * time.Minute)
	sum, err := s.St.RequestSummaryProject(r.Context(), p.ID, since)
	if err != nil {
		serverErr(w, s.Log, "load traffic", err)
		return
	}
	series, err := s.St.TrafficSeries(r.Context(), p.ID, since)
	if err != nil {
		serverErr(w, s.Log, "load traffic series", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"summary": sum, "series": series, "source": "dockyard edge proxy access records",
	})
}

func (s *Server) projectContainers(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.project(w, r)
	if !ok {
		return
	}
	all, err := s.St.LiveContainers(r.Context(), p.OrgID)
	if err != nil {
		serverErr(w, s.Log, "list containers", err)
		return
	}
	out := []store.ContainerView{}
	for _, c := range all {
		if c.ProjectID == p.ID {
			out = append(out, c)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"containers": out})
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
