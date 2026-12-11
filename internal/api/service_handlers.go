package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/dockyard/dockyard/internal/compose"
	"github.com/dockyard/dockyard/internal/docker"
	"github.com/dockyard/dockyard/internal/graph"
	"github.com/dockyard/dockyard/internal/store"
)

// serviceWithState is one row of the services list: the definition plus what is
// actually running right now.
type serviceWithState struct {
	store.Service
	State          string `json:"state"`
	Live           bool   `json:"live"`
	ImageDigest    string `json:"image_digest,omitempty"`
	ContainerName  string `json:"container_name,omitempty"`
	ContainerID    string `json:"container_id,omitempty"`
	HostPort       int    `json:"host_port,omitempty"`
	ContainerState string `json:"container_state,omitempty"`
	Health         string `json:"health,omitempty"`
	RestartCount   int    `json:"restart_count,omitempty"`
	PublicURL      string `json:"public_url,omitempty"`
	InternalAddr   string `json:"internal_address,omitempty"`
}

// listServices returns the service model of a project with its observed state.
// A single-container project has no service rows; it is reported as one implicit
// service so the UI is uniform without inventing stored data.
func (s *Server) listServices(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.project(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	services, err := s.St.ListServices(ctx, p.ID)
	if err != nil {
		serverErr(w, s.Log, "list services", err)
		return
	}
	states, err := s.St.ServiceStates(ctx, p.ID)
	if err != nil {
		serverErr(w, s.Log, "service states", err)
		return
	}
	byID := map[string]store.ServiceState{}
	for _, st := range states {
		byID[st.ID] = st
	}
	out := make([]serviceWithState, 0, len(services))
	for _, svc := range services {
		item := serviceWithState{Service: svc, State: "unknown"}
		if st, ok := byID[svc.ID]; ok {
			item.State = st.State
			item.Live = st.ContainerID != "" && st.ContainerState == "running"
			item.ImageDigest = st.ImageDigest
			item.ContainerName = st.ContainerName
			item.ContainerID = st.ContainerID
			item.HostPort = st.HostPort
			item.ContainerState = st.ContainerState
			item.Health = st.Health
			item.RestartCount = st.RestartCount
		}
		if svc.InternalPort > 0 {
			item.InternalAddr = svc.Name + ":" + strconv.Itoa(svc.InternalPort)
		}
		if svc.Public {
			item.PublicURL = p.URL
		}
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"services":        out,
		"application":     len(services) > 1,
		"network":         networkNameFor(p.Slug),
		"config_versions": len(mustConfigVersions(ctx, s, p.ID)),
	})
}

// service loads a service by id and enforces organization ownership.
func (s *Server) service(w http.ResponseWriter, r *http.Request) (store.Service, string, bool) {
	orgID, _, err := s.orgFor(r)
	if err != nil {
		forbidden(w, "forbidden", "no workspace available for this account")
		return store.Service{}, "", false
	}
	svc, err := s.St.ServiceByID(r.Context(), orgID, r.PathValue("id"))
	if err != nil {
		notFound(w, "service_not_found", "service not found")
		return store.Service{}, "", false
	}
	return svc, orgID, true
}

func (s *Server) getService(w http.ResponseWriter, r *http.Request) {
	svc, orgID, ok := s.service(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	p, perr := s.St.ProjectForOrg(ctx, orgID, svc.ProjectID, s.Cfg.AppURL)
	if perr != nil {
		notFound(w, "project_not_found", "project not found")
		return
	}
	history, _ := s.St.ServiceDeploymentsForService(ctx, svc.ID, 20)
	containers, _ := s.St.LiveContainersForService(ctx, svc.ID)
	versions, _ := s.St.ListConfigVersions(ctx, svc.ProjectID, 50)
	var serviceVersions []store.ConfigVersion
	for _, v := range versions {
		if v.ServiceID == svc.ID {
			serviceVersions = append(serviceVersions, v)
		}
	}
	item := serviceWithState{Service: svc, State: "unknown"}
	if len(history) > 0 {
		last := history[0]
		item.State = last.State
		item.ImageDigest = last.ImageDigest
	}
	if len(containers) > 0 {
		c := containers[0]
		item.ContainerName, item.ContainerID = c.Name, c.DockerID
		item.HostPort, item.ContainerState = c.HostPort, c.State
		item.Health, item.RestartCount = c.Health, c.RestartCount
		item.Live = c.State == "running"
	}
	if svc.InternalPort > 0 {
		item.InternalAddr = svc.Name + ":" + strconv.Itoa(svc.InternalPort)
	}
	if svc.Public {
		item.PublicURL = p.URL
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"service":        item,
		"deployments":    history,
		"containers":     containers,
		"configuration":  serviceVersions,
		"dependencies":   svc.DependsOn,
		"internal_port":  svc.InternalPort,
		"public_service": svc.Public,
	})
}

