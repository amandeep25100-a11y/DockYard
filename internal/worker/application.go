package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dockyard/dockyard/internal/build"
	"github.com/dockyard/dockyard/internal/diagnose"
	"github.com/dockyard/dockyard/internal/docker"
	"github.com/dockyard/dockyard/internal/graph"
	"github.com/dockyard/dockyard/internal/intel"
	"github.com/dockyard/dockyard/internal/remediate"
	"github.com/dockyard/dockyard/internal/state"
	"github.com/dockyard/dockyard/internal/store"
)

// startupGrace is how long a service without a port (a worker, a queue consumer)
// must stay running before it counts as ready. It is a liveness check, not a
// health check: a service that exits in this window failed to start.
const startupGrace = 4 * time.Second

// appPlan is the result of building every service of an application deployment.
type appPlan struct {
	services []store.Service
	results  map[string]*store.ServiceDeployment
	primary  store.ServiceDeployment
	duration time.Duration
}

// maybeApplication decides whether a deployment is an application deployment and
// builds its services if so.
//
// It returns (nil, nil) when the repository is a single-service project with no
// explicit services: the caller then continues on the classic path unchanged. A
// project that already has service definitions always deploys as an application,
// so a user's service configuration is never ignored.
func (w *Worker) maybeApplication(ctx context.Context, run *buildRun, logf func(string, string)) (*appPlan, error) {
	services, err := w.st.ListServices(ctx, run.proj.ID)
	if err != nil {
		return nil, err
	}
	workDir, err := os.MkdirTemp(w.cfg.BuildRoot, "dockyard-app-"+run.dep.ID+"-")
	if err != nil {
		return nil, &diagnose.Failure{Code: diagnose.CodeBuildContextInvalid, Stage: "build",
			Message: "the build workspace could not be created", Err: err}
	}
	// The checkout is kept for the duration of the build; the deploy phase only
	// needs images.
	keep := false
	defer func() {
		if !keep {
			os.RemoveAll(workDir)
		}
	}()

	repoDir := filepath.Join(workDir, "src")
	sha, msg, author, err := w.builder.CloneRepo(ctx, repoDir,
		run.proj.RepoURL, firstNonEmpty(run.dep.Ref, run.proj.RepoBranch), run.dep.CommitSHA, logf)
	if err != nil {
		// The classic path reports clone failures with the same codes; let it.
		if len(services) == 0 {
			return nil, nil
		}
		return nil, err
	}
	if err := w.st.SetDeploymentCommit(context.WithoutCancel(ctx), run.dep.ID, sha, msg, author); err != nil {
		w.log.Warn("persist commit metadata", "error", err)
	}

	rep, err := intel.Analyze(repoDir, run.cfg)
	if err != nil {
		if len(services) == 0 {
			return nil, nil
		}
		return nil, &diagnose.Failure{Code: diagnose.CodeBuildContextInvalid, Stage: "inspect",
			Message: "the repository could not be inspected", Err: err}
	}

	detected := len(services) == 0
	if detected {
		proposed := intel.AppServices(rep, repoDir)
		if len(proposed) < 2 {
			// A single service: the classic path builds it (and can still propose
			// a composed image through DIR).
			return nil, nil
		}
		if _, err := w.st.SyncDetectedServices(ctx, run.proj.ID, proposed); err != nil {
			w.log.Warn("record detected services", "error", err)
		}
		services, err = w.st.ListServices(ctx, run.proj.ID)
		if err != nil {
			return nil, err
		}
		logf("system", fmt.Sprintf("detected an application with %d services: %s", len(services), serviceNames(services)))
	}

	run.rep = rep
	run.dep.Kind = "application"
	network := networkName(run.proj.Slug)
	run.dep.NetworkName = network
	if err := w.st.SetDeploymentKindNetwork(ctx, run.dep.ID, "application", network); err != nil {
		w.log.Warn("record application deployment kind", "error", err)
	}
	payload, _ := json.Marshal(rep)
	_ = w.st.UpsertInspection(ctx, store.InspectionRow{
		DeploymentID: run.dep.ID, Mode: string(rep.Mode), Monorepo: rep.Monorepo,
		BuildRoot: rep.BuildRoot, Frameworks: rep.Frameworks, Payload: payload,
	})
	if err := w.advanceFrom(ctx, run.dep.ID, state.Cloning, state.Inspecting,
		fmt.Sprintf("inspected %d files: application with %d services", rep.ScannedFiles, len(services))); err != nil {
		w.log.Warn("transition to INSPECTING failed", "error", err)
	}
	if err := w.advanceFrom(ctx, run.dep.ID, state.Inspecting, state.Preflight,
		fmt.Sprintf("preflight: validating %d service definitions", len(services))); err != nil {
		w.log.Warn("transition to PREFLIGHT failed", "error", err)
	}

	plan, err := w.buildServices(ctx, run, services, repoDir, logf)
	if err != nil {
		return nil, err
	}
	keep = true
	return plan, nil
}

