import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "../api";
import { clock, timeAgo } from "../format";
import type { BuildEvidence, Event, Intelligence } from "../types";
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

const PROPOSAL_TONE: Record<string, string> = {
  pending_approval: "warn",
  approved: "busy",
  queued: "busy",
  executing: "busy",
  succeeded: "ok",
  rejected: "muted",
  expired: "muted",
  superseded: "muted",
  failed: "bad",
  verification_failed: "bad",
};

// RepairProposals shows the immutable proposals of this deployment. Approval is
// bound to the proposal hash and the configuration version it was computed
// against; the backend refuses a stale, tampered or already-decided proposal.
function RepairProposals({ projectId, deploymentId, onChanged }: {
  projectId: string;
  deploymentId: string;
  onChanged: () => void;
}) {
  const qc = useQueryClient();
  const toast = useToast();
  const query = useQuery({
    queryKey: ["repair-proposals", projectId],
    queryFn: () => api.repairProposals(projectId),
    refetchInterval: 10000,
  });
  const refresh = () => {
    void qc.invalidateQueries({ queryKey: ["repair-proposals", projectId] });
    onChanged();
  };
  const approve = useMutation({
    mutationFn: (id: string) => api.approveProposal(id),
    onSuccess: (res) => {
      toast(`Proposal approved. Deployment #${res.deployment.number} queued with it.`, "ok");
      refresh();
    },
    onError: (e) => toast(e instanceof Error ? e.message : "Approval failed", "bad"),
  });
  const reject = useMutation({
    mutationFn: (id: string) => api.rejectProposal(id),
    onSuccess: () => { toast("Proposal rejected. Nothing was changed.", "ok"); refresh(); },
    onError: (e) => toast(e instanceof Error ? e.message : "Rejection failed", "bad"),
  });
  const rows = (query.data?.proposals ?? []).filter((p) => p.deployment_id === deploymentId);
  if (rows.length === 0) return null;
  return (
    <Card
      title="Repair proposals"
      subtitle="Immutable, hashed proposals bound to this deployment and configuration version"
    >
      <div className="table-wrap">
        <table className="table">
          <caption className="sr-only">Repair proposals</caption>
          <thead>
            <tr>
              <th scope="col">Status</th>
              <th scope="col">Root cause</th>
              <th scope="col">Change</th>
              <th scope="col">Hash</th>
              <th scope="col">Expires</th>
              <th scope="col"><span className="sr-only">Actions</span></th>
            </tr>
          </thead>
          <tbody>
            {rows.map((p) => (
              <tr key={p.id}>
                <td><Tag tone={PROPOSAL_TONE[p.status] ?? "muted"}>{p.status.replace(/_/g, " ")}</Tag></td>
                <td className="mono">{p.root_cause_code || p.symptom_code}</td>
                <td>
                  {p.changes_detail.length === 0 ? (
                    <span className="hint">no configuration change</span>
                  ) : p.changes_detail.map((c) => (
                    <div key={c.field} className="mono cell-sub">
                      {c.field}: {c.from || "(empty)"} → {c.to}
                    </div>
                  ))}
                </td>
                <td className="mono cell-sub">{p.proposal_hash.slice(0, 12)}</td>
                <td className="cell-sub">{p.expires_at ? clock(p.expires_at) : "—"}</td>
                <td>
                  {p.decidable ? (
                    <div className="row-actions">
                      <Button
                        variant="primary"
                        onClick={() => approve.mutate(p.id)}
                        disabled={approve.isPending || reject.isPending}
                      >
                        Approve
                      </Button>
                      <Button
                        onClick={() => reject.mutate(p.id)}
                        disabled={approve.isPending || reject.isPending}
                      >
                        Reject
                      </Button>
                    </div>
                  ) : null}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <p className="hint">
        Approval applies the change to the project configuration and queues a new deployment. A proposal is
        superseded if the configuration changes first.
      </p>
    </Card>
  );
}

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

      <RepairProposals
        projectId={data.deployment.project_id}
        deploymentId={deploymentId}
        onChanged={refresh}
      />

      {latest ? (
          <Card title="Failure diagnosis" subtitle="Classified from the repository and the real build output">
          <dl className="kv">
            <div><dt>What failed</dt><dd>{latest.summary}</dd></div>
            <div><dt>Symptom</dt><dd className="mono">{latest.code}</dd></div>
            {latest.root_cause_code ? <div><dt>Root cause</dt><dd className="mono">{latest.root_cause_code}</dd></div> : null}
            <div><dt>Explanation</dt><dd>{latest.root_cause}</dd></div>
            <div><dt>Phase</dt><dd className="mono">{latest.phase || latest.stage}</dd></div>
            <div><dt>Affected service</dt><dd className="mono">{latest.service || "the application image"}</dd></div>
            <div><dt>Category</dt><dd><Tag>{latest.category}</Tag></dd></div>
            <div><dt>Severity</dt><dd><Tag tone={SEVERITY_TONE[latest.severity] ?? "muted"}>{latest.severity}</Tag></dd></div>
            {latest.confidence ? (
              <div>
                <dt>Confidence</dt>
                <dd>
                  <Tag tone={latest.confidence === "verified" ? "ok" : latest.confidence === "unknown" ? "muted" : "warn"}>
                    {latest.confidence}
                  </Tag>
                  {latest.confidence_reason ? <span className="cell-sub">{latest.confidence_reason}</span> : null}
                </dd>
              </div>
            ) : null}
            {latest.repair_policy ? (
              <div>
                <dt>Repair</dt>
                <dd>
                  <Tag tone={latest.repair_policy === "automatic" ? "busy" : latest.repair_policy === "approval" ? "warn" : "muted"}>
                    {latest.repair_policy}
                  </Tag>
                  {latest.verification ? <span className="cell-sub">{latest.verification}</span> : null}
                </dd>
              </div>
            ) : null}
            {latest.detected_port ? <div><dt>Detected port</dt><dd className="mono">{latest.detected_port}</dd></div> : null}
            {latest.exit_code !== undefined ? <div><dt>Exit code</dt><dd className="mono">{latest.exit_code}</dd></div> : null}
          </dl>
          {latest.investigation ? <EvidencePanel evidence={latest.investigation} /> : null}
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
          {latest.repair_policy === "manual" && latest.next_action ? (
            <>
              <h3 className="subhead">What to do next</h3>
              <Note tone="warn">{latest.next_action}</Note>
              {latest.alternatives && latest.alternatives.length > 0 ? (
                <ul className="evidence">
                  {latest.alternatives.map((a, i) => <li key={i}>{a}</li>)}
                </ul>
              ) : null}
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



const PATH_TONE: Record<string, string> = {
  present: "ok",
  present_directory: "ok",
  missing: "bad",
  outside_build_context: "warn",
  excluded_by_dockerignore: "warn",
  case_mismatch: "warn",
  path_traversal: "bad",
  symlink_escape: "bad",
  absolute_path: "bad",
  broken_symlink: "warn",
};

// EvidencePanel shows what Dockyard measured about the build, not the whole log.
function EvidencePanel({ evidence }: { evidence: BuildEvidence }) {
  const paths = evidence.paths ?? [];
  return (
    <>
      <h3 className="subhead">Build evidence</h3>
      <dl className="kv">
        <div><dt>Dockerfile</dt><dd className="mono">{evidence.dockerfile_path || "—"}{evidence.dockerfile_line ? `:${evidence.dockerfile_line}` : ""}</dd></div>
        <div><dt>Instruction</dt><dd className="mono break">{evidence.instruction || "—"}</dd></div>
        <div><dt>Build context</dt><dd className="mono">{evidence.build_context || "."}{evidence.files_in_context ? ` · ${evidence.files_in_context} files` : ""}</dd></div>
        {evidence.from_stage ? <div><dt>Stage copy</dt><dd className="mono">--from={evidence.from_stage}</dd></div> : null}
        {evidence.destination ? <div><dt>Destination</dt><dd className="mono">{evidence.destination}</dd></div> : null}
        {evidence.dockerfile_outside_context ? (
          <div><dt>Dockerfile location</dt><dd><Tag tone="warn">outside the build context</Tag></dd></div>
        ) : null}
        {evidence.generated_dockerfile ? (
          <div><dt>Dockerfile owner</dt><dd><Tag tone="busy">generated by Dockyard</Tag></dd></div>
        ) : null}
      </dl>
      {paths.length > 0 ? (
        <>
          <h3 className="subhead">Referenced paths</h3>
          <div className="table-wrap">
            <table className="table">
              <caption className="sr-only">Paths the failing instruction references</caption>
              <thead>
                <tr><th scope="col">Path</th><th scope="col">Status</th><th scope="col">Detail</th></tr>
              </thead>
              <tbody>
                {paths.map((p, i) => (
                  <tr key={`${p.path}-${i}`}>
                    <td className="mono break">{p.path}</td>
                    <td><Tag tone={PATH_TONE[p.status] ?? "muted"}>{p.status.replace(/_/g, " ")}</Tag></td>
                    <td>
                      {p.detail || "—"}
                      {p.actual_path ? <span className="cell-sub mono">found at {p.actual_path}</span> : null}
                      {p.ignore_rule ? <span className="cell-sub mono">rule: {p.ignore_rule}</span> : null}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </>
      ) : null}
      {evidence.dockerignore_rules && evidence.dockerignore_rules.length > 0 ? (
        <>
          <h3 className="subhead">.dockerignore rules in the context</h3>
          <ul className="evidence">
            {evidence.dockerignore_rules.map((r, i) => <li key={i} className="mono">{r}</li>)}
          </ul>
        </>
      ) : null}
      {evidence.security_findings && evidence.security_findings.length > 0 ? (
        <>
          <h3 className="subhead">Security findings</h3>
          <ul className="evidence">
            {evidence.security_findings.map((s, i) => <li key={i}>{s}</li>)}
          </ul>
        </>
      ) : null}
      {evidence.error_excerpt ? (
        <>
          <h3 className="subhead">Build output excerpt</h3>
          <pre className="pre-block">{evidence.error_excerpt}</pre>
        </>
      ) : null}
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