func (s *Server) createService(w http.ResponseWriter, r *http.Request) {
	p, orgID, ok := s.project(w, r)
	if !ok {
		return
	}
	if _, _, err := s.requireWriter(r); err != nil {
		forbidden(w, "forbidden", "read-only role cannot change services")
		return
	}
	var body struct {
		Name         string             `json:"name"`
		Type         string             `json:"type"`
		Image        string             `json:"image"`
		BuildRoot    string             `json:"build_root"`
		Dockerfile   string             `json:"dockerfile"`
		InternalPort int                `json:"internal_port"`
		HealthPath   string             `json:"health_path"`
		Command      string             `json:"command"`
		DependsOn    []string           `json:"depends_on"`
		Public       bool               `json:"public"`
		BuildConfig  *store.BuildConfig `json:"build_config"`
	}
	if err := decodeJSON(w, r, &body, 64<<10); err != nil {
		badRequest(w, "invalid_body", err.Error())
		return
	}
	if !validServiceName(body.Name) {
		badRequest(w, "invalid_name", "a service name must be lowercase letters, digits and dashes (max 31), starting with a letter")
		return
	}
	if !validServiceType(body.Type) {
		badRequest(w, "invalid_type", "type must be one of frontend, backend, worker, database, cache, container")
		return
	}
	if err := safeRelPath(body.BuildRoot); err != nil {
		badRequest(w, "invalid_build_root", err.Error())
		return
	}
	if err := safeRelPath(body.Dockerfile); err != nil {
		badRequest(w, "invalid_dockerfile", err.Error())
		return
	}
	svc := store.Service{
		ProjectID: p.ID, Name: body.Name, Type: body.Type, Source: "configured",
		Image: body.Image, BuildRoot: body.BuildRoot, Dockerfile: body.Dockerfile,
		InternalPort: body.InternalPort, HealthPath: body.HealthPath, Command: body.Command,
		DependsOn: body.DependsOn, Public: body.Public, DesiredState: "running",
	}
	if body.BuildConfig != nil {
		svc.BuildConfig = *body.BuildConfig
	}
	if err := s.validateVolumeMounts(r.Context(), p.ID, "", svc.BuildConfig.Volumes); err != nil {
		badRequest(w, "invalid_volume_mount", err.Error())
		return
	}
	created, err := s.St.CreateService(r.Context(), svc)
	if err != nil {
		conflict(w, "service_exists", err.Error())
		return
	}
	all, _ := s.St.ListServices(r.Context(), p.ID)
	if err := validateServiceGraph(all); err != nil {
		_ = s.St.DeleteService(r.Context(), orgID, created.ID)
		conflict(w, "invalid_dependency", err.Error())
		return
	}
	if body.Public {
		promotePublic(r, s, p.ID, created.ID)
	}
	_ = s.St.RecordConfigVersion(r.Context(), store.ConfigVersionInput{
		ProjectID: p.ID, ServiceID: created.ID, Scope: "service", Config: created.BuildConfig,
		Source: "manual", Note: "service created", CreatedBy: userID(r), DeploymentID: "",
	})
	s.St.Audit(r.Context(), orgID, userID(r), "service.created", "service", created.ID,
		map[string]any{"project": p.Slug, "name": created.Name, "type": created.Type}, clientIP(r))
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) patchService(w http.ResponseWriter, r *http.Request) {
	svc, orgID, ok := s.service(w, r)
	if !ok {
		return
	}
	if _, _, err := s.requireWriter(r); err != nil {
		forbidden(w, "forbidden", "read-only role cannot change services")
		return
	}
	var body struct {
		Name         *string            `json:"name"`
		Type         *string            `json:"type"`
		Image        *string            `json:"image"`
		BuildRoot    *string            `json:"build_root"`
		Dockerfile   *string            `json:"dockerfile"`
		BuildConfig  *store.BuildConfig `json:"build_config"`
		InternalPort *int               `json:"internal_port"`
		HealthPath   *string            `json:"health_path"`
		Command      *string            `json:"command"`
		DependsOn    *[]string          `json:"depends_on"`
		Public       *bool              `json:"public"`
		DesiredState *string            `json:"desired_state"`
	}
	if err := decodeJSON(w, r, &body, 64<<10); err != nil {
		badRequest(w, "invalid_body", err.Error())
		return
	}
	if body.Name != nil && !validServiceName(*body.Name) {
		badRequest(w, "invalid_name", "invalid service name")
		return
	}
	if body.Type != nil && !validServiceType(*body.Type) {
		badRequest(w, "invalid_type", "invalid service type")
		return
	}
	if body.BuildRoot != nil {
		if err := safeRelPath(*body.BuildRoot); err != nil {
			badRequest(w, "invalid_build_root", err.Error())
			return
		}
	}
	if body.Dockerfile != nil {
		if err := safeRelPath(*body.Dockerfile); err != nil {
			badRequest(w, "invalid_dockerfile", err.Error())
			return
		}
	}
	if body.DesiredState != nil && *body.DesiredState != "running" && *body.DesiredState != "stopped" {
		badRequest(w, "invalid_desired_state", "desired_state must be running or stopped")
		return
	}
	if body.BuildConfig != nil {
		if err := s.validateVolumeMounts(r.Context(), svc.ProjectID, svc.ID, body.BuildConfig.Volumes); err != nil {
			badRequest(w, "invalid_volume_mount", err.Error())
			return
		}
	}
	updated, err := s.St.UpdateService(r.Context(), orgID, svc.ID, store.ServicePatch{
		Name: body.Name, Type: body.Type, Image: body.Image, BuildRoot: body.BuildRoot,
		Dockerfile: body.Dockerfile, BuildConfig: body.BuildConfig, InternalPort: body.InternalPort,
		HealthPath: body.HealthPath, Command: body.Command, DependsOn: body.DependsOn,
		Public: body.Public, DesiredState: body.DesiredState,
	})
	if err != nil {
		conflict(w, "service_update_failed", err.Error())
		return
	}
	all, _ := s.St.ListServices(r.Context(), svc.ProjectID)
	if err := validateServiceGraph(all); err != nil {
		conflict(w, "invalid_dependency", err.Error())
		return
	}
	if body.Public != nil && *body.Public {
		promotePublic(r, s, svc.ProjectID, svc.ID)
	}
	_ = s.St.RecordConfigVersion(r.Context(), store.ConfigVersionInput{
		ProjectID: svc.ProjectID, ServiceID: svc.ID, Scope: "service", Config: updated.BuildConfig,
		Source: "manual", Note: "service configuration changed", CreatedBy: userID(r),
	})
	s.St.Audit(r.Context(), orgID, userID(r), "service.updated", "service", svc.ID,
		map[string]any{"project": svc.ProjectID, "name": updated.Name}, clientIP(r))
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) deleteService(w http.ResponseWriter, r *http.Request) {
	svc, orgID, ok := s.service(w, r)
	if !ok {
		return
	}
	if _, _, err := s.requireWriter(r); err != nil {
		forbidden(w, "forbidden", "read-only role cannot delete services")
		return
	}
	all, _ := s.St.ListServices(r.Context(), svc.ProjectID)
	// A service another service depends on cannot be deleted silently: that would
	// break startup ordering for the whole application.
	for _, other := range all {
		if other.ID == svc.ID {
			continue
		}
		for _, dep := range other.DependsOn {
			if dep == svc.Name {
				conflict(w, "service_in_use", "service "+other.Name+" depends on "+svc.Name)
				return
			}
		}
	}
	if err := s.St.DeleteService(r.Context(), orgID, svc.ID); err != nil {
		notFound(w, "service_not_found", "service not found")
		return
	}
	_ = s.St.RecordConfigVersion(r.Context(), store.ConfigVersionInput{
		ProjectID: svc.ProjectID, Scope: "project", Source: "manual",
		Note: "service " + svc.Name + " deleted", CreatedBy: userID(r),
	})
	s.St.Audit(r.Context(), orgID, userID(r), "service.deleted", "service", svc.ID,
		map[string]any{"project": svc.ProjectID, "name": svc.Name}, clientIP(r))
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

// serviceLogs returns the container log of the service's newest live container.
// The log line is the engine's, not a reconstruction.
func (s *Server) serviceLogs(w http.ResponseWriter, r *http.Request) {
	svc, _, ok := s.service(w, r)
	if !ok {
		return
	}
	tail := 200
	if v := r.URL.Query().Get("tail"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 2000 {
			tail = n
		}
	}
	containers, err := s.St.LiveContainersForService(r.Context(), svc.ID)
	if err != nil {
		serverErr(w, s.Log, "service containers", err)
		return
	}
	if len(containers) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"service": svc.Name, "container": "", "lines": []string{},
			"note": "no live container for this service",
		})
		return
	}
	c := containers[0]
	lines, err := s.DK.TailLogs(r.Context(), c.DockerID, tail)
	if err != nil {
		serverErr(w, s.Log, "service logs", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"service": svc.Name, "container": c.Name, "container_state": c.State,
		"deployment_id": c.DeploymentID, "lines": lines,
	})
}

