import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { api } from "../api";
import { clock } from "../format";
import { Card, Empty, ErrorNote, Note, PageHeader, Tag } from "../ui";

export function SecurityPage() {
  const [tab, setTab] = useState<"events" | "audit">("events");
  const events = useQuery({ queryKey: ["security-events"], queryFn: api.securityEvents, refetchInterval: 8000 });
  const audit = useQuery({ queryKey: ["audit-logs"], queryFn: api.auditLogs, refetchInterval: 8000 });

  return (
    <>
      <PageHeader
        title="Security"
        subtitle="Authentication, authorization, webhook and edge security signals recorded by this instance."
      />
      <Note tone="info">
        The full security assessment — 20 items with threat, verification method, result and status — is
        maintained in <span className="mono">SECURITY.md</span> and <span className="mono">docs/SECURITY_ASSESSMENT.md</span> alongside the test suite. This page shows the
        runtime signal, not a compliance claim.
      </Note>
      <div className="tabs" role="tablist" aria-label="Security sections">
        <button role="tab" aria-selected={tab === "events"} className={`tab ${tab === "events" ? "tab-on" : ""}`} onClick={() => setTab("events")}>
          Security events
        </button>
        <button role="tab" aria-selected={tab === "audit"} className={`tab ${tab === "audit" ? "tab-on" : ""}`} onClick={() => setTab("audit")}>
          Audit log
        </button>
      </div>
      {tab === "events" ? (
        <Card title="Security events" subtitle={events.data ? `Scope: ${events.data.scope}` : undefined}>
          {events.isError ? <ErrorNote error={events.error} /> : null}
          {events.data && events.data.events.length === 0 ? <Empty>No security events recorded.</Empty> : null}
          {events.data && events.data.events.length > 0 ? (
            <div className="table-wrap">
              <table className="table">
                <caption className="sr-only">Security events</caption>
                <thead><tr><th scope="col">Time</th><th scope="col">Severity</th><th scope="col">Kind</th><th scope="col">IP</th><th scope="col">Detail</th></tr></thead>
                <tbody>
                  {events.data.events.map((e) => (
                    <tr key={e.id}>
                      <td className="mono">{clock(e.created_at)}</td>
                      <td><Tag tone={e.severity === "critical" ? "bad" : e.severity === "warning" ? "warn" : "muted"}>{e.severity}</Tag></td>
                      <td className="mono">{e.kind}</td>
                      <td className="mono">{e.ip || "—"}</td>
                      <td className="mono cell-sub break">{JSON.stringify(e.detail)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : null}
        </Card>
      ) : (
        <Card title="Audit log" subtitle="Mutations attributed to an account or to the platform">
          {audit.isError ? <ErrorNote error={audit.error} /> : null}
          {audit.data && audit.data.logs.length === 0 ? <Empty>No audit entries yet.</Empty> : null}
          {audit.data && audit.data.logs.length > 0 ? (
            <div className="table-wrap">
              <table className="table">
                <caption className="sr-only">Audit log</caption>
                <thead><tr><th scope="col">Time</th><th scope="col">Actor</th><th scope="col">Action</th><th scope="col">Target</th><th scope="col">Metadata</th></tr></thead>
                <tbody>
                  {audit.data.logs.map((l) => (
                    <tr key={l.id}>
                      <td className="mono">{clock(l.created_at)}</td>
                      <td className="mono">{l.actor_email || "system"}</td>
                      <td className="mono">{l.action}</td>
                      <td className="mono">{l.target_type}{l.target_id ? `:${l.target_id.slice(0, 8)}` : ""}</td>
                      <td className="mono cell-sub break">{JSON.stringify(l.metadata)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : null}
        </Card>
      )}
    </>
  );
}
