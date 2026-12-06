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
	Queued         State = "QUEUED"
	Cloning        State = "CLONING"
	Building       State = "BUILDING"
	ImageReady     State = "IMAGE_READY"
	Starting       State = "STARTING"
	HealthChecking State = "HEALTH_CHECKING"
	Deploying      State = "DEPLOYING"
	Running        State = "RUNNING"
	Failed         State = "FAILED"
	RollingBack    State = "ROLLING_BACK"
	Cancelled      State = "CANCELLED"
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
	Cloning:        {Building, Failed, Cancelled},
	Building:       {ImageReady, Failed, Cancelled},
	ImageReady:     {Starting, Failed, Cancelled},
	Starting:       {HealthChecking, Failed, Cancelled},
	HealthChecking: {Deploying, Failed, Cancelled},
	Deploying:      {Running, Failed, Superseded}, // superseded: a newer deployment won the promotion race
	Running:        {RollingBack, Superseded, Stopped, Failed},
	RollingBack:    {Running, Failed},
	Failed:         {},
	Cancelled:      {},
	Superseded:     {},
	Stopped:        {},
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
	case Queued, Cloning, Building, ImageReady, Starting, HealthChecking, Deploying, RollingBack, Running:
		return true
	}
	return false
}

// Serving reports whether the deployment may receive traffic.
func Serving(s State) bool { return s == Running }

// All returns every state in a stable order (useful for docs and UI).
func All() []State {
	return []State{Queued, Cloning, Building, ImageReady, Starting, HealthChecking,
		Deploying, Running, Failed, RollingBack, Cancelled, Superseded, Stopped}
}
