package worker

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"time"

	"github.com/dockyard/dockyard/internal/docker"
	"github.com/dockyard/dockyard/internal/reconcile"
	"github.com/dockyard/dockyard/internal/state"
	"github.com/dockyard/dockyard/internal/storage"
	"github.com/dockyard/dockyard/internal/store"
)

// Reconciliation is split into stages that are each visible in the code:
//
//	observe     read Docker and PostgreSQL
//	compare     produce findings; never change anything
//	classify    map each finding to a drift code and a repair policy
//	record      store or update the drift
//	repair      execute only policy-allowed actions, one at a time
//	verify      re-observe and close a drift only when the condition is gone
//	summarise   record the pass
//
// Detection never mutates infrastructure. A recorded drift is evidence, not a
// permission to repair.

const reconcileLeaseName = "reconcile-pass"

type observation struct {
	containers   []docker.ContainerSummary
	volumes      []docker.VolumeInfo
	networks     []docker.NetworkSummary
	routes       []store.RouteState
	dbContainers []store.ContainerView
	dbVolumes    []store.ManagedVolume
	expectedNets []store.ProjectNetwork
	instance     string

	// inspections is the per-container evidence for image identity and network
	// membership. A container whose inspection failed is absent, and the pass
	// does not resolve image or network findings from that missing evidence.
	inspections        map[string]*docker.Inspection
	inspectionComplete bool
	stalled            []store.StalledTarget
	expiredLeases      []store.ExpiredLease
	stalledAndLeasesOK bool
}

