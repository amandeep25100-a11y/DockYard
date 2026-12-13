import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { api } from "../api";
import { bytes, clock, number, pct, timeAgo, uptime } from "../format";
import { Button, Card, Empty, ErrorNote, Note, PageHeader, Tag, Unavailable, useToast } from "../ui";

export function InfrastructurePage({ isAdmin }: { isAdmin: boolean }) {
  const qc = useQueryClient();
  const toast = useToast();
  const infra = useQuery({ queryKey: ["infrastructure"], queryFn: api.infrastructure, refetchInterval: 5000 });
  const rec = useQuery({ queryKey: ["reconciliation"], queryFn: api.reconciliation, refetchInterval: 10000 });
  const proposals = useQuery({
    queryKey: ["infrastructure-proposals"],
    queryFn: api.infrastructureProposals,
    refetchInterval: 10000,
  });
  const refreshProposals = () => {
    void qc.invalidateQueries({ queryKey: ["infrastructure-proposals"] });
    void qc.invalidateQueries({ queryKey: ["reconciliation"] });
  };
  const approveProposal = useMutation({
    mutationFn: api.approveProposal,
    onSuccess: () => {
      toast("Repair approved. Nothing is changed until you execute it.", "ok");
      refreshProposals();
    },
    onError: (e) => toast(e instanceof Error ? e.message : "Approval failed", "bad"),
  });
  const executeProposal = useMutation({
    mutationFn: api.executeProposal,
    onSuccess: (res) => {
      const status = res.proposal.status;
      toast(
        res.already_satisfied
          ? "The resource already matches the intended state; the proposal was superseded."
          : status === "succeeded"
            ? "Repair executed and verified."
            : `Repair ${status.replace(/_/g, " ")}${res.error ? `: ${res.error}` : ""}`,
        status === "succeeded" ? "ok" : "bad",
      );
      refreshProposals();
    },
    onError: (e) => toast(e instanceof Error ? e.message : "Execution failed", "bad"),
  });
  const [showCacheRecords, setShowCacheRecords] = useState(false);
  const cacheInfo = useQuery({
    queryKey: ["build-cache"],
    queryFn: api.buildCache,
    enabled: isAdmin,
    refetchInterval: 30000,
  });
  const reclaimCache = useMutation({
    mutationFn: (v: { keep: number; max: number }) =>
      api.reclaimBuildCache({ keep_storage_bytes: v.keep, max_bytes: v.max }),
    onSuccess: (res) => {
      const reclaimed = res.reclaim.reclaimed_bytes ?? 0;
      toast(
        res.error
          ? `Reclaim ${res.reclaim.status.replace(/_/g, " ")}: ${res.error}`
          : res.reclaim.status === "succeeded"
            ? `Measured ${bytes(reclaimed)} reclaimed of cache; volumes and images verified intact.`
            : `Reclaim ${res.reclaim.status.replace(/_/g, " ")}: ${res.error ?? "result not verified"}`,
        res.verified ? "ok" : "bad",
      );
      void qc.invalidateQueries({ queryKey: ["build-cache"] });
      void qc.invalidateQueries({ queryKey: ["infrastructure"] });
    },
    onError: (e) => toast(e instanceof Error ? e.message : "Reclaim failed", "bad"),
  });
  const cleanup = useMutation({
    mutationFn: api.cleanupOrphans,
    onSuccess: (res) => {
      toast(res.count === 0 ? "No orphan containers found." : `Removed ${res.count} orphan container(s).`, "ok");
      void qc.invalidateQueries({ queryKey: ["infrastructure"] });
    },
    onError: (e) => toast(e instanceof Error ? e.message : "Cleanup failed", "bad"),
  });

  if (infra.isError) return <ErrorNote error={infra.error} />;
  const d = infra.data;
  const cache = cacheInfo.data;
  const cacheInv = cache?.inventory;
  const reclaimable = cacheInv?.reclaimable_bytes ?? 0;
  // Bounded request: at most 1 GiB per action, and the engine keeps at least
  // the operator minimum. Nothing here targets a project, because cache has no
  // project ownership.
  const maxReclaim = Math.min(reclaimable, 1 << 30);
  const keepBudget = cache && cacheInv ? Math.max(cache.min_keep_bytes, cacheInv.total_bytes - maxReclaim) : 0;

  return (
    <>
      <PageHeader
        title="Infrastructure"
        subtitle="Observed engine state, not a model of it. Metrics are sampled, not simulated."
      />
      {d ? (
        <>
          <div className="kpis">
            <div className="kpi"><span className="kpi-label">Docker API</span><span className="kpi-value mono">{d.docker.api_version || <Unavailable>unreachable</Unavailable>}</span><span className="kpi-note mono">{d.docker.host}</span></div>
            <div className="kpi"><span className="kpi-label">Tracked containers</span><span className="kpi-value mono">{d.containers.length}</span><span className="kpi-note">labelled dockyard.managed=true · reconciled every 20s</span></div>
            <div className="kpi"><span className="kpi-label">Queue depth</span><span className="kpi-value mono">{d.queue_depth}</span><span className="kpi-note">queued build jobs</span></div>
            <div className="kpi"><span className="kpi-label">Host disk</span><span className="kpi-value mono">{d.disk.available ? `${d.disk.used_percent?.toFixed(1)}%` : "Unavailable"}</span><span className="kpi-note">{d.disk.available ? `${bytes(d.disk.free_bytes)} free of ${bytes(d.disk.total_bytes)}` : undefined}</span></div>
          </div>

          <Card title="Build capacity" subtitle="Platform-wide bounds; a project cannot raise them">
            <dl className="kv">
              <div><dt>Global concurrency</dt><dd>{d.build.worker_concurrency} build(s) per worker</dd></div>
              <div><dt>Per-project limit</dt><dd>{d.build.per_project_limit} concurrent build(s)</dd></div>
              <div><dt>Queue</dt><dd>{d.build.queued} queued of {d.build.max_queue} allowed · {d.build.active} running</dd></div>
              <div><dt>Disk pressure</dt><dd>{d.build.disk_pressure} · warn at {d.build.disk_warn_percent}%, stop at {d.build.disk_critical_percent}%</dd></div>
              <div><dt>Build limits</dt><dd>{d.build.build_memory_mb} MB, {d.build.build_cpus} CPU, timeout {d.build.build_timeout_seconds}s</dd></div>
            </dl>
            <p className="hint">{d.build.isolation}</p>
          </Card>

          {isAdmin ? (
            <Card
              title="Build cache"
              subtitle="Measured from the Docker engine (/system/df). Installation-level: cache records carry no project ownership"
              actions={
                <Button
                  variant="secondary"
                  loading={reclaimCache.isPending}
                  disabled={!cacheInv?.available || reclaimable === 0}
                  onClick={() => {
                    if (
                      window.confirm(
                        `Prune unused build cache now?\n\nThe engine keeps at least ${bytes(keepBudget)} of recent cache and can remove at most ${bytes(maxReclaim)}. Unused records only: records in use are protected by the engine. Volumes, images and containers are never pruned.\n\nThis is an installation-level action. It cannot target one project.`,
                      )
                    ) {
                      reclaimCache.mutate({ keep: keepBudget, max: maxReclaim });
                    }
                  }}
                >
                  Reclaim unused cache
                </Button>
              }
            >
              {cacheInfo.isError ? (
                <ErrorNote error={cacheInfo.error} />
              ) : !cache ? (
                <div className="skeleton" aria-hidden="true" />
              ) : !cacheInv?.available ? (
                <>
                  <Note tone="warn">
                    Cache inventory is unavailable: {cacheInv?.error ?? "the engine did not answer"}. No number is shown
                    because none was measured.
                  </Note>
                  <p className="hint">{cache.note}</p>
                </>
              ) : (
                <>
                  <dl className="kv">
                    <div><dt>Cache size (record sum)</dt><dd className="mono">{bytes(cacheInv.total_bytes)}</dd></div>
                    <div><dt>Reclaimable (unused)</dt><dd className="mono">{bytes(cacheInv.reclaimable_bytes)}</dd></div>
                    <div><dt>Records</dt><dd className="mono">{cacheInv.records} · {cacheInv.in_use_records} in use · {cacheInv.shared_records} shared</dd></div>
                    <div><dt>Last used</dt><dd>{cacheInv.newest_last_used ? timeAgo(cacheInv.newest_last_used) : <Unavailable>none reported</Unavailable>}{cacheInv.oldest_last_used ? ` · oldest ${timeAgo(cacheInv.oldest_last_used)}` : ""}</dd></div>
                    <div><dt>Unknown last use</dt><dd className="mono">{cacheInv.unknown_last_used_records} record(s)</dd></div>
                    <div><dt>Measured</dt><dd>{timeAgo(cacheInv.checked_at)} · {cacheInv.source}</dd></div>
                  </dl>
                  <p className="hint">
                    {cache.plan.ownership} A prune keeps at least the operator budget and removes only records the
                    engine reports as unused; a concurrent build can change the eligible set, so the result is measured
                    before and after and is never taken from the engine's own claim.
                  </p>
                  {cache.last_reclaim ? (
                    <p className="hint">
                      Last attempt: {cache.last_reclaim.status.replace(/_/g, " ")} by {cache.last_reclaim.actor_email || "unknown"} ·
                      requested max {bytes(cache.last_reclaim.requested_max_bytes)} · measured reclaimed{" "}
                      {cache.last_reclaim.reclaimed_bytes !== undefined && cache.last_reclaim.reclaimed_bytes !== null
                        ? bytes(cache.last_reclaim.reclaimed_bytes)
                        : "not measured"}
                      {cache.last_reclaim.error ? ` · ${cache.last_reclaim.error}` : ""}
                    </p>
                  ) : (
                    <p className="hint">No reclamation has run on this installation.</p>
                  )}
                  <div className="row-actions">
                    <Button variant="secondary" onClick={() => setShowCacheRecords((v) => !v)}>
                      {showCacheRecords ? "Hide eligible records" : `Preview ${cache.plan.eligible_records} eligible record(s)`}
                    </Button>
                  </div>
                  {showCacheRecords && (
                    cache.plan.records.length === 0 ? (
                      <Empty>No unused cache record is eligible.</Empty>
                    ) : (
                      <div className="table-wrap">
                        <table className="table">
                          <caption className="sr-only">Unused build-cache records, newest first</caption>
                          <thead>
                            <tr><th scope="col">Record</th><th scope="col">Type</th><th scope="col">Size</th><th scope="col">Last used</th><th scope="col">Uses</th></tr>
                          </thead>
                          <tbody>
                            {cache.plan.records.map((rec) => (
                              <tr key={rec.id}>
                                <td className="mono break">{rec.description || rec.id}</td>
                                <td className="mono">{rec.type}</td>
                                <td className="mono">{bytes(rec.size)}</td>
                                <td>{rec.last_used ? timeAgo(rec.last_used) : <Unavailable>unknown</Unavailable>}</td>
                                <td className="mono">{rec.usage_count}</td>
                              </tr>
                            ))}
                          </tbody>
                        </table>
                      </div>
                    )
                  )}
                </>
              )}
            </Card>
          ) : null}

          <Card title="Reconciliation" subtitle="Policy-driven: detect, classify, then repair only what the policy allows">
            {!rec.data?.last ? (
              <Empty>No reconciliation pass has completed yet. The worker runs one every 20 seconds.</Empty>
            ) : (
              <>
                <dl className="kv">
                  <div><dt>Infrastructure state</dt><dd>
                    <Tag tone={rec.data.state === "healthy" ? "ok" : rec.data.state === "degraded" ? "warn" : "bad"}>
                      {rec.data.state}
                    </Tag> {rec.data.reason}
                  </dd></div>
                  <div><dt>Last pass</dt><dd>{timeAgo(rec.data.last.finished_at)} · {rec.data.last.duration_ms} ms</dd></div>
                  <div><dt>Pass result</dt><dd>{rec.data.last.ok ? "completed" : `failed: ${rec.data.last.error}`}</dd></div>
                  <div><dt>Checked</dt><dd>{rec.data.last.containers_checked} container(s), {rec.data.last.volumes_checked} volume(s)</dd></div>
                  <div><dt>Open drift</dt><dd>{rec.data.counts.open} total · {rec.data.counts.critical} critical</dd></div>
                  <div><dt>Needs approval</dt><dd>{rec.data.counts.approval_required}</dd></div>
                  <div><dt>Needs a person</dt><dd>{rec.data.counts.manual_required}</dd></div>
                  <div><dt>Installation-level</dt><dd>{rec.data.counts.installation} open outside this workspace (count only; the rows are not shown to a tenant)</dd></div>
                  <div><dt>Repairs</dt><dd>{rec.data.last.repairs_verified} verified of {rec.data.last.repairs_attempted} attempted{rec.data.last.repairs_failed > 0 ? ` · ${rec.data.last.repairs_failed} failed` : ""}</dd></div>
                </dl>
                {rec.data.drifts.length > 0 && (
                  <div className="table-wrap">
                    <table className="table">
                      <caption className="sr-only">Open reconciliation drift, classified by repair policy</caption>
                      <thead>
                        <tr><th scope="col">Code</th><th scope="col">Resource</th><th scope="col">Severity</th><th scope="col">Policy</th><th scope="col">Status</th><th scope="col">Seen</th><th scope="col">Next action</th></tr>
                      </thead>
                      <tbody>
                        {rec.data.drifts.map((dr) => (
                          <tr key={dr.id}>
                            <td className="mono">{dr.code}</td>
                            <td className="mono break">{dr.resource}</td>
                            <td>{dr.severity}</td>
                            <td>{dr.class === "safe_automatic" ? "automatic" : dr.class === "approval_required" ? "approval" : "manual only"}</td>
                            <td>{dr.status}</td>
                            <td>{dr.observations}× · {timeAgo(dr.last_observed_at)}</td>
                            <td>{dr.recommended_action}</td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                )}
              </>
            )}
            <p className="hint">The pass observes Docker and PostgreSQL, records each difference with a stable code, and applies the policy. It repairs only two things by itself: a route to a verified live deployment, and the removal of a container whose deployment is already finished. Everything else is approval or manual. It never deletes a volume, never creates an empty replacement, and never rewrites ownership labels.</p>
          </Card>

          <Card
            title="Infrastructure repairs"
            subtitle="One approval authority. Approval records the decision; execution re-reads the resource and verifies the result"
          >
            {!proposals.data ? (
              <div className="skeleton" aria-hidden="true" />
            ) : proposals.data.proposals.length === 0 ? (
              <Empty>
                No infrastructure repair is proposed. Only a condition with a verified, non-destructive repair appears
                here.
              </Empty>
            ) : (
              <div className="table-wrap">
                <table className="table">
                  <caption className="sr-only">Infrastructure repair proposals</caption>
                  <thead>
                    <tr>
                      <th scope="col">Subject</th><th scope="col">Condition</th><th scope="col">Risk</th>
                      <th scope="col">Status</th><th scope="col">Attempts</th><th scope="col">Expires</th>
                      <th scope="col"><span className="sr-only">Actions</span></th>
                    </tr>
                  </thead>
                  <tbody>
                    {proposals.data.proposals.map((p) => (
                      <tr key={p.id}>
                        <td className="mono break">{p.subject_type}: {p.subject_id}</td>
                        <td className="mono">{p.symptom_code}</td>
                        <td>{p.risk ?? "—"}</td>
                        <td>
                          <Tag tone={p.status === "succeeded" ? "ok" : p.status === "failed" || p.status === "verification_failed" ? "bad" : "warn"}>
                            {p.status.replace(/_/g, " ")}
                          </Tag>
                          {p.last_error ? <div className="cell-sub">{p.last_error}</div> : null}
                        </td>
                        <td className="mono">{p.execution_attempts ?? 0}</td>
                        <td className="cell-sub">{p.expires_at ? clock(p.expires_at) : "—"}</td>
                        <td>
                          <div className="row-actions">
                            {p.status === "pending_approval" ? (
                              <Button
                                variant="primary"
                                onClick={() => approveProposal.mutate(p.id)}
                                disabled={approveProposal.isPending || executeProposal.isPending}
                              >
                                Approve
                              </Button>
                            ) : null}
                            {p.status === "approved" ? (
                              <Button
                                onClick={() => executeProposal.mutate(p.id)}
                                disabled={executeProposal.isPending || approveProposal.isPending}
                              >
                                Execute
                              </Button>
                            ) : null}
                          </div>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
            <p className="hint">
              Approval changes nothing. Execution revalidates the workspace and the resource, refuses a proposal whose
              observed state changed, refuses a resource Dockyard cannot prove it owns, and records a failed or
              unverified run as exactly that. A repair with no verified executor stays manual and is never offered.
            </p>
          </Card>

          <Card title="Containers" subtitle={`Source: ${d.metric_source} · interval ${d.metric_interval_seconds}s`}
            actions={
              isAdmin ? (
                <Button variant="secondary" loading={cleanup.isPending} onClick={() => cleanup.mutate()}>
                  Remove orphan containers
                </Button>
              ) : null
            }>
            {d.containers.length === 0 ? (
              <Empty>No live containers. There is nothing to show until an application is deployed.</Empty>
            ) : (
              <div className="table-wrap">
                <table className="table">
                  <caption className="sr-only">Live containers with measured resource usage</caption>
                  <thead>
                    <tr>
                      <th scope="col">Container</th><th scope="col">Project</th><th scope="col">State</th>
                      <th scope="col">Health</th><th scope="col">CPU</th><th scope="col">Memory</th>
                      <th scope="col">PIDs</th><th scope="col">Restarts</th><th scope="col">Port</th><th scope="col">Started</th>
                    </tr>
                  </thead>
                  <tbody>
                    {d.containers.map((c) => {
                      const m = d.metrics[c.deployment_id];
                      return (
                        <tr key={c.id}>
                          <td className="mono">{c.name}</td>
                          <td>{c.project_name} <span className="muted">#{c.deployment_number}</span></td>
                          <td className="mono">
                            {c.state}
                            {c.exit_code !== null && c.exit_code !== undefined && c.state !== "running"
                              ? <span className="cell-sub">exit {c.exit_code}</span>
                              : null}
                          </td>
                          <td><span className={`health health-${c.health}`}>{c.health}</span></td>
                          <td className="mono">{m ? pct(m.cpu_percent) : <Unavailable>none</Unavailable>}</td>
                          <td className="mono">{m && m.mem_bytes !== null ? bytes(m.mem_bytes) : <Unavailable>none</Unavailable>}</td>
                          <td className="mono">{m?.pids ?? <Unavailable>none</Unavailable>}</td>
                          <td className="mono">{c.restart_count}</td>
                          <td className="mono">{c.host_port} → {c.internal_port}</td>
                          <td title={c.created_at}>{timeAgo(c.created_at)}</td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}
            {isAdmin ? (
              <p className="hint">
                Orphan cleanup removes only containers labelled <span className="mono">dockyard.managed=true</span> that
                the database does not reference; every removal is written to the audit log. The reconciler never deletes
                containers on its own.
              </p>
            ) : null}
          </Card>

          <div className="two-col">
            <Card title="Build workers" subtitle="Presence is derived from active PostgreSQL job leases">
              {d.workers.length === 0 ? <Empty>No worker currently holds a build lease. Idle workers do not register.</Empty> : (
                <ul className="list">
                  {d.workers.map((w) => (
                    <li key={w.worker_id}>
                      <span className="mono">{w.worker_id}</span>
                      <span>{w.active_leases} active lease(s)</span>
                      <span className="muted">until {clock(w.latest_lease_expiry)}</span>
                    </li>
                  ))}
                </ul>
              )}
              <p className="hint">An idle worker is indistinguishable from a stopped one without a lease. This is a documented limitation of the lease-only design.</p>
            </Card>

            <Card title="Reconciliation drift" subtitle="Desired (PostgreSQL) vs observed (Docker) differences">
              {d.drift.length === 0 ? <Empty>No drift detected in the latest reconciliation pass.</Empty> : (
                <ul className="list">
                  {d.drift.map((item) => (
                    <li key={item.id}>
                      <Tag tone="warn">{item.kind}</Tag>
                      <span className="mono break">{String(item.detail.resource ?? "")}</span>
                      <span className="muted">{timeAgo(item.detected_at)}</span>
                    </li>
                  ))}
                </ul>
              )}
            </Card>
          </div>

          <Card title="Host" subtitle="Reported by the Dockyard processes">
            <dl className="kv kv-grid">
              <div><dt>CPUs</dt><dd>{d.host.cpus}</dd></div>
              <div><dt>OS / arch</dt><dd>{d.host.os}/{d.host.arch}</dd></div>
              <div><dt>Go</dt><dd className="mono">{d.host.go_version}</dd></div>
              <div><dt>API uptime</dt><dd>{uptime(d.process.uptime_seconds)}</dd></div>
              <div><dt>Goroutines</dt><dd>{number(d.process.goroutines)}</dd></div>
              <div><dt>Disk source</dt><dd className="mono">{d.disk.source ?? "unavailable"}</dd></div>
            </dl>
          </Card>
          <Note tone="info">
            Network throughput is measured per container (Docker rx/tx counters). Host-level metrics and
            load averages are intentionally not shown because Dockyard does not collect them.
          </Note>
        </>
      ) : <div className="skeleton tall" aria-hidden="true" />}
    </>
  );
}
