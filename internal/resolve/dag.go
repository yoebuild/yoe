package resolve

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// DAG represents the dependency graph of all units in a project.
//
// A DAG is immutable once BuildDAG returns it, so the topological order
// is computed at most once and reused. Callers ask for it repeatedly —
// the executor to schedule, the hasher to walk deps before dependents,
// the TUI to render — and on a Debian-scale project that walk is not
// free. Not safe for concurrent first use; every caller sorts before
// starting workers.
type DAG struct {
	Nodes map[yoestar.UnitKey]*Node

	order    []yoestar.UnitKey
	orderErr error
	sorted   bool

	// proj and distro are what BuildDAG was called with, kept so the
	// graph of another distro can be built on first need (CrossDAG).
	// proj also supplies the project-level hash inputs.
	proj   *yoestar.Project
	distro yoestar.Environment
	cross  map[yoestar.Environment]*crossDAG
}

type crossDAG struct {
	dag *DAG
	err error
}

// Node represents a unit in the dependency graph.
type Node struct {
	Key   yoestar.UnitKey
	Unit  *yoestar.Unit
	Deps  []yoestar.UnitKey // build-time dependencies
	Rdeps []yoestar.UnitKey // reverse dependencies (computed)
	// Cross lists the units this one needs from another distro's build
	// (output_deps). They are not nodes of this graph: each lives
	// in the graph CrossDAG returns for its distro.
	Cross []yoestar.CrossDep
}

