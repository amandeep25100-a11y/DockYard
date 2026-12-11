import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { api } from "../api";
import { DeploymentTable } from "../components";
import { LogView } from "../LogView";
import { IntelligencePanel } from "./Intelligence";
import {
  bytes, clock, digest, duration, ms, number, pct, repoLabel, shortSha, timeAgo,
} from "../format";
import { navigate } from "../router";
import type { ManagedVolume } from "../types";
import { Button, Card, CopyButton, Empty, ErrorNote, Field, Note, PageHeader, Sparkline, StateBadge, Tag, TrafficBars, Unavailable, useToast } from "../ui";

type Tab = "services" | "deployments" | "logs" | "intelligence" | "env" | "config" | "storage";

function hashDeployment(): string | undefined {
  const query = window.location.hash.split("?")[1] ?? "";
  return new URLSearchParams(query).get("deployment") ?? undefined;
}

export function ProjectPage({ id }: { id: string }) {
  const qc = useQueryClient();
  const toast = useToast();
  const project = useQuery({
    queryKey: ["project", id],
    queryFn: () => api.project(id),
    refetchInterval: 4000,
  });
  const [tab, setTab] = useState<Tab>(hashDeployment() ? "logs" : "services");
  const detail = project.data;
  const deployments = detail?.deployments ?? [];
  const [selected, setSelected] = useState<string | undefined>(hashDeployment() ?? detail?.live_deployment?.id);

  useEffect(() => {
    const sync = () => {
      const fromHash = hashDeployment();
      if (fromHash) {
        setSelected(fromHash);
        setTab("logs");
      }
    };
    sync();
    window.addEventListener("hashchange", sync);
    return () => window.removeEventListener("hashchange", sync);
  }, []);

  useEffect(() => {
    if (!selected && detail?.live_deployment?.id) setSelected(detail.live_deployment.id);
  }, [detail?.live_deployment?.id, selected]);

  const deploymentDetail = useQuery({
    queryKey: ["deployment", selected],
    queryFn: () => api.deployment(selected as string),
    enabled: Boolean(selected),
    refetchInterval: (query) => {
      const state = query.state.data?.deployment.state;
      return state && ["RUNNING", "FAILED", "SUPERSEDED", "STOPPED", "CANCELLED"].includes(state) ? 8000 : 2000;
    },
  });

  const deploy = useMutation({
    mutationFn: () => api.createDeployment(id),
    onSuccess: (dep) => {
      toast(`Deployment #${dep.number} queued.`, "ok");
      setSelected(dep.id);
      setTab("logs");
      void qc.invalidateQueries({ queryKey: ["project", id] });
      void qc.invalidateQueries({ queryKey: ["overview"] });
    },
    onError: (err) => toast(err instanceof Error ? err.message : "Deploy failed", "bad"),
  });

  if (project.isError) return <ErrorNote error={project.error} />;
  if (!detail) return <div className="skeleton tall" aria-hidden="true" />;

  const p = detail.project;
  const live = detail.live_deployment;
  const liveMetrics = deploymentDetail.data?.metrics ?? [];
  const cpuSeries = [...liveMetrics].reverse().map((m) => m.cpu_percent ?? 0);
  const memSeries = [...liveMetrics].reverse().map((m) => (m.mem_bytes ?? 0) / (1024 * 1024));
  const health = deploymentDetail.data?.health ?? detail.health;
  const lastHealth = health[0];

  return (
    <>
      <PageHeader
        title={p.name}
        subtitle={
          <span className="crumbs">
            <button className="linkish" onClick={() => navigate("projects")}>Projects</button>
            <span aria-hidden="true">/</span>
            <span className="mono">{repoLabel(p.repo_url)}</span>
            <span aria-hidden="true">·</span>
            <span className="mono">{p.repo_branch}</span>
            {live ? <StateBadge state={live.state} /> : <Tag>not deployed</Tag>}
          </span>
        }
        actions={
          <>
            <a className="btn btn-secondary" href={p.url} target="_blank" rel="noreferrer">Open application</a>
            <Button variant="primary" loading={deploy.isPending} onClick={() => deploy.mutate()}>
              Deploy {p.repo_branch}
            </Button>
          </>
        }
      />

      <div className="metric-grid">
        <Card title="Current deployment" className="metric-card">
          {live ? (
            <dl className="kv">
              <div><dt>Deployment</dt><dd>#{live.number} <Tag>{live.trigger}</Tag></dd></div>
              <div><dt>Commit</dt><dd className="mono">{shortSha(live.commit_sha)}</dd></div>
              <div><dt>Image</dt><dd className="mono">{digest(live.image_digest)}</dd></div>
              <div><dt>Build</dt><dd className="mono">{duration(live.build_duration_ms)}</dd></div>
              <div><dt>Deploy</dt><dd className="mono">{duration(live.deploy_duration_ms)}</dd></div>
              <div><dt>Container</dt><dd className="mono">{detail.container ? `${detail.container.host_port} → ${detail.container.internal_port}` : "—"}</dd></div>
              <div>
                <dt>Health</dt>
                <dd>
                  {lastHealth ? (
                    <span className={`health health-${lastHealth.ok ? "healthy" : "unhealthy"}`}>
                      {lastHealth.ok ? "passing" : "failing"} · {lastHealth.status_code || "no status"} · {lastHealth.latency_ms} ms
                    </span>
                  ) : <Unavailable>no health check recorded</Unavailable>}
                </dd>
              </div>
              <div><dt>Since</dt><dd>{timeAgo(live.created_at)}</dd></div>
            </dl>
          ) : (
            <Empty>This project has no RUNNING deployment yet. Deploy it to create a real container and URL.</Empty>
          )}
        </Card>

        <Card title="Resources" className="metric-card" subtitle={`${detail.metric_source} · every ${detail.metric_interval_seconds}s`}>
          {detail.metrics ? (
            <>
              <div className="kpis kpis-inline">
                <div className="kpi"><span className="kpi-label">CPU</span><span className="kpi-value mono">{pct(detail.metrics.cpu_percent)}</span></div>
                <div className="kpi"><span className="kpi-label">Memory</span><span className="kpi-value mono">{bytes(detail.metrics.mem_bytes)}</span></div>
                <div className="kpi"><span className="kpi-label">PIDs</span><span className="kpi-value mono">{detail.metrics.pids ?? "—"}</span></div>
              </div>
              <Sparkline values={cpuSeries} label="CPU percent, recent samples" format={(n) => `${n.toFixed(3)}%`} />
              <Sparkline values={memSeries} label="Memory in MiB, recent samples" format={(n) => `${n.toFixed(1)} MiB`} />
              <p className="hint">Latest sample {timeAgo(detail.metrics.ts)}. Charts plot stored samples only.</p>
            </>
          ) : (
            <Empty>Unavailable — no container metrics have been sampled yet.</Empty>
          )}
        </Card>

        <Card title="Traffic · last hour" className="metric-card" subtitle="Measured by the Dockyard edge proxy">
          <div className="kpis kpis-inline">
            <div className="kpi"><span className="kpi-label">Requests</span><span className="kpi-value mono">{number(detail.traffic.requests)}</span></div>
            <div className="kpi"><span className="kpi-label">Errors</span><span className="kpi-value mono">{number(detail.traffic.errors)}</span></div>
            <div className="kpi"><span className="kpi-label">Avg latency</span><span className="kpi-value mono">{ms(detail.traffic.avg_latency_ms)}</span></div>
          </div>
          <TrafficBars points={detail.traffic_series} />
          <p className="hint">Request counts are recorded per minute per deployment. Errors are 5xx/401/403 responses.</p>
        </Card>
      </div>

      <Card className="project-url">
        <div className="url-row">
          <span className="url-label">Application URL</span>
          <a className="mono url-value" href={p.url} target="_blank" rel="noreferrer">{p.url}</a>
          <CopyButton value={p.url} />
        </div>
        <p className="hint">
          {p.url.includes(".localhost")
            ? "Local domain strategy: *.localhost resolves to loopback in modern browsers. No public DNS or TLS certificate is configured."
            : "Point DNS for this hostname at this machine and terminate TLS in front of the edge proxy."}
        </p>
      </Card>

      <div className="tabs" role="tablist" aria-label="Project sections">
        {(["services", "deployments", "logs", "intelligence", "env", "config", "storage"] as Tab[]).map((t) => (
          <button
            key={t}
            role="tab"
            id={`tab-${t}`}
            aria-selected={tab === t}
            aria-controls={`panel-${t}`}
            className={`tab ${tab === t ? "tab-on" : ""}`}
            onClick={() => setTab(t)}
          >
            {t === "env" ? "Environment" : t === "config" ? "Configuration" : t === "logs" ? "Logs" : t === "intelligence" ? "Intelligence" : t === "services" ? "Services" : t === "storage" ? "Storage" : "Deployments"}
          </button>
        ))}
      </div>

      <div role="tabpanel" id={`panel-${tab}`} aria-labelledby={`tab-${tab}`}>
        {tab === "services" ? <ServicesPanel projectID={id} /> : null}

        {tab === "deployments" ? (
          <Card title="Deployment history" subtitle="Immutable records. Rollback starts a new deployment from the selected image.">
            <DeploymentTable items={deployments} liveId={live?.id} empty="No deployments yet." />
          </Card>
        ) : null}

        {tab === "logs" ? (
          <div className="logs-layout">
            <Card title="Logs" subtitle="Build output and container output are separate streams.">
              <div className="log-controls">
                <label className="inline-field">
                  <span>Deployment</span>
                  <select value={selected ?? ""} onChange={(e) => {
                    setSelected(e.target.value);
                    navigate(`projects/${id}?deployment=${e.target.value}`);
                  }}>
                    {deployments.map((d) => (
                      <option key={d.id} value={d.id}>#{d.number} · {d.state} · {shortSha(d.commit_sha)}</option>
                    ))}
                  </select>
                </label>
              </div>
              {selected ? <LogTabsBody selected={selected} /> : <Empty>Select a deployment to view its logs.</Empty>}
            </Card>

            {selected ? <DeploymentServicesCard deploymentId={selected} /> : null}

            <div className="side-stack">
              <Card title="State timeline" subtitle="Persisted transitions with timestamps">
                {deploymentDetail.data ? (
                  deploymentDetail.data.deployment.state === "FAILED" ? (
                    <Note tone="bad">{deploymentDetail.data.deployment.failure_reason || "Deployment failed."}</Note>
                  ) : null
                ) : null}
                <ol className="timeline">
                  {(deploymentDetail.data?.events ?? []).map((e) => (
                    <li key={e.id}>
                      <span className="timeline-dot" aria-hidden="true" />
                      <div>
                        <span className="mono timeline-state">{e.to_state}</span>
                        <p>{e.message}</p>
                        <span className="muted mono">{clock(e.created_at)}</span>
                      </div>
                    </li>
                  ))}
                  {(deploymentDetail.data?.events ?? []).length === 0 ? <li className="muted">No events recorded.</li> : null}
                </ol>
              </Card>
              <Card title="Health checks" subtitle="Recorded probes, newest first">
                {health.length === 0 ? <Empty>No health checks recorded.</Empty> : (
                  <ul className="health-list">
                    {health.slice(0, 8).map((h, i) => (
                      <li key={`${h.checked_at}-${i}`}>
                        <span className={`health health-${h.ok ? "healthy" : "unhealthy"}`}>{h.ok ? "pass" : "fail"}</span>
                        <span className="mono">{h.status_code || "—"}</span>
                        <span className="mono">{h.latency_ms} ms</span>
                        <span className="muted">{clock(h.checked_at)}</span>
                      </li>
                    ))}
                  </ul>
                )}
              </Card>
            </div>
          </div>
        ) : null}

        {tab === "intelligence" ? (
          selected ? (
            <IntelligencePanel deploymentId={selected} events={deploymentDetail.data?.events ?? []} />
          ) : (
            <Card title="Deployment intelligence">
              <Empty>Select a deployment to see how Dockyard inspected, verified and repaired it.</Empty>
            </Card>
          )
        ) : null}

        {tab === "env" ? <EnvPanel projectID={id} /> : null}

        {tab === "config" ? <ConfigurationPanel detail={detail} /> : null}

        {tab === "storage" ? <StoragePanel projectID={id} /> : null}
      </div>
    </>
  );
}

