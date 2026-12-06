export type DeploymentState =
  | "QUEUED" | "CLONING" | "BUILDING" | "IMAGE_READY" | "STARTING"
  | "HEALTH_CHECKING" | "DEPLOYING" | "RUNNING" | "FAILED"
  | "ROLLING_BACK" | "CANCELLED" | "SUPERSEDED" | "STOPPED";

export interface User {
  id: string;
  email: string;
  username: string;
  display_name: string;
  is_admin: boolean;
  created_at: string;
}

export interface Org { id: string; name: string; slug: string; role: string; created_at: string }

export interface Session {
  user: User;
  orgs: Org[];
  org: Org | null;
  csrf_token: string;
  first_run?: boolean;
}

export interface BuildConfig {
  language?: string;
  dockerfile?: string;
  install_cmd?: string;
  build_cmd?: string;
  start_cmd?: string;
  port?: number;
  health_path?: string;
  readonly_rootfs?: boolean;
  memory_mb?: number;
  cpus?: number;
}

export interface DeploymentInfo {
  id: string;
  number: number;
  state: DeploymentState;
  commit_sha: string;
  commit_message: string;
  created_at: string;
  image_digest: string;
}

export interface Project {
  id: string;
  org_id: string;
  name: string;
  slug: string;
  repo_provider: string;
  repo_url: string;
  repo_branch: string;
  repo_owner: string;
  repo_name: string;
  subdomain: string;
  build_config: BuildConfig;
  created_at: string;
  updated_at: string;
  url: string;
  latest_deployment?: DeploymentInfo;
  live_deployment?: DeploymentInfo;
}

export interface Deployment {
  id: string;
  project_id: string;
  org_id: string;
  number: number;
  state: DeploymentState;
  ref: string;
  commit_sha: string;
  commit_message: string;
  commit_author: string;
  trigger: string;
  build_config: BuildConfig;
  detected_language: string;
  dockerfile_path: string;
  image_tag: string;
  image_digest: string;
  image_size_bytes: number;
  build_started_at?: string;
  build_finished_at?: string;
  started_at?: string;
  finished_at?: string;
  failure_reason: string;
  rollback_of?: string;
  created_at: string;
  updated_at: string;
  project_name?: string;
  project_slug?: string;
  subdomain?: string;
  build_duration_ms?: number;
  deploy_duration_ms?: number;
}

export interface Event {
  id: number;
  deployment_id: string;
  from_state: string;
  to_state: string;
  message: string;
  created_at: string;
}

export interface Container {
  id: string;
  deployment_id: string;
  docker_id: string;
  name: string;
  host_port: number;
  internal_port: number;
  state: string;
  health: string;
  exit_code?: number;
  restart_count: number;
  stop_reason: string;
  created_at: string;
  updated_at: string;
  removed_at?: string;
  project_id?: string;
  project_name?: string;
  project_slug?: string;
  deployment_number?: number;
  deployment_state?: string;
  commit_sha?: string;
  image_digest?: string;
}

export interface MetricSample {
  ts: string;
  cpu_percent: number | null;
  mem_bytes: number | null;
  mem_limit_bytes: number | null;
  net_rx_bytes: number | null;
  net_tx_bytes: number | null;
  pids: number | null;
}

export interface HealthCheck {
  checked_at: string;
  ok: boolean;
  status_code: number;
  latency_ms: number;
  error: string;
}

export interface RequestSummary {
  requests: number;
  errors: number;
  avg_latency_ms: number;
  max_latency_ms: number;
  window_start: string;
}

export interface TrafficPoint {
  bucket: string;
  requests: number;
  errors: number;
  latency_ms: number;
}

export interface EnvVar { key: string; is_secret: boolean; value?: string; updated_at: string }

export interface ProjectDetail {
  project: Project;
  deployments: Deployment[];
  env: EnvVar[];
  live_deployment?: Deployment;
  container?: Container;
  metrics?: MetricSample;
  traffic: RequestSummary;
  traffic_series: TrafficPoint[];
  health: HealthCheck[];
  env_values_hidden: boolean;
  metric_source: string;
  metric_interval_seconds: number;
}

export interface Overview {
  projects: number;
  running_deployments: number;
  failed_deployments_24h: number;
  builds_24h: number;
  live_containers: number;
  traffic_1h: RequestSummary;
  recent_deployments: Deployment[];
  containers: Container[];
  metrics_by_deployment: Record<string, MetricSample>;
  metric_source: string;
  metric_interval_seconds: number;
}

export interface DeploymentDetail {
  deployment: Deployment;
  events: Event[];
  containers: Container[];
  health: HealthCheck[];
  metrics: MetricSample[];
  metric_source: string;
}

export interface LogLine { id: number; stream: string; line: string; ts: string }

export interface SecurityEvent {
  id: number;
  kind: string;
  severity: "info" | "warning" | "critical";
  ip: string;
  detail: Record<string, unknown>;
  created_at: string;
}

export interface AuditLog {
  id: number;
  actor_email: string;
  action: string;
  target_type: string;
  target_id: string;
  metadata: Record<string, unknown>;
  ip: string;
  created_at: string;
}

export interface Drift {
  id: number;
  kind: string;
  detail: Record<string, unknown>;
  detected_at: string;
}

export interface Infrastructure {
  containers: Container[];
  metrics: Record<string, MetricSample>;
  workers: { worker_id: string; active_leases: number; latest_lease_expiry: string }[];
  queue_depth: number;
  drift: Drift[];
  docker: { api_version: string; host: string };
  metric_source: string;
  metric_interval_seconds: number;
  host: { cpus: number; go_version: string; os: string; arch: string };
  disk: { available: boolean; total_bytes?: number; used_bytes?: number; free_bytes?: number; used_percent?: number; source?: string };
  process: { uptime_seconds: number; goroutines: number };
}

export interface Meta {
  product: string;
  tagline: string;
  version: string;
  github_configured: boolean;
  webhooks_configured: boolean;
  registration_open: boolean;
  first_run: boolean;
  public_host: string;
  proxy_port: number;
  local_only_domain: boolean;
  tls: boolean;
  tls_note: string;
}
