import { useQuery } from "@tanstack/react-query";
import { api } from "../api";
import { Metric, DeploymentTable } from "../components";
import { bytes, duration, number, pct, timeAgo, uptime } from "../format";
import { navigate } from "../router";
import { Button, Card, Empty, ErrorNote, Note, PageHeader, Unavailable } from "../ui";

export function OverviewPage() {
  const overview = useQuery({ queryKey: ["overview"], queryFn: api.overview, refetchInterval: 5000 });
  // Deployment intelligence metrics are aggregated from stored deployment,
  // diagnosis and remediation rows over a rolling 24h window.
  const intel = useQuery({
    queryKey: ["intel-metrics", "24h"],
    queryFn: () => api.intelligenceMetrics("24h"),
    refetchInterval: 15000,
  });
  if (overview.isError) return <ErrorNote error={overview.error} />;
  const data = overview.data;
  const latestMetric = (deploymentId: string) => data?.metrics_by_deployment?.[deploymentId];

  return (
    <>
      <PageHeader
        title="Overview"
        subtitle="Live state of this Dockyard instance. Every number here is read from the database or the Docker engine."
        actions={<Button variant="primary" onClick={() => navigate("projects")}>New project</Button>}
      />
      <div className="kpis">
        <Metric label="Projects" value={data ? number(data.projects) : "…"} note="active in this workspace" />
        <Metric
          label="Running deployments"
          value={data ? number(data.running_deployments) : "…"}
          note={data ? `${data.live_containers} containers recorded` : undefined}
        />
        <Metric
          label="Requests · last hour"
          value={data ? number(data.traffic_1h.requests) : "…"}
          note={data ? `${data.traffic_1h.errors} errors · avg ${data.traffic_1h.avg_latency_ms.toFixed(1)} ms` : undefined}
        />
        <Metric
          label="Failed · 24 h"
          value={data ? number(data.failed_deployments_24h) : "…"}
          note={data ? `${data.builds_24h} builds started` : undefined}
        />
      </div>

      <Card
        title="Deployment intelligence · last 24 h"
        subtitle={intel.data ? intel.data.provenance : "Aggregated from deployment, diagnosis and remediation records"}
        actions={<Button variant="ghost" onClick={() => navigate("deployments")}>All deployments</Button>}
      >
        {!intel.data ? (
          <div className="skeleton" aria-hidden="true" />
        ) : intel.data.finished === 0 && intel.data.remediation_attempts === 0 ? (
          <Empty>No finished deployments or repairs in this window. Nothing is estimated.</Empty>
        ) : (
          <div className="kpis kpis-inline">
            <div className="kpi">
              <span className="kpi-label">Success rate</span>
              <span className="kpi-value mono">{pct(intel.data.success_rate * 100)}</span>
              <span className="kpi-note">{intel.data.succeeded} of {intel.data.finished} finished</span>
            </div>
            <div className="kpi">
              <span className="kpi-label">Avg build</span>
              <span className="kpi-value mono">{duration(intel.data.avg_build_ms)}</span>
              <span className="kpi-note">{intel.data.deployments} deployments started</span>
            </div>
            <div className="kpi">
              <span className="kpi-label">Repairs</span>
              <span className="kpi-value mono">{intel.data.remediation_verified}/{intel.data.remediation_attempts}</span>
              <span className="kpi-note">verified of attempted</span>
            </div>
            <div className="kpi">
              <span className="kpi-label">Avg recovery</span>
              <span className="kpi-value mono">{intel.data.remediation_verified > 0 ? duration(intel.data.avg_recovery_ms) : "—"}</span>
              <span className="kpi-note">{intel.data.worker_recoveries} worker recoveries</span>
            </div>
            <div className="kpi">
              <span className="kpi-label">Awaiting approval</span>
              <span className="kpi-value mono">{number(intel.data.pending_approval)}</span>
              <span className="kpi-note">proposed repairs</span>
            </div>
            <div className="kpi">
              <span className="kpi-label">Top failure</span>
              <span className="kpi-value mono">{intel.data.failure_categories[0]?.category ?? "—"}</span>
              <span className="kpi-note">{intel.data.failure_categories[0] ? `${intel.data.failure_categories[0].count} diagnoses` : "no diagnoses recorded"}</span>
            </div>
          </div>
        )}
      </Card>

      <Card
        title="Recent deployments"
        subtitle="State transitions are persisted with timestamps."
        actions={<Button variant="ghost" onClick={() => navigate("deployments")}>All deployments</Button>}
      >
        {data ? (
          <DeploymentTable items={data.recent_deployments} showProject empty="No deployments yet. Create a project and deploy a repository." />
        ) : <div className="skeleton" aria-hidden="true" />}
      </Card>

      <Card
        title="Containers"
        subtitle={data ? `Resource metrics sampled every ${data.metric_interval_seconds}s from ${data.metric_source}` : undefined}
      >
        {data && data.containers.length === 0 ? (
          <Empty>No live containers. Deploy a project to see real resource usage here.</Empty>
        ) : null}
        {data && data.containers.length > 0 ? (
          <div className="table-wrap">
            <table className="table">
              <caption className="sr-only">Live containers and their latest measured resource usage</caption>
              <thead>
                <tr>
                  <th scope="col">Project</th>
                  <th scope="col">Container</th>
                  <th scope="col">Health</th>
                  <th scope="col">CPU</th>
                  <th scope="col">Memory</th>
                  <th scope="col">Container age</th>
                  <th scope="col">Port</th>
                </tr>
              </thead>
              <tbody>
                {data.containers.map((c) => {
                  const m = latestMetric(c.deployment_id);
                  return (
                    <tr key={c.id}>
                      <td>
                        <button className="linkish" onClick={() => navigate(`projects/${c.project_id}`)}>
                          {c.project_name} <span className="muted">#{c.deployment_number}</span>
                        </button>
                      </td>
                      <td className="mono cell-sub">{c.name}</td>
                      <td>
                        <span className={`health health-${c.health}`}>{c.health}</span>
                      </td>
                      <td className="mono">{m ? pct(m.cpu_percent) : <Unavailable>no sample</Unavailable>}</td>
                      <td className="mono">
                        {m && m.mem_bytes !== null ? bytes(m.mem_bytes) : <Unavailable>no sample</Unavailable>}
                        {m?.mem_limit_bytes ? <span className="cell-sub">of {bytes(m.mem_limit_bytes)}</span> : null}
                      </td>
                      <td>{timeAgo(c.created_at).replace(" ago", "")}</td>
                      <td className="mono">{c.host_port} → {c.internal_port}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        ) : null}
        {!data ? <div className="skeleton" aria-hidden="true" /> : null}
      </Card>

      <Note tone="info">
        The dashboard does not seed demo rows. Empty tables stay empty until a real deployment runs;
        metrics show <em>Unavailable</em> until the first Docker stats sample arrives.
      </Note>
    </>
  );
}

export function renderUptime(seconds: number | undefined) {
  return seconds === undefined ? <Unavailable>unknown</Unavailable> : uptime(seconds);
}
