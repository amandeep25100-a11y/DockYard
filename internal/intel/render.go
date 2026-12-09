package intel

import (
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/dockyard/dockyard/internal/store"
)

// systemPackages maps Python distributions that need operating-system libraries
// to those libraries. Only deterministic, well-known requirements are listed:
// anything not in this table is never guessed at.
var systemPackages = map[string][]string{
	"opencv-python":          {"libgl1", "libglib2.0-0"},
	"opencv-python-headless": {"libglib2.0-0"},
	"opencv-contrib-python":  {"libgl1", "libglib2.0-0"},
	"soundfile":              {"libsndfile1"},
	"librosa":                {"libsndfile1"},
	"audioread":              {"libsndfile1"},
	"psycopg2":               {"libpq5"},
	"psycopg2-binary":        {"libpq5"},
	"xgboost":                {"libgomp1"},
	"lightgbm":               {"libgomp1"},
	"pycairo":                {"libcairo2"},
	"weasyprint":             {"libpango-1.0-0", "libcairo2"},
	"mysqlclient":            {"default-libmysqlclient-dev", "gcc"},
	"python-magic":           {"libmagic1"},
}

// SystemPackages returns the OS packages required by the declared Python
// dependencies of a service, in a stable order.
func (s Service) SystemPackages() []string {
	seen := map[string]bool{}
	out := []string{}
	names := s.Dependencies
	sort.Strings(names)
	for _, dep := range names {
		for _, pkg := range systemPackages[strings.ToLower(dep)] {
			if !seen[pkg] {
				seen[pkg] = true
				out = append(out, pkg)
			}
		}
	}
	return out
}

// RenderSingle returns the Dockerfile Dockyard uses for a single-service
// repository. It is deterministic: identical input always produces identical
// output, so a generated configuration can be reviewed and reproduced.
// RenderSingle returns a Dockerfile whose COPY sources are relative to the
// service directory, because that directory is the build context for a single
// service. A generated Dockerfile that repeats the service directory
// (`COPY frontend/package.json` while the context is already `frontend/`) asks
// Docker for a path the context cannot contain. That mistake is what produced
// `missing_source_file` for repositories whose app lives in a subdirectory.
func RenderSingle(svc Service, port int) string {
	if port <= 0 {
		port = 8080
	}
	var b strings.Builder
	switch svc.Language {
	case "node":
		fmt.Fprintf(&b, "FROM node:22-alpine\n")
		fmt.Fprintf(&b, "WORKDIR /app\n")
		if base := path.Base(svc.Lockfile); svc.Lockfile != "" {
			fmt.Fprintf(&b, "COPY package.json ./package.json\n")
			fmt.Fprintf(&b, "COPY %s ./%s\n", base, base)
		} else {
			fmt.Fprintf(&b, "COPY package.json ./package.json\n")
		}
		fmt.Fprintf(&b, "RUN %s\n", svc.InstallCmd)
		fmt.Fprintf(&b, "COPY ./ ./.\n")
		if svc.BuildCmd != "" {
			fmt.Fprintf(&b, "RUN %s\n", svc.BuildCmd)
		}
		fmt.Fprintf(&b, "ENV NODE_ENV=production PORT=%d\n", port)
		fmt.Fprintf(&b, "EXPOSE %d\n", port)
		if svc.Server && svc.StartCmd != "" {
			fmt.Fprintf(&b, "HEALTHCHECK --interval=15s --timeout=4s --start-period=20s --retries=3 CMD wget -q -O /dev/null http://127.0.0.1:%d%s || exit 1\n", port, healthOrDefault(svc.HealthPath))
			fmt.Fprintf(&b, "CMD sh -c %q\n", svc.StartCmd)
		}
	case "python":
		fmt.Fprintf(&b, "FROM python:3.11-slim\n")
		fmt.Fprintf(&b, "ENV PYTHONUNBUFFERED=1 PIP_DISABLE_PIP_VERSION_CHECK=1\n")
		if pkgs := svc.SystemPackages(); len(pkgs) > 0 {
			fmt.Fprintf(&b, "RUN apt-get update && apt-get install -y --no-install-recommends %s \\\n && rm -rf /var/lib/apt/lists/*\n", strings.Join(pkgs, " "))
		}
		fmt.Fprintf(&b, "WORKDIR /app\n")
		fmt.Fprintf(&b, "COPY requirements.txt ./requirements.txt\n")
		fmt.Fprintf(&b, "RUN %s\n", svc.InstallCmd)
		fmt.Fprintf(&b, "COPY ./ ./.\n")
		if svc.BuildCmd != "" {
			fmt.Fprintf(&b, "RUN %s\n", svc.BuildCmd)
		}
		fmt.Fprintf(&b, "RUN useradd --create-home --uid 10001 app && chown -R app:app /app\n")
		fmt.Fprintf(&b, "ENV PORT=%d\nEXPOSE %d\nUSER app\n", port, port)
		fmt.Fprintf(&b, "HEALTHCHECK --interval=15s --timeout=4s --start-period=20s --retries=3 CMD python -c \"import urllib.request,sys; sys.exit(0 if urllib.request.urlopen('http://127.0.0.1:%d%s', timeout=3).status < 400 else 1)\"\n", port, healthOrDefault(svc.HealthPath))
		fmt.Fprintf(&b, "CMD [\"sh\",\"-c\",%q]\n", svc.StartCmd)
	case "go":
		fmt.Fprintf(&b, "FROM golang:1.23-alpine AS build\nWORKDIR /src\nCOPY ./ ./.\nRUN %s\n\n", svc.BuildCmd)
		fmt.Fprintf(&b, "FROM alpine:3.20\nRUN adduser -D -u 10001 app\nWORKDIR /app\nCOPY --from=build /app/server /app/server\nUSER app\n")
		fmt.Fprintf(&b, "ENV PORT=%d\nEXPOSE %d\n", port, port)
		fmt.Fprintf(&b, "CMD [%q]\n", svc.StartCmd)
	case "static":
		// A static service is served by nginx on container port 80. The generated
		// image runs unprivileged and keeps every writable path under /tmp, so it
		// works with Dockyard's read-only root filesystem and with all Linux
		// capabilities dropped. The stock image cannot start under those
		// restrictions: nginx needs a writable cache directory and needs root only
		// to chown it, which is exactly what a deployment candidate does not get.
		fmt.Fprintf(&b, "FROM nginx:1.27-alpine\n")
		fmt.Fprintf(&b, "COPY ./ /usr/share/nginx/html/\n")
		b.WriteString("RUN printf '%s\\n'")
		for _, line := range staticNginxConfig {
			fmt.Fprintf(&b, " '%s'", line)
		}
		b.WriteString(" > /etc/nginx/nginx.conf\n")
		fmt.Fprintf(&b, "EXPOSE %d\nUSER 101\n", StaticPort)
	default:
		b.WriteString("FROM scratch\n")
	}
	return b.String()
}

