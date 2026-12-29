package resolve

import (
	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// RuntimeClosure returns the unit names reachable from `roots` by walking
// `runtime_deps`, with each dep routed through ResolveProvidesForDistro so
// that virtual names like "toolchain" resolve to the per-distro concrete
// unit (toolchain-musl for alpine, toolchain-glibc for debian) rather than
// the single winner in the global proj.Provides table.
//
// The returned slice includes the roots themselves and every transitive
// runtime dep, deduplicated. Order is not significant — callers that need
// build ordering pass the result to BuildDAG / TopologicalSort.
//
// Names not present in `proj.Units` after provides routing are silently
// skipped: a missing runtime dep is the build planner's job to flag, not
// this walker's. Same goes for cycles — a `seen` set prevents infinite
// recursion; cycles in runtime_deps are not currently a build error.
//
// `effectiveDistro` filters per R21a: a unit whose Distro is set and
// doesn't match effectiveDistro is skipped. Empty effectiveDistro is a
// programmer error — every runtime closure walk happens in the context
// of an image, and the image's effective distro must resolve via the
// R20a/R21 cascade before walking.
//
// Use this from any caller that needs to ensure the runtime closure of a
// unit is built and published — most importantly `yoe deploy`, where a
// single-unit deploy must drag in everything `apk add` will need on the
// device, since image() does the same expansion in Starlark for image
// builds but the deploy path bypasses image().
func RuntimeClosure(proj *yoestar.Project, roots []string, effectiveDistro yoestar.Environment) []string {
	if !effectiveDistro.Decided() {
		panic("resolve: RuntimeClosure called with empty effectiveDistro (programmer error — R21a requires per-image scope)")
	}
	seen := make(map[string]bool, len(roots))
	var queue []string

	visit := func(name string) {
		if real := proj.ResolveProvidesForDistro(name, effectiveDistro); real != "" {
			name = real
		}
		u := proj.LookupUnit(effectiveDistro, name)
		if u == nil {
			return
		}
		if !u.Environment.Serves(effectiveDistro) {
			return
		}
		if seen[name] {
			return
		}
		seen[name] = true
		queue = append(queue, name)
	}

	for _, r := range roots {
		visit(r)
	}

	for i := 0; i < len(queue); i++ {
		u := proj.LookupUnit(effectiveDistro, queue[i])
		if u == nil {
			continue
		}
		for _, dep := range u.RuntimeDepsForDistro(effectiveDistro) {
			visit(dep)
		}
	}

	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	return out
}
