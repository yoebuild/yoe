package resolve

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// DAG is the dependency graph of a build. A node is a unit as built for
// one environment, identified by its key, so one graph can hold units of
// several distros: `busybox` built for Alpine and `busybox` built for
// Debian are two nodes.
//
// A DAG is immutable once built, so the topological order is computed at
// most once and reused. Callers ask for it repeatedly — the executor to
// schedule, the hasher to walk deps before dependents, the TUI to render
// — and on a Debian-scale project that walk is not free. Not safe for
// concurrent first use; every caller sorts before starting workers.
type DAG struct {
	Nodes map[yoestar.UnitKey]*Node

	order    []yoestar.UnitKey
	orderErr error
	sorted   bool

	// proj supplies the project-level hash inputs.
	proj *yoestar.Project
}

// Node is one unit in the graph, built for the environment its key names.
type Node struct {
	Key  yoestar.UnitKey
	Unit *yoestar.Unit

	// Deps are the sysroot dependencies: each one, and everything it
	// depends on in turn, is staged into this unit's sysroot. They are
	// always built for this unit's own environment.
	Deps []yoestar.UnitKey

	// Outputs are the output dependencies (output_deps): only the files
	// the named unit produced are staged, so the unit may be one built
	// for another environment. They are ordered by environment, then as
	// declared.
	Outputs []yoestar.UnitKey

	// Rdeps are the nodes that depend on this one through either kind of
	// edge, sorted.
	Rdeps []yoestar.UnitKey

	// Missing lists the dependencies that name no unit. A node that has
	// any cannot be built; see Unbuildable.
	Missing []MissingDep
}

// MissingDep is a dependency of a node that names no unit.
type MissingDep struct {
	// Key is what the dependency would have been.
	Key yoestar.UnitKey
	// Output reports an output dependency rather than a sysroot one.
	Output bool
}

// BuildDAG returns the graph of every unit visible to env, together with
// whatever those units need from other environments' builds. It is what a
// build with no named target starts from.
func BuildDAG(proj *yoestar.Project, env yoestar.Environment) (*DAG, error) {
	if !env.Decided() {
		return nil, fmt.Errorf("building the dependency graph: no distro was decided")
	}
	// Roots are listed before the graph is built, so a feed unit the
	// graph materializes for a dependency is a node but never a root.
	visible := proj.VisibleUnits(env)
	if len(visible) == 0 && !slices.Contains(proj.Environments(), env) {
		return nil, fmt.Errorf("the project loads no units for distro %q", env)
	}
	roots := make([]yoestar.UnitKey, 0, len(visible))
	for _, u := range visible {
		roots = append(roots, yoestar.UnitKey{Environment: env, Name: u.Name})
	}
	SortKeys(roots)
	return BuildGraph(proj, roots)
}

// BuildGraph returns the graph of the target units and everything they
// need, built outward from the targets. A unit reached through an output
// dependency is an ordinary node with its own environment, and what it
// needs is added the same way, to any depth.
//
// A target that names no unit is an error. A dependency that names no
// unit is recorded on the node that wanted it (Node.Missing) rather than
// reported here, because what to do about it is the caller's decision: a
// build of named targets needs every node, while a build of everything
// leaves out the units that cannot be built for its distro. Unbuildable
// reports both.
func BuildGraph(proj *yoestar.Project, targets []yoestar.UnitKey) (*DAG, error) {
	dag := &DAG{Nodes: make(map[yoestar.UnitKey]*Node), proj: proj}

	// find looks a key up in the catalog, which materializes a feed's
	// unit when a dependency names a package nothing has needed yet. A
	// feed that fails to answer stops the build of the graph.
	var findErr error
	find := func(key yoestar.UnitKey) *yoestar.Unit {
		u, err := proj.Lookup(key)
		if err != nil {
			if findErr == nil {
				findErr = err
			}
			return nil
		}
		return u
	}

	queue := make([]yoestar.UnitKey, 0, len(targets))
	for _, key := range targets {
		if !key.Environment.Decided() {
			return nil, fmt.Errorf("unit %q has no distro to be built for", key.Name)
		}
		unit := find(key)
		if findErr != nil {
			return nil, findErr
		}
		if unit == nil {
			return nil, fmt.Errorf("unit %q not found for %s", key.Name, key.Environment)
		}
		if _, ok := dag.Nodes[key]; !ok {
			dag.Nodes[key] = &Node{Key: key, Unit: unit}
			queue = append(queue, key)
		}
	}

	// want adds the node for a dependency of node, or records the
	// dependency as missing.
	want := func(node *Node, dep yoestar.UnitKey, output bool) {
		if _, ok := dag.Nodes[dep]; !ok {
			unit := find(dep)
			if unit == nil {
				node.Missing = append(node.Missing, MissingDep{Key: dep, Output: output})
				return
			}
			dag.Nodes[dep] = &Node{Key: dep, Unit: unit}
			queue = append(queue, dep)
		}
		if output {
			node.Outputs = append(node.Outputs, dep)
		} else {
			node.Deps = append(node.Deps, dep)
		}
	}

	for i := 0; i < len(queue); i++ {
		node := dag.Nodes[queue[i]]
		env := node.Key.Environment
		for _, dep := range sysrootDeps(proj, find, node.Unit, env) {
			want(node, yoestar.UnitKey{Environment: env, Name: dep}, false)
		}
		for _, out := range node.Unit.OutputDepKeys() {
			if !slices.Contains(node.Outputs, out) {
				want(node, out, true)
			}
		}
		if findErr != nil {
			return nil, fmt.Errorf("resolving what %s needs: %w", node.Key, findErr)
		}
	}

	for key, node := range dag.Nodes {
		for _, dep := range node.edges() {
			dag.Nodes[dep].Rdeps = append(dag.Nodes[dep].Rdeps, key)
		}
	}
	for _, node := range dag.Nodes {
		SortKeys(node.Rdeps)
	}
	return dag, nil
}