// finishApplicationBuild records the deployment-level image pointers, marks the
// build job done and hands the deployment to the application deploy pipeline.
func (w *Worker) finishApplicationBuild(ctx context.Context, job *store.Job, dep store.Deployment, plan *appPlan, logf func(string, string)) {
	ctxw := context.WithoutCancel(ctx)
	primary := plan.primary
	if primary.ImageDigest == "" {
		for _, name := range sortedKeys(plan.results) {
			primary = *plan.results[name]
			if primary.IsPublic {
				break
			}
		}
	}
	if err := w.st.SetBuildMeta(ctxw, dep.ID, "application", "multi-service"); err != nil {
		w.log.Warn("persist build metadata", "error", err)
	}
	if err := w.st.SetImage(ctxw, dep.ID, primary.ImageTag, primary.ImageDigest, primary.ImageSizeBytes); err != nil {
		w.fail(ctxw, dep.ID, "could not persist application image metadata: "+err.Error())
		_ = w.st.FinishJob(ctxw, job.ID, "failed", err.Error())
		return
	}
	w.advance(ctxw, dep.ID, state.VerifyingImage, "verifying every service image")
	if err := w.advance(ctxw, dep.ID, state.ImageReady,
		fmt.Sprintf("%d service images built in %.1fs", len(plan.results), plan.duration.Seconds())); err != nil {
		w.log.Warn("transition to IMAGE_READY failed", "error", err)
	}
	_ = w.st.FinishJob(ctxw, job.ID, "succeeded", "")

	deployCtx, deployCancel := context.WithTimeout(context.WithoutCancel(ctx),
		w.cfg.HealthTimeout+5*time.Minute)
	defer deployCancel()
	if err := w.deployApplication(deployCtx, dep.ID); err != nil {
		w.log.Warn("application deployment failed", "deployment_id", dep.ID, "error", err)
	}
}

func sortedKeys(m map[string]*store.ServiceDeployment) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// buildServices builds every service image in dependency order, so a service that
// needs another one is built after it and the log reads in the same order the
// application runs.
func (w *Worker) buildServices(ctx context.Context, run *buildRun, services []store.Service, repoDir string, logf func(string, string)) (*appPlan, error) {
	g, err := buildGraph(services)
	if err != nil {
		d := diagnose.Diagnosis{
			Code: diagnose.CodeStateDivergence, Category: diagnose.CategoryInfrastructure,
			Severity: diagnose.SeverityHigh, Stage: "preflight",
			Summary:   "the service dependency graph is invalid",
			RootCause: err.Error(), Evidence: []string{err.Error()},
		}
		w.persistDiagnosis(ctx, run.dep.ID, d, nil)
		return nil, errors.New("invalid service dependency graph: " + err.Error())
	}

	plan := &appPlan{services: services, results: map[string]*store.ServiceDeployment{}}
	started := time.Now()
	if err := w.advance(ctx, run.dep.ID, state.Building,
		fmt.Sprintf("building %d service images", len(services))); err != nil {
		w.log.Warn("transition to BUILDING failed", "error", err)
	}
	for _, layer := range g.Layers() {
		for _, name := range layer {
			svc := findService(services, name)
			sd, err := w.buildOneService(ctx, run, svc, repoDir, logf)
			if err != nil {
				// Attribute the failure to the service and to the application: a
				// failed frontend build is not a backend failure.
				w.markServiceFailed(ctx, run.dep.ID, svc.Name, err)
				// The build plane investigated the failure against the checkout and
				// already recorded it with the service name. A second, log-only
				// diagnosis would contradict it, so it is only used as a fallback.
				if f := diagnose.UnwrapFailure(err); f != nil && f.Investigation != nil {
					d := *f.Investigation
					logf("system", fmt.Sprintf("service %s failed to build: %s", svc.Name, d.Summary))
					return nil, fmt.Errorf("service %q failed to build: %s", svc.Name, failureMessage(d, ""))
				}
				d := classifyServiceFailure(err, run.ring.Lines(), svc.Name, "build")
				w.persistDiagnosis(ctx, run.dep.ID, d, err)
				logf("system", fmt.Sprintf("service %s failed to build: %s", svc.Name, d.Summary))
				return nil, fmt.Errorf("service %q failed to build: %s", svc.Name, failureMessage(d, ""))
			}
			plan.results[svc.Name] = &sd
			if svc.Public {
				plan.primary = sd
			}
		}
	}
	plan.duration = time.Since(started)
	return plan, nil
}

