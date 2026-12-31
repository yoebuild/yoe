package starlark

import (
	"fmt"
	"sort"

	"go.starlark.net/starlark"
)

// fnResolveClosure implements the resolve_closure(artifacts, distro=...)
// Starlark builtin. The image class computes the consuming image's
// effective distro from the R20a/R21 cascade and passes it as a kwarg;
// the walker uses it to filter R21a-tagged units that don't match.
//
// Replaces the old Starlark-side BFS in module-core/classes/image.star;
// see the long-form rationale below in closure().
func (e *Engine) fnResolveClosure(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("resolve_closure: takes exactly one positional argument (the list of root names)")
	}
	list, ok := args[0].(*starlark.List)
	if !ok {
		return nil, fmt.Errorf("resolve_closure: argument must be a list of strings, got %s", args[0].Type())
	}
	roots := make([]string, 0, list.Len())
	iter := list.Iterate()
	defer iter.Done()
	var item starlark.Value
	for iter.Next(&item) {
		s, ok := item.(starlark.String)
		if !ok {
			return nil, fmt.Errorf("resolve_closure: list element must be string, got %s", item.Type())
		}
		roots = append(roots, string(s))
	}
	effectiveDistro := Environment(kwString(kwargs, "distro"))
	if effectiveDistro == "" {
		return nil, fmt.Errorf("resolve_closure: distro kwarg required (the consuming image's effective distro from the R20a/R21 cascade)")
	}

	ordered, err := e.closure(roots, effectiveDistro)
	if err != nil {
		return nil, fmt.Errorf("resolve_closure: %w", err)
	}
	vals := make([]starlark.Value, len(ordered))
	for i, n := range ordered {
		vals[i] = starlark.String(n)
	}
	return starlark.NewList(vals), nil
}

// closure walks the runtime-dep graph rooted at `roots` and returns
// every reachable unit name in topological order (deps before
// dependents). On the way it:
//
//   - Resolves provides — a name like "linux" routes through the
//     engine's provides table to "linux-rpi4" (or whichever unit
//     declares that virtual).
//   - Materializes feed units on first reference: a name no module
//     defines for effectiveDistro is looked up in that distro's feeds,
//     and the unit a feed returns is stored in the catalog.
//   - Stays in one distro: every name is looked up under
//     effectiveDistro's key, so a unit tagged for another distro is
//     never part of this closure.
//
// Missing names (no real unit, no provides match, no synthetic
// provider, or filtered out by distro) error with the offending name
// in the message — apk/dpkg would have failed at install time
// otherwise; surfacing here makes the build's failure mode obvious.
//
// effectiveDistro panics when empty — every closure walk happens in
// the context of an image, and the image's effective distro must
// resolve via the R20a/R21 cascade before the walker runs. The only
// caller without an image scope is `yoe init`-style bootstrap, which
// never walks a closure.
func (e *Engine) closure(roots []string, effectiveDistro Environment) ([]string, error) {
	if !effectiveDistro.Decided() {
		panic("starlark: closure walker called with no distro decided (programmer error — a closure belongs to one image's distro)")
	}
	// First pass: BFS, materializing every reachable unit and recording
	// its resolved dependency names as it goes. Resolving deps here
	// rather than again in the sort keeps one resolver — and one
	// distro context — across both passes; using the distro-blind one
	// for the sort could have ordered against edges the walk never
	// followed.
	deps := make(map[string][]string, len(roots)*4)
	queue := append([]string(nil), roots...)
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		u, err := e.lookup(name, effectiveDistro)
		if err != nil {
			return nil, err
		}
		if u == nil {
			return nil, fmt.Errorf("unresolved name %q (not in any module, no provider, or filtered by distro=%q)%s",
				name, effectiveDistro, e.flatKernelHint(name, effectiveDistro))
		}
		if _, ok := deps[u.Name]; ok {
			continue
		}
		resolved := make([]string, 0, len(u.RuntimeDepsForDistro(effectiveDistro)))
		for _, dep := range u.RuntimeDepsForDistro(effectiveDistro) {
			du, err := e.lookup(dep, effectiveDistro)
			if err != nil {
				return nil, err
			}
			if du == nil {
				return nil, fmt.Errorf("unresolved name %q (runtime dep of %q; not in any module, no provider, or filtered by distro=%q)%s",
					dep, u.Name, effectiveDistro, e.flatKernelHint(dep, effectiveDistro))
			}
			resolved = append(resolved, du.Name)
		}
		deps[u.Name] = resolved
		queue = append(queue, resolved...)
	}

	return topoOrder(deps), nil
}

