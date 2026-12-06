import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { api } from "../api";
import { DeploymentTable } from "../components";
import { Card, ErrorNote, PageHeader } from "../ui";

const STATES = ["", "QUEUED", "BUILDING", "RUNNING", "FAILED", "SUPERSEDED", "STOPPED", "CANCELLED"];

export function DeploymentsPage() {
  const [state, setState] = useState("");
  const [project, setProject] = useState("");
  const projects = useQuery({ queryKey: ["projects"], queryFn: api.projects });
  const deployments = useQuery({
    queryKey: ["deployments", state, project],
    queryFn: () => api.deployments({ state: state || undefined, project_id: project || undefined, limit: 100 }),
    refetchInterval: 4000,
  });

  return (
    <>
      <PageHeader title="Deployments" subtitle="Every deployment is an immutable record tied to one commit and one image digest." />
      <Card
        title="All deployments"
        subtitle="Build duration is measured from image build start to completion; deploy duration from container start to a verified RUNNING state."
        actions={
          <div className="filters">
            <label className="inline-field">
              <span>Project</span>
              <select value={project} onChange={(e) => setProject(e.target.value)}>
                <option value="">All</option>
                {projects.data?.projects.map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}
              </select>
            </label>
            <label className="inline-field">
              <span>State</span>
              <select value={state} onChange={(e) => setState(e.target.value)}>
                {STATES.map((s) => <option key={s} value={s}>{s || "All"}</option>)}
              </select>
            </label>
          </div>
        }
      >
        {deployments.isError ? <ErrorNote error={deployments.error} /> : null}
        {deployments.data ? (
          <DeploymentTable items={deployments.data.deployments} showProject empty="No deployments match these filters." />
        ) : <div className="skeleton" aria-hidden="true" />}
      </Card>
    </>
  );
}