// StaticPort is the container port of a generated static service. The nginx
// image always listens there, so the port model must not advertise another one.
const StaticPort = 80

// staticNginxConfig is written into the generated image as /etc/nginx/nginx.conf.
// It defines the same site the stock image serves, but with a non-root process,
// a pid file and cache directories under /tmp (which Dockyard mounts as tmpfs).
var staticNginxConfig = []string{
	"worker_processes auto;",
	"pid /tmp/nginx.pid;",
	"error_log /dev/stderr warn;",
	"events { worker_connections 1024; }",
	"http {",
	"include /etc/nginx/mime.types;",
	"default_type application/octet-stream;",
	"access_log /dev/stdout;",
	"client_body_temp_path /tmp/client_temp;",
	"proxy_temp_path /tmp/proxy_temp;",
	"fastcgi_temp_path /tmp/fastcgi_temp;",
	"uwsgi_temp_path /tmp/uwsgi_temp;",
	"scgi_temp_path /tmp/scgi_temp;",
	"sendfile on;",
	"server {",
	"listen 80;",
	"listen [::]:80;",
	"server_name _;",
	"root /usr/share/nginx/html;",
	"index index.html;",
	"location / { try_files $uri $uri/ /index.html; }",
	"}",
	"}",
}

func healthOrDefault(p string) string {
	if strings.HasPrefix(p, "/") {
		return p
	}
	return "/"
}

