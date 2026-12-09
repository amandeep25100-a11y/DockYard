import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { api } from "../api";
import { bytes, clock, digest, number, pct, timeAgo } from "../format";
import { navigate } from "../router";
import { Button, Card, CopyButton, Empty, ErrorNote, Note, PageHeader, Tag, useToast } from "../ui";

// One service of an application. Every value on this page comes from the
// backend: the service definition, its service_deployments history, the live
// container, the engine's stats snapshot and the container's own log lines.
export function ServicePage({ id }: { id: string }) {
  const qc = useQueryClient();
  const toast = useToast();
  const [tail, setTail] = useState(200);

  const detail = useQuery({
    queryKey: ["service", id],
    queryFn: () => api.service(id),
    refetchInterval: 5000,
  });
  const metrics = useQuery({
    queryKey: ["service-metrics", id],
    queryFn: () => api.serviceMetrics(id),
    refetchInterval: 15_000,
  });
  const logs = useQuery({
    queryKey: ["service-logs", id, tail],
    queryFn: () => api.serviceLogs(id, tail),
    refetchInterval: 10_000,
  });

  const deploy = useMutation({
    mutationFn: (projectId: string) => api.createDeployment(projectId),
    onSuccess: (dep) => {
      toast(`Deployment #${dep.number} queued.`, "ok");
      void qc.invalidateQueries({ queryKey: ["service", id] });
    },
    onError: (e) => toast(e instanceof Error ? e.message : "Deploy failed", "bad"),
  });
  const rollback = useMutation({
    mutationFn: (deploymentId: string) => api.rollback(deploymentId),
    onSuccess: (dep) => {
      toast(`Rollback deployment #${dep.number} queued.`, "ok");
      void qc.invalidateQueries({ queryKey: ["service", id] });
    },
    onError: (e) => toast(e instanceof Error ? e.message : "Rollback failed", "bad"),
  });

  if (detail.isError) return <ErrorNote error={detail.error} />;
  if (!detail.data) return <div className="skeleton tall" aria-hidden="true" />;

  const svc = detail.data.service;
  const history = detail.data.deployments;
  const last = history[0];
  const running = svc.live;
  const healthTone = svc.health === "healthy" ? "ok" : svc.health === "unhealthy" ? "bad" : "muted";

  return (
    <>
      <PageHeader
        title={svc.name}
        subtitle={
          <span className="crumbs">
            <button className="linkish" onClick={() => navigate(`projects/${svc.project_id}`)}>Project</button>
            <span aria-hidden="true">/</span>
            <span>{svc.type}</span>
            <span aria-hidden="true">·</span>
            <span className="mono">{svc.source}</span>
          </span>
        }
        actions={
          <>
            <Button loading={deploy.isPending} onClick={() => deploy.mutate(svc.project_id)}>
              Deploy application
            </Button>
            <Button
              variant="secondary"
              loading={rollback.isPending}
              disabled={!last || !last.image_digest || last.state === "running"}
              onClick={() => {
                if (last && window.confirm(`Roll the whole application back to the service images of deployment #${last.deployment_number ?? ""}? All services are restored together.`)) {
                  rollback.mutate(last.deployment_id);
                }
              }}
            >
              Roll back application
            </Button>
          </>
        }
      />

      {svc.type === "worker" ? (
        <Note tone="info">
          This service has no network port. Readiness is a liveness check: the container must still be
          running after the startup grace period. There is no HTTP probe to pass.
        </Note>
      ) : null}

      <div className="metric-grid">
        <Card title="State" className="metric-card">
          <dl className="kv">
            <div><dt>Service state</dt><dd><Tag tone={svc.state === "ready" ? "ok" : svc.state === "failed" ? "bad" : "muted"}>{svc.state}</Tag></dd></div>
            <div><dt>Container</dt><dd>{running ? <Tag tone="ok">running</Tag> : <Tag>not running</Tag>}</dd></div>
            <div><dt>Health</dt><dd><Tag tone={healthTone}>{svc.health || "no health data"}</Tag></dd></div>
            <div><dt>Restarts</dt><dd className="mono">{number(svc.restart_count ?? 0)}</dd></div>
            <div><dt>Deployment</dt><dd className="mono">{last ? `#${last.deployment_number ?? "?"}` : "—"}</dd></div>
            <div><dt>Last change</dt><dd title={clock(svc.updated_at)}>{timeAgo(svc.updated_at)}</dd></div>
          </dl>
        </Card>

        <Card title="Image" className="metric-card">
          {last ? (
            <dl className="kv">
              <div><dt>Tag</dt><dd className="mono break">{last.image_tag || "—"}</dd></div>
              <div><dt>Digest</dt><dd className="mono">{digest(last.image_digest)}</dd></div>
              <div><dt>Size</dt><dd className="mono">{bytes(last.image_size_bytes)}</dd></div>
              <div><dt>Built</dt><dd>{last.build_finished_at ? timeAgo(last.build_finished_at) : "—"}</dd></div>
              <div><dt>Ready</dt><dd>{last.ready_at ? timeAgo(last.ready_at) : "—"}</dd></div>
            </dl>
          ) : <Empty>This service has not been deployed yet.</Empty>}
        </Card>

        <Card title="Ports and network" className="metric-card">
          <dl className="kv">
            <div><dt>Type</dt><dd>{svc.type}</dd></div>
            <div><dt>Container port</dt><dd className="mono">{svc.internal_port || "none (portless)"}</dd></div>
            <div><dt>Host binding</dt><dd className="mono">{svc.host_port ? `127.0.0.1:${svc.host_port}` : "none"}</dd></div>
            <div><dt>Internal address</dt><dd className="mono">{svc.internal_address || "—"}</dd></div>
            <div><dt>Public</dt><dd>{svc.public && svc.public_url ? <a className="mono" href={svc.public_url} target="_blank" rel="noreferrer">{svc.public_url}</a> : "internal only"}</dd></div>
            <div><dt>Container ID</dt><dd className="mono">{svc.container_id ? svc.container_id.slice(0, 12) : "—"}</dd></div>
          </dl>
        </Card>
      </div>

      <div className="two-col">
        <Card
          title="Metrics"
          subtitle="One engine snapshot. No historical chart is drawn, because none is stored per service."
          actions={<Button className="btn-xs" onClick={() => void metrics.refetch()} loading={metrics.isFetching}>Refresh</Button>}
        >
          {metrics.isError ? <ErrorNote error={metrics.error} /> : null}
          {!metrics.data ? <div className="skeleton" aria-hidden="true" /> : !metrics.data.available ? (
            <Empty>{metrics.data.reason || "No metrics available."}</Empty>
          ) : (
            <>
              <div className="kpis kpis-inline">
                <div className="kpi"><span className="kpi-label">CPU</span><span className="kpi-value mono">{pct(metrics.data.cpu_percent)}</span></div>
                <div className="kpi"><span className="kpi-label">Memory</span><span className="kpi-value mono">{bytes(metrics.data.memory_bytes)}</span></div>
                <div className="kpi"><span className="kpi-label">Memory limit</span><span className="kpi-value mono">{bytes(metrics.data.memory_limit_bytes ?? (metrics.data.memory_limit_mb ? metrics.data.memory_limit_mb * 1024 * 1024 : null))}</span></div>
              </div>
              <dl className="kv">
                <div><dt>Container state</dt><dd>{metrics.data.state || "—"}</dd></div>
                <div><dt>Exit code</dt><dd className="mono">{metrics.data.exit_code ?? "—"}</dd></div>
                <div><dt>OOM killed</dt><dd>{metrics.data.oom_killed ? "yes" : "no"}</dd></div>
                <div><dt>CPU limit</dt><dd className="mono">{metrics.data.cpu_limit ? `${metrics.data.cpu_limit} vCPU` : "project default"}</dd></div>
                <div><dt>Health</dt><dd>{metrics.data.health || "no engine health check"}</dd></div>
              </dl>
            </>
          )}
        </Card>

        <Card
          title="Logs"
          subtitle={logs.data?.container ? `container ${logs.data.container}` : "the service's own container output"}
          actions={
            <div className="segmented" role="group" aria-label="Log length">
              {[200, 500, 2000].map((n) => (
                <button key={n} className={tail === n ? "seg-on" : ""} aria-pressed={tail === n} onClick={() => setTail(n)}>{n}</button>
              ))}
            </div>
          }
        >
          {logs.isError ? <ErrorNote error={logs.error} /> : null}
          {!logs.data ? <div className="skeleton" aria-hidden="true" /> : logs.data.lines.length === 0 ? (
            <Empty>{logs.data.note || "No log lines for this service."}</Empty>
          ) : (
            <pre className="log-view" aria-label="Service log">{logs.data.lines.join("\n")}</pre>
          )}
          <p className="hint">Lines are read from the engine with a bounded tail ({tail}). The view refreshes every 10 s.</p>
        </Card>
      </div>

      <div className="two-col">
        <Card title="Health verification" subtitle="What Dockyard actually checks before traffic moves">
          <dl className="kv">
            <div><dt>Check type</dt><dd>{svc.internal_port > 0 ? "HTTP GET" : "process liveness"}</dd></div>
            <div><dt>Path</dt><dd className="mono">{svc.internal_port > 0 ? svc.health_path || "/" : "not applicable"}</dd></div>
            <div><dt>Target</dt><dd className="mono">{svc.internal_port > 0 ? `127.0.0.1:${svc.host_port ?? "?"} → ${svc.internal_port}` : "container must stay running"}</dd></div>
            <div><dt>Engine health</dt><dd>{svc.health || "not reported"}</dd></div>
            <div><dt>Latest service state</dt><dd>{svc.state}</dd></div>
            {last?.error ? <div><dt>Last error</dt><dd className="bad-text">{last.error}</dd></div> : null}
          </dl>
        </Card>

        <Card title="Configuration" subtitle="Non-secret definition of this service">
          <dl className="kv">
            <div><dt>Build root</dt><dd className="mono">{svc.build_root || "."}</dd></div>
            <div><dt>Dockerfile</dt><dd className="mono">{svc.dockerfile || "generated"}</dd></div>
            <div><dt>Language</dt><dd>{svc.build_config.language || "auto"}</dd></div>
            <div><dt>Start command</dt><dd className="mono">{svc.build_config.start_cmd || "image default"}</dd></div>
            <div><dt>Health path</dt><dd className="mono">{svc.health_path || "—"}</dd></div>
            <div><dt>CPU / memory</dt><dd className="mono">{svc.build_config.cpus ?? "default"} vCPU · {svc.build_config.memory_mb ? `${svc.build_config.memory_mb} MB` : "project default"}</dd></div>
            <div><dt>Dependencies</dt><dd>{svc.depends_on.length ? svc.depends_on.join(", ") : "none"}</dd></div>
            <div><dt>Configuration version</dt><dd className="mono">{svc.config_version}</dd></div>
          </dl>
          <p className="hint">Environment variables are stored per project and are never shown on this page.</p>
        </Card>
      </div>

      <Card title="Deployment history" subtitle="Every application version this service took part in, newest first">
        {history.length === 0 ? <Empty>This service has no deployment history yet.</Empty> : (
          <div className="table-wrap">
            <table className="table">
              <caption className="sr-only">Service deployment history</caption>
              <thead>
                <tr>
                  <th scope="col">Deployment</th>
                  <th scope="col">State</th>
                  <th scope="col">Image digest</th>
                  <th scope="col">Port</th>
                  <th scope="col">Ready</th>
                  <th scope="col">Error</th>
                </tr>
              </thead>
              <tbody>
                {history.map((h) => (
                  <tr key={h.id}>
                    <td><button className="linkish mono" onClick={() => navigate(`projects/${svc.project_id}?deployment=${h.deployment_id}`)}>#{h.deployment_number ?? "?"}</button></td>
                    <td><Tag tone={h.state === "ready" ? "ok" : h.state === "failed" ? "bad" : "muted"}>{h.state}</Tag></td>
                    <td className="mono">{digest(h.image_digest)}</td>
                    <td className="mono">{h.internal_port || "—"}</td>
                    <td>{h.ready_at ? timeAgo(h.ready_at) : "—"}</td>
                    <td className="muted">{h.error || "—"}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
    </>
  );
}
