import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "../api";
import { clock, timeAgo } from "../format";
import type { Event, Intelligence } from "../types";
import { Button, Card, Empty, Note, Tag, useToast } from "../ui";

const SEVERITY_TONE: Record<string, string> = {
  info: "muted",
  warning: "warn",
  recoverable: "busy",
  requires_user_action: "bad",
  critical_security: "bad",
  high: "bad",
  medium: "warn",
  low: "muted",
  critical: "bad",
};

const REMEDIATION_TONE: Record<string, string> = {
  verified: "ok",
  applied: "busy",
  proposed: "warn",
  failed: "bad",
  rejected: "muted",
  expired: "muted",
};

// The deployment timeline. Each phase shows the persisted transitions that
// belong to it, so inspection, preflight, build, verification, routing and
// repair appear in one chronological story.
const PHASES: { key: string; label: string; states: string[] }[] = [
  { key: "source", label: "Repository checkout", states: ["QUEUED", "CLONING"] },
  { key: "inspection", label: "Repository inspection", states: ["INSPECTING"] },
  { key: "preflight", label: "Preflight", states: ["PREFLIGHT"] },
  { key: "build", label: "Build", states: ["BUILDING"] },
  { key: "image", label: "Image verification", states: ["VERIFYING_IMAGE", "IMAGE_READY"] },
  { key: "start", label: "Container startup", states: ["STARTING"] },
  { key: "health", label: "Health verification", states: ["HEALTH_CHECKING"] },
  { key: "route", label: "Traffic routing", states: ["DEPLOYING", "RUNNING"] },
  { key: "recovery", label: "Diagnosis and repair", states: ["DIAGNOSING", "REMEDIATION_PLANNED", "REMEDIATING"] },
  { key: "end", label: "Finished", states: ["ROLLING_BACK", "FAILED", "CANCELLED", "SUPERSEDED", "STOPPED"] },
];

