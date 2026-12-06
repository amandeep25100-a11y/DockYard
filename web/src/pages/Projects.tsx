import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { api } from "../api";
import { bytes, pct, repoLabel, timeAgo } from "../format";
import { navigate } from "../router";
import type { Project } from "../types";
import { Button, Card, Empty, ErrorNote, Field, Modal, PageHeader, StateBadge, Tag, useToast } from "../ui";

export function ProjectsPage() {
  const projects = useQuery({ queryKey: ["projects"], queryFn: api.projects, refetchInterval: 6000 });
  const [open, setOpen] = useState(false);
  if (projects.isError) return <ErrorNote error={projects.error} />;

  return (
    <>
      <PageHeader
        title="Projects"
        subtitle="A project connects one Git repository and branch to a deployment pipeline."
        actions={<Button variant="primary" onClick={() => setOpen(true)}>New project</Button>}
      />
      {projects.data && projects.data.projects.length === 0 ? (
        <Card>
          <Empty>
            <p>No projects yet.</p>
            <p className="muted">
              Create a project from a Git URL (any reachable repository, including a local path) or a
              connected GitHub repository. The repository is validated before it is saved.
            </p>
          </Empty>
        </Card>
      ) : null}
      <div className="project-grid">
        {projects.data?.projects.map((p) => <ProjectCard key={p.id} project={p} />)}
      </div>
      <CreateProjectModal open={open} onClose={() => setOpen(false)} />
    </>
  );
}

