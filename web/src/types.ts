export type DeploymentState =
  | "QUEUED" | "CLONING" | "INSPECTING" | "PREFLIGHT" | "BUILDING"
  | "VERIFYING_IMAGE" | "IMAGE_READY" | "STARTING" | "HEALTH_CHECKING"
  | "DEPLOYING" | "RUNNING" | "FAILED" | "ROLLING_BACK" | "CANCELLED"
  | "SUPERSEDED" | "STOPPED" | "DIAGNOSING" | "REMEDIATION_PLANNED" | "REMEDIATING";

// ---- Deployment Intelligence & Recovery ----

export interface InspectionService {
  name: string;
  path: string;
  kind: string;
  language: string;
  frameworks: string[];
  manifest: string;
  lockfile: string;
  entry_point: string;
  install_cmd: string;
  build_cmd: string;
  start_cmd: string;
  output_dir: string;
  port: number;
  health_path: string;
  routes: string[];
  evidence: string[];
  server: boolean;
}

export interface InspectionIssue { code: string; message: string; evidence: string[] }

export interface Inspection {
  root: string;
  mode: "dockerfile" | "single" | "composed" | "unsupported" | "invalid";
  monorepo: boolean;
  services: InspectionService[];
  frameworks: string[];
  languages: string[];
  build_root: string;
  dockerfile_path: string;
  nested_dockerfiles?: string[];
  port: number;
  health_path: string;
  primary?: InspectionService;
  frontend?: InspectionService;
  generated_dockerfile?: string;
  generated_from?: string[];
  issues: InspectionIssue[];
  notes: string[];
  required_env?: { name: string; evidence: string; service: string }[];
  secret_risks?: { path: string; kind: string }[];
  scanned_files: number;
  reason?: string;
}

export type FindingSeverity =
  | "info" | "warning" | "recoverable" | "requires_user_action" | "critical_security";

export interface Finding {
  id: string;
  rule: string;
  severity: FindingSeverity;
  component: string;
  evidence: string[];
  root_cause: string;
  proposed_resolution: string;
  auto_remediable: boolean;
  requires_approval: boolean;
  verification: string;
}

export interface PreflightReport {
  build_ready: boolean;
  blocked: boolean;
  findings: Finding[];
  summary: string;
  configuration_generated: boolean;
  generated_from?: string[];
}

export type PathStatus =
  | "present" | "present_directory" | "missing" | "outside_build_context"
  | "excluded_by_dockerignore" | "case_mismatch" | "broken_symlink"
  | "symlink_escape" | "path_traversal" | "absolute_path";

export interface PathEvidence {
  path: string;
  resolved?: string;
  status: PathStatus;
  detail?: string;
  ignore_rule?: string;
  actual_path?: string;
}

export interface BuildEvidence {
  dockerfile_path?: string;
  dockerfile_line?: number;
  instruction?: string;
  instruction_type?: string;
  build_stage?: string;
  source_paths?: string[];
  destination?: string;
  from_stage?: string;
  build_context: string;
  dockerfile_outside_context?: boolean;
  files_in_context?: number;
  paths?: PathEvidence[];
  dockerignore_rules?: string[];
  security_findings?: string[];
  exit_code?: number;
  error_excerpt?: string;
  generated_dockerfile?: boolean;
  suggested_context?: string;
}

export interface Diagnosis {
  code: string;
  category: string;
  severity: string;
  stage: string;
  summary: string;
  root_cause: string;
  root_cause_code?: string;
  confidence?: "verified" | "likely" | "possible" | "unknown";
  confidence_reason?: string;
  service?: string;
  phase?: string;
  repair_policy?: "automatic" | "approval" | "manual";
  verification?: string;
  next_action?: string;
  alternatives?: string[];
  investigation?: BuildEvidence;
  evidence: string[];
  log_lines: string[];
  retryable: boolean;
  detected_port?: number;
  exit_code?: number;
  signal?: string;
}

export interface RemediationChange { field: string; from: string; to: string }

export type ProposalStatus =
  | "pending_approval" | "approved" | "rejected" | "expired" | "queued"
  | "executing" | "succeeded" | "failed" | "verification_failed" | "superseded";

