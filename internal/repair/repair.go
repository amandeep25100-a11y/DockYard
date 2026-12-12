// Package repair executes approved infrastructure repairs.
//
// It is deliberately small. An executor exists only for an operation Dockyard
// can prove: the subject must carry Dockyard's ownership labels, the operation
// must be idempotent, and the result must be verified by re-reading the engine.
// An operation without an executor here stays manual, whatever its policy says.
//
// The approval decision is not made here. This package runs only after the
// proposal is approved and the caller has claimed the execution row, so two
// callers can never run the same repair.
package repair

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/dockyard/dockyard/internal/docker"
	"github.com/dockyard/dockyard/internal/proposals"
	"github.com/dockyard/dockyard/internal/reconcile"
)

// ErrNoExecutor reports that the proposal names an operation this build cannot
// perform. It is not a failure of the resource.
var ErrNoExecutor = errors.New("no verified executor exists for this repair")

// ErrOwnership reports that a resource with the target name exists but Dockyard
// cannot prove it owns it. The repair stops and a person must look.
var ErrOwnership = errors.New("a resource with this name exists and Dockyard cannot prove ownership")

// NetworkPlan is the immutable change of a network recreation proposal.
type NetworkPlan struct {
	Action      string            `json:"action"`
	Network     string            `json:"network"`
	ProjectSlug string            `json:"project_slug"`
	Labels      map[string]string `json:"labels"`
}

// NetworkName is the single naming rule for a project network. It matches the
// name the worker creates, so a repair can never target a different network.
func NetworkName(slug string) string {
	name := "dockyard-project-" + slug
	if len(name) > 60 {
		name = name[:60]
	}
	return strings.TrimRight(name, "-")
}