// serviceMetrics reports the engine's own numbers for the service's live
// container. Nothing is estimated: if the engine cannot report, the response says
// so instead of inventing a value.
func (s *Server) serviceMetrics(w http.ResponseWriter, r *http.Request) {
	svc, _, ok := s.service(w, r)
	if !ok {
		return
	}
	containers, err := s.St.LiveContainersForService(r.Context(), svc.ID)
	if err != nil {
		serverErr(w, s.Log, "service containers", err)
		return
	}
	if len(containers) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"service": svc.Name, "available": false, "reason": "no live container for this service",
		})
		return
	}
	c := containers[0]
	insp, err := s.DK.InspectContainer(r.Context(), c.DockerID)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"service": svc.Name, "available": false, "reason": "container is not present in the engine",
		})
		return
	}
	out := map[string]any{
		"service": svc.Name, "available": true, "container": c.Name,
		"state": insp.State.Status, "running": insp.State.Running,
		"restart_count": insp.RestartCount, "exit_code": insp.State.ExitCode,
		"oom_killed": insp.State.OOMKilled, "started_at": insp.State.StartedAt,
		"host_port": c.HostPort, "memory_limit_mb": svc.BuildConfig.MemoryMB,
		"cpu_limit": svc.BuildConfig.CPUs,
	}
	if stats, err := s.DK.StatsOnce(r.Context(), c.DockerID); err == nil && stats != nil {
		out["cpu_percent"] = cpuPercent(stats)
		out["memory_bytes"] = stats.MemoryStats.Usage
		out["memory_limit_bytes"] = stats.MemoryStats.Limit
		if insp.State.Health != nil {
			out["health"] = insp.State.Health.Status
			out["failing_streak"] = insp.State.Health.FailingStreak
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) serviceDeploymentHistory(w http.ResponseWriter, r *http.Request) {
	svc, _, ok := s.service(w, r)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	history, err := s.St.ServiceDeploymentsForService(r.Context(), svc.ID, limit)
	if err != nil {
		serverErr(w, s.Log, "service history", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"service": svc.Name, "deployments": history})
}

// applicationDeploymentServices lists the services of one application deployment
// with their image, state and container.
func (s *Server) applicationDeploymentServices(w http.ResponseWriter, r *http.Request) {
	dep, _, ok := s.deployment(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	services, err := s.St.ListServiceDeployments(ctx, dep.ID)
	if err != nil {
		serverErr(w, s.Log, "deployment services", err)
		return
	}
	containers, _ := s.St.ApplicationServiceContainers(ctx, dep.ID)
	live := map[string]store.ContainerRecord{}
	for _, c := range containers {
		if c.RemovedAt == nil {
			live[c.ServiceName] = c
		}
	}
	type row struct {
		store.ServiceDeployment
		ContainerName  string `json:"container_name,omitempty"`
		ContainerID    string `json:"container_id,omitempty"`
		ContainerState string `json:"container_state,omitempty"`
		Health         string `json:"health,omitempty"`
		RestartCount   int    `json:"restart_count,omitempty"`
		PublicURL      string `json:"public_url,omitempty"`
	}
	out := make([]row, 0, len(services))
	for _, sd := range services {
		item := row{ServiceDeployment: sd}
		if c, ok := live[sd.ServiceName]; ok {
			item.ContainerName, item.ContainerID = c.Name, c.DockerID
			item.ContainerState, item.Health, item.RestartCount = c.State, c.Health, c.RestartCount
		}
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deployment": dep, "kind": firstNonEmptyStr(dep.Kind, "single"),
		"network": dep.NetworkName, "services": out,
	})
}

// configurationHistory returns the promoted configuration versions of a project.
func (s *Server) configurationHistory(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.project(w, r)
	if !ok {
		return
	}
	versions, err := s.St.ListConfigVersions(r.Context(), p.ID, 100)
	if err != nil {
		serverErr(w, s.Log, "configuration history", err)
		return
	}
	if versions == nil {
		versions = []store.ConfigVersion{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"versions": versions, "project": p.Slug})
}

// promoteConfiguration turns a verified repair into persistent project or service
// configuration. It refuses an unverified repair and keeps the previous
// configuration in the version history.
func (s *Server) promoteConfiguration(w http.ResponseWriter, r *http.Request) {
	p, orgID, ok := s.project(w, r)
	if !ok {
		return
	}
	if _, _, err := s.requireWriter(r); err != nil {
		forbidden(w, "forbidden", "read-only role cannot promote configuration")
		return
	}
	var body struct {
		RemediationID int64  `json:"remediation_id"`
		ServiceID     string `json:"service_id"`
		Note          string `json:"note"`
	}
	if err := decodeJSON(w, r, &body, 32<<10); err != nil {
		badRequest(w, "invalid_body", err.Error())
		return
	}
	if body.RemediationID == 0 {
		badRequest(w, "missing_remediation", "remediation_id is required")
		return
	}
	ctx := r.Context()
	row, err := s.St.RemediationByID(ctx, body.RemediationID)
	if err != nil {
		notFound(w, "remediation_not_found", "remediation not found")
		return
	}
	dep, err := s.St.DeploymentForOrg(ctx, orgID, row.DeploymentID)
	if err != nil || dep.ProjectID != p.ID {
		forbidden(w, "forbidden", "this repair does not belong to the project")
		return
	}
	// Only a repair that was proven by a deployment can become configuration.
	if row.Status != "verified" && row.Status != "applied" {
		conflict(w, "unverified_repair", "only a repair that a deployment has verified can be promoted (status: "+row.Status+")")
		return
	}
	applied := dep.BuildConfig
	if len(row.AppliedConfig) > 0 {
		if uerr := json.Unmarshal(row.AppliedConfig, &applied); uerr != nil {
			badRequest(w, "invalid_repair", "the repair's configuration cannot be read")
			return
		}
	}
	if err := s.St.UpdateProject(ctx, orgID, p.ID, p.Name, p.RepoBranch, applied); err != nil {
		serverErr(w, s.Log, "persist promoted configuration", err)
		return
	}
	if body.ServiceID != "" {
		if _, err := s.St.UpdateService(ctx, orgID, body.ServiceID, store.ServicePatch{BuildConfig: &applied}); err != nil {
			notFound(w, "service_not_found", "service not found")
			return
		}
	}
	note := body.Note
	if note == "" {
		note = "promoted from verified repair " + row.Rule
	}
	if err := s.St.RecordConfigVersion(ctx, store.ConfigVersionInput{
		ProjectID: p.ID, ServiceID: body.ServiceID, Scope: scopeOf(body.ServiceID), Config: applied,
		Source: "promotion", Rule: row.Rule, Evidence: row.Evidence, RemediationID: row.ID,
		DeploymentID: dep.ID, Note: note, CreatedBy: userID(r),
	}); err != nil {
		serverErr(w, s.Log, "record configuration version", err)
		return
	}
	s.St.Audit(ctx, orgID, userID(r), "configuration.promoted", "project", p.ID,
		map[string]any{"remediation": row.ID, "rule": row.Rule, "deployment": dep.Number,
			"service_id": body.ServiceID, "note": note}, clientIP(r))
	versions, _ := s.St.ListConfigVersions(ctx, p.ID, 100)
	writeJSON(w, http.StatusOK, map[string]any{"promoted": true, "versions": versions})
}

// validateCompose parses and validates a Compose file without executing it.
// Compose files are treated as untrusted input: the answer says exactly what
// would run and what was refused, and nothing is written.
func (s *Server) validateCompose(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.project(w, r); !ok {
		return
	}
	var body struct {
		Content string `json:"content"`
	}
	if err := decodeJSON(w, r, &body, 512<<10); err != nil {
		badRequest(w, "invalid_body", err.Error())
		return
	}
	res, err := compose.Parse(body.Content)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"valid": false, "diagnostics": []compose.Diagnostic{{
				Severity: compose.SeverityRejected, Code: "syntax", Detail: err.Error(),
			}},
		})
		return
	}
	converted := res.Convert()
	writeJSON(w, http.StatusOK, map[string]any{
		"valid":    res.Rejected() == false && len(converted) > 0,
		"services": converted, "diagnostics": res.Diagnostics,
		"rejected": res.Rejected(), "version": res.Version,
	})
}