// An immutable repair proposal: the object an operator approves. Its evidence,
// change, configuration version and hash never change after creation.
export interface RepairProposal {
  id: string;
  project_id: string;
  // Empty on an infrastructure proposal: its subject is not a deployment.
  deployment_id?: string;
  service_id?: string;
  org_id?: string;
  subject_type?: string;
  subject_id?: string;
  observed_fingerprint?: string;
  preconditions?: unknown;
  risk?: string;
  execution_attempts?: number;
  idempotency_key?: string;
  last_error?: string;
  symptom_code: string;
  root_cause_code: string;
  evidence_snapshot: unknown;
  proposed_change: unknown;
  changes_detail: RemediationChange[];
  scope: string;
  permission: "automatic" | "approval" | "manual";
  status: ProposalStatus;
  approval_required: boolean;
  decidable: boolean;
  configuration_version: string;
  proposal_hash: string;
  created_at: string;
  expires_at?: string;
  approved_at?: string;
  rejected_at?: string;
  executed_at?: string;
  verified_at?: string;
  result?: unknown;
  resolved_deployment_id?: string;
}

export interface Remediation {
  id: number;
  deployment_id: string;
  rule: string;
  issue_id: string;
  status: "proposed" | "applied" | "verified" | "failed" | "rejected" | "expired";
  automated: boolean;
  requires_approval: boolean;
  reason: string;
  verification: string;
  generated_config?: string;
  attempt: number;
  error: string;
  created_at: string;
  applied_at?: string;
  verified_at?: string;
  changes_detail: RemediationChange[];
  evidence_detail: string[];
  approvable: boolean;
}

export interface RecoveryView { status: string; label: string; detail: string }

export interface Intelligence {
  deployment: Deployment;
  inspection?: Inspection;
  inspection_at?: string;
  generated_by?: string;
  preflight?: PreflightReport;
  diagnoses: Diagnosis[];
  remediations: Remediation[];
  recovery: RecoveryView;
  failure_taxonomy: string[];
}

export interface IntelligenceMetrics {
  window: string;
  window_start: string;
  deployments: number;
  finished: number;
  succeeded: number;
  failed: number;
  success_rate: number;
  avg_build_ms: number;
  avg_recovery_ms: number;
  recovered_deployments: number;
  remediation_attempts: number;
  remediation_verified: number;
  remediation_failed: number;
  remediation_success_rate: number;
  remediation_rules: { rule: string; total: number; verified: number; failed: number }[];
  pending_approval: number;
  rollbacks: number;
  worker_recoveries: number;
  container_restarts_total: number;
  failure_categories: { category: string; count: number }[];
  failure_codes: { code: string; count: number }[];
  provenance: string;
}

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