// ReconcileOnce runs one reconciliation pass. It is safe to call concurrently:
// a database lease lets one worker run a pass while the others skip it.
func (w *Worker) ReconcileOnce(ctx context.Context) store.ReconcileRun {
	started := time.Now()
	run := store.ReconcileRun{StartedAt: started, OK: true, DockerAvailable: true}

	owner := w.cfg.WorkerID
	if owner == "" {
		owner = "worker"
	}
	got, err := w.st.TryAcquireReconcileLease(ctx, reconcileLeaseName, owner, 2*time.Minute)
	if err != nil {
		w.log.Warn("reconcile: acquire lease", "error", err)
		return run
	}
	if !got {
		// Another pass is running. Skipping is not an inspection result, so no
		// run row is written and nothing is resolved from missing evidence.
		return run
	}
	defer func() {
		relCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = w.st.ReleaseReconcileLease(relCtx, reconcileLeaseName, owner)
	}()

	obs, err := w.observeInfrastructure(ctx)
	if err != nil {
		// Docker is unavailable. Every finding from this pass would be a guess,
		// so nothing is repaired and nothing is resolved. The condition itself is
		// recorded so it is visible.
		run.OK = false
		run.DockerAvailable = false
		run.Error = err.Error()
		_, _, _ = w.st.ObserveDrift(ctx, store.Finding{
			Code:     reconcile.DockerUnavailable,
			Resource: "docker-engine",
			Detail:   map[string]any{"error": err.Error(), "detail": "observations from this pass are incomplete; no repair was attempted"},
		})
		_w := run
		_w.FinishedAt = time.Now()
		_w.DurationMS = int(_w.FinishedAt.Sub(_w.StartedAt).Milliseconds())
		_ = w.st.RecordReconcileRun(context.WithoutCancel(ctx), _w)
		return _w
	}
	_ = w.st.ResolveDriftVerified(ctx, reconcile.DockerUnavailable, "docker-engine")
	run.ContainersChecked = len(obs.containers)

	findings := w.compareInfrastructure(ctx, obs)

	// Record every finding with its classification. The status a new drift gets
	// comes from the policy class, not from the detector.
	byCode := map[reconcile.Code][]string{}
	ids := map[string]int64{}
	for _, f := range findings {
		id, _, err := w.st.ObserveDrift(ctx, f)
		if err != nil {
			w.log.Warn("reconcile: record drift", "code", f.Code, "resource", f.Resource, "error", err)
			continue
		}
		ids[string(f.Code)+"\x00"+f.Resource] = id
		byCode[f.Code] = append(byCode[f.Code], f.Resource)
	}

	// A drift that needs approval and has a verified executor gets one immutable
	// proposal. This only records what could be done; it changes nothing.
	w.proposeInfrastructureRepairs(ctx, findings)

	// Repairs: only actions the policy marks automatic are executed, and only
	// after the smallest possible change.
	for _, f := range findings {
		d := reconcile.Decide(f.Code)
		if !d.Automatic || d.Action == reconcile.ActionNone || d.Action == reconcile.ActionResolveObservation {
			continue
		}
		if d.Action == reconcile.ActionRemoveTerminalContainer {
			run.RepairsAttempted++
			if ok := w.retireContainer(ctx, f); ok {
				run.RepairsVerified++
				_ = w.st.ResolveDriftVerified(ctx, f.Code, f.Resource)
			} else {
				run.RepairsFailed++
			}
			continue
		}
		if d.Action == reconcile.ActionRebuildRoute {
			run.RepairsAttempted++
			route := store.RouteState{Hostname: f.Resource, ProjectID: f.ProjectID, DeploymentID: f.DeploymentID}
			ok, err := w.rebuildRoute(ctx, route)
			if err != nil || !ok {
				run.RepairsFailed++
				id := ids[string(f.Code)+"\x00"+f.Resource]
				if id != 0 {
					_ = w.st.SetDriftStatus(ctx, id, string(reconcile.StatusVerificationFailed),
						"the route was changed but the resulting state did not verify")
				}
				w.log.Warn("reconcile: route repair did not verify", "hostname", f.Resource, "error", err)
				continue
			}
			run.RepairsVerified++
			if id := ids[string(f.Code)+"\x00"+f.Resource]; id != 0 {
				_ = w.st.ResolveDriftVerified(ctx, f.Code, f.Resource)
			}
		}
	}

	// Resolve drifts of codes this pass examined whose resource is no longer a
	// finding. This is verification by re-observation, not a cleanup.
	for _, code := range examinedFor(obs) {
		_ = w.st.ResolveVerifiedNotIn(ctx, code, byCode[code])
	}

	// Volume findings also feed the pass counters.
	for _, f := range findings {
		switch f.Code {
		case reconcile.VolumeMissing:
			run.VolumesMissing++
		case reconcile.VolumeOrphan:
			run.VolumesOrphan++
		case reconcile.VolumeMismatch:
			run.VolumesMismatch++
		}
	}
	run.VolumesChecked = len(obs.dbVolumes)

	counts, err := w.st.DriftCountsAll(ctx)
	if err == nil {
		run.DriftsOpen = counts.Open
		run.DriftsCritical = counts.Critical
		run.DriftsApproval = counts.Approval
		run.DriftsManual = counts.Manual
	} else {
		run.OK = false
		run.Error = "count drifts: " + err.Error()
	}

	run.FinishedAt = time.Now()
	run.DurationMS = int(run.FinishedAt.Sub(run.StartedAt).Milliseconds())
	if err := w.st.RecordReconcileRun(ctx, run); err != nil {
		w.log.Warn("record reconcile run", "error", err)
	}
	if run.DriftsCritical > 0 {
		w.log.Warn("reconcile found critical drift", "critical", run.DriftsCritical,
			"approval_required", run.DriftsApproval, "manual", run.DriftsManual)
	}
	return run
}

// examinedFor returns the codes whose absence from this pass is proof that the
// condition is gone. Image and network findings are only added when every
// container inspection succeeded; otherwise an unreadable container would be
// resolved as healthy.
func examinedFor(obs observation) []reconcile.Code {
	codes := append([]reconcile.Code{}, examinedCodes...)
	if obs.inspectionComplete {
		codes = append(codes, reconcile.ContainerWrongImage, reconcile.ContainerWrongNetwork)
	}
	if obs.stalledAndLeasesOK {
		codes = append(codes, reconcile.DeploymentStalled, reconcile.JobLeaseExpired)
	}
	return codes
}

