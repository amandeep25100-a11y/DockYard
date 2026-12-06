package state

import (
	"errors"
	"testing"
)

func TestHappyPath(t *testing.T) {
	path := []State{Queued, Cloning, Building, ImageReady, Starting, HealthChecking, Deploying, Running, Superseded}
	for i := 1; i < len(path); i++ {
		if err := Validate(path[i-1], path[i]); err != nil {
			t.Fatalf("expected %s → %s to be legal: %v", path[i-1], path[i], err)
		}
	}
}

func TestRollbackReuseIsExplicitlyAllowed(t *testing.T) {
	if err := Validate(Queued, ImageReady); err != nil {
		t.Fatalf("rollback image reuse should be allowed: %v", err)
	}
	// But generic skipping is still rejected: no jumping from QUEUED to RUNNING.
	if err := Validate(Queued, Running); err == nil {
		t.Fatal("QUEUED → RUNNING must be rejected")
	}
	if err := Validate(Building, Starting); err == nil {
		t.Fatal("BUILDING → STARTING must be rejected")
	}
}

func TestInvalidTransitions(t *testing.T) {
	cases := [][2]State{
		{Building, Running},
		{Running, Building},
		{Failed, Running},
		{Cancelled, Queued},
		{Superseded, Running},
		{Stopped, Running},
		{Deploying, HealthChecking},
		{Cloning, ImageReady},
	}
	for _, c := range cases {
		if err := Validate(c[0], c[1]); !errors.Is(err, ErrInvalidTransition) {
			t.Fatalf("%s → %s must be rejected, got %v", c[0], c[1], err)
		}
	}
}

func TestTerminalStates(t *testing.T) {
	for _, s := range []State{Failed, Cancelled, Superseded, Stopped} {
		if !Terminal(s) {
			t.Fatalf("%s should be terminal", s)
		}
		if Active(s) {
			t.Fatalf("%s should not be active", s)
		}
	}
	if Terminal(Running) || !Serving(Running) {
		t.Fatal("RUNNING should be non-terminal and serving")
	}
	// A RUNNING deployment can still fail: the container may exit at any time.
	if !Active(Running) {
		t.Fatal("RUNNING must be active so a crashed container can be failed")
	}
	if err := Validate(Running, Failed); err != nil {
		t.Fatalf("RUNNING → FAILED must be legal: %v", err)
	}
	if err := Validate(Deploying, Superseded); err != nil {
		t.Fatalf("DEPLOYING → SUPERSEDED must be legal for a promotion race: %v", err)
	}
}

func TestUnknownStates(t *testing.T) {
	if _, err := Parse("RUNNING "); err == nil {
		t.Fatal("trimmed variants must not parse")
	}
	if err := Validate(State("NOPE"), Running); err == nil {
		t.Fatal("unknown source must be rejected")
	}
	if err := Validate(Running, State("NOPE")); err == nil {
		t.Fatal("unknown target must be rejected")
	}
}

func TestEveryStateReachable(t *testing.T) {
	seen := map[State]bool{Queued: true}
	queue := []State{Queued}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, next := range transitions[cur] {
			if !seen[next] {
				seen[next] = true
				queue = append(queue, next)
			}
		}
	}
	for _, s := range All() {
		if !seen[s] {
			t.Fatalf("state %s is unreachable from QUEUED", s)
		}
	}
}
