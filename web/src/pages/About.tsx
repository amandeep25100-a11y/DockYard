import { useQuery } from "@tanstack/react-query";
import { api } from "../api";
import { Card, Note, PageHeader, Tag } from "../ui";

const IMPLEMENTED = [
  ["Git-driven builds", "Clone, commit resolution, language detection, generated Dockerfile or existing Dockerfile, BuildKit build with full log capture."],
  ["Deployment state machine", "QUEUED → CLONING → BUILDING → IMAGE_READY → STARTING → HEALTH_CHECKING → DEPLOYING → RUNNING, plus FAILED/CANCELLED/SUPERSEDED/STOPPED. Illegal transitions are rejected in Go and by conditional SQL."],
  ["Container lifecycle", "Create, start, stop, restart, remove via the Docker Engine API with CPU, memory and PID limits, dropped capabilities and no-new-privileges."],
  ["Zero-downtime switching", "New container must pass HTTP health checks before the edge route moves; the previous deployment is superseded only afterwards."],
  ["Rollback", "A new deployment reuses a previous image digest, is verified the same way, and is recorded as a rollback."],
  ["Edge routing", "Host-based routing from PostgreSQL, health-aware 503s, per-minute request/latency metrics."],
  ["Real observability", "Docker stats sampled on an interval into PostgreSQL; health-check history; build and runtime logs; no synthetic values."],
  ["Reconciliation", "Worker compares desired state, containers, and routes; repairs routes only, reports containers; orphan cleanup is an explicit admin action."],
  ["Recovery", "Job leases with heartbeats, interrupted-build detection with one bounded replacement, runtime action requeueing."],
  ["Security baseline", "Argon2id passwords, server-side CSRF tokens, webhook HMAC + replay protection, AES-256-GCM secrets, rate limiting, audit and security events."],
];

const LIMITATIONS = [
  ["Single host", "One Docker engine and one PostgreSQL database. No multi-node scheduler."],
  ["Trusted workloads", "Containers share the host kernel. Standard Docker isolation is not a hostile multi-tenant boundary; Dockyard is scoped to a trusted operator."],
  ["TLS", "Not terminated by Dockyard. Local development uses *.localhost over HTTP; public deployments need a TLS terminator in front of the proxy."],
  ["GitHub", "OAuth and webhook code exists but is untested on this instance because no GitHub credentials are configured."],
  ["Custom domains", "The domains table exists, but custom-domain routing and certificate automation are not implemented."],
  ["Buildpacks", "Dockerfile generation for Node, Python and Go only; no Cloud Native Buildpacks."],
  ["Worker liveness", "Idle workers are invisible: presence is inferred from active job leases."],
  ["Percentiles", "Latency is stored as sum/max per minute; p50/p95 are not computed."],
  ["Billing", "Not implemented. No pricing, refund or subscription surfaces exist."],
];

export function AboutPage() {
  const meta = useQuery({ queryKey: ["meta"], queryFn: api.meta });
  return (
    <>
      <PageHeader title="About this build" subtitle="An honest status page for the software you are running." />
      <Note tone="info">
        Dockyard is a self-hosted PaaS prototype built as an engineering project. The capabilities below are
        implemented and exercised on this host; anything not listed is not claimed.
      </Note>
      <div className="two-col">
        <Card title="Implemented" subtitle="Verified against real containers and real data">
          <ul className="status-list">
            {IMPLEMENTED.map(([title, body]) => (
              <li key={title}>
                <div className="status-head"><Tag tone="ok">implemented</Tag><strong>{title}</strong></div>
                <p>{body}</p>
              </li>
            ))}
          </ul>
        </Card>
        <Card title="Known limitations" subtitle="Documented, not hidden">
          <ul className="status-list">
            {LIMITATIONS.map(([title, body]) => (
              <li key={title}>
                <div className="status-head"><Tag tone="warn">limitation</Tag><strong>{title}</strong></div>
                <p>{body}</p>
              </li>
            ))}
          </ul>
        </Card>
      </div>
      <Card title="Documentation" subtitle="The repository docs are the source of truth">
        <ul className="doc-links">
          <li><span className="mono">README.md</span> — setup, features, limitations</li>
          <li><span className="mono">docs/ARCHITECTURE.md</span> — control/build/execution/networking planes</li>
          <li><span className="mono">docs/SECURITY.md</span> — 20-item security assessment with evidence</li>
          <li><span className="mono">docs/COMPLIANCE.md</span> — privacy, legal, accessibility readiness</li>
          <li><span className="mono">docs/API.md</span> — REST contract</li>
          <li><span className="mono">docs/BENCHMARKS.md</span> — measured numbers and methodology</li>
          <li><span className="mono">IMPLEMENTATION_STATUS.md</span> — what works, what does not</li>
        </ul>
        <p className="hint">Version {meta.data?.version ?? "—"} · product name and tagline are original to this project.</p>
      </Card>
    </>
  );
}
