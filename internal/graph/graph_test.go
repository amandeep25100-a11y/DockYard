package graph

import (
	"reflect"
	"strings"
	"testing"
)

func TestLayersOrderDependenciesFirst(t *testing.T) {
	g, err := New([]string{"frontend", "backend", "db", "worker"}, map[string][]string{
		"frontend": {"backend"},
		"backend":  {"db"},
		"worker":   {"db"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"db"}, {"backend", "worker"}, {"frontend"}}
	if got := g.Layers(); !reflect.DeepEqual(got, want) {
		t.Fatalf("layers = %v, want %v", got, want)
	}
	// Shutdown is the reverse: dependents stop before dependencies.
	if got := g.ShutdownOrder(); strings.Join(got, ",") != "frontend,worker,backend,db" {
		t.Fatalf("shutdown order = %v", got)
	}
}

func TestIndependentServicesShareOneLayer(t *testing.T) {
	g, err := New([]string{"a", "b", "c"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if layers := g.Layers(); len(layers) != 1 || len(layers[0]) != 3 {
		t.Fatalf("independent services must start in parallel, got %v", layers)
	}
}

func TestRefusesCycle(t *testing.T) {
	_, err := New([]string{"a", "b", "c"}, map[string][]string{
		"a": {"b"}, "b": {"c"}, "c": {"a"},
	})
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("expected a cycle error, got %v", err)
	}
}

func TestRefusesMissingAndSelfDependency(t *testing.T) {
	if _, err := New([]string{"a"}, map[string][]string{"a": {"missing"}}); err == nil {
		t.Fatal("a dependency outside the application must be refused")
	}
	if _, err := New([]string{"a"}, map[string][]string{"a": {"a"}}); err == nil {
		t.Fatal("a self-dependency must be refused")
	}
	if _, err := New([]string{"a", "a"}, nil); err == nil {
		t.Fatal("a duplicate service name must be refused")
	}
}