// examinedCodes are the codes whose absence from a pass is proof that the
// condition is gone. A code is only listed here when the pass really observes
// the resource it describes.
var examinedCodes = []reconcile.Code{
	reconcile.ContainerMissing,
	reconcile.ContainerOrphan,
	reconcile.ContainerExited,
	reconcile.ContainerDuplicate,
	reconcile.VolumeMissing,
	reconcile.VolumeOrphan,
	reconcile.VolumeMismatch,
	reconcile.RouteStale,
	reconcile.RouteUnavailable,
	reconcile.NetworkMissing,
	reconcile.NetworkMismatch,
}

// observeInfrastructure reads the actual state. A Docker error is returned as
// an error instead of being treated as "everything disappeared".
func (w *Worker) observeInfrastructure(ctx context.Context) (observation, error) {
	var obs observation
	instance, err := w.st.InstanceID(ctx)
	if err != nil {
		return obs, err
	}
	obs.instance = instance
	if obs.containers, err = w.dk.ListContainers(ctx, map[string]string{"dockyard.managed": "true"}); err != nil {
		return obs, err
	}
	if obs.volumes, err = w.dk.ListVolumes(ctx, map[string]string{storage.LabelManaged: "true"}); err != nil {
		return obs, err
	}
	if obs.networks, err = w.dk.ListNetworks(ctx, map[string]string{"dockyard.managed": "true"}); err != nil {
		return obs, err
	}
	if obs.expectedNets, err = w.st.ExpectedProjectNetworks(ctx); err != nil {
		return obs, err
	}
	if obs.dbContainers, err = w.st.AllLiveContainers(ctx); err != nil {
		return obs, err
	}
	if obs.dbVolumes, err = w.st.AllManagedVolumes(ctx); err != nil {
		return obs, err
	}
	if obs.routes, err = w.st.AllRoutes(ctx); err != nil {
		return obs, err
	}
	obs.inspections, obs.inspectionComplete = w.inspectTracked(ctx, obs.containers, obs.dbContainers)
	idle := w.cfg.StallThreshold
	if idle <= 0 {
		idle = 5 * time.Minute
	}
	if obs.stalled, err = w.st.StalledDeploymentTargets(ctx, idle); err != nil {
		w.log.Warn("reconcile: read stalled deployments", "error", err)
	} else if obs.expiredLeases, err = w.st.ExpiredJobLeases(ctx); err != nil {
		w.log.Warn("reconcile: read expired job leases", "error", err)
	} else {
		obs.stalledAndLeasesOK = true
	}
	return obs, nil
}

// inspectTracked reads the immutable image id and network attachments of every
// tracked container that the engine still has. A failed inspection is recorded
// as incomplete evidence, not as a mismatch.
func (w *Worker) inspectTracked(ctx context.Context, summaries []docker.ContainerSummary, rows []store.ContainerView) (map[string]*docker.Inspection, bool) {
	present := make(map[string]bool, len(summaries))
	for _, s := range summaries {
		present[s.ID] = true
	}
	out := make(map[string]*docker.Inspection, len(rows))
	complete := true
	for _, c := range rows {
		if c.DockerID == "" || !present[c.DockerID] {
			continue
		}
		insp, err := w.dk.InspectContainer(ctx, c.DockerID)
		if err != nil {
			if !docker.IsNotFound(err) {
				complete = false
				w.log.Warn("reconcile: inspect tracked container", "container", c.Name, "error", err)
			}
			continue
		}
		out[c.DockerID] = insp
	}
	return out, complete
}