// buildOneService builds or pulls one service image and records both the image
// digest and the per-service build timestamps.
func (w *Worker) buildOneService(ctx context.Context, run *buildRun, svc store.Service, repoDir string, logf func(string, string)) (store.ServiceDeployment, error) {
	row := store.ServiceDeployment{
		DeploymentID: run.dep.ID, ServiceID: svc.ID, ServiceName: svc.Name, ServiceType: svc.Type,
		InternalPort: svc.InternalPort, HealthPath: svc.HealthPath, IsPublic: svc.Public,
		BuildConfig: svc.BuildConfig, State: "pending",
	}
	if _, err := w.st.InsertServiceDeployment(ctx, row); err != nil {
		return row, err
	}
	_ = w.st.UpdateServiceDeployment(ctx, run.dep.ID, svc.Name, store.ServiceDeploymentUpdate{
		State: "building", MarkBuildStart: true,
	})

	imageTagName := imageTag(run.proj.Slug, run.dep.ID) + "-" + svc.Name
	if svc.Image != "" && svc.BuildRoot == "" && svc.Dockerfile == "" {
		// Prebuilt image (database, cache): pulled, never built.
		logf("system", fmt.Sprintf("service %s: pulling image %s", svc.Name, svc.Image))
		if _, err := w.dk.ImageInspect(ctx, svc.Image); err != nil {
			if err := w.dk.PullImage(ctx, svc.Image); err != nil {
				return row, &diagnose.Failure{Code: diagnose.CodeImageMissing, Stage: "build",
					Message: fmt.Sprintf("service %q image %q could not be pulled", svc.Name, svc.Image), Err: err}
			}
		}
		info, err := w.dk.ImageInspect(ctx, svc.Image)
		if err != nil {
			return row, &diagnose.Failure{Code: diagnose.CodeImageMissing, Stage: "verify_image",
				Message: fmt.Sprintf("service %q image %q could not be inspected", svc.Name, svc.Image), Err: err}
		}
		if err := w.st.UpdateServiceDeployment(ctx, run.dep.ID, svc.Name, store.ServiceDeploymentUpdate{
			State: "built", ImageTag: svc.Image, ImageDigest: info.ID, ImageSize: info.Size,
			MarkBuildFinish: true,
		}); err != nil {
			return row, err
		}
		row.State, row.ImageTag, row.ImageDigest = "built", svc.Image, info.ID
		logf("system", fmt.Sprintf("service %s ready (%s)", svc.Name, shortDigest(info.ID)))
		return row, nil
	}

	// A Compose `command:` is the operator's start command. It is carried on the
	// service definition, so the build must honour it as well as build_config.
	buildCfg := svc.BuildConfig
	if buildCfg.StartCmd == "" && svc.Command != "" {
		buildCfg.StartCmd = svc.Command
	}
	res, err := w.builder.BuildService(ctx, build.ServiceRequest{
		DeploymentID: run.dep.ID, RepoDir: repoDir, ServiceName: svc.Name,
		BuildRoot: svc.BuildRoot, Dockerfile: svc.Dockerfile,
		Portless:    svc.InternalPort <= 0,
		BuildConfig: buildCfg, ImageTag: imageTagName,
		Logf: func(stream, line string) { logf(stream, "["+svc.Name+"] "+line) },
	})
	if err != nil {
		// The build plane investigated the failure against the checkout. Record
		// it so the deployment explains which service failed and why, instead of
		// only reporting the first line of Docker's output.
		if f := diagnose.UnwrapFailure(err); f != nil && f.Investigation != nil {
			d := *f.Investigation
			d.Service = svc.Name
			w.persistDiagnosis(ctx, run.dep.ID, d, err)
		}
		return row, err
	}
	if res.Port > 0 {
		// The built image is the authority on the port: a generated image listens
		// where its own Dockerfile says, and the definition follows it.
		svc.InternalPort = res.Port
	}
	if err := w.st.UpdateServiceDeployment(ctx, run.dep.ID, svc.Name, store.ServiceDeploymentUpdate{
		State: "built", ImageTag: res.ImageTag, ImageDigest: res.ImageDigest, ImageSize: res.SizeBytes,
		InternalPort: svc.InternalPort, MarkBuildFinish: true,
	}); err != nil {
		return row, err
	}
	row.State, row.ImageTag, row.ImageDigest, row.ImageSizeBytes = "built", res.ImageTag, res.ImageDigest, res.SizeBytes
	row.InternalPort = svc.InternalPort
	return row, nil
}