// topoOrder returns the names in deps ordered so a unit follows
// everything it depends on. deps maps each unit to its already-resolved
// dependency names.
//
// Kahn's algorithm, emitted in waves: every unit whose dependencies are
// all satisfied goes out together, sorted. The sort is what makes the
// result reproducible — this list becomes an image's artifact list, and
// an order that varied between runs would be a difference with no cause.
//
// A cycle leaves units that never reach in-degree zero. They are
// appended in sorted order rather than reported: a runtime-dep cycle
// (two packages depending on each other) is normal in a distribution,
// and both package managers resolve installation order themselves.
func topoOrder(deps map[string][]string) []string {
	indeg := make(map[string]int, len(deps))
	rdeps := make(map[string][]string, len(deps))
	for name, ds := range deps {
		indeg[name] += 0
		counted := make(map[string]bool, len(ds))
		for _, d := range ds {
			// A self-dependency, a dep outside the closure, or a
			// repeated dep would each inflate the in-degree and strand
			// the unit at the end.
			if d == name || counted[d] {
				continue
			}
			if _, ok := deps[d]; !ok {
				continue
			}
			counted[d] = true
			indeg[name]++
			rdeps[d] = append(rdeps[d], name)
		}
	}

	var ready []string
	for name, n := range indeg {
		if n == 0 {
			ready = append(ready, name)
		}
	}
	sort.Strings(ready)

	ordered := make([]string, 0, len(deps))
	for len(ready) > 0 {
		ordered = append(ordered, ready...)
		var next []string
		for _, name := range ready {
			for _, rd := range rdeps[name] {
				indeg[rd]--
				if indeg[rd] == 0 {
					next = append(next, rd)
				}
			}
		}
		sort.Strings(next)
		ready = next
	}

	if len(ordered) < len(deps) {
		emitted := make(map[string]bool, len(ordered))
		for _, n := range ordered {
			emitted[n] = true
		}
		var stuck []string
		for name := range deps {
			if !emitted[name] {
				stuck = append(stuck, name)
			}
		}
		sort.Strings(stuck)
		ordered = append(ordered, stuck...)
	}
	return ordered
}

// flatKernelHint returns a suffix pointing the machine author at
// distro_unit when the unresolved name is the selected machine's flat
// kernel unit. A machine writing kernel(unit = ...) asserts that one
// kernel works on every distro; when the kernel really is distro-
// specific the assertion breaks here, with a name the reader has no
// reason to connect to their machine definition. Naming the fix is the
// difference between an opaque miss and an actionable one.
//
// Returns "" for every other unresolved name, so the common case reads
// exactly as before.
func (e *Engine) flatKernelHint(name string, effectiveDistro Environment) string {
	if e.project == nil {
		return ""
	}
	m, ok := e.machines[e.project.Defaults.Machine]
	if !ok || m.Kernel.Unit != name {
		return ""
	}
	return fmt.Sprintf("\n  %q is machine %q's kernel, declared as kernel(unit = %q), which claims the same kernel"+
		"\n  works on every distro. If it exists only for some, declare it per distro instead:"+
		"\n      kernel(distro_unit = {%q: %q, ...}, provides = ...)"+
		"\n  Images for the distros it does not list are then marked not-buildable on this machine"+
		"\n  rather than failing here.",
		name, m.Name, name, effectiveDistro, name)
}

// lookup returns the unit rawName means for effectiveDistro: the name is
// first resolved through the provides table, and the resulting key is
// looked up in the catalog, which materializes a feed's unit when a feed
// is what satisfies it.
//
// Returns (nil, nil) when nothing has the name; the caller decides
// whether that is an error or a search miss.
func (e *Engine) lookup(rawName string, effectiveDistro Environment) (*Unit, error) {
	if !effectiveDistro.Decided() {
		return nil, fmt.Errorf("looking up %q: no distro was decided for the lookup", rawName)
	}
	name := e.resolveProvidesForDistro(rawName, effectiveDistro)
	return e.catalog.Lookup(UnitKey{Environment: effectiveDistro, Name: name})
}

// resolveProvidesForDistro returns the unit a virtual name stands for in
// effectiveDistro's builds, or the name unchanged when it is not a
// virtual there. When a virtual has candidates across distros (e.g.
// "toolchain" provided by toolchain-musl for alpine and toolchain-glibc
// for debian), the one for effectiveDistro is picked.
func (e *Engine) resolveProvidesForDistro(name string, effectiveDistro Environment) string {
	if e.project == nil {
		return name
	}
	if mapped := e.project.ResolveProvidesForDistro(name, effectiveDistro); mapped != "" {
		return mapped
	}
	return name
}