// compareInfrastructure produces findings only. It does not stop containers,
// rewrite routes or touch volumes.
func (w *Worker) compareInfrastructure(ctx context.Context, obs observation) []store.Finding {
	findings := []store.Finding{}
	byName := map[string]docker.ContainerSummary{}
	for _, c := range obs.containers {
		byName[observedContainerName(c)] = c
	}
	dbByName := map[string]store.ContainerView{}
	for _, c := range obs.dbContainers {
		dbByName[c.Name] = c
	}

	// Containers Docker has but the database does not claim.
	for name, dc := range byName {
		if _, ok := dbByName[name]; ok {
			continue
		}
		findings = append(findings, store.Finding{
			Code:     reconcile.ContainerOrphan,
			Resource: name,
			Detail: map[string]any{
				"docker_id": dc.ID, "docker_state": dc.State, "image": dc.Image,
				"detail": "no live container row owns this container; Dockyard will not remove it",
			},
		})
	}

	// Containers the database claims.
	seenDeployment := map[string]int{}
	for _, c := range obs.dbContainers {
		dockerC, present := byName[c.Name]
		st := state.State(c.DeploymentState)
		terminal := st == state.Failed || st == state.Superseded || st == state.Stopped || st == state.Cancelled
		if present {
			seenDeployment[c.DeploymentID]++
			if terminal {
				// A finished deployment should not keep a container. The removal
				// happens in the repair stage, not here.
				findings = append(findings, store.Finding{
					Code: reconcile.ContainerRetired, Resource: c.Name,
					ProjectID: c.ProjectID, DeploymentID: c.DeploymentID,
					Detail: map[string]any{"deployment_state": c.DeploymentState,
						"docker_state": dockerC.State, "docker_id": c.DockerID},
				})
				continue
			}
			if dockerC.State != "running" {
				findings = append(findings, store.Finding{
					Code: reconcile.ContainerExited, Resource: c.Name,
					ProjectID: c.ProjectID, DeploymentID: c.DeploymentID,
					Detail: map[string]any{"docker_state": dockerC.State, "deployment_state": c.DeploymentState},
				})
			}
			continue
		}
		// The container is absent. For a finished deployment that is the expected
		// outcome, and the row is retired. For a deployment that is still being
		// built or deployed, absence is normal. Only a RUNNING deployment with no
		// container is a real difference.
		if terminal {
			// The container is already gone; reconcile the row.
			_ = w.st.MarkContainerRemoved(ctx, c.ID, "deployment is "+c.DeploymentState)
			continue
		}
		switch st {
		case state.Running:
			findings = append(findings, store.Finding{
				Code: reconcile.ContainerMissing, Resource: c.Name,
				ProjectID: c.ProjectID, DeploymentID: c.DeploymentID,
				Detail: map[string]any{
					"docker_id": c.DockerID, "deployment_state": c.DeploymentState,
					"detail": "the deployment is RUNNING but its container is not on the engine",
				},
			})
		case state.Queued, state.Building, state.Starting, state.Deploying, state.Remediating:
			// A transitional deployment has no container yet or is replacing one.
			// This is expected and is not reported.
		}
	}

	// Several running containers for one active deployment.
	running := map[string][]string{}
	for _, c := range obs.containers {
		if c.State != "running" {
			continue
		}
		key := c.Labels["dockyard.project"] + "\x00" + c.Labels["dockyard.service"] + "\x00" + c.Labels["dockyard.deployment"]
		running[key] = append(running[key], observedContainerName(c))
	}
	for key, names := range running {
		if len(names) < 2 {
			continue
		}
		sort.Strings(names)
		parts := splitN(key, '\x00', 3)
		findings = append(findings, store.Finding{
			Code: reconcile.ContainerDuplicate, Resource: parts[0] + "/" + parts[1],
			ProjectID: parts[0], DeploymentID: parts[2],
			Detail: map[string]any{
				"containers": names, "count": len(names),
				"detail": "more than one running container claims this deployment; Dockyard will not choose one",
			},
		})
	}

	// Container identity and network attachment. Only a deployment that should
	// be serving is checked, so a container being replaced during a deployment
	// transition is not reported as wrong.
	serving := map[state.State]bool{
		state.Running: true, state.Deploying: true, state.HealthChecking: true,
		state.Starting: true, state.RollingBack: true,
	}
	for _, c := range obs.dbContainers {
		if !serving[state.State(c.DeploymentState)] {
			continue
		}
		insp := obs.inspections[c.DockerID]
		if insp == nil {
			continue
		}
		expectedImage := c.ServiceImageDigest
		if expectedImage == "" {
			expectedImage = c.ImageDigest
		}
		if expectedImage != "" && insp.Image != "" && insp.Image != expectedImage {
			findings = append(findings, store.Finding{
				Code: reconcile.ContainerWrongImage, Resource: c.Name,
				ProjectID: c.ProjectID, DeploymentID: c.DeploymentID,
				Detail: map[string]any{
					"service":           c.ServiceName,
					"expected_image_id": expectedImage,
					"observed_image_id": insp.Image,
					"reference":         insp.Config.Image,
					"detail":            "the container runs an image whose id is not the digest recorded for this deployment; Dockyard will not replace it automatically",
				},
			})
		}
		if c.NetworkName == "" {
			continue
		}
		ep, attached := insp.NetworkSettings.Networks[c.NetworkName]
		if !attached {
			observed := make([]string, 0, len(insp.NetworkSettings.Networks))
			for name := range insp.NetworkSettings.Networks {
				observed = append(observed, name)
			}
			sort.Strings(observed)
			findings = append(findings, store.Finding{
				Code: reconcile.ContainerWrongNetwork, Resource: c.Name,
				ProjectID: c.ProjectID, DeploymentID: c.DeploymentID,
				Detail: map[string]any{
					"service":           c.ServiceName,
					"expected_network":  c.NetworkName,
					"observed_networks": observed,
					"reason":            "missing_attachment",
					"detail":            "the container is not attached to the network its project owns",
				},
			})
			continue
		}
		var extra []string
		for name := range insp.NetworkSettings.Networks {
			if name != c.NetworkName {
				extra = append(extra, name)
			}
		}
		sort.Strings(extra)
		aliases := append([]string{}, ep.Aliases...)
		sort.Strings(aliases)
		missingAlias := c.ServiceName != "" && !containsString(aliases, c.ServiceName)
		if missingAlias || len(extra) > 0 {
			reason := "unexpected_attachment"
			if missingAlias {
				reason = "missing_alias"
			}
			findings = append(findings, store.Finding{
				Code: reconcile.ContainerWrongNetwork, Resource: c.Name,
				ProjectID: c.ProjectID, DeploymentID: c.DeploymentID,
				Detail: map[string]any{
					"service":             c.ServiceName,
					"expected_network":    c.NetworkName,
					"observed_aliases":    aliases,
					"expected_alias":      c.ServiceName,
					"unexpected_networks": extra,
					"reason":              reason,
					"detail":              "the network attachment does not give the service the DNS name it expects; Dockyard will not move it automatically",
				},
			})
		}
	}

	// Stalled deployments and expired job leases are desired-state findings read
	// from PostgreSQL with its own clock. A heartbeat that is still being
	// renewed excludes a deployment from the stalled set.
	for _, st := range obs.stalled {
		findings = append(findings, store.Finding{
			Code: reconcile.DeploymentStalled, Resource: st.ID,
			ProjectID: st.ProjectID, DeploymentID: st.ID,
			Detail: map[string]any{
				"state": st.State, "idle_seconds": st.IdleSeconds,
				"last_updated_at": st.UpdatedAt,
				"detail":          "the deployment has not changed state and no build lease is being renewed",
			},
		})
	}
	for _, l := range obs.expiredLeases {
		findings = append(findings, store.Finding{
			Code: reconcile.JobLeaseExpired, Resource: "job:" + strconv.FormatInt(l.JobID, 10),
			ProjectID: l.ProjectID, DeploymentID: l.DeploymentID,
			Detail: map[string]any{
				"job_id": l.JobID, "job_state": l.JobState, "deployment_state": l.DeployState,
				"leased_by": l.LeasedBy, "lease_expired_at": l.ExpiredAt,
				"detail": "the worker that holds this job stopped renewing the lease; recovery requeues or fails it",
			},
		})
	}

	// Volumes.
	volByName := map[string]docker.VolumeInfo{}
	observedVolumes := make([]string, 0, len(obs.volumes))
	for _, v := range obs.volumes {
		volByName[v.Name] = v
		observedVolumes = append(observedVolumes, v.Name)
	}
	known := map[string]bool{}
	for _, row := range obs.dbVolumes {
		known[row.DockerName] = true
		v, ok := volByName[row.DockerName]
		if !ok {
			findings = append(findings, store.Finding{
				Code: reconcile.VolumeMissing, Resource: row.DockerName, ProjectID: row.ProjectID,
				Detail: map[string]any{
					"volume_id": row.ID,
					"detail":    "the Docker volume that holds this data is not on the engine; no empty replacement was created",
				},
			})
			continue
		}
		if v.Labels[storage.LabelInstance] != obs.instance ||
			v.Labels[storage.LabelProject] != row.ProjectID ||
			v.Labels[storage.LabelVolume] != row.ID {
			findings = append(findings, store.Finding{
				Code: reconcile.VolumeMismatch, Resource: row.DockerName, ProjectID: row.ProjectID,
				Detail: map[string]any{
					"volume_id":      row.ID,
					"instance_label": v.Labels[storage.LabelInstance],
					"project_label":  v.Labels[storage.LabelProject],
					"volume_label":   v.Labels[storage.LabelVolume],
					"detail":         "the labels do not prove ownership by this row; Dockyard will not mount or remove it",
				},
			})
		}
	}
	for _, name := range observedVolumes {
		if known[name] {
			continue
		}
		findings = append(findings, store.Finding{
			Code: reconcile.VolumeOrphan, Resource: name,
			Detail: map[string]any{
				"labels": volByName[name].Labels,
				"detail": "a managed volume exists with no database row; it is reported, never removed automatically",
			},
		})
	}

	// Networks. Only the isolated network of a live application deployment is
	// expected; a finished application no longer expects one.
	netByName := map[string]docker.NetworkSummary{}
	for _, n := range obs.networks {
		netByName[n.Name] = n
	}
	for _, exp := range obs.expectedNets {
		n, ok := netByName[exp.Network]
		if !ok {
			findings = append(findings, store.Finding{
				Code: reconcile.NetworkMissing, Resource: exp.Network,
				ProjectID: exp.ProjectID, DeploymentID: exp.DeploymentID,
				Detail: map[string]any{
					"network": exp.Network, "project_slug": exp.Slug,
					"detail": "the isolated network of this project's application deployment is not on the engine",
				},
			})
			continue
		}
		if n.Labels["dockyard.managed"] != "true" || n.Labels["dockyard.project"] != exp.Slug {
			findings = append(findings, store.Finding{
				Code: reconcile.NetworkMismatch, Resource: exp.Network,
				ProjectID: exp.ProjectID, DeploymentID: exp.DeploymentID,
				Detail: map[string]any{
					"network_id": n.ID, "labels": n.Labels, "project_slug": exp.Slug,
					"detail": "the network is not labelled as owned by this project; Dockyard will not attach to it",
				},
			})
		}
	}

	// Routes.
	for _, r := range obs.routes {
		if r.DeploymentID == "" {
			// A route with no target is the normal state before the first
			// successful deployment. Reporting it as an outage was a false
			// positive; nothing is recorded and any old report is closed.
			_ = w.st.ResolveDriftVerified(ctx, reconcile.RouteUnavailable, r.Hostname)
			continue
		}
		live := (r.DeploymentState == string(state.Running) || r.DeploymentState == string(state.Deploying)) && r.HasContainer
		if live {
			continue
		}
		target, err := w.st.LiveDeployment(ctx, r.ProjectID)
		if err == nil && target.ID != "" {
			findings = append(findings, store.Finding{
				Code: reconcile.RouteStale, Resource: r.Hostname, ProjectID: r.ProjectID,
				DeploymentID: r.DeploymentID,
				Detail: map[string]any{
					"previous_deployment": r.DeploymentID, "previous_state": r.DeploymentState,
					"repair_to": target.ID,
					"detail":    "the route target is not serving; a RUNNING deployment with a live container exists",
				},
			})
			continue
		}
		findings = append(findings, store.Finding{
			Code: reconcile.RouteUnavailable, Resource: r.Hostname, ProjectID: r.ProjectID,
			DeploymentID: r.DeploymentID,
			Detail: map[string]any{
				"state":  r.DeploymentState,
				"detail": "the route target is not serving and the project has no verified live deployment",
			},
		})
	}
	return findings
}

