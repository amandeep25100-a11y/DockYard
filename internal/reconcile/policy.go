// Package reconcile holds the drift taxonomy and the repair policy. It is pure
// logic: it does not talk to Docker, the database or HTTP, so the decision "may
// this condition be repaired automatically?" is testable on its own.
//
// The central rule: detection is automatic, repair is policy-driven, and a
// destructive or ambiguous repair always needs a person.
package reconcile

import (
	"fmt"
	"sort"
)

// Class is the repair policy class of a drift code.
type Class string

const (
	// ClassSafeAutomatic may be executed without a person. Only actions that are
	// non-destructive, idempotent, ownership-checked and verifiable belong here.
	ClassSafeAutomatic Class = "safe_automatic"
	// ClassApprovalRequired must not execute until an operator approves the
	// proposed change against the evidence it was computed from.
	ClassApprovalRequired Class = "approval_required"
	// ClassManualOnly must never be executed by Dockyard, even after approval.
	ClassManualOnly Class = "manual_only"
)

var classRank = map[Class]int{ClassSafeAutomatic: 0, ClassApprovalRequired: 1, ClassManualOnly: 2}

// Severity orders how much a drift matters, not how dangerous it is to repair.
type Severity string

const (
	SeverityInfo     Severity = "info"
	SeverityWarning  Severity = "warning"
	SeverityCritical Severity = "critical"
)

// Action names the concrete repair. An empty action means "record only".
type Action string

const (
	ActionNone Action = ""

	// Safe, non-destructive actions.
	ActionResolveObservation      Action = "resolve_observation"
	ActionRebuildRoute            Action = "rebuild_route_from_live_deployment"
	ActionRemoveTerminalContainer Action = "remove_terminal_container"

	// Approval-required actions. None of these has an executor yet; a matching
	// drift waits in awaiting_approval instead of changing anything.
	ActionRecreateContainer Action = "recreate_container"
	ActionRestartContainer  Action = "restart_container"
	ActionRecreateNetwork   Action = "recreate_network"
	ActionReattachVolume    Action = "reattach_volume"
	ActionRetargetRoute     Action = "retarget_route"

	// Manual only. These are never executed by Dockyard.
	ActionDeleteVolume          Action = "delete_volume"
	ActionReplaceVolume         Action = "replace_volume"
	ActionRelabelResource       Action = "relabel_resource"
	ActionRemoveUnknownResource Action = "remove_unknown_resource"
	ActionInvestigate           Action = "investigate_manually"
)

// Status is the lifecycle state of one recorded drift.
type Status string

const (
	StatusOpen               Status = "open"
	StatusAwaitingApproval   Status = "awaiting_approval"
	StatusManualRequired     Status = "manual_required"
	StatusResolved           Status = "resolved"
	StatusVerificationFailed Status = "verification_failed"
)

// Code is a stable drift code. It is stored in the database and is part of the
// public API, so it must not change when wording changes.
type Code string

const (
	ContainerMissing      Code = "container_missing"
	ContainerOrphan       Code = "container_orphan"
	ContainerExited       Code = "container_exited"
	ContainerUnhealthy    Code = "container_unhealthy"
	ContainerWrongImage   Code = "container_wrong_image"
	ContainerWrongNetwork Code = "container_wrong_network"
	ContainerDuplicate    Code = "container_duplicate"

	VolumeMissing  Code = "volume_missing"
	VolumeOrphan   Code = "volume_orphan"
	VolumeMismatch Code = "volume_mismatch"

	NetworkMissing  Code = "network_missing"
	NetworkMismatch Code = "network_mismatch"

	RouteUnbound     Code = "route_unbound"
	RouteStale       Code = "route_stale"
	RouteUnavailable Code = "route_unavailable"

	DeploymentStalled Code = "deployment_stalled"
	JobLeaseExpired   Code = "job_lease_expired"

	DockerUnavailable Code = "docker_unavailable"
)

