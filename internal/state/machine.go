// Package state defines Dockyard's deployment state machine.
//
// The machine is deliberately data-driven: the transition table is the single
// source of truth used by the API, the worker and the tests. Persisting a state
// change always happens as a conditional UPDATE (... WHERE state = <expected>),
// so a state that is not reachable through this table cannot be written by a
// concurrent process.
package state

import (
	"errors"
	"fmt"
)

type State string

const (
	Queued  State = "QUEUED"
	Cloning State = "CLONING"
	// Inspecting and Preflight exist so the pipeline records what the repository
	// actually contains before a build starts. They last milliseconds to seconds
	// and never replace a human decision: a blocking finding goes to DIAGNOSING.
	Inspecting State = "INSPECTING"
	Preflight  State = "PREFLIGHT"
	Building   State = "BUILDING"
	// VerifyingImage confirms the image really exists and records its digest
	// before anything tries to run it.
	VerifyingImage State = "VERIFYING_IMAGE"
	ImageReady     State = "IMAGE_READY"
	Starting       State = "STARTING"
	HealthChecking State = "HEALTH_CHECKING"
	Deploying      State = "DEPLOYING"
	Running        State = "RUNNING"
	Failed         State = "FAILED"
	RollingBack    State = "ROLLING_BACK"
	Cancelled      State = "CANCELLED"
	// The diagnosis loop. A failure enters DIAGNOSING from any pre-runtime
	// state; a permitted repair moves DIAGNOSING → REMEDIATION_PLANNED →
	// REMEDIATING → BUILDING (the rebuild). FAILED remains terminal, so a
	// deployment is either recovered or failed, never both.
	Diagnosing         State = "DIAGNOSING"
	RemediationPlanned State = "REMEDIATION_PLANNED"
	Remediating        State = "REMEDIATING"
	// Superseded and Stopped are extensions to the brief's state list. A
	// deployment that has been replaced by a newer healthy one must not remain
	// RUNNING (that would make "which deployment serves traffic?" ambiguous),
	// and a manually stopped deployment is distinct from a failed one.
	Superseded State = "SUPERSEDED"
	Stopped    State = "STOPPED"
)

var ErrInvalidTransition = errors.New("invalid deployment state transition")

// transitions is the complete legal edge set.
var transitions = map[State][]State{
	Queued:         {Cloning, ImageReady, Cancelled}, // ImageReady only for rollbacks that reuse an existing image
	Cloning:        {Inspecting, Building, Diagnosing, Failed, Cancelled},
	Inspecting:     {Preflight, Diagnosing, Failed, Cancelled},
	Preflight:      {Building, Diagnosing, Failed, Cancelled},
	Building:       {VerifyingImage, ImageReady, Diagnosing, Failed, Cancelled},
	VerifyingImage: {ImageReady, Diagnosing, Failed, Cancelled},
	ImageReady:     {Starting, Failed, Cancelled},
	Starting:       {HealthChecking, Failed, Cancelled},
	HealthChecking: {Deploying, Diagnosing, Failed, Cancelled},
	Deploying:      {Running, Failed, Superseded}, // superseded: a newer deployment won the promotion race
	Running:        {RollingBack, Superseded, Stopped, Failed},
	RollingBack:    {Running, Failed},
	Diagnosing:     {RemediationPlanned, Failed, Cancelled},
	// REMEDIATION_PLANNED → FAILED is the "waiting for you" exit: a repair that
	// needs approval never blocks a worker.
	RemediationPlanned: {Remediating, Diagnosing, Failed, Cancelled},
	Remediating:        {Building, Starting, Diagnosing, Failed, Cancelled},
	Failed:             {},
	Cancelled:          {},
	Superseded:         {},
	Stopped:            {},
}

func Parse(s string) (State, error) {
	st := State(s)
	if _, ok := transitions[st]; !ok {
		return "", fmt.Errorf("unknown deployment state %q", s)
	}
	return st, nil
}

// CanTransition reports whether from → to is a legal edge.
func CanTransition(from, to State) bool {
	for _, candidate := range transitions[from] {
		if candidate == to {
			return true
		}
	}
	return false
}

// Validate returns an error describing why a transition is illegal.
func Validate(from, to State) error {
	if _, ok := transitions[from]; !ok {
		return fmt.Errorf("%w: unknown source state %q", ErrInvalidTransition, from)
	}
	if _, ok := transitions[to]; !ok {
		return fmt.Errorf("%w: unknown target state %q", ErrInvalidTransition, to)
	}
	if !CanTransition(from, to) {
		return fmt.Errorf("%w: %s → %s", ErrInvalidTransition, from, to)
	}
	return nil
}

// Terminal reports whether no further transitions are possible.
func Terminal(s State) bool { return len(transitions[s]) == 0 }

// Active reports whether the deployment still exists as operational state and
// may therefore be failed or cancelled. RUNNING is active: a running container
// that dies must be reported as FAILED, not silently ignored.
func Active(s State) bool {
	switch s {
	case Queued, Cloning, Inspecting, Preflight, Building, VerifyingImage, ImageReady,
		Starting, HealthChecking, Deploying, RollingBack, Running,
		Diagnosing, RemediationPlanned, Remediating:
		return true
	}
	return false
}

// Serving reports whether the deployment may receive traffic.
func Serving(s State) bool { return s == Running }

// All returns every state in a stable order (useful for docs and UI).
func All() []State {
	return []State{Queued, Cloning, Inspecting, Preflight, Building, VerifyingImage,
		ImageReady, Starting, HealthChecking, Deploying, Running, Failed, RollingBack,
		Cancelled, Superseded, Stopped, Diagnosing, RemediationPlanned, Remediating}
}

// Phase maps every state to the pipeline phase shown in the deployment timeline.
func Phase(s State) string {
	switch s {
	case Queued, Cloning:
		return "source"
	case Inspecting, Preflight:
		return "inspection"
	case Building, VerifyingImage, ImageReady:
		return "build"
	case Starting, HealthChecking, Deploying:
		return "verification"
	case Running:
		return "serving"
	case Diagnosing, RemediationPlanned, Remediating:
		return "recovery"
	}
	return "finished"
}