// lookup returns the unit a key names among those the project has
// loaded, or nil.
func lookup(proj *yoestar.Project, key yoestar.UnitKey) *yoestar.Unit {
	return proj.LookupUnit(key.Environment, key.Name)
}

// sysrootDeps returns the names of the units that unit, built for env,
// needs in its sysroot.
//
// For image units, Artifacts are also dependencies (they must be built
// before the image can be assembled).
//
// A unit's build/task container, when it names a container *unit* (not
// an external image like "golang:1.24"), is also a build-time
// dependency: the container image must exist before any task runs
// inside it. Classes that compile (module-core) declare this in deps
// explicitly, but prebuilt classes like alpine_pkg set deps=[] and only
// container="toolchain-musl" — without this implicit edge the container
// is never scheduled and `docker run` fails on a missing image.
func sysrootDeps(proj *yoestar.Project, find func(yoestar.UnitKey) *yoestar.Unit, unit *yoestar.Unit, env yoestar.Environment) []string {
	has := func(name string) *yoestar.Unit {
		return find(yoestar.UnitKey{Environment: env, Name: name})
	}
	// DepsForDistro merges unit.Deps with any distro-specific additions
	// (distro_deps[env]) so a unit that says "python3" on alpine and
	// "python3.11" on debian gets the right build edges.
	deps := append([]string{}, unit.DepsForDistro(env)...)
	if unit.Class == "image" {
		deps = append(deps, unit.Artifacts...)
	}
	deps = appendContainerDeps(deps, proj, has, unit, env)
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
		deps = appendRuntimeClosureOfDeps(deps, has, unit.Name, env)
	}
	return resolveDeps(deps, proj, env)
}