// compose builds a plan for a monorepo that has exactly one static frontend and
// one backend service. Anything else is refused: combining two server
// processes into one container would change runtime behaviour in a way Dockyard
// is not allowed to decide on its own.
func compose(rep *Report, cfg store.BuildConfig) error {
	var frontend, backend *Service
	for i := range rep.Services {
		svc := &rep.Services[i]
		if svc.Kind == "frontend" && !svc.Server && svc.BuildCmd != "" {
			if frontend != nil {
				return fmt.Errorf("two static frontends were detected (%s/ and %s/); split them into separate projects", frontend.Path, svc.Path)
			}
			frontend = svc
			continue
		}
		if svc.Server {
			if backend != nil {
				return fmt.Errorf("two server processes were detected (%s/ and %s/); Dockyard runs one service per deployment", orDot(backend.Path), orDot(svc.Path))
			}
			backend = svc
		}
	}
	if frontend == nil || backend == nil {
		return fmt.Errorf("no single image can serve the detected services; set an explicit build configuration")
	}
	if backend.Language != "python" && backend.Language != "node" {
		return fmt.Errorf("combining a %s backend with a static frontend is not supported by the generator", backend.Language)
	}
	if backend.StartCmd == "" {
		return fmt.Errorf("the backend start command could not be determined from %s", backend.Manifest)
	}
	port := pickPort(cfg.Port, backend.Port)
	health := pickHealth(cfg.HealthPath, backend.HealthPath)

	rep.Mode = ModeComposed
	rep.Monorepo = true
	rep.BuildRoot = ""
	rep.Primary = backend
	rep.Frontend = frontend
	rep.Port = port
	rep.HealthPath = health
	staticDir := "/app/static"
	if backend.Language == "node" {
		staticDir = "/app/public"
	}
	rep.GeneratedDockerfile = renderComposed(*frontend, *backend, port, health, staticDir)
	rep.GeneratedFrom = []string{
		frontend.Manifest, frontend.Lockfile, backend.Manifest,
	}
	rep.GeneratedFrom = compact(rep.GeneratedFrom)
	rep.note("generated a multi-stage configuration: %s (static assets) + %s (application), served from one container on port %d",
		frontend.Manifest, backend.Manifest, port)
	return nil
}

func compact(vals []string) []string {
	out := []string{}
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			out = append(out, v)
		}
	}
	return out
}

func renderComposed(frontend, backend Service, port int, healthPath, staticDir string) string {
	var b strings.Builder
	feDir := frontend.Path
	beDir := backend.Path

	// ---- frontend build stage ----
	fmt.Fprintf(&b, "# generated by Dockyard from: %s, %s, %s\n",
		frontend.Manifest, frontend.Lockfile, backend.Manifest)
	fmt.Fprintf(&b, "FROM node:22-alpine AS frontend\n")
	fmt.Fprintf(&b, "WORKDIR /src\n")
	fmt.Fprintf(&b, "COPY %s/package.json ./\n", feDir)
	if base := path.Base(frontend.Lockfile); frontend.Lockfile != "" {
		fmt.Fprintf(&b, "COPY %s ./%s\n", frontend.Lockfile, base)
	}
	fmt.Fprintf(&b, "RUN %s\n", frontend.InstallCmd)
	fmt.Fprintf(&b, "COPY %s/ ./\n", feDir)
	fmt.Fprintf(&b, "RUN %s\n", frontend.BuildCmd)

	// ---- runtime stage ----
	fmt.Fprintf(&b, "\n")
	switch backend.Language {
	case "python":
		fmt.Fprintf(&b, "FROM python:3.11-slim\n")
		fmt.Fprintf(&b, "ENV PYTHONUNBUFFERED=1 PIP_DISABLE_PIP_VERSION_CHECK=1\n")
		if pkgs := backend.SystemPackages(); len(pkgs) > 0 {
			fmt.Fprintf(&b, "RUN apt-get update && apt-get install -y --no-install-recommends %s \\\n && rm -rf /var/lib/apt/lists/*\n", strings.Join(pkgs, " "))
		}
		fmt.Fprintf(&b, "WORKDIR /app\n")
		fmt.Fprintf(&b, "COPY %s/requirements.txt ./requirements.txt\n", beDir)
		fmt.Fprintf(&b, "RUN %s\n", backend.InstallCmd)
		fmt.Fprintf(&b, "COPY %s/ ./\n", beDir)
		fmt.Fprintf(&b, "COPY --from=frontend /src/%s ./static\n", frontend.OutputDir)
		fmt.Fprintf(&b, "RUN useradd --create-home --uid 10001 app && chown -R app:app /app\n")
		fmt.Fprintf(&b, "ENV PORT=%d STATIC_DIR=%s\nEXPOSE %d\nUSER app\n", port, staticDir, port)
		fmt.Fprintf(&b, "HEALTHCHECK --interval=15s --timeout=4s --start-period=20s --retries=3 CMD python -c \"import urllib.request,sys; sys.exit(0 if urllib.request.urlopen('http://127.0.0.1:%d%s', timeout=3).status < 400 else 1)\"\n", port, healthOrDefault(healthPath))
		fmt.Fprintf(&b, "CMD [\"sh\",\"-c\",%q]\n", backend.StartCmd)
	case "node":
		fmt.Fprintf(&b, "FROM node:22-alpine\n")
		fmt.Fprintf(&b, "WORKDIR /app\n")
		fmt.Fprintf(&b, "COPY %s/package.json ./\n", beDir)
		if base := path.Base(backend.Lockfile); backend.Lockfile != "" {
			fmt.Fprintf(&b, "COPY %s ./%s\n", backend.Lockfile, base)
		}
		fmt.Fprintf(&b, "RUN %s\n", backend.InstallCmd)
		fmt.Fprintf(&b, "COPY %s/ ./\n", beDir)
		if backend.BuildCmd != "" {
			fmt.Fprintf(&b, "RUN %s\n", backend.BuildCmd)
		}
		fmt.Fprintf(&b, "COPY --from=frontend /src/%s ./%s\n", frontend.OutputDir, strings.TrimPrefix(staticDir, "/app/"))
		fmt.Fprintf(&b, "ENV NODE_ENV=production PORT=%d STATIC_DIR=%s\nEXPOSE %d\n", port, staticDir, port)
		fmt.Fprintf(&b, "HEALTHCHECK --interval=15s --timeout=4s --start-period=20s --retries=3 CMD wget -q -O /dev/null http://127.0.0.1:%d%s || exit 1\n", port, healthOrDefault(healthPath))
		fmt.Fprintf(&b, "CMD sh -c %q\n", backend.StartCmd)
	}
	return b.String()
}

