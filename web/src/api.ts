import type {
  AuditLog, BuildCacheView, CacheReclaim, ConfigVersion, Deployment, DeploymentDetail, Infrastructure, Intelligence, ReconcileRun, ReconciliationView,
  IntelligenceMetrics, LogLine, Meta, Org, Overview, Project, ProjectDetail, SecurityEvent,
  ManagedVolume, RepairProposal, ServiceDeploymentRow, ServiceDetail, ServiceLogs, ServiceMetrics,
  ServicesResponse, Session, User,
} from "./types";

let csrfToken = "";

export function setCSRF(token: string) {
  csrfToken = token;
}

export class ApiError extends Error {
  status: number;
  code: string;
  constructor(status: number, code: string, message: string) {
    super(message);
    this.status = status;
    this.code = code;
  }
}

async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers);
  const method = (init.method || "GET").toUpperCase();
  if (init.body && !headers.has("Content-Type")) {
    headers.set("Content-Type", "application/json");
  }
  if (method !== "GET" && method !== "HEAD") {
    headers.set("X-CSRF-Token", csrfToken);
  }
  const res = await fetch(path, { ...init, headers, credentials: "same-origin" });
  if (res.status === 204) return undefined as T;
  const text = await res.text();
  let body: unknown = null;
  if (text) {
    try {
      body = JSON.parse(text);
    } catch {
      throw new ApiError(res.status, "bad_response", "The server returned a non-JSON response.");
    }
  }
  if (!res.ok) {
    const err = (body as { error?: { code?: string; message?: string } } | null)?.error;
    throw new ApiError(res.status, err?.code ?? "request_failed", err?.message ?? res.statusText);
  }
  return body as T;
}

function json(body: unknown): RequestInit {
  return { method: "POST", body: JSON.stringify(body) };
}