// resolveDeps walks a deps list and replaces any virtual names with the
// concrete unit providing them in distro, dropping repeats.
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
// dep. The consuming unit's own name is excluded so a unit that depends
// on its own runtime closure doesn't loop. The per-distro runtime-deps
// merge (RuntimeDepsForDistro) applies, so distro_runtime_deps additions
// on a transitive dep show up in the consumer's closure under the right
// consuming distro.
//
// Only runtime deps that name a unit of this distro become build edges.
// The expansion exists to schedule those units before the consumer
// builds, and a feed package's runtime list can name things no unit
// stands for (a virtual the distro's package manager resolves on its
// own), which are not something to schedule.
func appendRuntimeClosureOfDeps(deps []string, has func(string) *yoestar.Unit, self string, distro yoestar.Environment) []string {
	seen := make(map[string]bool, len(deps))
	for _, d := range deps {
		seen[d] = true
	}
	queue := append([]string{}, deps...)
	for i := 0; i < len(queue); i++ {
		u := has(queue[i])
		if u == nil {
			continue
		}
		for _, r := range u.RuntimeDepsForDistro(distro) {
			if r == self || seen[r] {
				continue
			}
			seen[r] = true
			if has(r) == nil {
				continue // no unit to schedule for this distro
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
// External images and names that resolve to nothing this distro defines
// are skipped: neither is something this build schedules.
func appendContainerDeps(deps []string, proj *yoestar.Project, has func(string) *yoestar.Unit, unit *yoestar.Unit, distro yoestar.Environment) []string {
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
		if has(ref.Name) == nil {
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

// Keys returns every key in the graph, sorted.
func (d *DAG) Keys() []yoestar.UnitKey {
	keys := make([]yoestar.UnitKey, 0, len(d.Nodes))
	for key := range d.Nodes {
		keys = append(keys, key)
	}
	SortKeys(keys)
	return keys
}

// Environments returns the environments the graph holds units of, sorted.
func (d *DAG) Environments() []yoestar.Environment {
	seen := map[yoestar.Environment]bool{}
	var envs []yoestar.Environment
	for key := range d.Nodes {
		if !seen[key.Environment] {
			seen[key.Environment] = true
			envs = append(envs, key.Environment)
		}
	}
	slices.Sort(envs)
	return envs
}

// Label returns how a key is shown to the user: the bare unit name when
// the graph holds one environment, and the qualified "alpine:busybox"
// form when it holds several and a bare name could mean two units.
func (d *DAG) Label(key yoestar.UnitKey) string {
	return LabelFor(key, len(d.Environments()) > 1)
}

// LabelFor is Label for a caller that already knows whether more than
// one environment is in play.
func LabelFor(key yoestar.UnitKey, qualified bool) string {
	if qualified {
		return key.String()
	}
	return key.Name
}

// edges returns every dependency of a node, of both kinds, without
// repeats: what has to be built before it.
func (n *Node) edges() []yoestar.UnitKey {
	if len(n.Outputs) == 0 {
		return n.Deps
	}
	out := append([]yoestar.UnitKey{}, n.Deps...)
	for _, o := range n.Outputs {
		if !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	return out
}

// Edges returns every dependency of the node at key, of both kinds: what
// has to be built before it.
func (d *DAG) Edges(key yoestar.UnitKey) []yoestar.UnitKey {
	if n, ok := d.Nodes[key]; ok {
		return n.edges()
	}
	return nil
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
		inDegree[key] = len(node.edges())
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
		return nil, d.cycleError(inDegree)
	}
	return order, nil
}

// cycleError reports one cycle among the nodes the sort could not place.
// A cycle is between units, not distros: a Debian unit that needs an
// Alpine unit that needs another Debian unit is a valid chain, and only
// a unit that ends up needing itself is an error.
func (d *DAG) cycleError(inDegree map[yoestar.UnitKey]int) error {
	var stuck []yoestar.UnitKey
	for key, deg := range inDegree {
		if deg > 0 {
			stuck = append(stuck, key)
		}
	}
	SortKeys(stuck)
	inCycle := make(map[yoestar.UnitKey]bool, len(stuck))
	for _, k := range stuck {
		inCycle[k] = true
	}
	// Every stuck node has a stuck dependency, so walking dependencies
	// from any of them returns to a node already on the path.
	path := []yoestar.UnitKey{stuck[0]}
	at := map[yoestar.UnitKey]int{stuck[0]: 0}
	for {
		var next yoestar.UnitKey
		found := false
		for _, dep := range d.Nodes[path[len(path)-1]].edges() {
			if inCycle[dep] {
				next, found = dep, true
				break
			}
		}
		if !found {
			break
		}
		if i, ok := at[next]; ok {
			path = append(path[i:], next)
			break
		}
		at[next] = len(path)
		path = append(path, next)
	}
	qualified := len(d.Environments()) > 1
	labels := make([]string, len(path))
	for i, k := range path {
		labels[i] = LabelFor(k, qualified)
	}
	return fmt.Errorf("dependency cycle detected: %s", strings.Join(labels, " → "))
}

// DepsOf returns everything a unit depends on through either kind of
// edge, transitively (not including itself): what has to be built before
// it can be.
func (d *DAG) DepsOf(key yoestar.UnitKey) ([]yoestar.UnitKey, error) {
	if _, ok := d.Nodes[key]; !ok {
		return nil, fmt.Errorf("unit %q not found for %s", key.Name, key.Environment)
	}

	visited := make(map[yoestar.UnitKey]bool)
	var result []yoestar.UnitKey

	var walk func(n yoestar.UnitKey)
	walk = func(n yoestar.UnitKey) {
		for _, dep := range d.Nodes[n].edges() {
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

// TransitiveDeps returns the sysroot dependencies of a node,
// transitively, in topological order (deepest deps first). This is what
// is staged into the unit's sysroot. Output dependencies are not
// followed: only the named unit's own output is staged for those.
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

// RdepsOf returns the transitive reverse dependencies (what depends on
// key through either kind of edge).
func (d *DAG) RdepsOf(key yoestar.UnitKey) ([]yoestar.UnitKey, error) {
	if _, ok := d.Nodes[key]; !ok {
		return nil, fmt.Errorf("unit %q not found for %s", key.Name, key.Environment)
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

// Unbuildable is a node that cannot be built, and why.
type Unbuildable struct {
	Key    yoestar.UnitKey
	Reason string
	// Cause reports that the reason is the node's own: it has a
	// dependency that names no unit, or it is an image the selected
	// machine cannot boot. Otherwise the node depends on one that is.
	Cause bool
}

// Unbuildable returns the nodes that cannot be built: a node with a
// dependency that names no unit, an image the selected machine cannot
// boot, and every node that depends on either. Causes come first, sorted,
// then their dependents, nearest first.
//
// A build of named targets treats any entry as an error, since it needs
// every node in its graph. A build of everything leaves these units out
// and says why.
func (d *DAG) Unbuildable() []Unbuildable {
	reasons := map[yoestar.UnitKey]string{}
	var out []Unbuildable
	for _, key := range d.Keys() {
		node := d.Nodes[key]
		switch {
		case node.Unit.NotBuildable():
			reasons[key] = node.Unit.UnbuildableReason()
		case len(node.Missing) > 0:
			reasons[key] = d.missingReason(node)
		default:
			continue
		}
		out = append(out, Unbuildable{Key: key, Reason: reasons[key], Cause: true})
	}
	for i := 0; i < len(out); i++ {
		for _, rdep := range d.Nodes[out[i].Key].Rdeps {
			if _, ok := reasons[rdep]; ok {
				continue
			}
			reasons[rdep] = fmt.Sprintf("%s needs %s, which cannot be built",
				unitLabel(rdep), unitLabel(out[i].Key))
			out = append(out, Unbuildable{Key: rdep, Reason: reasons[rdep]})
		}
	}
	return out
}

// unitLabel names a unit and the distro it is built for, as error
// messages do.
func unitLabel(key yoestar.UnitKey) string {
	return fmt.Sprintf("%s (%s)", key.Name, key.Environment)
}

// missingReason explains the first dependency of node that names no
// unit, and what to add to the project when that is the likely cause.
func (d *DAG) missingReason(node *Node) string {
	m := node.Missing[0]
	hint := ""
	switch others := d.environmentsWith(m.Key); {
	case !d.hasFeedFor(m.Key.Environment):
		hint = fmt.Sprintf("; add module-%s to the project", m.Key.Environment)
	case len(others) > 0:
		hint = fmt.Sprintf(" (%s has a unit of that name)", strings.Join(others, ", "))
	}
	if m.Output {
		return fmt.Sprintf("%s needs %s from %s, which has no unit of that name%s",
			unitLabel(node.Key), m.Key.Name, m.Key.Environment, hint)
	}
	return fmt.Sprintf("%s depends on %q, which %s does not provide%s",
		unitLabel(node.Key), m.Key.Name, m.Key.Environment, hint)
}

// hasFeedFor reports whether the project loads a package feed for env.
// When it loads none, a missing dependency there is most likely a distro
// module the project has yet to add.
func (d *DAG) hasFeedFor(env yoestar.Environment) bool {
	for _, sm := range d.proj.SyntheticModules {
		if sm != nil && sm.Environment == env {
			return true
		}
	}
	return false
}

// environmentsWith returns the other environments that have a unit named
// as key is, sorted.
func (d *DAG) environmentsWith(key yoestar.UnitKey) []string {
	var out []string
	for _, env := range d.proj.Environments() {
		if env == key.Environment {
			continue
		}
		if lookup(d.proj, yoestar.UnitKey{Environment: env, Name: key.Name}) != nil {
			out = append(out, string(env))
		}
	}
	sort.Strings(out)
	return out
}
