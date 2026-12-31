package query

import (
	"github.com/yoebuild/yoe/internal/resolve"
	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// BuildInClosure returns the units reachable from root, each named with
// the distro it is built for. It walks build-time deps (Unit.Deps),
// output dependencies (Unit.OutputDeps, which may name another distro),
// runtime deps (routed through the distro's provides), and — for image
// units — the artifact list. The root is included.
//
// An output dependency carries its own distro, so the closure of a
// Debian image whose kernel embeds an Alpine initramfs holds Debian keys
// and Alpine keys side by side. Everything else stays in the distro of
// the unit that names it.
//
// Returns nil if root is not a unit in proj, or names no distro (the
// root comes from what the user typed). Callers treat nil as "match
// nothing", which is how `in:nonexistent` behaves.
//
// Cycles and missing dependency names are tolerated: the walker never
// revisits a key, and missing names are skipped (the build planner is
// responsible for reporting them).
func BuildInClosure(proj *yoestar.Project, root yoestar.UnitKey) map[yoestar.UnitKey]bool {
	if proj == nil || !root.Environment.Decided() {
		return nil
	}
	if proj.LookupUnit(root.Environment, root.Name) == nil {
		return nil
	}

	seen := map[yoestar.UnitKey]bool{}
	// byEnv groups the walked names by distro, for the runtime closure
	// below; queue holds the names that closure still has to be rooted at.
	byEnv := map[yoestar.Environment][]string{}
	var walk func(key yoestar.UnitKey)
	walk = func(key yoestar.UnitKey) {
		// Provides resolve per distro, so a virtual like "toolchain"
		// routes to toolchain-musl in an Alpine closure and
		// toolchain-glibc in a Debian one.
		if real := proj.ResolveProvidesForDistro(key.Name, key.Environment); real != "" {
			key.Name = real
		}
		u := proj.LookupUnit(key.Environment, key.Name)
		if u == nil || seen[key] {
			return
		}
		seen[key] = true
		byEnv[key.Environment] = append(byEnv[key.Environment], key.Name)
		for _, dep := range u.DepsForDistro(key.Environment) {
			walk(yoestar.UnitKey{Environment: key.Environment, Name: dep})
		}
		for _, out := range u.OutputDepKeys() {
			walk(out)
		}
		// Image units carry their package list in Artifacts; treat those
		// as deps for closure purposes, as the build graph does.
		if u.Class == "image" {
			for _, a := range u.Artifacts {
				walk(yoestar.UnitKey{Environment: key.Environment, Name: a})
			}
		}
	}
	walk(root)

	// Union the runtime-dep closure rooted at every unit walked so far,
	// not just root. An image's own RuntimeDeps are empty — its package
	// set lives in Artifacts — so rooting only at root would expand
	// nothing. Rooting at the whole walked set pulls in each member's
	// transitive runtime deps (e.g. python3 → libexpat). Each distro's
	// names are closed within that distro. A runtime dep can itself have
	// build and output deps, so those are walked too, until no distro
	// gains a name.
	done := map[yoestar.Environment]int{}
	for changed := true; changed; {
		changed = false
		for env, names := range byEnv {
			if done[env] == len(names) {
				continue
			}
			done[env] = len(names)
			changed = true
			for _, name := range resolve.RuntimeClosure(proj, names, env) {
				walk(yoestar.UnitKey{Environment: env, Name: name})
			}
		}
	}
	return seen
}