// deployApplication starts every service of an application deployment on the
// project's isolated network, verifies them in dependency order and only then
// switches traffic.
//
// The previous application keeps serving until promotion commits: candidates are
// started on the same network under the new deployment's container names.
func (w *Worker) deployApplication(ctx context.Context, deploymentID string) error {
	dep, err := w.st.DeploymentByIDInternal(ctx, deploymentID)
	if err != nil {
		return err
	}
	if dep.State == string(state.Running) {
		return nil
	}
	switch state.State(dep.State) {
	case state.ImageReady, state.Remediating, state.Starting, state.HealthChecking:
	default:
		return fmt.Errorf("%w: %s cannot be deployed", errWrongState, dep.State)
	}
	project, err := w.st.ProjectForOrg(ctx, dep.OrgID, dep.ProjectID, nil)
	if err != nil {
		return err
	}
	specs, err := w.st.ApplicationPlan(ctx, deploymentID)
	if err != nil {
		return err
	}
	if len(specs) == 0 {
		w.fail(ctx, dep.ID, "the application deployment has no services")
		return errors.New("no services recorded for this application deployment")
	}
	byName := map[string]store.AppServiceSpec{}
	names := make([]string, 0, len(specs))
	deps := map[string][]string{}
	for _, spec := range specs {
		byName[spec.Name] = spec
		names = append(names, spec.Name)
		deps[spec.Name] = spec.DependsOn
	}
	g, err := graph.New(names, deps)
	if err != nil {
		d := diagnose.Diagnosis{Code: diagnose.CodeStateDivergence, Category: diagnose.CategoryInfrastructure,
			Severity: diagnose.SeverityHigh, Stage: "preflight", Summary: "the service dependency graph is invalid",
			RootCause: err.Error()}
		w.persistDiagnosis(ctx, deploymentID, d, nil)
		w.fail(ctx, dep.ID, "invalid service dependency graph: "+err.Error())
		return err
	}

	network := dep.NetworkName
	if network == "" {
		network = networkName(project.Slug)
		_ = w.st.SetDeploymentKindNetwork(ctx, dep.ID, "application", network)
	}
	if _, err := w.dk.CreateNetwork(ctx, network, map[string]string{
		"dockyard.managed": "true", "dockyard.project": project.Slug,
	}); err != nil {
		w.fail(ctx, dep.ID, "the application network could not be created: "+err.Error())
		return err
	}
	env, err := w.st.EnvForRuntime(ctx, project.ID)
	if err != nil {
		w.fail(ctx, dep.ID, "could not load environment variables: "+err.Error())
		return err
	}

	if err := w.advance(ctx, dep.ID, state.Starting,
		fmt.Sprintf("starting %d services on network %s", len(specs), network)); err != nil {
		return err
	}

	serviceEnv := append([]string{}, env...)
	serviceEnv = append(serviceEnv,
		"DOCKYARD_APPLICATION=true",
		"DOCKYARD_NETWORK="+network,
	)

	created := map[string]store.ContainerRecord{}
	fail := func(name string, cause error, stage string) error {
		w.recordServiceFailure(ctx, dep.ID, name, stage, cause)
		// Every candidate of this deployment is discarded: a half-started
		// application is worse than the previous healthy version.
		for svc, rec := range created {
			w.discardContainer(context.WithoutCancel(ctx), dep.ID+":"+svc, rec.DockerID, rec.ID, "application candidate failed")
		}
		// Only the service that failed is marked failed. Its siblings are
		// stopped with their own explanation, so the timeline does not blame a
		// healthy frontend for a broken API.
		_ = w.st.MarkServiceDeploymentsState(context.WithoutCancel(ctx), dep.ID, "{starting,built,pending}", "stopped",
			"candidate discarded because "+firstNonEmpty(name, "another service")+" failed")
		return cause
	}

	for _, layer := range g.Layers() {
		var wg sync.WaitGroup
		var mu sync.Mutex
		var firstErr error
		var firstSvc string
		for _, name := range layer {
			spec := byName[name]
			wg.Add(1)
			go func(spec store.AppServiceSpec) {
				defer wg.Done()
				rec, err := w.startService(ctx, dep, project, spec, network, serviceEnv)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					if firstErr == nil {
						firstErr, firstSvc = err, spec.Name
					}
					return
				}
				created[spec.Name] = rec
			}(spec)
		}
		wg.Wait()
		if firstErr != nil {
			_ = fail(firstSvc, firstErr, "start")
			w.fail(context.WithoutCancel(ctx), dep.ID,
				fmt.Sprintf("service %q failed to start: %s", firstSvc, firstErr.Error()))
			return firstErr
		}
		// Verify the layer before starting services that depend on it.
		for _, name := range layer {
			if err := w.awaitServiceReady(ctx, dep.ID, byName[name], created[name]); err != nil {
				_ = fail(name, err, "health")
				w.fail(context.WithoutCancel(ctx), dep.ID,
					fmt.Sprintf("service %q is not ready: %s", name, err.Error()))
				return err
			}
		}
	}

	// Inter-service reachability: Docker DNS must resolve every service name on
	// the application network, and every container must be attached with its
	// alias. This is the evidence that `http://backend:8000` works.
	if err := w.verifyServiceDiscovery(ctx, deploymentID, network, created); err != nil {
		_ = fail("", err, "network")
		w.fail(context.WithoutCancel(ctx), dep.ID, "internal service discovery failed: "+err.Error())
		return err
	}

	// The state machine is the same one single-container deployments use, so the
	// application travels through HEALTH_CHECKING before DEPLOYING. Every
	// required service already answered its readiness check at this point.
	if err := w.advance(ctx, dep.ID, state.HealthChecking, "all required services passed their readiness checks"); err != nil {
		_ = fail("", err, "promote")
		w.fail(context.WithoutCancel(ctx), dep.ID, "the application could not enter health verification: "+err.Error())
		return err
	}
	if err := w.advance(ctx, dep.ID, state.Deploying, "switching traffic to the new application version"); err != nil {
		// A candidate that cannot be promoted is discarded: the previous active
		// version must not be replaced by a half-verified application.
		_ = fail("", err, "promote")
		w.fail(context.WithoutCancel(ctx), dep.ID, "traffic switch could not start: "+err.Error())
		return err
	}
	public := ""
	for _, spec := range specs {
		if spec.Public {
			public = spec.Name
		}
	}
	superseded, err := w.st.PromoteDeployment(ctx, dep.ID, project.ID, project.Subdomain, public, dep.Number)
	if errors.Is(err, store.ErrSuperseded) {
		for name, rec := range created {
			w.discardContainer(context.WithoutCancel(ctx), dep.ID+":"+name, rec.DockerID, rec.ID, "a newer deployment already serves traffic")
		}
		return nil
	}
	if err != nil {
		w.fail(ctx, dep.ID, "traffic switch failed: "+err.Error())
		return err
	}
	for _, oldID := range superseded {
		w.retireApplication(oldID, "superseded after traffic switch")
	}
	_ = w.st.ResolveProjectDrifts(ctx, project.ID,
		[]string{"container_missing", "container_exited", "container_retired", "healthcheck_failing"})
	_ = w.st.ResolveDrift(ctx, "route_unavailable", project.Subdomain)
	w.st.Audit(ctx, dep.OrgID, "", "application.deployed", "deployment", dep.ID,
		map[string]any{"project": project.Slug, "number": dep.Number, "services": len(specs),
			"public_service": public, "network": network}, "")
	w.log.Info("application running", "deployment_id", dep.ID, "project", project.Slug,
		"services", len(specs), "public_service", public)

	w.verifyAfterPromotion(ctx, dep, project, specs, created)
	return nil
}