// BuildDAG constructs a dependency graph from a loaded project. When
// effectiveDistro is non-empty, deps are resolved through the per-
// distro view of proj.Provides so virtual references (e.g.
// container="toolchain") pick the variant matching the consuming
// closure. Per-distro filtering of which units appear in the DAG is
// applied AFTER iteration — same-name cross-distro collisions land
// in the catalog at most once, and the DAG passes them through; the
// build executor's per-name filter restricts what actually builds.
func BuildDAG(proj *yoestar.Project, effectiveDistro yoestar.Environment) (*DAG, error) {
	dag := &DAG{Nodes: make(map[yoestar.UnitKey]*Node), proj: proj, distro: effectiveDistro}

	// Pick the unit source. Per-distro view when distro is known —
	// the closure walker's resolution has already settled — so
	// cross-distro same-name collisions yield the right variant in
	// the DAG node.
	//
	// When iterating the per-distro view, unresolvable deps are
	// SKIPPED rather than erroring: an untagged unit (module-core's
	// nodejs-hello) may pull in a dep (nodejs) provided only by a
	// different distro's feed. That's fine — nodejs-hello isn't in
	// any debian image's closure, the build executor's filter
	// prunes it, and the dep validation needn't second-guess
	// catalog completeness. For the distro-less iteration path,
	// missing deps still error to preserve the older invariant
	// callers (describe, graph, refs) rely on.
	var units map[string]*yoestar.Unit
	allowMissingDeps := false
	if effectiveDistro != "" && proj.DistroViews != nil {
		if view, ok := proj.DistroViews[effectiveDistro]; ok {
			units = view
			allowMissingDeps = true
		}
	}
	if units == nil {
		// Distro-less path: collect one entry per unit name across
		// every module via AllUnits. First match wins — same as the
		// legacy flat catalog's registration-order-wins behavior.
		units = map[string]*yoestar.Unit{}
		for name, u := range proj.AllUnits() {
			if _, ok := units[name]; !ok {
				units[name] = u
			}
		}
	}

	// Add all units as nodes.
	// For image units, Artifacts are also dependencies (they must be built
	// before the image can be assembled).
	//
	// A unit's build/task container, when it names a container *unit*
	// (not an external image like "golang:1.24"), is also a build-time
	// dependency: the container image must exist before any task runs
	// inside it. Classes that compile (module-core) declare this in deps
	// explicitly, but prebuilt classes like alpine_pkg set deps=[] and
	// only container="toolchain-musl" — without this implicit edge the
	// container is never scheduled and `docker run` fails on a missing
	// image. (The old EnsureImage() was removed when containers became
	// DAG-participating units.)
	for name, unit := range units {
		// Resolve distro context once: prefer the caller's
		// effectiveDistro (the image being built), then the unit's
		// own tag for untagged-source-unit standalone builds.
		resolveDistro := effectiveDistro
		if resolveDistro == "" {
			resolveDistro = unit.Environment.BuildFor()
		}
		// DepsForDistro merges unit.Deps with any distro-specific
		// additions (distro_deps[resolveDistro]) so a unit that says
		// "python3" on alpine and "python3.11" on debian gets the
		// right per-consumer build edges. Plain unit.Deps when no
		// per-distro entry exists.
		deps := append([]string{}, unit.DepsForDistro(resolveDistro)...)
		if unit.Class == "image" {
			deps = append(deps, unit.Artifacts...)
		}
		deps = appendContainerDeps(deps, proj, units, unit, resolveDistro)
		// Build-time dep on a feed-materialized split package (e.g.
		// Debian's python3.11 wrapper) pulls in the package's runtime
		// closure as additional build-time edges, so the actual
		// interpreter (python3.11-minimal), library (libpython3.11-
		// minimal), and stdlib (libpython3.11-stdlib) are scheduled
		// and staged before this unit runs its tasks. Alpine's
		// monolithic apks usually have an empty runtime closure of
		// their own, so the union is a no-op for the alpine path.
		// Image artifacts use their own runtime closure pass at
		// rootfs assembly time, so skip the expansion for them.
		if unit.Class != "image" {
			deps = appendRuntimeClosureOfDeps(deps, units, name, resolveDistro)
		}
		// Every node of this graph is built for the one environment the
		// graph was asked for, so a dependency's key differs from its
		// consumer's only in the name.
		key := yoestar.UnitKey{Environment: effectiveDistro, Name: name}
		node := &Node{Key: key, Unit: unit}
		for _, dep := range resolveDeps(deps, proj, resolveDistro) {
			node.Deps = append(node.Deps, yoestar.UnitKey{Environment: effectiveDistro, Name: dep})
		}
		// Only a build with a known consuming distro has "another"
		// distro to depend on.
		for _, c := range unit.CrossDepsFor(effectiveDistro) {
			if r := proj.ResolveProvidesForDistro(c.Unit, c.Environment); r != "" {
				c.Unit = r
			}
			node.Cross = append(node.Cross, c)
		}
		dag.Nodes[key] = node
	}

	// Validate that all dependencies exist and compute reverse deps.
	// In the per-distro-view iteration mode, drop edges to missing
	// deps silently: an untagged unit's dep on a feed-only name (e.g.
	// nodejs-hello → nodejs from alpine.main) is naturally
	// unresolvable in the debian view but doesn't represent a real
	// failure — the unit isn't reached by any debian image's closure.
	for key, node := range dag.Nodes {
		filtered := node.Deps[:0]
		for _, dep := range node.Deps {
			target, ok := dag.Nodes[dep]
			if !ok {
				if allowMissingDeps {
					continue
				}
				return nil, fmt.Errorf("unit %q depends on %q, which does not exist", key.Name, dep.Name)
			}
			filtered = append(filtered, dep)
			target.Rdeps = append(target.Rdeps, key)
		}
		node.Deps = filtered
	}

	// Sort rdeps for deterministic output
	for _, node := range dag.Nodes {
		SortKeys(node.Rdeps)
	}

	return dag, nil
}