// BuildRequest is the resolved, minimal build instruction the builder needs.
type BuildRequest struct {
	Mode         Mode
	Dockerfile   string // repository-relative path of an existing Dockerfile
	ContextDir   string // absolute build context
	DockerfileAt string // absolute Dockerfile path (existing or generated)
	Generated    bool
	Body         string // generated Dockerfile content, when Generated
	Port         int
	HealthPath   string
	Language     string
}

// Plan resolves a report into concrete build instructions.
func (r *Report) Plan(root string, cfg store.BuildConfig) (BuildRequest, error) {
	switch r.Mode {
	case ModeDockerfile:
		return BuildRequest{
			Mode: ModeDockerfile, Dockerfile: r.DockerfilePath, ContextDir: root,
			DockerfileAt: joinPath(root, r.DockerfilePath), Port: pickPort(cfg.Port, r.Port),
			HealthPath: pickHealth(cfg.HealthPath, r.HealthPath), Language: "dockerfile",
		}, nil
	case ModeSingle:
		if r.Primary == nil {
			return BuildRequest{}, &ErrAmbiguous{Reason: "no service was detected"}
		}
		svc := *r.Primary
		svc.InstallCmd = firstNonEmpty(cfg.InstallCmd, svc.InstallCmd)
		svc.BuildCmd = firstNonEmpty(cfg.BuildCmd, svc.BuildCmd)
		svc.StartCmd = firstNonEmpty(cfg.StartCmd, svc.StartCmd)
		// A static site is served by the generated nginx image, whose default
		// command is the server: it needs no start command from the user.
		if svc.Server && svc.StartCmd == "" && svc.Kind != "static" {
			return BuildRequest{}, &ErrAmbiguous{Reason: fmt.Sprintf(
				"a %s service was detected in %s/ but no start command could be determined; set build_config.start_cmd",
				svc.Language, orDot(svc.Path))}
		}
		port := pickPort(cfg.Port, r.Port)
		if svc.Language == "static" {
			// The generated nginx image listens on 80 only; advertising another
			// container port would bind and probe a socket that does not exist.
			port = StaticPort
		}
		body := RenderSingle(svc, port)
		return BuildRequest{
			Mode: ModeSingle, ContextDir: joinPath(root, svc.Path),
			DockerfileAt: joinPath(joinPath(root, svc.Path), "Dockerfile.dockyard"),
			Generated:    true, Body: body, Port: port,
			HealthPath: pickHealth(cfg.HealthPath, svc.HealthPath), Language: svc.Language,
		}, nil
	case ModeComposed:
		return BuildRequest{
			Mode: ModeComposed, ContextDir: root,
			DockerfileAt: joinPath(root, "Dockerfile.dockyard"),
			Generated:    true, Body: r.GeneratedDockerfile, Port: pickPort(cfg.Port, r.Port),
			HealthPath: pickHealth(cfg.HealthPath, r.HealthPath), Language: "composed",
		}, nil
	}
	reason := r.Reason
	if reason == "" {
		reason = "the repository cannot be deployed without an explicit build configuration"
	}
	return BuildRequest{}, &ErrAmbiguous{Reason: reason}
}

func joinPath(root, rel string) string {
	if rel == "" || rel == "." {
		return root
	}
	return root + string('/') + strings.TrimPrefix(rel, "./")
}