export const api = {
  meta: () => request<Meta>("/api/meta"),
  me: () => request<Session>("/api/auth/me"),
  login: async (email: string, password: string) => {
    const session = await request<Session>("/api/auth/login", json({ email, password }));
    setCSRF(session.csrf_token);
    return session;
  },
  register: async (body: { email: string; username: string; password: string; display_name: string }) => {
    const session = await request<Session>("/api/auth/register", json(body));
    setCSRF(session.csrf_token);
    return session;
  },
  logout: async () => {
    await request<void>("/api/auth/logout", { method: "POST" });
    setCSRF("");
  },
  changePassword: (current_password: string, new_password: string) =>
    request<{ ok: boolean }>("/api/auth/password", json({ current_password, new_password })),
  deleteAccount: (password: string, confirm: string) =>
    request<{ deleted: boolean; detail: string }>("/api/auth/delete", json({ password, confirm })),

  overview: () => request<Overview>("/api/overview"),
  projects: () => request<{ projects: Project[] }>("/api/projects"),
  project: (id: string) => request<ProjectDetail>(`/api/projects/${id}`),
  createProject: (body: Record<string, unknown>) =>
    request<Project>("/api/projects", json(body)),
  deleteProject: (id: string) => request<void>(`/api/projects/${id}`, { method: "DELETE" }),
  updateProject: (id: string, body: Record<string, unknown>) =>
    request<{ updated: boolean }>(`/api/projects/${id}`, { method: "PATCH", body: JSON.stringify(body) }),
  putEnv: (id: string, key: string, value: string) =>
    request<{ saved: boolean }>(`/api/projects/${id}/env`, { method: "PUT", body: JSON.stringify({ key, value }) }),
  deleteEnv: (id: string, key: string) =>
    request<void>(`/api/projects/${id}/env/${encodeURIComponent(key)}`, { method: "DELETE" }),

  deployments: (params?: { project_id?: string; limit?: number; state?: string }) => {
    const q = new URLSearchParams();
    if (params?.project_id) q.set("project_id", params.project_id);
    if (params?.limit) q.set("limit", String(params.limit));
    if (params?.state) q.set("state", params.state);
    const suffix = q.toString() ? `?${q}` : "";
    return request<{ deployments: Deployment[] }>(`/api/deployments${suffix}`);
  },
  createDeployment: (projectId: string) =>
    request<Deployment>(`/api/projects/${projectId}/deployments`, {
      method: "POST",
      body: JSON.stringify({ idempotency_key: crypto.randomUUID() }),
    }),
  deployment: (id: string) => request<DeploymentDetail>(`/api/deployments/${id}`),
  intelligence: (id: string) => request<Intelligence>(`/api/deployments/${id}/intelligence`),
  approveRemediation: (id: string, rid: number) =>
    request<{ approved: boolean; deployment: Deployment }>(
      `/api/deployments/${id}/remediations/${rid}/approve`, { method: "POST" }),
  rejectRemediation: (id: string, rid: number) =>
    request<{ rejected: boolean }>(
      `/api/deployments/${id}/remediations/${rid}/reject`, { method: "POST" }),
  repairProposals: (projectId: string) =>
    request<{ proposals: RepairProposal[] }>(`/api/projects/${projectId}/repair-proposals`),
  approveProposal: (id: string) =>
    request<{ proposal: RepairProposal; deployment: Deployment }>(
      `/api/repair-proposals/${id}/approve`, { method: "POST" }),
  rejectProposal: (id: string) =>
    request<RepairProposal>(`/api/repair-proposals/${id}/reject`, { method: "POST" }),
  infrastructureProposals: () =>
    request<{ proposals: RepairProposal[] }>(`/api/infrastructure/repair-proposals`),
  // Execution is a separate authority from approval. The server revalidates the
  // subject, refuses a stale proposal, and verifies the result.
  executeProposal: (id: string) =>
    request<{
      proposal: RepairProposal;
      executed: boolean;
      verified?: boolean;
      already_satisfied?: boolean;
      error?: string;
    }>(`/api/repair-proposals/${id}/execute`, { method: "POST" }),
  intelligenceMetrics: (window: "24h" | "7d" | "30d" | "all" = "24h") =>
    request<IntelligenceMetrics>(`/api/intelligence/metrics?window=${window}`),
  cancelDeployment: (id: string) =>
    request<{ cancelled: boolean }>(`/api/deployments/${id}/cancel`, { method: "POST" }),
  rollback: (id: string) => request<Deployment>(`/api/deployments/${id}/rollback`, { method: "POST" }),
  restart: (id: string) => request<{ queued: boolean }>(`/api/deployments/${id}/restart`, { method: "POST" }),
  stop: (id: string) => request<{ queued: boolean }>(`/api/deployments/${id}/stop`, { method: "POST" }),
  logs: (id: string, type: "build" | "runtime", after = 0, limit = 500) =>
    request<{ logs: LogLine[]; next_after: number }>(`/api/deployments/${id}/logs?type=${type}&after=${after}&limit=${limit}`),

  services: (projectId: string) => request<ServicesResponse>(`/api/projects/${projectId}/services`),
  volumes: (projectId: string) =>
    request<{ volumes: ManagedVolume[] }>(`/api/projects/${projectId}/volumes`),
  createVolume: (projectId: string, body: { name: string; description?: string }) =>
    request<ManagedVolume>(`/api/projects/${projectId}/volumes`, json(body)),
  attachVolume: (id: string, body: { service_id: string; mount_path: string; read_only?: boolean }) =>
    request<{ attached: boolean; service: string; mount_path: string; note: string }>(
      `/api/volumes/${id}/attach`, json(body)),
  detachVolume: (id: string, serviceId: string) =>
    request<{ detached: boolean; service: string }>(`/api/volumes/${id}/detach`, json({ service_id: serviceId })),
  deleteVolume: (id: string, name: string) =>
    request<{ deleted: boolean; docker_volume_present: boolean }>(
      `/api/volumes/${id}?confirm=${encodeURIComponent(name)}`, { method: "DELETE" }),
  service: (id: string) => request<ServiceDetail>(`/api/services/${id}`),
  serviceLogs: (id: string, tail = 200) =>
    request<ServiceLogs>(`/api/services/${id}/logs?tail=${tail}`),
  serviceMetrics: (id: string) => request<ServiceMetrics>(`/api/services/${id}/metrics`),
  serviceHistory: (id: string) =>
    request<{ service: string; deployments: ServiceDeploymentRow[] }>(`/api/services/${id}/deployments`),
  deploymentServices: (id: string) =>
    request<{ deployment: Deployment; kind: string; network: string; services: ServiceDeploymentRow[] }>(
      `/api/deployments/${id}/services`),
  configurationHistory: (projectId: string) =>
    request<{ versions: ConfigVersion[]; project: string }>(
      `/api/projects/${projectId}/configuration-history`),

  infrastructure: () => request<Infrastructure>("/api/infrastructure"),
  reconciliation: () =>
    request<ReconciliationView>("/api/reconciliation"),
  securityEvents: () => request<{ events: SecurityEvent[]; scope: string }>("/api/security/events"),
  auditLogs: () => request<{ logs: AuditLog[] }>("/api/audit-logs"),
  cleanupOrphans: () => request<{ removed: string[]; count: number }>("/api/system/cleanup", { method: "POST" }),
  buildCache: () => request<BuildCacheView>("/api/system/build-cache"),
  // Installation-level action. The server requires an explicit confirmation
  // string, a keep budget and a maximum number of bytes to remove.
  reclaimBuildCache: (body: { keep_storage_bytes: number; max_bytes: number }) =>
    request<{ reclaim: CacheReclaim; result: unknown; executed: boolean; verified: boolean; error?: string }>(
      "/api/system/build-cache/reclaim",
      json({ confirm: "reclaim-build-cache", ...body }),
    ),
  systemInfo: () => request<Record<string, unknown>>("/api/system/info"),
  githubStartURL: (orgId: string) => `/api/auth/github/start?org=${encodeURIComponent(orgId)}`,
};

export type { Org, User };