// resolveDeps walks a deps list and replaces any virtual names with the
// concrete unit providing them. Per R9, the resolution is distro-aware
// — when distro is set, ResolveProvidesForDistro picks the candidate
// whose Distro matches. When distro is "", falls back to the global
// proj.Provides table.
func resolveDeps(deps []string, proj *yoestar.Project, distro yoestar.Environment) []string {
	out := make([]string, 0, len(deps))
	seen := make(map[string]bool, len(deps))
	for _, d := range deps {
		resolved := proj.ResolveProvidesForDistro(d, distro)
		if resolved == "" {
			resolved = d
		}
		if seen[resolved] {
			continue
		}
		seen[resolved] = true
		out = append(out, resolved)
	}
	return out
}

// appendRuntimeClosureOfDeps walks the runtime_deps of each entry
// already in deps and appends every transitively-reachable runtime
// dep. The walk is bounded by `units` (the per-distro view from
// BuildDAG), and the consuming unit's own name is excluded so a
// unit that depends on itself's runtime closure doesn't loop. The
// per-distro runtime-deps merge (RuntimeDepsForDistro) applies, so
// distro_runtime_deps additions on a transitive dep show up in the
// consumer's closure under the right consuming distro.
//
// Only runtime deps that name a unit present in `units` become build
// edges: the expansion exists to schedule those units before the
// consumer builds, so a name with no unit in this view can't be
// scheduled and would only create a dangling edge. This matters for
// the distro-less union catalog, where a same-name unit (e.g.
// "python3") may non-deterministically resolve to the Debian variant
// whose runtime closure references split-package names (python3-
// minimal, …) that only exist in the Debian view. Skipping the
// unmaterialized names keeps the distro-less DAG valid regardless of
// which variant the union catalog happened to pick, while the per-
// distro views — where the split packages do resolve — still pull
// them in.
func appendRuntimeClosureOfDeps(deps []string, units map[string]*yoestar.Unit, self string, distro yoestar.Environment) []string {
	seen := make(map[string]bool, len(deps))
	for _, d := range deps {
		seen[d] = true
	}
	queue := append([]string{}, deps...)
	for i := 0; i < len(queue); i++ {
		u, ok := units[queue[i]]
		if !ok {
			continue
		}
		for _, r := range u.RuntimeDepsForDistro(distro) {
			if r == self || seen[r] {
				continue
			}
			seen[r] = true
			if _, ok := units[r]; !ok {
				continue // no unit to schedule in this view; don't add a dangling edge
			}
			deps = append(deps, r)
			queue = append(queue, r)
		}
	}
	return deps
}

// appendContainerDeps adds a build edge for each container unit the
// unit's tasks run inside — the container image has to exist before any
// task can run in it. Resolution goes through resolve.ContainerRef so
// what gets scheduled here is exactly what the executor later runs.
//
// External images and names that resolve to nothing this project defines
// are skipped: neither is something yoe builds, and adding an edge to a
// name with no unit would only create a dangling dep.
func appendContainerDeps(deps []string, proj *yoestar.Project, units map[string]*yoestar.Unit, unit *yoestar.Unit, distro yoestar.Environment) []string {
	seen := make(map[string]bool, len(deps))
	for _, d := range deps {
		seen[d] = true
	}
	for _, ref := range ContainerRefsOf(proj, unit, distro) {
		// A container unit that builds inside itself must not depend on
		// itself, which would be a cycle in the build order.
		if ref.External || ref.Name == unit.Name || seen[ref.Name] {
			continue
		}
		if _, ok := units[ref.Name]; !ok {
			continue
		}
		seen[ref.Name] = true
		deps = append(deps, ref.Name)
	}
	return deps
}

// CompareKeys orders keys by environment, then name.
func CompareKeys(a, b yoestar.UnitKey) int {
	if c := strings.Compare(string(a.Environment), string(b.Environment)); c != 0 {
		return c
	}
	return strings.Compare(a.Name, b.Name)
}

// SortKeys sorts keys by environment, then name, so output that lists
// keys is reproducible.
func SortKeys(keys []yoestar.UnitKey) {
	slices.SortFunc(keys, CompareKeys)
}