export function IntelligencePanel({ deploymentId, events }: { deploymentId: string; events: Event[] }) {
  const qc = useQueryClient();
  const toast = useToast();
  const query = useQuery({
    queryKey: ["intelligence", deploymentId],
    queryFn: () => api.intelligence(deploymentId),
    refetchInterval: 5000,
  });
  const refresh = () => {
    void qc.invalidateQueries({ queryKey: ["intelligence", deploymentId] });
    void qc.invalidateQueries({ queryKey: ["project"] });
    void qc.invalidateQueries({ queryKey: ["deployment", deploymentId] });
  };
  const approve = useMutation({
    mutationFn: (id: number) => api.approveRemediation(deploymentId, id),
    onSuccess: (res) => {
      toast(`Repair approved. Deployment #${res.deployment.number} queued with it.`, "ok");
      refresh();
    },
    onError: (e) => toast(e instanceof Error ? e.message : "Approval failed", "bad"),
  });
  const reject = useMutation({
    mutationFn: (id: number) => api.rejectRemediation(deploymentId, id),
    onSuccess: () => { toast("Repair rejected. Nothing was changed.", "ok"); refresh(); },
    onError: (e) => toast(e instanceof Error ? e.message : "Rejection failed", "bad"),
  });

  if (query.isError) {
    return <Card title="Deployment intelligence"><Note tone="bad">{query.error instanceof Error ? query.error.message : "Unavailable"}</Note></Card>;
  }
  if (!query.data) return <div className="skeleton tall" aria-hidden="true" />;
  const data = query.data;
  const latest = data.diagnoses[0];

  return (
    <>
      <Card
        title="Recovery status"
        subtitle="Derived from the persisted state machine and the remediation audit trail"
        actions={<Tag tone={data.recovery.status === "recovered" ? "ok" : data.recovery.status.includes("intervention") ? "bad" : "warn"}>{data.recovery.label}</Tag>}
      >
        <p className="hint">{data.recovery.detail}</p>
        {data.recovery.status === "awaiting_approval" && data.remediations.some((r) => r.approvable) ? (
          <Note tone="warn">
            A repair is proposed but not applied. Nothing changes until you approve it; the currently serving
            deployment keeps running.
          </Note>
        ) : null}
      </Card>

      {latest ? (
        <Card title="Failure diagnosis" subtitle="Classified from actual evidence, not from a generic error string">
          <dl className="kv">
            <div><dt>What failed</dt><dd>{latest.summary}</dd></div>
            <div><dt>Where</dt><dd className="mono">{latest.stage}</dd></div>
            <div><dt>Failure code</dt><dd className="mono">{latest.code}</dd></div>
            <div><dt>Category</dt><dd><Tag>{latest.category}</Tag></dd></div>
            <div><dt>Severity</dt><dd><Tag tone={SEVERITY_TONE[latest.severity] ?? "muted"}>{latest.severity}</Tag></dd></div>
            <div><dt>Root cause</dt><dd>{latest.root_cause}</dd></div>
            <div>
              <dt>Automatic repair</dt>
              <dd>
                {data.remediations.some((r) => r.issue_id === latest.code || r.status === "verified")
                  ? "A repair rule applies to this failure — see the remediation history."
                  : "No safe automatic repair exists for this failure."}
              </dd>
            </div>
            {latest.detected_port ? <div><dt>Detected port</dt><dd className="mono">{latest.detected_port}</dd></div> : null}
            {latest.exit_code !== undefined ? <div><dt>Exit code</dt><dd className="mono">{latest.exit_code}</dd></div> : null}
          </dl>
          {latest.evidence.length > 0 ? (
            <>
              <h3 className="subhead">Evidence</h3>
              <ul className="evidence">
                {latest.evidence.map((e, i) => <li key={i} className="mono">{e}</li>)}
              </ul>
            </>
          ) : null}
          {latest.log_lines.length > 0 ? (
            <>
              <h3 className="subhead">Supporting log output</h3>
              <pre className="pre-block">{latest.log_lines.join("\n")}</pre>
            </>
          ) : null}
          {data.diagnoses.length > 1 ? (
            <p className="hint">{data.diagnoses.length} diagnoses recorded for this deployment; the newest is shown above.</p>
          ) : null}
        </Card>
      ) : (
        <Card title="Failure diagnosis" subtitle="No failure was classified for this deployment">
          <Empty>No diagnosis recorded. Nothing failed, so there is nothing to diagnose.</Empty>
        </Card>
      )}

      <Card title="Deployment intelligence" subtitle="What Dockyard found in the repository and how it decided to build it">
        {data.inspection ? <InspectionBody data={data} /> : <Empty>No inspection recorded. Deployments queued before inspection existed have no report.</Empty>}
      </Card>

      <Card title="Preflight findings" subtitle={data.preflight ? data.preflight.summary : "No preflight report"}>
        {data.preflight && data.preflight.findings.length > 0 ? (
          <div className="table-wrap">
            <table className="table">
              <caption className="sr-only">Preflight findings</caption>
              <thead>
                <tr>
                  <th scope="col">Severity</th>
                  <th scope="col">Issue</th>
                  <th scope="col">Component</th>
                  <th scope="col">Root cause</th>
                  <th scope="col">Proposed resolution</th>
                  <th scope="col">Repair</th>
                </tr>
              </thead>
              <tbody>
                {data.preflight.findings.map((f) => (
                  <tr key={f.id}>
                    <td><Tag tone={SEVERITY_TONE[f.severity] ?? "muted"}>{f.severity.replace(/_/g, " ")}</Tag></td>
                    <td className="mono">{f.rule}</td>
                    <td className="mono">{f.component}</td>
                    <td>
                      <span>{f.root_cause}</span>
                      {f.evidence.length > 0 ? <span className="cell-sub mono" title={f.evidence.join("\n")}>{f.evidence[0]}</span> : null}
                    </td>
                    <td>{f.proposed_resolution}</td>
                    <td>
                      {f.auto_remediable ? <Tag tone="busy">automatic</Tag> : f.requires_approval ? <Tag tone="warn">needs approval</Tag> : <Tag>manual</Tag>}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <Empty>{data.preflight ? "No findings: the repository is ready to build." : "This deployment has no preflight report."}</Empty>
        )}
      </Card>

      <Card title="Remediation history" subtitle="Each decision with its reason, change and verification">
        {data.remediations.length === 0 ? (
          <Empty>No repairs were proposed or applied for this deployment.</Empty>
        ) : (
          <div className="table-wrap">
            <table className="table">
              <caption className="sr-only">Remediation history</caption>
              <thead>
                <tr>
                  <th scope="col">Rule</th>
                  <th scope="col">Status</th>
                  <th scope="col">Problem</th>
                  <th scope="col">Change</th>
                  <th scope="col">Verification</th>
                  <th scope="col">When</th>
                  <th scope="col"><span className="sr-only">Actions</span></th>
                </tr>
              </thead>
              <tbody>
                {data.remediations.map((r) => (
                  <tr key={r.id}>
                    <td className="mono">{r.rule}</td>
                    <td>
                      <Tag tone={REMEDIATION_TONE[r.status] ?? "muted"}>{r.status}</Tag>
                      <span className="cell-sub">{r.automated ? "automatic" : "requested"}{r.requires_approval ? " · approval" : ""}</span>
                    </td>
                    <td>{r.reason}</td>
                    <td className="mono">
                      {r.changes_detail.length === 0 ? "—" : r.changes_detail.map((c) => `${c.field}: ${c.from || "∅"} → ${c.to}`).join("; ")}
                    </td>
                    <td>
                      <span>{r.verification || "—"}</span>
                      {r.error ? <span className="cell-sub">{r.error}</span> : null}
                    </td>
                    <td title={r.created_at}>
                      {timeAgo(r.created_at)}
                      {r.verified_at ? <span className="cell-sub">verified {timeAgo(r.verified_at)}</span> : null}
                    </td>
                    <td>
                      {r.approvable ? (
                        <div className="row-actions">
                          <Button className="btn-xs" variant="primary" loading={approve.isPending} onClick={() => approve.mutate(r.id)}>Approve</Button>
                          <Button className="btn-xs" variant="ghost" loading={reject.isPending} onClick={() => reject.mutate(r.id)}>Reject</Button>
                        </div>
                      ) : null}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>

      <Card title="Deployment timeline" subtitle="Inspection, preflight, build, verification, routing and repair in one sequence">
        {events.length === 0 ? <Empty>No events recorded.</Empty> : <PhaseTimeline events={events} />}
      </Card>
    </>
  );
}



function InspectionBody({ data }: { data: Intelligence }) {
  const rep = data.inspection;
  if (!rep) return null;
  return (
    <>
      <dl className="kv">
        <div><dt>Result</dt><dd><Tag tone={rep.mode === "unsupported" || rep.mode === "invalid" ? "bad" : "ok"}>{rep.mode}</Tag></dd></div>
        <div><dt>Monorepo</dt><dd>{rep.monorepo ? "yes" : "no"}</dd></div>
        <div><dt>Build root</dt><dd className="mono">{rep.build_root || "."}</dd></div>
        <div><dt>Frameworks</dt><dd>{rep.frameworks.length > 0 ? rep.frameworks.join(", ") : "—"}</dd></div>
        <div><dt>Files inspected</dt><dd className="mono">{rep.scanned_files}</dd></div>
        <div><dt>Internal port</dt><dd className="mono">{rep.port || "—"}</dd></div>
        <div><dt>Health path</dt><dd className="mono">{rep.health_path || "—"}</dd></div>
        <div><dt>Reported</dt><dd>{data.inspection_at ? clock(data.inspection_at) : "—"}</dd></div>
      </dl>

      {rep.services.length > 0 ? (
        <>
          <h3 className="subhead">Detected services</h3>
          <div className="table-wrap">
            <table className="table">
              <caption className="sr-only">Services found in the repository</caption>
              <thead>
                <tr>
                  <th scope="col">Directory</th>
                  <th scope="col">Kind</th>
                  <th scope="col">Language</th>
                  <th scope="col">Frameworks</th>
                  <th scope="col">Manifest</th>
                  <th scope="col">Start</th>
                  <th scope="col">Port</th>
                  <th scope="col">Health</th>
                </tr>
              </thead>
              <tbody>
                {rep.services.map((s) => (
                  <tr key={`${s.path}-${s.language}`}>
                    <td className="mono">{s.path || "."}</td>
                    <td><Tag>{s.kind}</Tag></td>
                    <td className="mono">{s.language}</td>
                    <td>{s.frameworks.join(", ") || "—"}</td>
                    <td className="mono">{s.manifest}</td>
                    <td className="mono break">{s.start_cmd || "—"}</td>
                    <td className="mono">{s.port || "—"}</td>
                    <td className="mono">{s.health_path || "—"}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </>
      ) : null}

      {rep.generated_dockerfile ? (
        <>
          <h3 className="subhead">Generated configuration</h3>
          <p className="hint">
            Generated from {data.generated_by || (rep.generated_from ?? []).join(", ") || "repository evidence"}.
            It is used inside the build workspace only; the repository is never modified.
          </p>
          <pre className="pre-block">{rep.generated_dockerfile}</pre>
        </>
      ) : null}

      {rep.notes.length > 0 ? (
        <>
          <h3 className="subhead">Notes</h3>
          <ul className="evidence">
            {rep.notes.map((n, i) => <li key={i}>{n}</li>)}
          </ul>
        </>
      ) : null}
    </>
  );
}

function PhaseTimeline({ events }: { events: Event[] }) {
  const byState = new Map<string, Event[]>();
  for (const e of events) {
    const list = byState.get(e.to_state) ?? [];
    list.push(e);
    byState.set(e.to_state, list);
  }
  const phases = PHASES.map((p) => ({
    ...p,
    items: p.states.flatMap((s) => byState.get(s) ?? []).sort((a, b) => a.id - b.id),
  })).filter((p) => p.items.length > 0);

  return (
    <ol className="timeline">
      {phases.map((p) => (
        <li key={p.key}>
          <span className="timeline-dot" aria-hidden="true" />
          <div>
            <span className="timeline-state">{p.label}</span>
            <ul className="phase-events">
              {p.items.map((e) => (
                <li key={e.id}>
                  <span className="mono timeline-state">{e.to_state}</span>
                  <p>{e.message}</p>
                  <span className="muted mono">{clock(e.created_at)}</span>
                </li>
              ))}
            </ul>
          </div>
        </li>
      ))}
    </ol>
  );
}