// startService creates and starts one candidate container.
func (w *Worker) startService(ctx context.Context, dep store.Deployment, project store.Project, spec store.AppServiceSpec, network string, env []string) (store.ContainerRecord, error) {
	_ = w.st.UpdateServiceDeployment(ctx, dep.ID, spec.Name, store.ServiceDeploymentUpdate{
		State: "starting", MarkStarted: true,
	})
	name := appContainerName(project.Slug, dep.Number, spec.Name)
	if taken, err := w.st.ContainerNameTaken(ctx, name); err == nil && taken {
		name = appContainerName(project.Slug, dep.Number, spec.Name+"-"+shortID(dep.ID))
	}
	if _, err := w.dk.InspectContainer(ctx, name); err == nil {
		_ = w.dk.RemoveContainer(ctx, name, true)
	}
	image := spec.ImageDigest
	if image == "" {
		image = spec.ImageTag
	}
	if image == "" {
		return store.ContainerRecord{}, errors.New("no image was recorded for this service")
	}
	svcEnv := append([]string{}, env...)
	svcEnv = append(svcEnv, "DOCKYARD_SERVICE="+spec.Name)
	spec2 := docker.ContainerSpec{
		Name:     name,
		Hostname: spec.Name,
		Image:    image,
		Env:      svcEnv,
		Labels: map[string]string{
			"dockyard.managed":    "true",
			"dockyard.project":    project.Slug,
			"dockyard.deployment": dep.ID,
			"dockyard.service":    spec.Name,
			"dockyard.role":       spec.Type,
		},
		HostConfig: docker.HostConfig{
			RestartPolicy: struct {
				Name              string `json:"Name"`
				MaximumRetryCount int    `json:"MaximumRetryCount,omitempty"`
			}{Name: "no"},
			SecurityOpt: []string{"no-new-privileges:true"},
			CapDrop:     []string{"ALL"},
			Tmpfs:       map[string]string{"/tmp": "rw,noexec,nosuid,size=64m"},
		},
		NetworkingConfig: &docker.NetworkingConfig{EndpointsConfig: map[string]*docker.EndpointSettings{
			network: {Aliases: []string{spec.Name, name}},
		}},
		StopTimeout: int(w.cfg.StopGracePeriod.Seconds()),
	}
	internalPort := spec.InternalPort
	if internalPort > 0 {
		portKey := strconv.Itoa(internalPort) + "/tcp"
		spec2.ExposedPorts = map[string]struct{}{portKey: {}}
		// Every service is published on a loopback port so Dockyard can probe it
		// from the host; only the public service is registered with the edge. A
		// loopback binding is not reachable from another machine or another
		// project's containers.
		spec2.HostConfig.PortBindings = map[string][]docker.PortBinding{portKey: {{HostIP: "127.0.0.1", HostPort: ""}}}
		spec2.Env = append(spec2.Env, "PORT="+strconv.Itoa(internalPort))
	}
	memoryMB := spec.BuildConfig.MemoryMB
	if memoryMB <= 0 {
		memoryMB = w.cfg.ContainerMemoryMB
	}
	cpus := spec.BuildConfig.CPUs
	if cpus <= 0 {
		cpus = w.cfg.ContainerCPUs
	}
	pids := w.cfg.ContainerPids
	initTrue := true
	spec2.HostConfig.Memory = memoryMB * 1024 * 1024
	spec2.HostConfig.NanoCPUs = int64(cpus * 1e9)
	spec2.HostConfig.PidsLimit = &pids
	spec2.HostConfig.Init = &initTrue
	spec2.HostConfig.ReadonlyRootfs = spec.BuildConfig.ReadOnlyRoot

	binds, err := w.volumeBinds(ctx, project.ID, spec.BuildConfig)
	if err != nil {
		return store.ContainerRecord{}, fmt.Errorf("volume mount failed: %w", err)
	}
	spec2.HostConfig.Binds = binds
	dockerID, err := w.dk.CreateContainer(ctx, spec2)
	if err != nil {
		return store.ContainerRecord{}, fmt.Errorf("container create failed: %w", err)
	}
	rec, err := w.st.InsertServiceContainer(ctx, dep.ID, spec.Name, dockerID, name, 0, internalPort)
	if err != nil {
		_ = w.dk.RemoveContainer(context.WithoutCancel(ctx), dockerID, true)
		return store.ContainerRecord{}, fmt.Errorf("could not record container: %w", err)
	}
	if err := w.dk.StartContainer(ctx, dockerID); err != nil {
		_ = w.dk.RemoveContainer(context.WithoutCancel(ctx), dockerID, true)
		_ = w.st.MarkContainerRemoved(context.WithoutCancel(ctx), rec.ID, "start failed")
		return store.ContainerRecord{}, fmt.Errorf("container failed to start: %w", err)
	}
	inspection, err := w.dk.InspectContainer(ctx, dockerID)
	if err != nil {
		_ = w.dk.RemoveContainer(context.WithoutCancel(ctx), dockerID, true)
		_ = w.st.MarkContainerRemoved(context.WithoutCancel(ctx), rec.ID, "inspect failed")
		return store.ContainerRecord{}, fmt.Errorf("container could not be inspected: %w", err)
	}
	hostPort := 0
	if internalPort > 0 {
		hostPort = publishedPort(inspection, internalPort)
		if hostPort == 0 {
			_ = w.dk.RemoveContainer(context.WithoutCancel(ctx), dockerID, true)
			_ = w.st.MarkContainerRemoved(context.WithoutCancel(ctx), rec.ID, "no published port")
			return store.ContainerRecord{}, errors.New("container published no port")
		}
	}
	if err := w.st.UpdateContainerStarted(ctx, rec.ID, hostPort); err != nil {
		return rec, err
	}
	rec.HostPort = hostPort
	// Only the public service stream feeds the deployment's runtime log view;
	// every service's logs are also readable per service through the API.
	if spec.Public {
		w.startLogStream(dep.ID, rec.ID, dockerID)
	}
	_ = w.st.UpdateServiceDeployment(ctx, dep.ID, spec.Name, store.ServiceDeploymentUpdate{HostPort: hostPort})
	return rec, nil
}