// Key returns the key of the unit called name in this graph, which
// holds one environment's build.
func (d *DAG) Key(name string) yoestar.UnitKey {
	return yoestar.UnitKey{Environment: d.distro, Name: name}
}

// TopologicalSort returns units in build order (dependencies before
// dependents), or an error if the graph contains a cycle. The result is
// memoized; callers must not modify the returned slice.
func (d *DAG) TopologicalSort() ([]yoestar.UnitKey, error) {
	if !d.sorted {
		d.order, d.orderErr = d.topologicalSort()
		d.sorted = true
	}
	return d.order, d.orderErr
}

func (d *DAG) topologicalSort() ([]yoestar.UnitKey, error) {
	// Kahn's algorithm. inDegree[x] is how many deps x is waiting on, so a
	// unit becomes schedulable when it reaches zero.
	inDegree := make(map[yoestar.UnitKey]int, len(d.Nodes))
	for key, node := range d.Nodes {
		inDegree[key] = len(node.Deps)
	}

	// Queue starts with nodes that have no dependencies
	var queue []yoestar.UnitKey
	for key, deg := range inDegree {
		if deg == 0 {
			queue = append(queue, key)
		}
	}
	SortKeys(queue) // deterministic order

	var order []yoestar.UnitKey
	for len(queue) > 0 {
		// Pop first
		key := queue[0]
		queue = queue[1:]
		order = append(order, key)

		// For each node that depends on this one, decrement in-degree
		node := d.Nodes[key]
		for _, rdep := range node.Rdeps {
			inDegree[rdep]--
			if inDegree[rdep] == 0 {
				queue = append(queue, rdep)
				SortKeys(queue) // keep deterministic
			}
		}
	}

	if len(order) != len(d.Nodes) {
		// Find the cycle for a useful error message
		var cycleNodes []string
		for key, deg := range inDegree {
			if deg > 0 {
				cycleNodes = append(cycleNodes, key.Name)
			}
		}
		sort.Strings(cycleNodes)
		return nil, fmt.Errorf("dependency cycle detected involving: %s", strings.Join(cycleNodes, ", "))
	}

	return order, nil
}

// DepsOf returns the transitive dependencies of a unit (not including itself).
func (d *DAG) DepsOf(key yoestar.UnitKey) ([]yoestar.UnitKey, error) {
	if _, ok := d.Nodes[key]; !ok {
		return nil, fmt.Errorf("unit %q not found", key.Name)
	}

	visited := make(map[yoestar.UnitKey]bool)
	var result []yoestar.UnitKey

	var walk func(n yoestar.UnitKey)
	walk = func(n yoestar.UnitKey) {
		node := d.Nodes[n]
		for _, dep := range node.Deps {
			if !visited[dep] {
				visited[dep] = true
				result = append(result, dep)
				walk(dep)
			}
		}
	}

	walk(key)
	SortKeys(result)
	return result, nil
}

// TransitiveDeps returns all transitive dependencies of a node
// in topological order (deepest deps first). This is used to assemble
// per-unit sysroots from declared dependencies.
func (d *DAG) TransitiveDeps(key yoestar.UnitKey) []yoestar.UnitKey {
	visited := map[yoestar.UnitKey]bool{}
	var result []yoestar.UnitKey
	var walk func(n yoestar.UnitKey)
	walk = func(n yoestar.UnitKey) {
		if visited[n] {
			return
		}
		visited[n] = true
		if node, ok := d.Nodes[n]; ok {
			for _, dep := range node.Deps {
				walk(dep)
			}
		}
		result = append(result, n)
	}
	// Walk deps of the target, not the target itself
	if node, ok := d.Nodes[key]; ok {
		for _, dep := range node.Deps {
			walk(dep)
		}
	}
	return result
}