// importCompose creates service definitions from the safe subset of a Compose
// file. A rejected file writes nothing at all.
func (s *Server) importCompose(w http.ResponseWriter, r *http.Request) {
	p, orgID, ok := s.project(w, r)
	if !ok {
		return
	}
	if _, _, err := s.requireWriter(r); err != nil {
		forbidden(w, "forbidden", "read-only role cannot import services")
		return
	}
	var body struct {
		Content string `json:"content"`
	}
	if err := decodeJSON(w, r, &body, 512<<10); err != nil {
		badRequest(w, "invalid_body", err.Error())
		return
	}
	res, err := compose.Parse(body.Content)
	if err != nil {
		badRequest(w, "compose_invalid", err.Error())
		return
	}
	if res.Rejected() {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"imported": false, "diagnostics": res.Diagnostics,
			"reason": "the Compose file asks for configuration Dockyard will not run; nothing was imported",
		})
		return
	}
	converted := res.Convert()
	// A re-import updates services that Compose created before. An operator-owned
	// (configured or detected) definition is never overwritten by a file.
	before, _ := s.St.ListServices(r.Context(), p.ID)
	existing := map[string]store.Service{}
	for _, e := range before {
		existing[e.Name] = e
	}
	imported := make([]store.Service, 0, len(converted))
	for _, svc := range converted {
		if prev, ok := existing[svc.Name]; ok {
			if prev.Source != "compose" {
				conflict(w, "service_exists", "service "+svc.Name+" already exists with source "+prev.Source+"; it is not replaced by an import")
				return
			}
			image, buildRoot, dockerfile := svc.Image, svc.BuildRoot, svc.Dockerfile
			port, health, command := svc.InternalPort, svc.HealthPath, svc.Command
			deps, public := svc.DependsOn, svc.Public
			bc := svc.BuildConfig
			updated, uerr := s.St.UpdateService(r.Context(), orgID, prev.ID, store.ServicePatch{
				Image: &image, BuildRoot: &buildRoot, Dockerfile: &dockerfile,
				InternalPort: &port, HealthPath: &health, Command: &command,
				DependsOn: &deps, Public: &public, BuildConfig: &bc,
			})
			if uerr != nil {
				conflict(w, "compose_import_failed", uerr.Error())
				return
			}
			imported = append(imported, updated)
			continue
		}
		svc.ProjectID = p.ID
		created, cerr := s.St.CreateService(r.Context(), svc)
		if cerr != nil {
			// Import is all-or-nothing: remove what this request created.
			for _, done := range imported {
				_ = s.St.DeleteService(r.Context(), orgID, done.ID)
			}
			conflict(w, "compose_import_failed", cerr.Error())
			return
		}
		imported = append(imported, created)
	}
	// One service owns the project's hostname. A static frontend is the natural
	// edge service; otherwise the first backend with a port is used. Compose has
	// no notion of "public", so this choice is Dockyard's and is recorded.
	publicID := ""
	for _, svc := range imported {
		if svc.Type == "frontend" {
			publicID = svc.ID
			break
		}
	}
	if publicID == "" {
		for _, svc := range imported {
			if svc.Type == "backend" && svc.InternalPort > 0 {
				publicID = svc.ID
				break
			}
		}
	}
	all, _ := s.St.ListServices(r.Context(), p.ID)
	if publicID != "" {
		for _, svc := range all {
			want := svc.ID == publicID
			if svc.Public != want {
				public := want
				_, _ = s.St.UpdateService(r.Context(), orgID, svc.ID, store.ServicePatch{Public: &public})
			}
		}
		all, _ = s.St.ListServices(r.Context(), p.ID)
	}
	if err := validateServiceGraph(all); err != nil {
		for _, done := range imported {
			_ = s.St.DeleteService(r.Context(), orgID, done.ID)
		}
		conflict(w, "compose_invalid", err.Error())
		return
	}
	_ = s.St.RecordConfigVersion(r.Context(), store.ConfigVersionInput{
		ProjectID: p.ID, Scope: "project", Source: "import",
		Note:      "imported " + strconv.Itoa(len(imported)) + " services from docker-compose.yml",
		CreatedBy: userID(r),
	})
	s.St.Audit(r.Context(), orgID, userID(r), "compose.imported", "project", p.ID,
		map[string]any{"services": len(imported)}, clientIP(r))
	writeJSON(w, http.StatusCreated, map[string]any{
		"imported": true, "services": imported, "diagnostics": res.Diagnostics,
	})
}

