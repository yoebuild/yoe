package source

import (
	"strings"
	"testing"

	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// A source command resolves the units it is given like a build target:
// a qualified name selects that distro's definition, a bare name the
// project's, and a name with no unit is an error.
func TestFilterUnits_ResolvesTargets(t *testing.T) {
	alpine := &yoestar.Unit{Name: "busybox", Environment: "alpine", Source: "https://example.com/alpine.git"}
	debian := &yoestar.Unit{Name: "busybox", Environment: "debian", Source: "https://example.com/debian.git"}
	proj := &yoestar.Project{
		DefaultEnvironment: "debian",
		UnitsByModule: map[string]map[string]*yoestar.Unit{
			"alpine.main": {"busybox": alpine},
			"debian.main": {"busybox": debian},
		},
		DistroViews: map[yoestar.Environment]map[string]*yoestar.Unit{
			"alpine": {"busybox": alpine},
			"debian": {"busybox": debian},
		},
	}

	for target, want := range map[string]*yoestar.Unit{
		"busybox":        debian,
		"debian:busybox": debian,
		"alpine:busybox": alpine,
	} {
		got, err := filterUnits(proj, []string{target})
		if err != nil {
			t.Errorf("filterUnits(%q): %v", target, err)
			continue
		}
		if len(got) != 1 || got[0] != want {
			t.Errorf("filterUnits(%q) picked the wrong definition: %+v", target, got)
		}
	}

	if _, err := filterUnits(proj, []string{"no-such-unit"}); err == nil || !strings.Contains(err.Error(), "no-such-unit") {
		t.Errorf("an unknown unit should be an error naming it, got %v", err)
	}
}