// RdepsOf returns the transitive reverse dependencies (what depends on key).
func (d *DAG) RdepsOf(key yoestar.UnitKey) ([]yoestar.UnitKey, error) {
	if _, ok := d.Nodes[key]; !ok {
		return nil, fmt.Errorf("unit %q not found", key.Name)
	}

	visited := make(map[yoestar.UnitKey]bool)
	var result []yoestar.UnitKey

	var walk func(n yoestar.UnitKey)
	walk = func(n yoestar.UnitKey) {
		node := d.Nodes[n]
		for _, rdep := range node.Rdeps {
			if !visited[rdep] {
				visited[rdep] = true
				result = append(result, rdep)
				walk(rdep)
			}
		}
	}

	walk(key)
	SortKeys(result)
	return result, nil
}

// CrossDAG returns the dependency graph of another distro's build, for
// resolving this graph's cross-distro dependencies. It is built on first
// need and reused; like TopologicalSort it is not safe for concurrent
// first use, so callers resolve it before starting workers.
func (d *DAG) CrossDAG(distro yoestar.Environment) (*DAG, error) {
	if c, ok := d.cross[distro]; ok {
		return c.dag, c.err
	}
	if d.cross == nil {
		d.cross = map[yoestar.Environment]*crossDAG{}
	}
	c := &crossDAG{}
	if d.proj == nil {
		c.err = fmt.Errorf("no project to resolve distro %q from", distro)
	} else {
		c.dag, c.err = BuildDAG(d.proj, distro)
	}
	d.cross[distro] = c
	return c.dag, c.err
}

// CrossDistros returns the sorted set of other distros that units in
// names depend on. An empty names means every unit in the graph.
func (d *DAG) CrossDistros(names []yoestar.UnitKey) []yoestar.Environment {
	seen := map[yoestar.Environment]bool{}
	add := func(n *Node) {
		for _, c := range n.Cross {
			seen[c.Environment] = true
		}
	}
	if len(names) == 0 {
		for _, n := range d.Nodes {
			add(n)
		}
	} else {
		for _, name := range names {
			if n, ok := d.Nodes[name]; ok {
				add(n)
			}
		}
	}
	out := make([]yoestar.Environment, 0, len(seen))
	for dist := range seen {
		out = append(out, dist)
	}
	slices.Sort(out)
	return out
}

// CheckCross verifies that every cross-distro dependency of unit name can
// be built: the other distro's graph has the target, everything the
// target needs is there too, and nothing it needs depends on a third
// distro in turn.
//
// The second check exists because a per-distro graph drops a dependency
// it has no unit for. That is right for an untagged unit no image of the
// distro uses, and wrong here, where it would leave the target to fail
// in the middle of its build for want of a package. The usual cause is a
// project that does not load the other distro's module.
func (d *DAG) CheckCross(key yoestar.UnitKey) error {
	node, ok := d.Nodes[key]
	if !ok {
		return nil
	}
	for _, c := range node.Cross {
		what := fmt.Sprintf("%s needs %s from %s", key.Name, c.Unit, c.Environment)
		hint := fmt.Sprintf("add module-%s to the project", c.Environment)
		cdag, err := d.CrossDAG(c.Environment)
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		ckey := c.Key()
		if _, ok := cdag.Nodes[ckey]; !ok {
			return fmt.Errorf("%s, which has no unit of that name; %s", what, hint)
		}
		for _, dep := range append(cdag.TransitiveDeps(ckey), ckey) {
			n := cdag.Nodes[dep]
			if len(n.Cross) > 0 {
				return fmt.Errorf("%s, but %s there needs %s from %s in turn; cross-distro dependencies go one level deep",
					what, dep.Name, n.Cross[0].Unit, n.Cross[0].Environment)
			}
			for _, want := range resolveDeps(n.Unit.DepsForDistro(c.Environment), d.proj, c.Environment) {
				if _, ok := cdag.Nodes[cdag.Key(want)]; !ok {
					return fmt.Errorf("%s, but %s there depends on %q, which %s does not provide; %s",
						what, dep.Name, want, c.Environment, hint)
				}
			}
		}
	}
	return nil
}