// rebuildRoute is the only automatic repair with a state change. It re-reads
// the live deployment, changes one pointer, then re-observes the route to prove
// the intended outcome. A successful Docker or database call is not enough.
func (w *Worker) rebuildRoute(ctx context.Context, r store.RouteState) (bool, error) {
	if r.ProjectID == "" {
		return false, errors.New("route has no project")
	}
	target, err := w.st.LiveDeployment(ctx, r.ProjectID)
	if err != nil || target.ID == "" {
		return false, err
	}
	if err := w.st.SetRoute(ctx, r.ProjectID, r.Hostname, target.ID); err != nil {
		return false, err
	}
	rid, rerr := w.st.InsertRemediation(ctx, store.RemediationRow{
		DeploymentID: target.ID, Rule: "stale_route_rebuilt",
		IssueID: "stale_route:" + r.Hostname, Status: "verified", Automated: true,
		Reason: "the route pointed at a deployment that is not serving; it now points at the live deployment",
		Evidence: jsonBytes(map[string]any{
			"hostname": r.Hostname, "previous_deployment": r.DeploymentID, "repaired_to": target.ID,
		}),
		Verification: "the route resolves to a RUNNING deployment with a live container",
	})
	if rerr != nil {
		rid = 0
	}
	// Verify by reading the route back.
	routes, err := w.st.AllRoutes(ctx)
	if err != nil {
		return false, err
	}
	for _, x := range routes {
		if x.Hostname != r.Hostname {
			continue
		}
		if x.DeploymentID == target.ID && x.DeploymentState == string(state.Running) && x.HasContainer {
			if rid != 0 {
				_ = w.st.UpdateRemediation(ctx, rid, "verified", "", nil, "")
			}
			return true, nil
		}
		if rid != 0 {
			_ = w.st.UpdateRemediation(ctx, rid, "verification_failed",
				"the route was changed but the resulting state is not verified", nil, "")
		}
		return false, nil
	}
	return false, errors.New("route disappeared during repair")
}