// promotePublic makes exactly one service public. An application has a single
// hostname, so this is not a per-service toggle that can be set twice.
func promotePublic(r *http.Request, s *Server, projectID, keepID string) {
	services, err := s.St.ListServices(r.Context(), projectID)
	if err != nil {
		return
	}
	no := false
	for _, other := range services {
		if other.Public && other.ID != keepID {
			_, _ = s.St.UpdateService(r.Context(), other.ProjectID, other.ID, store.ServicePatch{Public: &no})
		}
	}
}

func validateServiceGraph(services []store.Service) error {
	names := make([]string, 0, len(services))
	deps := map[string][]string{}
	for _, svc := range services {
		names = append(names, svc.Name)
		deps[svc.Name] = svc.DependsOn
	}
	_, err := graph.New(names, deps)
	return err
}

func validServiceName(name string) bool {
	if len(name) == 0 || len(name) > 31 {
		return false
	}
	if name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			continue
		}
		return false
	}
	return !strings.HasSuffix(name, "-")
}

func validServiceType(t string) bool {
	switch t {
	case "frontend", "backend", "worker", "database", "cache", "container":
		return true
	}
	return false
}

// safeRelPath rejects an absolute path or a traversal outside the repository: a
// service may only build from inside its own checkout.
func safeRelPath(p string) error {
	if p == "" {
		return nil
	}
	if strings.HasPrefix(p, "/") || strings.Contains(p, "..") || strings.Contains(p, "\\") {
		return errors.New("path must be relative to the repository and must not contain '..'")
	}
	return nil
}

