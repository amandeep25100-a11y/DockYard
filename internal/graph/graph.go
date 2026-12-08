// Package graph builds and validates the dependency graph of an application.
//
// Startup order and shutdown order are the only things Dockyard derives from it:
// independent services start in parallel, and a service never starts before
// everything it depends on is ready. A cycle is refused, not guessed around.
package graph

import (
	"fmt"
	"sort"
	"strings"
)

// Graph is a validated directed acyclic graph of service names.
type Graph struct {
	names  []string
	edges  map[string][]string // service -> services it depends on
	byName map[string]bool
}

// New validates a dependency map. Missing references and cycles are errors: both
// would make a deployment's startup order impossible to satisfy.
func New(services []string, dependsOn map[string][]string) (*Graph, error) {
	g := &Graph{edges: map[string][]string{}, byName: map[string]bool{}}
	for _, n := range services {
		n = strings.TrimSpace(n)
		if n == "" {
			return nil, fmt.Errorf("a service has an empty name")
		}
		if g.byName[n] {
			return nil, fmt.Errorf("service %q is defined twice", n)
		}
		g.byName[n] = true
		g.names = append(g.names, n)
	}
	sort.Strings(g.names)
	for name, deps := range dependsOn {
		if !g.byName[name] {
			return nil, fmt.Errorf("dependency declared by unknown service %q", name)
		}
		seen := map[string]bool{}
		for _, d := range deps {
			d = strings.TrimSpace(d)
			if d == "" {
				continue
			}
			if !g.byName[d] {
				return nil, fmt.Errorf("service %q depends on %q, which is not part of this application", name, d)
			}
			if d == name {
				return nil, fmt.Errorf("service %q depends on itself", name)
			}
			if seen[d] {
				continue
			}
			seen[d] = true
			g.edges[name] = append(g.edges[name], d)
		}
		sort.Strings(g.edges[name])
	}
	if cycle := g.findCycle(); cycle != nil {
		return nil, fmt.Errorf("the dependency graph contains a cycle: %s", strings.Join(cycle, " -> "))
	}
	return g, nil
}

// Names returns the services in a stable order.
func (g *Graph) Names() []string {
	out := make([]string, len(g.names))
	copy(out, g.names)
	return out
}

// DependsOn returns the direct dependencies of a service.
func (g *Graph) DependsOn(name string) []string {
	out := make([]string, len(g.edges[name]))
	copy(out, g.edges[name])
	return out
}

// Dependents returns the services that depend on the given one (directly).
func (g *Graph) Dependents(name string) []string {
	var out []string
	for _, n := range g.names {
		for _, d := range g.edges[n] {
			if d == name {
				out = append(out, n)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// Layers returns the usual topological levels: every service in layer N depends
// only on services in layers < N, so a layer can start in parallel.
func (g *Graph) Layers() [][]string {
	remaining := map[string][]string{}
	for _, n := range g.names {
		deps := make([]string, len(g.edges[n]))
		copy(deps, g.edges[n])
		remaining[n] = deps
	}
	var layers [][]string
	done := map[string]bool{}
	for len(done) < len(g.names) {
		var layer []string
		for _, n := range g.names {
			if done[n] {
				continue
			}
			ready := true
			for _, d := range remaining[n] {
				if !done[d] {
					ready = false
					break
				}
			}
			if ready {
				layer = append(layer, n)
			}
		}
		if len(layer) == 0 {
			// New() rejects cycles, so this is unreachable; returning what is
			// left is still safer than looping forever.
			return append(layers, g.undone(done))
		}
		sort.Strings(layer)
		for _, n := range layer {
			done[n] = true
		}
		layers = append(layers, layer)
	}
	return layers
}

// ShutdownOrder is the reverse start order: dependents stop before their
// dependencies, so a database never goes away under a running backend.
func (g *Graph) ShutdownOrder() []string {
	layers := g.Layers()
	var out []string
	for i := len(layers) - 1; i >= 0; i-- {
		layer := append([]string{}, layers[i]...)
		sort.Sort(sort.Reverse(sort.StringSlice(layer)))
		out = append(out, layer...)
	}
	return out
}

func (g *Graph) undone(done map[string]bool) []string {
	var out []string
	for _, n := range g.names {
		if !done[n] {
			out = append(out, n)
		}
	}
	return out
}

func (g *Graph) findCycle() []string {
	const (
		white = 0
		grey  = 1
		black = 2
	)
	color := map[string]int{}
	var stack []string
	var cycle []string
	var visit func(string) bool
	visit = func(n string) bool {
		color[n] = grey
		stack = append(stack, n)
		for _, d := range g.edges[n] {
			switch color[d] {
			case grey:
				// Trim the stack to the cycle itself.
				for i, s := range stack {
					if s == d {
						cycle = append(append([]string{}, stack[i:]...), d)
						return true
					}
				}
				cycle = []string{n, d}
				return true
			case white:
				if visit(d) {
					return true
				}
			}
		}
		stack = stack[:len(stack)-1]
		color[n] = black
		return false
	}
	for _, n := range g.names {
		if color[n] == white && visit(n) {
			return cycle
		}
	}
	return nil
}
