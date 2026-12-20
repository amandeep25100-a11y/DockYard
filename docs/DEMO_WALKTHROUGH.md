# Demo walkthrough (2–4 minutes)

This is a script for a short screen recording or live walkthrough of Dockyard.
It uses only real features and real responses. **No video is recorded or included
in this repository**; capture it from your own running instance with disposable
test data.

Use a local or disposable instance only. Do not show real credentials, real
repositories, customer names, email addresses or production hosts. The walkthrough
below was written against the current tree and the features shown in the
screenshots in [docs/assets/screenshots](assets/screenshots/).

## Setup before recording

1. Start a fresh local stack:

   ```bash
   ./scripts/bootstrap.sh
   ./scripts/dev.sh
   ```

   Wait until the API on `http://127.0.0.1:8090` and the edge proxy on
   `http://127.0.0.1:8080` answer.

2. Open `http://127.0.0.1:8090` in a clean browser profile at a desktop viewport
   (the screenshots use 1440x1000). Create the first operator account with a
   disposable email such as `demo@dockyard.example` and a disposable password.

3. Prepare disposable projects in the UI before recording, or create them during
   the recording:

   - **Go API:** repository `/absolute/path/to/dockyard/examples/go-api`, branch
     `master`, port `8080`, health path `/healthz`.
   - **Multi-Service Demo:** repository created by
     `bash examples/multi-service/versions.sh` (default path
     `/tmp/mso-fixtures/multi-service`, branches `a` to `e`), then add the
     `api`, `frontend` and `worker` services in the project's **Services** tab
     (or paste a small Compose file in the import box). `examples/multi-service`
     itself is a fixture, not a git repository, and `bootstrap.sh` does not
     initialize it.
   - **Port Mismatch:** repository
     `/absolute/path/to/dockyard/examples/port-mismatch`, used to show diagnosis
     and recovery for a port mismatch.
   - **Broken Go:** repository
     `/absolute/path/to/dockyard/examples/broken-go`, used to show a real failed
     build and preserved previous deployment where applicable.
   - A managed volume attached to the multi-service application, if you want to
     show the Storage tab with an existing volume.

4. Deploy the Go API twice (for example version 1.0.0 then 2.0.0, or use the
   existing example versions) so there is a deployment history and a rollback
   candidate. Deploy the multi-service application and the port-mismatch
   example if you want to show their detail pages. Use disposable Docker
   resources only.

5. Close unrelated tabs and notifications. Keep the terminal and test data out of
   view unless you intend to show them.

**Alternative for a terminal-only demo:** run `./scripts/demo.sh` against the
local stack. It asserts six scenarios (successful deploy, failed build, container
crash, rollback, concurrent deploy, CPU monitoring) and mutates
`examples/go-api` by design. See [docs/DEMO.md](DEMO.md) and
[docs/demo-output.txt](demo-output.txt). That is a separate take from the UI
walkthrough below.

## Recording script

Target length: **2–4 minutes**. Speak about what is on screen; do not describe
features that are not implemented. Use the top navigation: Overview, Projects,
Deployments, Infrastructure, Security, Settings.

### 0:00–0:15 — Open with the problem

**Screen:** Overview dashboard (`Overview`).

**Narration:** "Dockyard is a self-hosted deployment platform. It takes a Git
repository, builds a Docker image with BuildKit, starts a bounded container,
routes traffic through a health-aware edge proxy, and records what actually
happened. This is a local instance with disposable test data."

**Point to:** project count, running/failed projects, recent builds and the
health/activity summary that is present on screen. Read the real values; do not
claim values you do not see.

### 0:15–0:45 — Project and deployment history

**Screen:** `Projects` → `Go API` project page (`Project`).

**Narration:** "Here is one project. It has a deployment history with states,
timestamps and versions. The newest successful deployment is the one serving
traffic; earlier deployments remain in the history as rollback candidates."

**Actions:**

- Click the **Go API** project.
- Show the deployment table and select a deployment to open its details.
- If available, point to the deployment timeline/logs tab.

**Expected on screen:** a project with at least two deployments, one `RUNNING`
and others `SUPERSEDED` or historical; no second `RUNNING` deployment.

### 0:45–1:25 — Deployment intelligence, failure diagnosis and recovery

**Screen:** Deployment intelligence / diagnosis view for the port-mismatch
deployment or another failed-then-recovered deployment (see
`deployment-intelligence.png` and `deployment-diagnosis.png`).

**Narration:** "When a deployment fails, Dockyard does not just show an exit code.
It inspects the repository and build output, classifies the failure, and shows
the evidence. Here the application reported port 8080 while the health probe used
8000. Dockyard recorded the probe evidence and the application log line, and the
recovery status shows the deployment is serving traffic after the applied repair
was verified."

**Actions:**

- Open the failed/recovered deployment for **Port Mismatch** (or the equivalent
  failure you prepared).
- Show **Recovery status**, **Failure diagnosis**, evidence, and **Deployment
  intelligence** (result, detected port, health path, notes).