// Kind is the static description and policy of one drift code.
type Kind struct {
	Code        Code     `json:"code"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Severity    Severity `json:"severity"`
	Class       Class    `json:"class"`
	Action      Action   `json:"action"`
	// Recommended is what an operator should do when Dockyard will not act.
	Recommended string `json:"recommended"`
}

var kinds = map[Code]Kind{
	ContainerMissing: {
		Code: ContainerMissing, Title: "Expected container is missing",
		Description: "The database expects a container for an active deployment, and the Docker engine does not have it.",
		Severity:    SeverityCritical, Class: ClassApprovalRequired, Action: ActionRecreateContainer,
		Recommended: "Approve a recreation of the container from the recorded image digest, or roll back to a deployment that still has a container.",
	},
	ContainerOrphan: {
		Code: ContainerOrphan, Title: "Container has no database owner",
		Description: "A container carries the Dockyard managed label but no live container row refers to it.",
		Severity:    SeverityWarning, Class: ClassManualOnly, Action: ActionInvestigate,
		Recommended: "Inspect the container and its logs. Remove it yourself only when you are sure it is not in use; Dockyard will not delete it.",
	},
	ContainerExited: {
		Code: ContainerExited, Title: "Application container exited",
		Description: "The container stopped and the deployment it belongs to is no longer serving traffic.",
		Severity:    SeverityWarning, Class: ClassManualOnly, Action: ActionInvestigate,
		Recommended: "Read the container logs and the deployment diagnosis. Redeploy when the cause is fixed.",
	},
	ContainerUnhealthy: {
		Code: ContainerUnhealthy, Title: "Health probe is failing",
		Description: "The readiness or health probe has failed repeatedly while the container is running.",
		Severity:    SeverityWarning, Class: ClassManualOnly, Action: ActionInvestigate,
		Recommended: "Check the health path, the port and the application logs. Dockyard will not restart a running application on its own.",
	},
	ContainerWrongImage: {
		Code: ContainerWrongImage, Title: "Container runs an unexpected image",
		Description: "The container image digest does not match the digest recorded for its deployment.",
		Severity:    SeverityCritical, Class: ClassManualOnly, Action: ActionInvestigate,
		Recommended: "Find out how the container changed. Dockyard will not replace a container whose image it cannot explain.",
	},
	ContainerWrongNetwork: {
		Code: ContainerWrongNetwork, Title: "Container network attachment is wrong",
		Description: "The container is not attached to the project network with the DNS alias its service expects.",
		Severity:    SeverityCritical, Class: ClassManualOnly, Action: ActionInvestigate,
		Recommended: "Find out how the container lost its attachment or alias, then redeploy the service. Dockyard has no executor for this repair and will not move a running container.",
	},
	ContainerDuplicate: {
		Code: ContainerDuplicate, Title: "Several containers claim one active deployment",
		Description: "More than one live container carries the active deployment's role.",
		Severity:    SeverityCritical, Class: ClassManualOnly, Action: ActionInvestigate,
		Recommended: "Decide which container is serving. Dockyard will not guess which duplicate to keep.",
	},
	VolumeMissing: {
		Code: VolumeMissing, Title: "Managed volume is missing",
		Description: "A managed volume row exists but the Docker volume that holds the data does not.",
		Severity:    SeverityCritical, Class: ClassManualOnly, Action: ActionReplaceVolume,
		Recommended: "Restore the volume from a backup. Do not accept an empty replacement: it would hide the data loss.",
	},
	VolumeOrphan: {
		Code: VolumeOrphan, Title: "Managed volume has no database row",
		Description: "A Docker volume carries the Dockyard managed label but no managed volume row owns it.",
		Severity:    SeverityWarning, Class: ClassManualOnly, Action: ActionInvestigate,
		Recommended: "Back it up before you touch it, then remove it yourself if it is not needed. Dockyard never deletes application data.",
	},
	VolumeMismatch: {
		Code: VolumeMismatch, Title: "Volume labels do not prove ownership",
		Description: "The volume's instance, project or volume label does not match the row that claims it.",
		Severity:    SeverityCritical, Class: ClassManualOnly, Action: ActionRelabelResource,
		Recommended: "Investigate the labels before mounting or removing anything. Dockyard will not rewrite ownership labels.",
	},
	NetworkMissing: {
		Code: NetworkMissing, Title: "Project network is missing",
		Description: "A project whose services use an isolated network no longer has that network.",
		Severity:    SeverityWarning, Class: ClassApprovalRequired, Action: ActionRecreateNetwork,
		Recommended: "Approve recreation of the empty network, then redeploy the services that use it.",
	},
	NetworkMismatch: {
		Code: NetworkMismatch, Title: "Network ownership does not match",
		Description: "A network with the project's name is not labelled as owned by this project.",
		Severity:    SeverityCritical, Class: ClassManualOnly, Action: ActionInvestigate,
		Recommended: "Check who created the network. Dockyard will not attach containers to a network it cannot prove it owns.",
	},
	RouteUnbound: {
		Code: RouteUnbound, Title: "Project has no bound route yet",
		Description: "The route exists but points at no deployment. This is the normal state before the first successful deployment.",
		Severity:    SeverityInfo, Class: ClassSafeAutomatic, Action: ActionResolveObservation,
		Recommended: "Nothing. The route binds when a deployment passes its readiness checks.",
	},
	RouteStale: {
		Code: RouteStale, Title: "Route points at a deployment that is not serving",
		Description: "The route target is not RUNNING or has no live container.",
		Severity:    SeverityWarning, Class: ClassSafeAutomatic, Action: ActionRebuildRoute,
		Recommended: "Dockyard rebuilds the route from the verified live deployment of the project.",
	},
	RouteUnavailable: {
		Code: RouteUnavailable, Title: "No verified deployment can serve this route",
		Description: "The route points at a deployment that is not serving and the project has no RUNNING deployment with a live container.",
		Severity:    SeverityCritical, Class: ClassApprovalRequired, Action: ActionRetargetRoute,
		Recommended: "Redeploy the project, or approve a route change to a deployment you have checked yourself.",
	},
	DeploymentStalled: {
		Code: DeploymentStalled, Title: "Deployment is stuck in a transitional state",
		Description: "A deployment has not changed state for longer than the configured threshold and no build lease is being renewed.",
		Severity:    SeverityCritical, Class: ClassManualOnly, Action: ActionInvestigate,
		Recommended: "Inspect the deployment timeline, then cancel it and redeploy. A slow but heartbeat-renewing step is not reported.",
	},
	JobLeaseExpired: {
		Code: JobLeaseExpired, Title: "Build job lease expired",
		Description: "An active build job is claimed by a worker whose lease expired.",
		Severity:    SeverityWarning, Class: ClassManualOnly, Action: ActionInvestigate,
		Recommended: "Check that the worker that owned the lease is gone. Recovery requeues the job or fails the deployment; retry or cancel it if it stays.",
	},
	DockerUnavailable: {
		Code: DockerUnavailable, Title: "Docker engine is unavailable",
		Description: "The Docker API did not answer. Observations from this pass are incomplete, so no repair was attempted.",
		Severity:    SeverityCritical, Class: ClassManualOnly, Action: ActionInvestigate,
		Recommended: "Check the Docker daemon. Dockyard retries with backoff and reconciles when the engine answers again.",
	},
}

// Lookup returns the classification of a code. Unknown codes are manual-only:
// an unknown condition is never repaired automatically.
func Lookup(code Code) Kind {
	if k, ok := kinds[code]; ok {
		return k
	}
	return Kind{
		Code: code, Title: string(code),
		Description: "This drift code has no policy entry.",
		Severity:    SeverityWarning, Class: ClassManualOnly, Action: ActionInvestigate,
		Recommended: "Investigate the resource yourself. Dockyard does not repair conditions it does not classify.",
	}
}

// Decision is the policy result for one observed drift.
type Decision struct {
	Code          Code     `json:"code"`
	Severity      Severity `json:"severity"`
	Class         Class    `json:"class"`
	Action        Action   `json:"action"`
	Automatic     bool     `json:"automatic"`
	NeedsApproval bool     `json:"needs_approval"`
	Manual        bool     `json:"manual_only"`
	Recommended   string   `json:"recommended"`
	// Reason explains, in one sentence, why this class was chosen.
	Reason string `json:"reason"`
}

// Decide maps a code to its decision. It is the only place that turns a class
// into an executable permission.
func Decide(code Code) Decision {
	k := Lookup(code)
	d := Decision{Code: code, Severity: k.Severity, Class: k.Class, Action: k.Action, Recommended: k.Recommended}
	switch k.Class {
	case ClassSafeAutomatic:
		d.Automatic = true
		d.Reason = "the action is non-destructive, idempotent and verified after execution"
	case ClassApprovalRequired:
		d.NeedsApproval = true
		d.Reason = "the action changes a resource that holds state or serves traffic, so a person must approve it"
	default:
		d.Manual = true
		d.Reason = "the action could destroy data, or Dockyard cannot prove the correct outcome, so it never runs automatically"
	}
	return d
}

// SortClass returns the higher-ranked (more restrictive) class.
func SortClass(a, b Class) Class {
	if classRank[b] > classRank[a] {
		return b
	}
	return a
}

// Codes returns every known code, sorted, for documentation and tests.
func Codes() []Code {
	out := make([]Code, 0, len(kinds))
	for c := range kinds {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// Executor reports whether an action has an implementation in this build. A
// policy may name an action while the executor is still missing; callers must
// check this before claiming that a repair is possible, and an approval-required
// action without an executor must never be presented as executable.
func Executor(a Action) bool {
	switch a {
	case ActionResolveObservation, ActionRebuildRoute, ActionRemoveTerminalContainer:
		return true
	// ActionRecreateNetwork creates an empty, ownership-labelled network. It is
	// approval-required and runs only from an approved, claimed proposal.
	case ActionRecreateNetwork:
		return true
	}
	return false
}

// Validate reports a policy table error. It is called from a unit test so an
// inconsistent table cannot ship.
func Validate() error {
	for c, k := range kinds {
		if k.Code != c {
			return fmt.Errorf("kind %q has code %q", c, k.Code)
		}
		if k.Title == "" || k.Recommended == "" {
			return fmt.Errorf("%q is missing a title or a recommendation", c)
		}
		switch k.Class {
		case ClassSafeAutomatic:
			if !Executor(k.Action) {
				return fmt.Errorf("%q claims automatic repair with no executor", c)
			}
		case ClassApprovalRequired, ClassManualOnly:
		default:
			return fmt.Errorf("%q has unknown class %q", c, k.Class)
		}
	}
	return nil
}

const (
	// ContainerRetired records the removal of a container whose deployment is
	// already terminal. The action happened; the row is kept as history.
	ContainerRetired Code = "container_retired"
	// HealthcheckFailing is reported by the health probe, not the pass.
	HealthcheckFailing Code = "healthcheck_failing"
	// DiskPressure is reported by the build loop's statfs check.
	DiskPressure Code = "disk_pressure"
)

func init() {
	kinds[ContainerRetired] = Kind{
		Code: ContainerRetired, Title: "Container of a finished deployment was removed",
		Description: "The container belonged to a deployment in a terminal state, so it is no longer serving.",
		Severity:    SeverityInfo, Class: ClassSafeAutomatic, Action: ActionRemoveTerminalContainer,
		Recommended: "Nothing. The container of a finished deployment is removed and the record is kept as history.",
	}
	kinds[HealthcheckFailing] = Kind{
		Code: HealthcheckFailing, Title: "Health probe is failing",
		Description: "The readiness probe failed repeatedly while the container kept running.",
		Severity:    SeverityWarning, Class: ClassManualOnly, Action: ActionInvestigate,
		Recommended: "Check the health path, port and application logs. Dockyard does not restart a running application on its own.",
	}
	kinds[DiskPressure] = Kind{
		Code: DiskPressure, Title: "Disk pressure on the build filesystem",
		Description: "Used space crossed a configured threshold.",
		Severity:    SeverityWarning, Class: ClassManualOnly, Action: ActionInvestigate,
		Recommended: "Free space, or remove old images and build cache yourself. Dockyard blocks new builds at the critical threshold.",
	}
}
