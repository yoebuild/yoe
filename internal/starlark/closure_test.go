package starlark

import (
	"slices"
	"sort"
	"testing"
)

// makeTestEngine returns an engine pre-populated with a tiny project
// + units suitable for closure-walk testing.
func makeTestEngine() *Engine {
	e := NewEngine()
	e.project = &Project{
		Provides: map[string]string{
			"linux": "linux-generic",
		},
	}
	register := func(u *Unit) {
		e.units[u.Name] = u
	}
	register(&Unit{Environment: AnyEnvironment, Name: "musl", Class: "unit"})
	register(&Unit{Environment: AnyEnvironment, Name: "zlib", Class: "unit", RuntimeDeps: []string{"musl"}})
	register(&Unit{Environment: AnyEnvironment, Name: "openssl", Class: "unit", RuntimeDeps: []string{"musl", "zlib"}})
	register(&Unit{Environment: AnyEnvironment, Name: "openssh", Class: "unit", RuntimeDeps: []string{"openssl", "musl"}})
	register(&Unit{Environment: AnyEnvironment, Name: "linux-generic", Class: "unit"})
	return e
}

func TestClosure_TransitiveResolution(t *testing.T) {
	e := makeTestEngine()
	got, err := e.closure([]string{"openssh"}, "alpine")
	if err != nil {
		t.Fatalf("closure: %v", err)
	}
	want := []string{"musl", "zlib", "openssl", "openssh"}
	if !sameSet(got, want) {
		t.Errorf("got %v, want %v (same set)", got, want)
	}

	// Topo order: dep must come before dependent.
	if idx(got, "musl") > idx(got, "zlib") {
		t.Errorf("musl must come before zlib in %v", got)
	}
	if idx(got, "zlib") > idx(got, "openssl") {
		t.Errorf("zlib must come before openssl in %v", got)
	}
	if idx(got, "openssl") > idx(got, "openssh") {
		t.Errorf("openssl must come before openssh in %v", got)
	}
}

func TestClosure_ProvidesResolution(t *testing.T) {
	e := makeTestEngine()
	// Root "linux" should resolve via provides → "linux-generic".
	got, err := e.closure([]string{"linux"}, "alpine")
	if err != nil {
		t.Fatalf("closure: %v", err)
	}
	if !slices.Contains(got, "linux-generic") {
		t.Errorf("got %v, want linux-generic in result", got)
	}
}

func TestClosure_UnresolvedName(t *testing.T) {
	e := makeTestEngine()
	_, err := e.closure([]string{"never-heard-of-it"}, "alpine")
	if err == nil {
		t.Fatal("want error for unresolved name")
	}
}

func TestClosure_MaterializesSynthetic(t *testing.T) {
	e := makeTestEngine()
	// A synthetic module that provides "openssh-server" (NOT in
	// e.units) and "musl-extra" with a dep on the existing "musl".
	cache := map[string]*Unit{
		"openssh-server": {Environment: AnyEnvironment, Name: "openssh-server", Class: "unit", RuntimeDeps: []string{"musl"}, Module: "alpine.main"},
		"musl-extra":     {Environment: AnyEnvironment, Name: "musl-extra", Class: "unit", RuntimeDeps: []string{"musl"}, Module: "alpine.main"},
	}
	sm := &SyntheticModule{
		Name:   "alpine.main",
		Lookup: func(n string) (*Unit, error) { return cache[n], nil },
		Names:  func() []string { return []string{"openssh-server", "musl-extra"} },
	}
	e.syntheticModules = []*SyntheticModule{sm}

	got, err := e.closure([]string{"openssh-server"}, "alpine")
	if err != nil {
		t.Fatalf("closure: %v", err)
	}
	want := []string{"musl", "openssh-server"}
	if !sameSet(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}

	// Materialization side effect: openssh-server should now be in
	// e.units so BuildDAG sees it.
	if _, ok := e.units["openssh-server"]; !ok {
		t.Error("openssh-server should have been registered into e.units after Lookup")
	}
	// Untouched names stay out of e.units (laziness check).
	if _, ok := e.units["musl-extra"]; ok {
		t.Error("musl-extra was never referenced; should not be in e.units")
	}
}

func TestClosure_PointerStability(t *testing.T) {
	e := makeTestEngine()
	cache := map[string]*Unit{
		"feed-pkg": {Environment: AnyEnvironment, Name: "feed-pkg", Class: "unit", Module: "alpine.main"},
	}
	var lookupCount int
	sm := &SyntheticModule{
		Name: "alpine.main",
		Lookup: func(n string) (*Unit, error) {
			lookupCount++
			return cache[n], nil
		},
		Names: func() []string { return []string{"feed-pkg"} },
	}
	e.syntheticModules = []*SyntheticModule{sm}

	_, err := e.closure([]string{"feed-pkg"}, "alpine")
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.closure([]string{"feed-pkg"}, "alpine")
	if err != nil {
		t.Fatal(err)
	}
	// First closure call materializes via the synthetic walk
	// (Lookup #1 — e.units empty initially, synthetic returns the
	// untagged feed-pkg, walker registers it under the bare name).
	// Second call hits e.units[feed-pkg] on the fast path — no
	// Lookup.
	if lookupCount != 1 {
		t.Errorf("lookupCount = %d, want 1 across two closure calls", lookupCount)
	}
}

func TestClosure_EmptyRoots(t *testing.T) {
	e := makeTestEngine()
	got, err := e.closure(nil, "alpine")
	if err != nil {
		t.Fatalf("closure(nil): %v", err)
	}
	if len(got) != 0 {
		t.Errorf("got %v, want []", got)
	}
}

func TestClosure_Cycle(t *testing.T) {
	// A cycle in runtime_deps: a → b → a. Both must surface in the
	// result (no infinite loop, no error — matching Starlark's old
	// behavior of "append remaining" at the tail).
	e := NewEngine()
	e.project = &Project{Provides: map[string]string{}}
	e.units["a"] = &Unit{Environment: AnyEnvironment, Name: "a", RuntimeDeps: []string{"b"}}
	e.units["b"] = &Unit{Environment: AnyEnvironment, Name: "b", RuntimeDeps: []string{"a"}}

	got, err := e.closure([]string{"a"}, "alpine")
	if err != nil {
		t.Fatalf("closure: %v", err)
	}
	sort.Strings(got)
	want := []string{"a", "b"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func idx(ss []string, target string) int {
	for i, s := range ss {
		if s == target {
			return i
		}
	}
	return -1
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	as := append([]string(nil), a...)
	bs := append([]string(nil), b...)
	sort.Strings(as)
	sort.Strings(bs)
	return slices.Equal(as, bs)
}