- Do not claim automatic repair for a case that required approval or was manual
  only; read the policy shown on screen.

**Expected on screen:** a real diagnosis with symptom, explanation, evidence and
supporting log output; recovery status such as `Recovered` only if the page
shows it.

### 1:25–1:55 — Logs and observability

**Screen:** Deployment logs (`deployment-logs.png`) or the deployment log view.

**Narration:** "Build and runtime logs are persisted per deployment and streamed
to the dashboard. Request metrics and container samples come from the proxy and
the Docker Engine; nothing is seeded. If a value is unavailable, the UI says so
instead of showing zero."

**Actions:**

- Select a deployment's build or runtime logs.
- Show the filter line input; optionally type a short filter (for example
  `listening`) and show the matching lines.
- Point to log download and, if present after a future contribution, copy.

**Expected on screen:** real build or runtime log lines associated with the
selected deployment; a clear "No lines match the filter" state if the filter is
empty.

### 1:55–2:25 — Multi-service application and managed storage

**Screen:** `Multi-Service Demo` project → **Services** tab
(`multi-service-services.png`), then a service detail page
(`multi-service-detail.png`), then **Storage** (`managed-volumes.png`).

**Narration:** "Dockyard supports multi-service applications. This project has
an API, a worker and a frontend. The Services tab shows each service's state and
the dependency graph. Opening a service shows its own logs, metrics, health and
configuration history. Managed volumes keep data across redeploys and rollbacks,
and the Storage tab shows attachment state and mounts."

**Actions:**

- Open a service in the dependency graph or table to show its detail.
- Open the **Storage** tab and point to a managed volume and whether it is
  attached.

**Expected on screen:** services table plus dependency graph; service detail
with tabs; managed volume with mount/attachment state. Do not claim backup or
restore controls exist in the UI if they do not; backups are run with the scripts
in `scripts/backup.sh`, `scripts/restore.sh` and `scripts/volume-backup.sh` /
`scripts/volume-restore.sh`.

### 2:25–2:55 — Infrastructure reconciliation and security

**Screen:** `Infrastructure` → Reconciliation (`infrastructure-reconciliation.png`)
or `Infrastructure` (`infrastructure.png`), then `Security` (`security-audit.png`).

**Narration:** "Reconciliation detects drift, classifies it by policy, and
repairs only what the policy allows. It never deletes a volume, never creates an
empty replacement and never strips ownership labels. Approval and execution are
separate steps, and both are audited. The Security page shows audit and security
events recorded by the platform."

**Note:** The screenshot in this repository was captured on an isolated
disposable instance, where open drift and installation-level drift were both
zero. If you run on a shared host, installation-level drift from other
containers on the host can appear in the counts. Describe the real counts and
state shown on your own running instance; do not hide them or call the
installation healthy if the page says `degraded`.

**Actions:**

- Show infrastructure state, open drift totals and container list.
- Optionally open a repair proposal if one exists; do not fabricate one.
- Open **Security** and point to the recorded event categories.

**Expected on screen:** reconciliation state and counts from the real pass;
containers with real state/health/CPU/memory; security events from real actions.

### 2:55–3:15 — Limits and close

**Screen:** `Settings` (`settings.png`) or `About & limits`.

**Narration:** "Dockyard is pre-1.0 and scoped to a trusted single-operator
environment. It does not implement TLS termination, autoscaling, email delivery,
SSO or 2FA, and the UI does not pretend otherwise. Repository inspection, tests,
evidence, benchmarks and the roadmap are in the project docs."

**Point to:** settings/limits page with real configuration values. Do not display
secrets or the encryption key.

## Verification checklist

Use this checklist after a rehearsal and before publishing a recording:

- [ ] The recording is 2–4 minutes and shows a fresh or disposable instance.
- [ ] No real credentials, API keys, encryption key contents, personal data,
      customer names or real hostnames appear on screen.
- [ ] No real `.env`, terminal history, browser profile data or secrets are
      visible.
- [ ] Every project, deployment, service, log line and metric shown came from
      the running app in this session.
- [ ] Exactly one deployment is `RUNNING` per project wherever deployment state
      is visible.
- [ ] Diagnosis, recovery status, drift counts and states match what the UI
      actually displayed; no unsupported fix, certification or feature is
      described in the narration.
- [ ] A failed build shows real compiler output; a health failure shows real
      evidence.
- [ ] The multi-service page shows real services and, if present, a real
      dependency graph; the Storage tab shows real volumes or an honest empty
      state.
- [ ] Limits in the closing narration match the README and
      `IMPLEMENTATION_STATUS.md`.
- [ ] The video description or README links to the repository and names the
      commit shown.

## After recording

- Delete the disposable projects, containers and volumes created for the demo,
  or use a disposable instance and remove it.
- Do not publish a recording that shows tokens, session cookies, the encryption
  key or unrelated host resources.
- If you publish screenshots from your recording, mark them with the viewport,
  theme and date, as done in [README.md](../README.md).