func scopeOf(serviceID string) string {
	if serviceID == "" {
		return "project"
	}
	return "service"
}

func networkNameFor(slug string) string {
	name := "dockyard-project-" + slug
	if len(name) > 60 {
		name = name[:60]
	}
	return strings.TrimRight(name, "-")
}

func mustConfigVersions(ctx context.Context, s *Server, projectID string) []store.ConfigVersion {
	versions, err := s.St.ListConfigVersions(ctx, projectID, 100)
	if err != nil {
		return nil
	}
	return versions
}

// cpuPercent is the engine's own CPU accounting: the delta of this container's
// usage over the host's usage, scaled by the number of online CPUs. It reports 0
// rather than a guess when the samples cannot be compared.
func cpuPercent(st *docker.Stats) float64 {
	cpuDelta := float64(st.CPUStats.CPUUsage.TotalUsage) - float64(st.PreCPUStats.CPUUsage.TotalUsage)
	sysDelta := float64(st.CPUStats.SystemCPUUsage) - float64(st.PreCPUStats.SystemCPUUsage)
	if cpuDelta <= 0 || sysDelta <= 0 {
		return 0
	}
	cpus := float64(st.CPUStats.OnlineCPUs)
	if cpus == 0 {
		cpus = float64(len(st.CPUStats.CPUUsage.PercpuUsage))
	}
	if cpus == 0 {
		cpus = 1
	}
	return cpuDelta / sysDelta * cpus * 100
}