export interface BuildConfigExtras extends BuildConfig {
  architecture?: string;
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

// One recorded reconciliation drift with its policy classification.
export interface DriftView {
  id: number;
  code: string;
  kind: string;
  severity: "info" | "warning" | "critical";
  class: "safe_automatic" | "approval_required" | "manual_only";
  status: "open" | "awaiting_approval" | "manual_required" | "resolved" | "verification_failed";
  resource: string;
  detail: Record<string, unknown>;
  detected_at: string;
  last_observed_at: string;
  observations: number;
  recommended_action: string;
  manual_reason?: string;
}

export interface DriftCounts {
  open: number;
  critical: number;
  approval_required: number;
  manual_required: number;
  warning: number;
  info: number;
  installation: number;
}

export interface ReconciliationView {
  state: "healthy" | "degraded" | "failed" | "unknown";
  reason: string;
  last: ReconcileRun | null;
  recent: ReconcileRun[];
  open_drift: number;
  counts: DriftCounts;
  drifts: DriftView[];
}

export interface Infrastructure {
  containers: Container[];
  metrics: Record<string, MetricSample>;
  workers: { worker_id: string; active_leases: number; latest_lease_expiry: string }[];
  queue_depth: number;
  drift: Drift[];
  build: BuildCapacity;
  docker: { api_version: string; host: string };
  metric_source: string;
  metric_interval_seconds: number;
  host: { cpus: number; go_version: string; os: string; arch: string };
  disk: { available: boolean; total_bytes?: number; used_bytes?: number; free_bytes?: number; used_percent?: number; source?: string };
  process: { uptime_seconds: number; goroutines: number };
}

// ---- Build cache (installation-level) ----

export interface BuildCacheInventory {
  available: boolean;
  error?: string;
  checked_at: string;
  source: string;
  total_bytes: number;
  reclaimable_bytes: number;
  records: number;
  in_use_records: number;
  shared_records: number;
  unknown_last_used_records: number;
  oldest_last_used?: string;
  newest_last_used?: string;
}

export interface BuildCacheRecord {
  id: string;
  type: string;
  description: string;
  size: number;
  last_used?: string;
  usage_count: number;
}

export interface BuildCachePlan {
  ownership: string;
  project_scoped: boolean;
  eligible_records: number;
  eligible_bytes: number;
  protected_in_use_records: number;
  keep_storage_bytes: number;
  max_reclaim_bytes: number;
  records: BuildCacheRecord[];
  truncated: boolean;
}

export interface CacheReclaim {
  id: number;
  actor_email: string;
  keep_storage_bytes: number;
  requested_max_bytes: number;
  before_bytes: number;
  after_bytes?: number;
  reclaimed_bytes?: number;
  eligible_records: number;
  eligible_bytes: number;
  protected_records: number;
  status: string;
  error?: string;
  detail?: Record<string, unknown>;
  started_at: string;
  finished_at?: string;
}

export interface BuildCacheView {
  inventory: BuildCacheInventory;
  plan: BuildCachePlan;
  min_keep_bytes: number;
  recent_reclaims: CacheReclaim[];
  last_reclaim?: CacheReclaim;
  scope: string;
  note: string;
}

// ---- Multi-service orchestration ----

export interface ServiceDefinition {
  id: string;
  project_id: string;
  name: string;
  type: "frontend" | "backend" | "worker" | "database" | "cache" | "container";
  source: "detected" | "configured" | "compose";
  image?: string;
  build_root: string;
  dockerfile: string;
  build_config: BuildConfig;
  internal_port: number;
  health_path: string;
  command: string;
  depends_on: string[];
  public: boolean;
  desired_state: string;
  config_version: number;
  created_at: string;
  updated_at: string;
}

export interface ServiceState extends ServiceDefinition {
  state: string;
  live: boolean;
  image_digest?: string;
  container_name?: string;
  container_id?: string;
  host_port?: number;
  container_state?: string;
  health?: string;
  restart_count?: number;
  public_url?: string;
  internal_address?: string;
}

export interface ServicesResponse {
  services: ServiceState[];
  application: boolean;
  network: string;
  config_versions: number;
}

export interface ServiceDeploymentRow {
  id: string;
  deployment_id: string;
  service_id: string;
  service_name: string;
  service_type: string;
  image_tag: string;
  image_digest: string;
  image_size_bytes: number;
  state: string;
  internal_port: number;
  host_port: number;
  health_path: string;
  is_public: boolean;
  error: string;
  build_started_at?: string;
  build_finished_at?: string;
  started_at?: string;
  ready_at?: string;
  created_at: string;
  deployment_number?: number;
  deployment_created_at?: string;
}

export interface ServiceDetail {
  service: ServiceState;
  deployments: ServiceDeploymentRow[];
  containers: Container[];
  configuration: ConfigVersion[];
  dependencies: string[];
  internal_port: number;
  public_service: boolean;
}

export interface ServiceLogs {
  service: string;
  container: string;
  container_state?: string;
  deployment_id?: string;
  lines: string[];
  note?: string;
}

export interface ServiceMetrics {
  service: string;
  available: boolean;
  reason?: string;
  container?: string;
  state?: string;
  running?: boolean;
  restart_count?: number;
  exit_code?: number;
  oom_killed?: boolean;
  started_at?: string;
  host_port?: number;
  memory_limit_mb?: number;
  cpu_limit?: number;
  cpu_percent?: number | null;
  memory_bytes?: number | null;
  memory_limit_bytes?: number | null;
  health?: string;
  failing_streak?: number;
}

export interface ConfigVersion {
  id: string;
  project_id: string;
  service_id?: string;
  scope: "project" | "service";
  version: number;
  config: BuildConfig;
  source: string;
  note: string;
  created_by?: string;
  deployment_id?: string;
  created_at: string;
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

export type VolumeAttachment = {
  service_id: string;
  service_name: string;
  mount_path: string;
  read_only: boolean;
  live: boolean;
};

export type ManagedVolume = {
  id: string;
  project_id: string;
  service_id?: string;
  name: string;
  docker_name: string;
  description: string;
  status: string;
  created_at: string;
  last_attached_at?: string;
  last_backup_at?: string;
  attachments: VolumeAttachment[];
  attached: boolean;
  live: boolean;
  usage_available: boolean;
  usage_note: string;
};

export interface ReconcileRun {
  id: number;
  started_at: string;
  finished_at: string;
  duration_ms: number;
  ok: boolean;
  error?: string;
  containers_checked: number;
  volumes_checked: number;
  volumes_missing: number;
  volumes_orphan: number;
  volumes_mismatch: number;
  drifts_open: number;
  drifts_critical: number;
  drifts_approval: number;
  drifts_manual: number;
  repairs_attempted: number;
  repairs_verified: number;
  repairs_failed: number;
  docker_available: boolean;
}

export interface BuildCapacity {
  worker_concurrency: number;
  per_project_limit: number;
  max_queue: number;
  queued: number;
  active: number;
  disk_pressure: string;
  disk_warn_percent: number;
  disk_critical_percent: number;
  build_memory_mb: number;
  build_cpus: number;
  build_timeout_seconds: number;
  isolation: string;
}
