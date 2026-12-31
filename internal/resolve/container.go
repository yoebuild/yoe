package resolve

import (
	"strings"

	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// ContainerRef is a resolved container reference.
type ContainerRef struct {
	// Name is the reference after virtual-provides resolution: the
	// concrete container unit's name, or the external image string
	// unchanged.
	Name string

	// External reports that Name is an image published elsewhere
	// ("golang:1.24", "docker.io/library/alpine") rather than a unit this
	// project builds. External images are never scheduled.
	External bool

	// Unit is the container unit Name resolves to, or nil when the
	// reference is external or names nothing this project defines.
	Unit *yoestar.Unit
}

// ResolveContainer resolves the container reference `ref` of a unit
// being built for distro, whose build (or one of whose tasks) runs
// inside it.
//
// Two things ask this question and they have to give the same answer:
// the DAG decides which container unit gets *built*, and the executor
// decides which image docker *runs*. When those disagree, yoe builds
// container X and runs container Y — a failure that looks like a broken
// toolchain rather than a resolution bug.
//
// A bare name may be virtual: `container = "toolchain"` resolves through
// the provides table to the concrete per-distro unit (toolchain-musl on
// Alpine, toolchain-debian-13 on Debian). The distro is the one the
// consuming unit is built for — an untagged source unit pulled into a
// Debian image gets Debian's toolchain.
//
// A reference that names no container unit of that distro is returned
// as-is with a nil Unit; it is neither scheduled nor given a yoe tag.
func ResolveContainer(proj *yoestar.Project, ref string, distro yoestar.Environment) ContainerRef {
	if ref == "" {
		return ContainerRef{}
	}
	// An external image reference carries a tag or a registry path;
	// a project container unit is a bare name.
	if strings.Contains(ref, ":") || strings.Contains(ref, "/") {
		return ContainerRef{Name: ref, External: true}
	}

	name := ref
	if resolved := proj.ResolveProvidesForDistro(name, distro); resolved != "" {
		name = resolved
	}
	u := proj.LookupUnit(distro, name)
	return ContainerRef{Name: name, Unit: u}
}

// ContainerRefsOf returns every container reference a unit's build
// needs: its own, plus any per-task override. Used to add build edges so
// each container is built before the tasks that run inside it.
//
// A reference that resolves back to the consuming unit is included —
// whether that is a self-edge to drop or a real image name to run is the
// caller's call, and the two callers answer it differently.
func ContainerRefsOf(proj *yoestar.Project, unit *yoestar.Unit, effectiveDistro yoestar.Environment) []ContainerRef {
	var out []ContainerRef
	add := func(ref string) {
		if r := ResolveContainer(proj, ref, effectiveDistro); r.Name != "" {
			out = append(out, r)
		}
	}
	add(unit.Container)
	for _, t := range unit.Tasks {
		add(t.Container)
	}
	return out
}
