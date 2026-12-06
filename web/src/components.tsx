import { useMutation, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { api } from "./api";
import { digest, duration, shortSha, timeAgo } from "./format";
import { navigate } from "./router";
import type { Deployment } from "./types";
import { Button, ConfirmButton, StateBadge, Tag, useToast } from "./ui";

const ACTIVE = new Set([
  "QUEUED", "CLONING", "BUILDING", "IMAGE_READY", "STARTING", "HEALTH_CHECKING", "DEPLOYING", "ROLLING_BACK",
]);

export function DeploymentTable({
  items, showProject = false, liveId, empty,
}: { items: Deployment[]; showProject?: boolean; liveId?: string; empty?: ReactNode }) {
  const qc = useQueryClient();
  const toast = useToast();
  const refresh = () => {
    void qc.invalidateQueries({ queryKey: ["project"] });
    void qc.invalidateQueries({ queryKey: ["deployments"] });
    void qc.invalidateQueries({ queryKey: ["overview"] });
  };
  const rollback = useMutation({
    mutationFn: (id: string) => api.rollback(id),
    onSuccess: () => { toast("Rollback queued. The previous image is starting.", "ok"); refresh(); },
    onError: (e) => toast(e instanceof Error ? e.message : "Rollback failed", "bad"),
  });
  const cancel = useMutation({
    mutationFn: (id: string) => api.cancelDeployment(id),
    onSuccess: () => { toast("Deployment cancelled.", "ok"); refresh(); },
    onError: (e) => toast(e instanceof Error ? e.message : "Cancel failed", "bad"),
  });
  const restart = useMutation({
    mutationFn: (id: string) => api.restart(id),
    onSuccess: () => { toast("Restart queued; the worker will execute it.", "ok"); refresh(); },
    onError: (e) => toast(e instanceof Error ? e.message : "Restart failed", "bad"),
  });
  const stop = useMutation({
    mutationFn: (id: string) => api.stop(id),
    onSuccess: () => { toast("Stop queued.", "ok"); refresh(); },
    onError: (e) => toast(e instanceof Error ? e.message : "Stop failed", "bad"),
  });

  if (items.length === 0) {
    return <div className="empty">{empty ?? "No deployments yet."}</div>;
  }
  return (
    <div className="table-wrap">
      <table className="table">
        <caption className="sr-only">Deployments</caption>
        <thead>
          <tr>
            <th scope="col">#</th>
            {showProject ? <th scope="col">Project</th> : null}
            <th scope="col">State</th>
            <th scope="col">Commit</th>
            <th scope="col">Trigger</th>
            <th scope="col">Build</th>
            <th scope="col">Image</th>
            <th scope="col">Created</th>
            <th scope="col"><span className="sr-only">Actions</span></th>
          </tr>
        </thead>
        <tbody>
          {items.map((d) => {
            const isLive = d.id === liveId;
            // A rollback creates a new deployment from an older image. Rolling
            // back to the deployment that is currently live is meaningless.
            const canRollback = Boolean(d.image_digest) && ["SUPERSEDED", "STOPPED"].includes(d.state) && !isLive;
            return (
              <tr key={d.id} className={isLive ? "row-live" : undefined}>
                <td className="mono">{d.number}</td>
                {showProject ? (
                  <td>
                    <button className="linkish" onClick={() => navigate(`projects/${d.project_id}`)}>
                      {d.project_name || d.project_slug || "project"}
                    </button>
                  </td>
                ) : null}
                <td><StateBadge state={d.state} /></td>
                <td>
                  <span className="mono">{shortSha(d.commit_sha)}</span>
                  {d.commit_message ? <span className="cell-sub" title={d.commit_message}>{d.commit_message}</span> : null}
                </td>
                <td><Tag>{d.trigger}</Tag></td>
                <td className="mono">{duration(d.build_duration_ms)}</td>
                <td className="mono">{digest(d.image_digest)}</td>
                <td title={d.created_at}>{timeAgo(d.created_at)}</td>
                <td>
                  <div className="row-actions">
                    <Button className="btn-xs" variant="ghost" onClick={() => navigate(`projects/${d.project_id}?deployment=${d.id}`)}>
                      Inspect
                    </Button>
                    {d.state === "RUNNING" ? (
                      <>
                        <Button className="btn-xs" variant="ghost" onClick={() => restart.mutate(d.id)}>Restart</Button>
                        <ConfirmButton
                          label="Stop"
                          title={`Stop deployment #${d.number}?`}
                          body="The container is stopped and the route is cleared. This is a manual stop, not a failure."
                          confirmLabel="Stop deployment"
                          onConfirm={async () => { await stop.mutateAsync(d.id); }}
                        />
                      </>
                    ) : null}
                    {ACTIVE.has(d.state) ? (
                      <Button className="btn-xs" variant="ghost" onClick={() => cancel.mutate(d.id)}>Cancel</Button>
                    ) : null}
                    {canRollback ? (
                      <ConfirmButton
                        label="Roll back"
                        title={`Roll back to deployment #${d.number}?`}
                        body={
                          <>
                            Dockyard starts a new deployment from image <span className="mono">{digest(d.image_digest)}</span>,
                            health-checks it, switches traffic, then removes the current container. The current
                            deployment keeps serving until the rollback passes its health checks.
                          </>
                        }
                        confirmLabel="Roll back"
                        variant="primary"
                        onConfirm={async () => { await rollback.mutateAsync(d.id); }}
                      />
                    ) : null}
                  </div>
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

export function Metric({ label, value, note }: { label: string; value: ReactNode; note?: ReactNode }) {
  return (
    <div className="kpi">
      <span className="kpi-label">{label}</span>
      <span className="kpi-value">{value}</span>
      {note ? <span className="kpi-note">{note}</span> : null}
    </div>
  );
}