function ProjectCard({ project }: { project: Project }) {
  const overview = useQuery({ queryKey: ["overview"], queryFn: api.overview, refetchInterval: 8000 });
  const live = project.live_deployment;
  const metric = live ? overview.data?.metrics_by_deployment?.[live.id] : undefined;
  return (
    <article className="project-card">
      <header className="project-card-head">
        <div>
          <h2>{project.name}</h2>
          <p className="project-repo mono">{repoLabel(project.repo_url)} · {project.repo_branch}</p>
        </div>
        {live ? <StateBadge state={live.state} /> : <Tag>not deployed</Tag>}
      </header>
      <dl className="project-meta">
        <div><dt>URL</dt><dd><a className="mono" href={project.url} target="_blank" rel="noreferrer">{project.url.replace(/^http:\/\//, "")}</a></dd></div>
        <div><dt>Commit</dt><dd className="mono">{live?.commit_sha?.slice(0, 8) ?? "—"}</dd></div>
        <div><dt>Deployment</dt><dd>{live ? `#${live.number}` : "—"}</dd></div>
        <div>
          <dt>CPU / memory</dt>
          <dd className="mono">
            {metric ? `${pct(metric.cpu_percent)} · ${bytes(metric.mem_bytes)}` : <span className="muted">no sample yet</span>}
          </dd>
        </div>
      </dl>
      <footer className="project-card-foot">
        <span className="muted">updated {timeAgo(project.updated_at)}</span>
        <Button className="btn-sm" onClick={() => navigate(`projects/${project.id}`)}>Open</Button>
      </footer>
    </article>
  );
}

function CreateProjectModal({ open, onClose }: { open: boolean; onClose: () => void }) {
  const qc = useQueryClient();
  const toast = useToast();
  const [name, setName] = useState("");
  const [provider, setProvider] = useState("git");
  const [repoURL, setRepoURL] = useState("");
  const [branch, setBranch] = useState("main");
  const [language, setLanguage] = useState("");
  const [dockerfile, setDockerfile] = useState("");
  const [startCmd, setStartCmd] = useState("");
  const [installCmd, setInstallCmd] = useState("");
  const [buildCmd, setBuildCmd] = useState("");
  const [port, setPort] = useState("8080");
  const [healthPath, setHealthPath] = useState("/");
  const [owner, setOwner] = useState("");
  const [repoName, setRepoName] = useState("");
  const [repoID, setRepoID] = useState("");
  const [advanced, setAdvanced] = useState(false);
  const [error, setError] = useState<unknown>(null);

  const github = useQuery({
    queryKey: ["github-repos"],
    queryFn: () => fetch("/api/github/repos").then(async (r) => {
      if (!r.ok) throw new Error("GitHub is not configured or not connected.");
      return r.json() as Promise<{ account: string; repositories: { id: number; full_name: string; clone_url: string; default_branch: string; owner: { login: string }; name: string }[] }>;
    }),
    enabled: open && provider === "github",
    retry: false,
  });

  const create = useMutation({
    mutationFn: () =>
      api.createProject({
        name,
        repo_provider: provider,
        repo_url: repoURL,
        repo_branch: branch,
        repo_owner: owner,
        repo_name: repoName,
        github_repo_id: repoID ? Number(repoID) : 0,
        build_config: {
          language: language || undefined,
          dockerfile: dockerfile || undefined,
          start_cmd: startCmd || undefined,
          install_cmd: installCmd || undefined,
          build_cmd: buildCmd || undefined,
          port: port ? Number(port) : 0,
          health_path: healthPath || undefined,
        },
      }),
    onSuccess: (project) => {
      toast(`Project ${project.name} created.`, "ok");
      void qc.invalidateQueries({ queryKey: ["projects"] });
      void qc.invalidateQueries({ queryKey: ["overview"] });
      onClose();
      navigate(`projects/${project.id}`);
    },
    onError: (err) => setError(err),
  });

  return (
    <Modal
      open={open}
      title="New project"
      description="The repository is contacted and the branch verified before the project is created."
      onClose={onClose}
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button variant="primary" loading={create.isPending} onClick={() => { setError(null); create.mutate(); }}>
            Create project
          </Button>
        </>
      }
    >
      <form className="form" onSubmit={(e) => { e.preventDefault(); setError(null); create.mutate(); }}>
        <Field label="Project name" htmlFor="p-name" required hint="Displayed in the dashboard; a URL slug is derived from it.">
          <input id="p-name" required minLength={3} maxLength={80} value={name} onChange={(e) => setName(e.target.value)} placeholder="Go API" />
        </Field>
        <Field label="Repository source" htmlFor="p-provider">
          <select id="p-provider" value={provider} onChange={(e) => setProvider(e.target.value)}>
            <option value="git">Any Git URL or local path</option>
            <option value="github">GitHub repository</option>
          </select>
        </Field>
        {provider === "github" ? (
          <>
            <Field label="Repository" htmlFor="p-gh-repo" hint={github.isError ? "GitHub is not configured on this instance. Connect it in Settings or use a Git URL." : undefined}>
              <select
                id="p-gh-repo"
                onChange={(e) => {
                  const repo = github.data?.repositories.find((r) => String(r.id) === e.target.value);
                  if (!repo) return;
                  setRepoURL(repo.clone_url);
                  setBranch(repo.default_branch);
                  setOwner(repo.owner.login);
                  setRepoName(repo.name);
                  setRepoID(String(repo.id));
                }}
                defaultValue=""
              >
                <option value="" disabled>Select a repository</option>
                {github.data?.repositories.map((r) => (
                  <option key={r.id} value={r.id}>{r.full_name}</option>
                ))}
              </select>
            </Field>
            <Field label="Repository URL" htmlFor="p-repourl-gh" required>
              <input id="p-repourl-gh" required value={repoURL} onChange={(e) => setRepoURL(e.target.value)} placeholder="https://github.com/owner/repo.git" />
            </Field>
          </>
        ) : (
          <Field label="Repository URL" htmlFor="p-repourl" required hint="HTTPS, SSH, file:// or an absolute local path. Validated with git ls-remote.">
            <input id="p-repourl" required value={repoURL} onChange={(e) => setRepoURL(e.target.value)} placeholder="/path/to/repo or https://host/owner/repo.git" />
          </Field>
        )}
        <div className="form-row">
          <Field label="Branch" htmlFor="p-branch" required>
            <input id="p-branch" required value={branch} onChange={(e) => setBranch(e.target.value)} />
          </Field>
          <Field label="Internal port" htmlFor="p-port" hint="The container port Dockyard health-checks and routes to.">
            <input id="p-port" inputMode="numeric" value={port} onChange={(e) => setPort(e.target.value.replace(/[^0-9]/g, ""))} />
          </Field>
        </div>
        <Field label="Health path" htmlFor="p-health" hint="A GET request must answer 2xx/3xx before traffic is switched.">
          <input id="p-health" value={healthPath} onChange={(e) => setHealthPath(e.target.value)} />
        </Field>

        <button type="button" className="disclosure" onClick={() => setAdvanced((v) => !v)} aria-expanded={advanced}>
          {advanced ? "▾" : "▸"} Build configuration
        </button>
        {advanced ? (
          <div className="advanced">
            <Field label="Language" htmlFor="p-lang" hint="Leave on auto-detect unless detection is ambiguous.">
              <select id="p-lang" value={language} onChange={(e) => setLanguage(e.target.value)}>
                <option value="">Auto-detect</option>
                <option value="dockerfile">Dockerfile</option>
                <option value="node">Node.js</option>
                <option value="python">Python</option>
                <option value="go">Go</option>
              </select>
            </Field>
            <Field label="Dockerfile path" htmlFor="p-dockerfile" hint="Relative to the repository root. Overrides generated builds.">
              <input id="p-dockerfile" value={dockerfile} onChange={(e) => setDockerfile(e.target.value)} placeholder="Dockerfile" />
            </Field>
            <Field label="Install command" htmlFor="p-install">
              <input id="p-install" value={installCmd} onChange={(e) => setInstallCmd(e.target.value)} placeholder="npm ci" />
            </Field>
            <Field label="Build command" htmlFor="p-build">
              <input id="p-build" value={buildCmd} onChange={(e) => setBuildCmd(e.target.value)} placeholder="npm run build" />
            </Field>
            <Field label="Start command" htmlFor="p-start" hint="Required when Dockyard cannot determine it (e.g. no Procfile for Python).">
              <input id="p-start" value={startCmd} onChange={(e) => setStartCmd(e.target.value)} placeholder="node server.js" />
            </Field>
          </div>
        ) : null}
        {error ? <ErrorNote error={error} /> : null}
      </form>
    </Modal>
  );
}