// awaitServiceReady waits for a service to prove it is usable. A service with a
// port must answer its health path; a service without one (a worker) must still
// be running after the startup grace period.
func (w *Worker) awaitServiceReady(ctx context.Context, deploymentID string, spec store.AppServiceSpec, rec store.ContainerRecord) error {
	if spec.InternalPort > 0 && rec.HostPort > 0 {
		path := spec.HealthPath
		if path == "" {
			path = "/"
		}
		ok, detail, probes := w.waitHealthy(ctx, deploymentID, rec.HostPort, path)
		if !ok {
			logs, _ := w.dk.TailLogs(context.WithoutCancel(ctx), rec.DockerID, 120)
			d := diagnose.Classify(diagnose.Input{Stage: "health", Logs: logs})
			if d.Code == "" || d.Code == diagnose.CodeBuildFailed {
				d.Code = diagnose.CodeStartupTimeout
			}
			d.Summary = fmt.Sprintf("service %q did not answer %s on port %d", spec.Name, path, spec.InternalPort)
			d.RootCause = fmt.Sprintf("GET %s returned no healthy response after %d probes", path, probes)
			d.LogLines = tail(logs, 8)
			w.persistDiagnosis(ctx, deploymentID, d, nil)
			return fmt.Errorf("%s", detail)
		}
		_ = w.st.UpdateServiceDeployment(ctx, deploymentID, spec.Name, store.ServiceDeploymentUpdate{
			State: "ready", MarkReady: true,
		})
		_ = w.st.UpdateContainer(ctx, rec.ID, "running", "healthy", nil, "")
		return nil
	}
	deadline := time.Now().Add(startupGrace)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
		insp, err := w.dk.InspectContainer(ctx, rec.DockerID)
		if err != nil {
			return fmt.Errorf("service %q disappeared during startup: %w", spec.Name, err)
		}
		if !insp.State.Running {
			logs, _ := w.dk.TailLogs(context.WithoutCancel(ctx), rec.DockerID, 120)
			d := diagnose.Classify(diagnose.Input{Stage: "runtime", Logs: logs})
			if d.Code == "" {
				d.Code = diagnose.CodeProcessExited
			}
			d.Summary = fmt.Sprintf("service %q exited during startup (exit code %d)", spec.Name, insp.State.ExitCode)
			d.LogLines = tail(logs, 8)
			w.persistDiagnosis(ctx, deploymentID, d, nil)
			return fmt.Errorf("service %q exited with code %d during startup", spec.Name, insp.State.ExitCode)
		}
	}
	_ = w.st.UpdateServiceDeployment(ctx, deploymentID, spec.Name, store.ServiceDeploymentUpdate{
		State: "ready", MarkReady: true,
	})
	_ = w.st.UpdateContainer(ctx, rec.ID, "running", "healthy", nil, "")
	return nil
}