// NetworkFingerprint is the identity of the observed state of a network at the
// moment a proposal is made or executed. It covers existence and ownership, so
// a network that appeared, disappeared or changed owner since the proposal
// makes the proposal stale.
func NetworkFingerprint(network, slug string, exists, owned bool) string {
	form := struct {
		Subject string `json:"subject"`
		Network string `json:"network"`
		Project string `json:"project"`
		Exists  bool   `json:"exists"`
		Owned   bool   `json:"owned"`
	}{"network", network, slug, exists, owned}
	raw, _ := json.Marshal(form)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// BuildNetworkPlan builds the change, the preconditions and the fingerprint of
// a proposal to recreate a missing project network. It refuses to build a plan
// for a network that is not the project's own network name.
func BuildNetworkPlan(slug, network string) (change map[string]any, preconditions map[string]any, fingerprint string, err error) {
	if slug == "" || network == "" {
		return nil, nil, "", errors.New("a network repair needs a project slug and a network name")
	}
	if network != NetworkName(slug) {
		return nil, nil, "", fmt.Errorf("network %q is not the network of project %q", network, slug)
	}
	labels := map[string]string{"dockyard.managed": "true", "dockyard.project": slug}
	change = map[string]any{
		"action": "recreate_network", "network": network, "project_slug": slug, "labels": labels,
	}
	preconditions = map[string]any{
		"network_absent":  true,
		"expected_labels": labels,
		"project_slug":    slug,
	}
	return change, preconditions, NetworkFingerprint(network, slug, false, false), nil
}

// Observation is the actual state of a repair subject read from the engine.
type Observation struct {
	Exists bool              `json:"exists"`
	Owned  bool              `json:"owned"`
	ID     string            `json:"id,omitempty"`
	Labels map[string]string `json:"labels,omitempty"`
	// Detail explains an unexpected state in one sentence.
	Detail string `json:"detail,omitempty"`
}

// Outcome is the result of an execution attempt.
type Outcome struct {
	// Executed reports that the engine was changed by this call.
	Executed bool `json:"executed"`
	// Verified reports that the intended postcondition was read back.
	Verified bool           `json:"verified"`
	Detail   map[string]any `json:"detail,omitempty"`
}

// Executor performs the narrow, verified repairs Dockyard supports.
type Executor struct {
	DK  *docker.Client
	Log *slog.Logger
}

func New(dk *docker.Client, log *slog.Logger) *Executor {
	return &Executor{DK: dk, Log: log}
}

// Plan reads the immutable change of a proposal. It refuses a change whose
// action does not match the proposal's symptom, so a proposal cannot be used to
// run an operation it did not describe.
func Plan(p proposals.Proposal) (NetworkPlan, error) {
	if p.SymptomCode != string(reconcile.NetworkMissing) {
		return NetworkPlan{}, ErrNoExecutor
	}
	var plan NetworkPlan
	if err := json.Unmarshal(p.ProposedChange, &plan); err != nil {
		return NetworkPlan{}, fmt.Errorf("read the proposed change: %w", err)
	}
	if plan.Action != "recreate_network" || plan.Network == "" || plan.ProjectSlug == "" {
		return NetworkPlan{}, errors.New("the proposed change is not a complete network recreation")
	}
	if plan.Network != NetworkName(plan.ProjectSlug) {
		return NetworkPlan{}, fmt.Errorf("the proposed network %q does not belong to project %q", plan.Network, plan.ProjectSlug)
	}
	return plan, nil
}

// Observe reads the current state of the subject. It changes nothing.
func (e *Executor) Observe(ctx context.Context, p proposals.Proposal) (Observation, string, error) {
	plan, err := Plan(p)
	if err != nil {
		return Observation{}, "", err
	}
	info, err := e.DK.InspectNetwork(ctx, plan.Network)
	if docker.IsNotFound(err) {
		return Observation{Exists: false, Detail: "the network does not exist"},
			NetworkFingerprint(plan.Network, plan.ProjectSlug, false, false), nil
	}
	if err != nil {
		return Observation{}, "", err
	}
	owned := info.Labels["dockyard.managed"] == "true" && info.Labels["dockyard.project"] == plan.ProjectSlug
	obs := Observation{Exists: true, Owned: owned, ID: info.ID, Labels: info.Labels}
	if !owned {
		obs.Detail = "the network exists but its labels do not prove ownership by this project"
	}
	return obs, NetworkFingerprint(plan.Network, plan.ProjectSlug, true, owned), nil
}

// Execute performs the repair and verifies it. It re-reads the subject first,
// so a race that created the network after the claim is not overwritten.
func (e *Executor) Execute(ctx context.Context, p proposals.Proposal) (Outcome, error) {
	plan, err := Plan(p)
	if err != nil {
		return Outcome{}, err
	}
	obs, _, err := e.Observe(ctx, p)
	if err != nil {
		return Outcome{}, err
	}
	if obs.Exists {
		if obs.Owned {
			// Another actor created the correct network. The repair is no
			// longer necessary; nothing is changed and nothing is claimed.
			return Outcome{Executed: false, Verified: true,
				Detail: map[string]any{"already_present": true, "network_id": obs.ID}}, nil
		}
		return Outcome{Executed: false, Verified: false,
			Detail: map[string]any{"network_id": obs.ID, "labels": obs.Labels}}, ErrOwnership
	}
	id, err := e.DK.CreateNetwork(ctx, plan.Network, plan.Labels)
	if err != nil {
		return Outcome{Executed: false}, fmt.Errorf("create network: %w", err)
	}
	verified, verr := e.DK.InspectNetwork(ctx, plan.Network)
	if verr != nil {
		return Outcome{Executed: true}, fmt.Errorf("verify network after creation: %w", verr)
	}
	ok := verified.ID != "" &&
		verified.Labels["dockyard.managed"] == "true" &&
		verified.Labels["dockyard.project"] == plan.ProjectSlug
	out := Outcome{Executed: true, Verified: ok, Detail: map[string]any{
		"network_id": verified.ID, "labels": verified.Labels, "labels_verified": ok,
	}}
	if !ok {
		return out, errors.New("the created network did not verify its ownership labels")
	}
	if id != verified.ID {
		out.Detail["reported_network_id"] = id
	}
	return out, nil
}