// retireContainer removes a container whose deployment is already terminal.
// Ownership is proven by the database row and the name match; an unlabelled
// container is never a candidate.
func (w *Worker) retireContainer(ctx context.Context, f store.Finding) bool {
	// All three facts must agree: the name, the deployment id and the deployment
	// state. The database row is the owner; the label alone is not proof.
	dockerID, _ := f.Detail["docker_id"].(string)
	if dockerID == "" {
		return false
	}
	var view store.ContainerView
	found := false
	rows, err := w.st.AllLiveContainers(ctx)
	if err != nil {
		return false
	}
	for _, c := range rows {
		if c.Name == f.Resource && c.DeploymentID == f.DeploymentID {
			view, found = c, true
			break
		}
	}
	if !found {
		return false
	}
	w.stopStream(view.DeploymentID)
	if err := w.dk.StopContainer(ctx, dockerID, w.cfg.StopGracePeriod); err != nil && !docker.IsNotFound(err) {
		w.log.Warn("retire container: stop", "container", f.Resource, "error", err)
		return false
	}
	if err := w.dk.RemoveContainer(ctx, dockerID, true); err != nil && !docker.IsNotFound(err) {
		w.log.Warn("retire container: remove", "container", f.Resource, "error", err)
		return false
	}
	// Verify: the container must no longer exist.
	if _, err := w.dk.InspectContainer(ctx, dockerID); err == nil {
		return false
	} else if !docker.IsNotFound(err) {
		return false
	}
	_ = w.st.MarkContainerRemoved(ctx, view.ID, "deployment is "+view.DeploymentState)
	w.log.Info("retired container of finished deployment", "container", f.Resource, "state", view.DeploymentState)
	return true
}

func observedContainerName(c docker.ContainerSummary) string {
	if len(c.Names) == 0 {
		return c.ID[:12]
	}
	name := c.Names[0]
	for len(name) > 0 && name[0] == '/' {
		name = name[1:]
	}
	return name
}

func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func splitN(s string, sep byte, n int) []string {
	out := make([]string, 0, n)
	start := 0
	for i := 0; i < len(s) && len(out) < n-1; i++ {
		if s[i] == sep {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}