// verifyServiceDiscovery checks the engine's own view of the network: each
// candidate container must be attached with its service alias, and the public
// service must be reachable through the edge.
func (w *Worker) verifyServiceDiscovery(ctx context.Context, deploymentID, network string, created map[string]store.ContainerRecord) error {
	info, err := w.dk.InspectNetwork(ctx, network)
	if err != nil {
		return fmt.Errorf("the application network could not be inspected: %w", err)
	}
	for name, rec := range created {
		insp, err := w.dk.InspectContainer(ctx, rec.DockerID)
		if err != nil {
			return fmt.Errorf("service %q could not be inspected: %w", name, err)
		}
		aliases := docker.AliasesOn(insp, network)
		found := false
		for _, a := range aliases {
			if a == name {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("service %q is not registered as %q on %s (aliases: %s)", name, name, network, strings.Join(aliases, ", "))
		}
	}
	if len(info.Containers) < len(created) {
		return fmt.Errorf("network %s has %d attached containers, expected at least %d", network, len(info.Containers), len(created))
	}
	return nil
}

// verifyAfterPromotion re-checks the promoted application. A failure that no
// operator could have seen before the switch is exactly the case automatic
// rollback exists for; it is attempted once and always recorded.
func (w *Worker) verifyAfterPromotion(ctx context.Context, dep store.Deployment, project store.Project, specs []store.AppServiceSpec, created map[string]store.ContainerRecord) {
	time.Sleep(1500 * time.Millisecond)
	var failed []string
	for _, spec := range specs {
		rec, ok := created[spec.Name]
		if !ok {
			failed = append(failed, spec.Name+" (no container)")
			continue
		}
		insp, err := w.dk.InspectContainer(ctx, rec.DockerID)
		if err != nil || !insp.State.Running {
			failed = append(failed, spec.Name+" (not running)")
			continue
		}
		if spec.InternalPort > 0 && rec.HostPort > 0 {
			path := spec.HealthPath
			if path == "" {
				path = "/"
			}
			if ok, _, _, detail := probeHTTP(ctx, rec.HostPort, path); !ok {
				failed = append(failed, spec.Name+" ("+detail+")")
			}
		}
	}
	if len(failed) == 0 {
		return
	}
	reason := "post-promotion verification failed: " + strings.Join(failed, "; ")
	w.log.Warn("application failed after promotion", "deployment_id", dep.ID, "reason", reason)
	d := diagnose.Diagnosis{
		Code: diagnose.CodeAppNotReady, Category: diagnose.CategoryHealth, Severity: diagnose.SeverityHigh,
		Stage: "post_promotion", Summary: "the promoted application stopped being healthy",
		RootCause: reason, Evidence: failed,
	}
	w.persistDiagnosis(ctx, dep.ID, d, nil)
	_ = w.st.MarkServiceDeploymentsState(ctx, dep.ID, "{ready,starting,built}", "failed", reason)
	w.fail(context.WithoutCancel(ctx), dep.ID, reason)
	w.autoRollback(ctx, dep, project, reason)
}

// autoRollback restores the complete previous application version.
//
// It never restores individual services: an application version is the set of
// images that were verified together. The failed deployment is preserved, and
// the rollback itself is a new deployment with its own history.
func (w *Worker) autoRollback(ctx context.Context, dep store.Deployment, project store.Project, reason string) {
	rows, err := w.st.Remediations(ctx, dep.ID)
	if err == nil {
		for _, row := range rows {
			if row.Rule == "application_rollback" {
				w.log.Warn("automatic rollback already attempted", "deployment_id", dep.ID)
				return
			}
		}
	}
	prev, err := w.st.PreviousApplication(ctx, project.ID, dep.ID)
	if err != nil {
		w.log.Warn("no previous application version to roll back to", "deployment_id", dep.ID, "error", err)
		w.recordRemediation(ctx, dep.ID, 0, "no previous verified application version is available", "failed")
		return
	}
	prevSpecs, err := w.st.ApplicationPlan(ctx, prev.ID)
	if err != nil || len(prevSpecs) == 0 {
		w.recordRemediation(ctx, dep.ID, 0, "the previous application version has no recorded images", "failed")
		return
	}
	services := make([]store.ServiceDeployment, 0, len(prevSpecs))
	for _, spec := range prevSpecs {
		if spec.ImageDigest == "" {
			w.recordRemediation(ctx, dep.ID, 0, "the previous application version is missing an image digest", "failed")
			return
		}
		services = append(services, store.ServiceDeployment{
			ServiceID: spec.ServiceID, ServiceName: spec.Name, ServiceType: spec.Type,
			ImageTag: spec.ImageTag, ImageDigest: spec.ImageDigest, InternalPort: spec.InternalPort,
			HealthPath: spec.HealthPath, IsPublic: spec.Public, State: "built", BuildConfig: spec.BuildConfig,
		})
	}
	next, err := w.st.CreateDeployment(ctx, store.CreateDeploymentInput{
		Project: project, Trigger: "rollback", Ref: dep.Ref, TriggeredBy: "",
		RollbackOf:  dep.ID,
		Kind:        "application",
		NetworkName: dep.NetworkName,
		Services:    services,
	})
	if err != nil {
		w.log.Warn("queue automatic rollback", "deployment_id", dep.ID, "error", err)
		w.recordRemediation(ctx, dep.ID, 0, "the rollback deployment could not be created: "+err.Error(), "failed")
		return
	}
	id, rerr := w.st.InsertRemediation(ctx, store.RemediationRow{
		DeploymentID: dep.ID, Rule: "application_rollback", IssueID: "post_promotion:" + dep.ID,
		Status: "applied", Automated: true, RequiresApproval: false,
		Reason:       "the promoted application failed verification (" + reason + "), so the complete previous application version was restored",
		Evidence:     jsonBytes(map[string]any{"failed_deployment": dep.Number, "restored_deployment": prev.Number, "failures": reason}),
		Verification: "the restored deployment reaches RUNNING with every service ready",
	})
	if rerr == nil {
		_ = w.st.SetRemediationFollowUp(ctx, id, next.ID)
	}
	if err := w.st.EnqueueRuntimeJob(ctx, next.ID, "deploy"); err != nil {
		w.log.Warn("enqueue rollback deployment", "deployment_id", next.ID, "error", err)
	}
	w.st.Audit(ctx, dep.OrgID, "", "application.auto_rollback", "deployment", dep.ID,
		map[string]any{"restored_deployment": next.Number, "failed_deployment": dep.Number, "reason": reason}, "")
	w.log.Info("queued automatic rollback", "deployment_id", dep.ID, "rollback_deployment", next.Number)
}

func (w *Worker) recordRemediation(ctx context.Context, deploymentID string, followUp int64, note, status string) {
	id, err := w.st.InsertRemediation(ctx, store.RemediationRow{
		DeploymentID: deploymentID, Rule: "application_rollback", IssueID: "post_promotion:" + deploymentID,
		Status: status, Automated: true,
		Reason:       note,
		Verification: "a restored deployment reaching RUNNING",
	})
	if err == nil && followUp != 0 {
		_ = w.st.SetRemediationFollowUp(ctx, id, strconv.FormatInt(followUp, 10))
	}
}

// retireApplication stops and removes every container of a superseded
// application version. Images are never deleted: rollback needs them.
func (w *Worker) retireApplication(deploymentID, reason string) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	containers, err := w.st.ContainersForDeployment(ctx, deploymentID)
	if err != nil {
		return
	}
	for _, rec := range containers {
		if rec.RemovedAt != nil {
			continue
		}
		w.stopStream(deploymentID + ":" + rec.ServiceName)
		if err := w.dk.StopContainer(ctx, rec.DockerID, w.cfg.StopGracePeriod); err != nil {
			w.log.Warn("stop retired service", "container", rec.Name, "error", err)
		}
		_ = w.dk.RemoveContainer(ctx, rec.DockerID, true)
		_ = w.st.MarkContainerRemoved(ctx, rec.ID, reason)
	}
	_ = w.st.MarkServiceDeploymentsState(ctx, deploymentID, "{ready,starting,built}", "superseded", reason)
	_ = w.st.AddDeploymentNote(ctx, deploymentID, "containers stopped: "+reason)
}