// The log type toggle and viewer share state; the key on LogView remounts the
// stream when either the deployment or the log type changes.
function LogTabsBody({ selected }: { selected: string }) {
  const [kind, setKind] = useState<"build" | "runtime">("build");
  return (
    <>
      <div className="segmented segmented-block" role="group" aria-label="Log type">
        <button className={kind === "build" ? "seg-on" : ""} onClick={() => setKind("build")} aria-pressed={kind === "build"}>Build</button>
        <button className={kind === "runtime" ? "seg-on" : ""} onClick={() => setKind("runtime")} aria-pressed={kind === "runtime"}>Runtime</button>
      </div>
      <LogView key={`${selected}-${kind}`} deploymentId={selected} type={kind} />
    </>
  );
}

function EnvPanel({ projectID }: { projectID: string }) {
  const qc = useQueryClient();
  const toast = useToast();
  const project = useQuery({ queryKey: ["project", projectID], queryFn: () => api.project(projectID) });
  const [key, setKey] = useState("");
  const [value, setValue] = useState("");
  const [reveal, setReveal] = useState(false);

  const save = useMutation({
    mutationFn: () => api.putEnv(projectID, key.trim(), value),
    onSuccess: () => {
      toast("Environment variable saved (encrypted at rest).", "ok");
      setKey("");
      setValue("");
      void qc.invalidateQueries({ queryKey: ["project", projectID] });
    },
    onError: (e) => toast(e instanceof Error ? e.message : "Save failed", "bad"),
  });
  const remove = useMutation({
    mutationFn: (k: string) => api.deleteEnv(projectID, k),
    onSuccess: () => {
      toast("Environment variable deleted.", "ok");
      void qc.invalidateQueries({ queryKey: ["project", projectID] });
    },
    onError: (e) => toast(e instanceof Error ? e.message : "Delete failed", "bad"),
  });

  const vars = project.data?.env ?? [];
  return (
    <div className="two-col">
      <Card title="Environment variables" subtitle="Values are encrypted with AES-256-GCM; the key lives outside the database.">
        {vars.length === 0 ? <Empty>No environment variables set.</Empty> : (
          <div className="table-wrap">
            <table className="table">
              <caption className="sr-only">Environment variables</caption>
              <thead><tr><th scope="col">Key</th><th scope="col">Value</th><th scope="col">Updated</th><th scope="col"><span className="sr-only">Actions</span></th></tr></thead>
              <tbody>
                {vars.map((v) => (
                  <tr key={v.key}>
                    <td className="mono">{v.key}</td>
                    <td className="mono muted">{reveal ? v.value || "(hidden)" : "••••••••"}</td>
                    <td>{timeAgo(v.updated_at)}</td>
                    <td>
                      <Button className="btn-xs" variant="ghost" onClick={() => remove.mutate(v.key)}>Delete</Button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        <label className="checkbox-row">
          <input type="checkbox" checked={reveal} onChange={(e) => setReveal(e.target.checked)} />
          Reveal values for this session
        </label>
        <Note tone="info">
          Changing variables does not restart a running container. Deploy again to apply them;
          the deployment record captures the configuration used.
        </Note>
      </Card>
      <Card title="Set a variable">
        <form className="form" onSubmit={(e) => { e.preventDefault(); if (key.trim()) save.mutate(); }}>
          <Field label="Key" htmlFor="env-key" required hint="Letters, digits and underscore; must not start with a digit.">
            <input id="env-key" value={key} onChange={(e) => setKey(e.target.value)} placeholder="DATABASE_URL" />
          </Field>
          <Field label="Value" htmlFor="env-value">
            <textarea id="env-value" rows={4} value={value} onChange={(e) => setValue(e.target.value)} />
          </Field>
          <Button type="submit" variant="primary" loading={save.isPending}>Save variable</Button>
        </form>
      </Card>
    </div>
  );
}

function ConfigurationPanel({ detail }: { detail: import("../types").ProjectDetail }) {
  const p = detail.project;
  const bc = p.build_config;
  return (
    <>
    <div className="two-col">
      <Card title="Repository" subtitle="Validated when the project was created">
        <dl className="kv">
          <div><dt>Provider</dt><dd>{p.repo_provider}</dd></div>
          <div><dt>Repository</dt><dd className="mono break">{p.repo_url}</dd></div>
          <div><dt>Branch</dt><dd className="mono">{p.repo_branch}</dd></div>
          <div><dt>Subdomain</dt><dd className="mono">{p.subdomain}</dd></div>
        </dl>
      </Card>
      <Card title="Build configuration" subtitle="Snapshot is stored on every deployment">
        <dl className="kv">
          <div><dt>Language</dt><dd>{bc.language || "auto-detect"}</dd></div>
          <div><dt>Dockerfile</dt><dd className="mono">{bc.dockerfile || "generated when absent"}</dd></div>
          <div><dt>Install</dt><dd className="mono">{bc.install_cmd || "language default"}</dd></div>
          <div><dt>Build</dt><dd className="mono">{bc.build_cmd || "language default"}</dd></div>
          <div><dt>Start</dt><dd className="mono">{bc.start_cmd || "detected (Procfile / package.json)"}</dd></div>
          <div><dt>Port</dt><dd className="mono">{bc.port || 8080}</dd></div>
          <div><dt>Health path</dt><dd className="mono">{bc.health_path || "/"}</dd></div>
        </dl>
        <DeleteProject projectID={p.id} name={p.name} />
      </Card>
    </div>
    <ConfigHistory projectID={p.id} />
    </>
  );
}

// ConfigHistory lists the promoted configuration versions the backend recorded.
// It never edits them: a configuration becomes deployment input through a
// verified repair, so this view is read-only by design.
function ConfigHistory({ projectID }: { projectID: string }) {
  const history = useQuery({
    queryKey: ["config-history", projectID],
    queryFn: () => api.configurationHistory(projectID),
  });
  const versions = history.data?.versions ?? [];
  return (
    <Card title="Configuration history" subtitle="Versioned snapshots. Promotion is a verified backend action, so this view is read-only.">
      {history.isError ? <ErrorNote error={history.error} /> : null}
      {history.isLoading ? <div className="skeleton" aria-hidden="true" /> : versions.length === 0 ? (
        <Empty>No configuration versions have been recorded for this project.</Empty>
      ) : (
        <div className="table-wrap">
          <table className="table">
            <caption className="sr-only">Configuration versions</caption>
            <thead>
              <tr><th scope="col">Version</th><th scope="col">Scope</th><th scope="col">Source</th><th scope="col">Note</th><th scope="col">Deployment</th><th scope="col">Created</th></tr>
            </thead>
            <tbody>
              {versions.map((v) => (
                <tr key={v.id}>
                  <td className="mono">v{v.version}</td>
                  <td>{v.scope}</td>
                  <td>{v.source}</td>
                  <td>{v.note || "—"}</td>
                  <td className="mono">{v.deployment_id ? "linked" : "—"}</td>
                  <td title={clock(v.created_at)}>{timeAgo(v.created_at)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </Card>
  );
}

// DeploymentServicesCard shows the per-service state of one application
// deployment. This is where a failure is attributed to the service that broke.
function DeploymentServicesCard({ deploymentId }: { deploymentId: string }) {
  const data = useQuery({
    queryKey: ["deployment-services", deploymentId],
    queryFn: () => api.deploymentServices(deploymentId),
    refetchInterval: 4000,
  });
  const rows = data.data?.services ?? [];
  if (data.isError) return <Card title="Services"><ErrorNote error={data.error} /></Card>;
  return (
    <Card title="Services in this deployment" subtitle={data.data ? `network ${data.data.network}` : "per-service state, image and port"}>
      {rows.length === 0 ? <Empty>This deployment has no service records; it is a single-container deployment.</Empty> : (
        <ul className="svc-list">
          {rows.map((s) => (
            <li key={s.id}>
              <div className="svc-row">
                <button className="linkish mono" onClick={() => navigate(`services/${s.service_id}`)}>{s.service_name}</button>
                <Tag tone={s.state === "ready" ? "ok" : s.state === "failed" ? "bad" : "muted"}>{s.state}</Tag>
                <span className="muted mono">{s.image_digest ? s.image_digest.replace("sha256:", "").slice(0, 12) : "no image"}</span>
                <span className="muted mono">{s.internal_port ? `port ${s.internal_port}` : "portless"}</span>
              </div>
              {s.error ? <p className="bad-text">{s.error}</p> : null}
            </li>
          ))}
        </ul>
      )}
    </Card>
  );
}

function DeleteProject({ projectID, name }: { projectID: string; name: string }) {
  const qc = useQueryClient();
  const toast = useToast();
  const remove = useMutation({
    mutationFn: () => api.deleteProject(projectID),
    onSuccess: () => {
      toast("Project deleted. The worker removes its containers during reconciliation.", "ok");
      void qc.invalidateQueries({ queryKey: ["projects"] });
      navigate("projects");
    },
    onError: (e) => toast(e instanceof Error ? e.message : "Delete failed", "bad"),
  });
  return (
    <div className="danger-zone">
      <div>
        <h3>Delete project</h3>
        <p className="hint">Stops serving the project, removes its route and marks deployments stopped. Logs and deployment history are removed with it.</p>
      </div>
      <Button variant="danger" loading={remove.isPending} onClick={() => {
        if (window.confirm(`Delete ${name}? This removes its route and deployment history.`)) remove.mutate();
      }}>Delete project</Button>
    </div>
  );
}

// ServicesPanel is the application view of a project: every service with the
// state the backend actually recorded, and the dependency edges that decide
// startup order. Nothing here is inferred from a container merely existing.
function ServicesPanel({ projectID }: { projectID: string }) {
  const services = useQuery({
    queryKey: ["services", projectID],
    queryFn: () => api.services(projectID),
    refetchInterval: 5000,
  });

  if (services.isError) return <ErrorNote error={services.error} />;
  if (!services.data) return <div className="skeleton tall" aria-hidden="true" />;

  const rows = services.data.services;
  const ready = rows.filter((s) => s.state === "ready").length;
  const failed = rows.filter((s) => s.state === "failed").length;
  const edges: string[] = [];
  for (const svc of rows) {
    for (const dep of svc.depends_on) edges.push(`${svc.name} → ${dep}`);
  }
  const overall = failed > 0 ? "failed" : ready === rows.length ? "healthy" : "in progress";

  return (
    <>
      <Card
        title="Application"
        subtitle={`${services.data.application ? "multi-service application" : "single service"} · network ${services.data.network}`}
        actions={
          <Button className="btn-xs" onClick={() => void services.refetch()} loading={services.isFetching}>
            Refresh
          </Button>
        }
      >
        <div className="kpis kpis-inline">
          <div className="kpi"><span className="kpi-label">Services</span><span className="kpi-value mono">{rows.length}</span></div>
          <div className="kpi"><span className="kpi-label">Ready</span><span className="kpi-value mono">{ready}</span></div>
          <div className="kpi"><span className="kpi-label">Failed</span><span className="kpi-value mono">{failed}</span></div>
          <div className="kpi"><span className="kpi-label">Overall</span><span className="kpi-value"><Tag tone={overall === "healthy" ? "ok" : overall === "failed" ? "bad" : "muted"}>{overall}</Tag></span></div>
        </div>
        <p className="hint">
          {failed > 0
            ? `${failed} service${failed === 1 ? "" : "s"} failed, so the application is not healthy even if other services still run.`
            : ready === rows.length
              ? "Every service reports ready from its own readiness check."
              : "Some services have not reached ready yet. The application is not promoted until all required services pass."}
        </p>
      </Card>

      <Card title="Services" subtitle="State, health and placement of each service">
        {rows.length === 0 ? (
          <Empty>
            This project has no service definitions. It deploys as one container; add services to run an
            application with independent builds and a shared network.
          </Empty>
        ) : (
          <div className="table-wrap">
            <table className="table">
              <caption className="sr-only">Project services</caption>
              <thead>
                <tr>
                  <th scope="col">Service</th>
                  <th scope="col">Type</th>
                  <th scope="col">State</th>
                  <th scope="col">Health</th>
                  <th scope="col">Port</th>
                  <th scope="col">Restarts</th>
                  <th scope="col">Digest</th>
                  <th scope="col">Depends on</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((s) => (
                  <tr key={s.id}>
                    <td>
                      <button className="linkish mono" onClick={() => navigate(`services/${s.id}`)}>{s.name}</button>
                      {s.public ? <Tag tone="ok">public</Tag> : null}
                    </td>
                    <td>{s.type}</td>
                    <td><Tag tone={s.state === "ready" ? "ok" : s.state === "failed" ? "bad" : "muted"}>{s.state}</Tag></td>
                    <td>{s.health ? <Tag tone={s.health === "healthy" ? "ok" : s.health === "unhealthy" ? "bad" : "muted"}>{s.health}</Tag> : <span className="muted">not reported</span>}</td>
                    <td className="mono">{s.internal_port ? `${s.internal_port}${s.host_port ? ` → ${s.host_port}` : ""}` : "none"}</td>
                    <td className="mono">{number(s.restart_count ?? 0)}</td>
                    <td className="mono">{digest(s.image_digest)}</td>
                    <td className="mono">{s.depends_on.length ? s.depends_on.join(", ") : "—"}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>

      <Card title="Dependency graph" subtitle="Startup order follows these edges; a cycle is a configuration error">
        {edges.length === 0 ? (
          <Empty>No service depends on another one.</Empty>
        ) : (
          <ul className="dep-graph">
            {edges.map((e) => (
              <li key={e} className="mono">{e}</li>
            ))}
          </ul>
        )}
      </Card>
    </>
  );
}


// StoragePanel manages project-scoped Docker named volumes. It never shows a
// size: Docker does not report one, so the panel says so instead of guessing.
function StoragePanel({ projectID }: { projectID: string }) {
  const qc = useQueryClient();
  const toast = useToast();
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const volumes = useQuery({
    queryKey: ["volumes", projectID],
    queryFn: () => api.volumes(projectID),
    refetchInterval: 8000,
  });
  const services = useQuery({
    queryKey: ["services", projectID],
    queryFn: () => api.services(projectID),
  });

  const refresh = () => {
    void qc.invalidateQueries({ queryKey: ["volumes", projectID] });
    void qc.invalidateQueries({ queryKey: ["services", projectID] });
  };
  const create = useMutation({
    mutationFn: () => api.createVolume(projectID, { name, description }),
    onSuccess: (v) => {
      toast(`Volume ${v.name} created.`, "ok");
      setName("");
      setDescription("");
      refresh();
    },
    onError: (e) => toast(e instanceof Error ? e.message : "Create failed", "bad"),
  });
  const remove = useMutation({
    mutationFn: (v: { id: string; name: string }) => api.deleteVolume(v.id, v.name),
    onSuccess: () => {
      toast("Volume deleted.", "ok");
      refresh();
    },
    onError: (e) => toast(e instanceof Error ? e.message : "Delete failed", "bad"),
  });
  const detach = useMutation({
    mutationFn: (a: { id: string; serviceId: string }) => api.detachVolume(a.id, a.serviceId),
    onSuccess: () => {
      toast("Mount removed. The next deployment will not mount it.", "ok");
      refresh();
    },
    onError: (e) => toast(e instanceof Error ? e.message : "Detach failed", "bad"),
  });

  const rows = volumes.data?.volumes ?? [];
  const svcRows = services.data?.services ?? [];

  return (
    <>
      <Card
        title="Persistent volumes"
        subtitle="Docker named volumes owned by this project. Data survives redeployment, rollback and restarts."
      >
        {volumes.isError ? <ErrorNote error={volumes.error} /> : null}
        {volumes.isLoading ? <div className="skeleton" aria-hidden="true" /> : rows.length === 0 ? (
          <Empty>No managed volumes yet. Create one, then attach it to a service at a container path.</Empty>
        ) : (
          <div className="table-wrap">
            <table className="table">
              <caption className="sr-only">Managed volumes</caption>
              <thead>
                <tr>
                  <th scope="col">Volume</th>
                  <th scope="col">Mount</th>
                  <th scope="col">State</th>
                  <th scope="col">Created</th>
                  <th scope="col">Backup</th>
                  <th scope="col">Actions</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((v) => (
                  <tr key={v.id}>
                    <td>
                      <span className="mono">{v.name}</span>
                      {v.description ? <p className="hint">{v.description}</p> : null}
                      <p className="hint mono">{v.docker_name}</p>
                    </td>
                    <td>
                      {v.attachments.length === 0 ? <span className="muted">not attached</span> : (
                        <div>
                          {v.attachments.map((a) => (
                            <div key={a.service_id} className="svc-row">
                              <span className="mono">{a.service_name}:{a.mount_path}</span>
                              {a.read_only ? <Tag tone="muted">read-only</Tag> : null}
                              {a.live ? <Tag tone="ok">live</Tag> : <Tag tone="muted">next deploy</Tag>}
                              <Button
                                className="btn-xs"
                                loading={detach.isPending}
                                onClick={() => detach.mutate({ id: v.id, serviceId: a.service_id })}
                              >
                                Detach
                              </Button>
                            </div>
                          ))}
                        </div>
                      )}
                    </td>
                    <td><Tag tone={v.status === "active" ? "ok" : "muted"}>{v.status}</Tag></td>
                    <td title={clock(v.created_at)}>{timeAgo(v.created_at)}</td>
                    <td>
                      {v.last_backup_at
                        ? <span title={clock(v.last_backup_at)}>{timeAgo(v.last_backup_at)}</span>
                        : <span className="muted">none recorded</span>}
                    </td>
                    <td>
                      <Button
                        variant="danger"
                        className="btn-xs"
                        loading={remove.isPending}
                        onClick={() => {
                          if (v.attached) {
                            toast("Detach the volume from every service first.", "bad");
                            return;
                          }
                          if (window.confirm(`Delete volume ${v.name}? Its data is removed and cannot be recovered.`)) {
                            remove.mutate({ id: v.id, name: v.name });
                          }
                        }}
                      >
                        Delete
                      </Button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        <p className="hint">
          Size is not shown: Docker does not report the size of a volume. Measure it on the host if you need it.
        </p>
      </Card>

      <Card title="Create a volume" subtitle="The Docker volume is created immediately with ownership labels.">
        <form className="form" onSubmit={(e) => { e.preventDefault(); create.mutate(); }}>
          <div className="form-row">
            <Field label="Name" htmlFor="vol-name" required hint="Lowercase letters, digits and dashes.">
              <input id="vol-name" required value={name} onChange={(e) => setName(e.target.value)} placeholder="app-data" />
            </Field>
            <Field label="Description" htmlFor="vol-desc">
              <input id="vol-desc" value={description} onChange={(e) => setDescription(e.target.value)} placeholder="Uploads and generated files" />
            </Field>
          </div>
          <Button type="submit" variant="primary" loading={create.isPending}>Create volume</Button>
        </form>
      </Card>

      {rows.length > 0 && svcRows.length > 0 ? (
        <Card title="Attach a volume" subtitle="The mount takes effect on the next deployment of the service.">
          {rows.map((v) => (
            <AttachForm key={v.id} volume={v} services={svcRows} onDone={refresh} />
          ))}
        </Card>
      ) : null}
    </>
  );
}

function AttachForm({
  volume, services, onDone,
}: {
  volume: ManagedVolume;
  services: { id: string; name: string }[];
  onDone: () => void;
}) {
  const toast = useToast();
  const [serviceId, setServiceId] = useState(services[0]?.id ?? "");
  const [mountPath, setMountPath] = useState("/data");
  const [readOnly, setReadOnly] = useState(false);
  const attach = useMutation({
    mutationFn: () => api.attachVolume(volume.id, { service_id: serviceId, mount_path: mountPath, read_only: readOnly }),
    onSuccess: (res) => {
      toast(`${volume.name} attached to ${res.service} at ${res.mount_path}. Deploy the service to mount it.`, "ok");
      onDone();
    },
    onError: (e) => toast(e instanceof Error ? e.message : "Attach failed", "bad"),
  });
  return (
    <form
      className="form-row"
      onSubmit={(e) => { e.preventDefault(); if (serviceId) attach.mutate(); }}
    >
      <Field label={`${volume.name} → service`} htmlFor={`attach-svc-${volume.id}`}>
        <select id={`attach-svc-${volume.id}`} value={serviceId} onChange={(e) => setServiceId(e.target.value)}>
          {services.map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}
        </select>
      </Field>
      <Field label="Container path" htmlFor={`attach-path-${volume.id}`} hint="Absolute, not /, /proc, /sys, /dev, /tmp or /run.">
        <input id={`attach-path-${volume.id}`} value={mountPath} onChange={(e) => setMountPath(e.target.value)} />
      </Field>
      <label className="check">
        <input type="checkbox" checked={readOnly} onChange={(e) => setReadOnly(e.target.checked)} />
        Read-only
      </label>
      <Button type="submit" loading={attach.isPending}>Attach</Button>
    </form>
  );
}