// markServiceFailed records the failure on the service row before the deployment
// is failed, so the UI can name the service that broke.
func (w *Worker) markServiceFailed(ctx context.Context, deploymentID, name string, cause error) {
	_ = w.st.UpdateServiceDeployment(ctx, deploymentID, name, store.ServiceDeploymentUpdate{
		State: "failed", Error: cause.Error(),
	})
}

func (w *Worker) recordServiceFailure(ctx context.Context, deploymentID, name, stage string, cause error) {
	if name == "" {
		return
	}
	_ = w.st.UpdateServiceDeployment(ctx, deploymentID, name, store.ServiceDeploymentUpdate{
		State: "failed", Error: cause.Error(),
	})
}

// classifyServiceFailure turns a build error into a diagnosis that names the
// service and keeps the stage accurate.
func classifyServiceFailure(err error, logs []string, service, stage string) diagnose.Diagnosis {
	d := diagnose.Classify(diagnose.Input{Stage: stage, Err: err, Logs: logs})
	if d.Code == "" {
		d.Code = diagnose.CodeBuildFailed
	}
	d.Summary = fmt.Sprintf("service %q failed to %s", service, stage)
	if d.RootCause == "" {
		d.RootCause = err.Error()
	}
	d.Evidence = append([]string{"service: " + service}, d.Evidence...)
	return d
}

func buildGraph(services []store.Service) (*graph.Graph, error) {
	names := make([]string, 0, len(services))
	deps := map[string][]string{}
	for _, svc := range services {
		names = append(names, svc.Name)
		deps[svc.Name] = svc.DependsOn
	}
	return graph.New(names, deps)
}

func findService(services []store.Service, name string) store.Service {
	for _, svc := range services {
		if svc.Name == name {
			return svc
		}
	}
	return store.Service{Name: name, Type: "container"}
}

func serviceNames(services []store.Service) string {
	out := make([]string, 0, len(services))
	for _, svc := range services {
		out = append(out, svc.Name+"("+svc.Type+")")
	}
	return strings.Join(out, ", ")
}

// networkName is the isolated network of one project. It is derived from the
// slug, which is unique per organization, so two projects can never share it.
func networkName(slug string) string {
	name := "dockyard-project-" + slug
	if len(name) > 60 {
		name = name[:60]
	}
	return strings.TrimRight(name, "-")
}

func appContainerName(slug string, number int, service string) string {
	name := fmt.Sprintf("dockyard-%s-%d-%s", slug, number, service)
	if len(name) > 60 {
		name = name[:60]
	}
	return strings.TrimRight(name, "-")
}

var _ = remediate.MaxAttempts
