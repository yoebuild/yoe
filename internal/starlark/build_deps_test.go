package starlark

import (
	"fmt"
	"testing"
)

// feedOf returns a feed for env that serves the given units by name. A
// unit may be listed under a name other than its own, which is how a feed
// answers a virtual name.
func feedOf(name string, env Environment, units map[string]*Unit) *SyntheticModule {
	return &SyntheticModule{
		Name: name, Environment: env,
		Lookup: func(n string) (*Unit, error) {
			u := units[n]
			if u == nil {
				return nil, nil
			}
			copy := *u
			return &copy, nil
		},
		Names: func() []string {
			var names []string
			for n := range units {
				names = append(names, n)
			}
			return names
		},
	}
}

func buildDepsEngine(t *testing.T, defaultEnv Environment, units []*Unit, feeds ...*SyntheticModule) (*Engine, *Project) {
	t.Helper()
	e := NewEngine()
	proj := &Project{DefaultEnvironment: defaultEnv, Provides: map[string]string{}}
	e.testProject(proj)
	e.testFeeds(feeds...)
	for _, u := range units {
		u.ModuleIndex = 1
		u.Module = "core"
		e.catalog.Add(u)
	}
	if err := materializeBuildDeps(e, proj); err != nil {
		t.Fatalf("materializeBuildDeps: %v", err)
	}
	return e, proj
}

func wantLoaded(t *testing.T, proj *Project, env Environment, names ...string) {
	t.Helper()
	for _, name := range names {
		if proj.LookupUnit(env, name) == nil {
			t.Errorf("%s:%s should have been materialized", env, name)
		}
	}
}

// A build dep only a feed has is materialized, together with the runtime
// closure the feed's package brings, to any depth.
func TestMaterializeBuildDeps_FollowsBuildAndRuntimeDeps(t *testing.T) {
	_, proj := buildDepsEngine(t, "debian",
		[]*Unit{{Name: "app", Class: "unit", Environment: AnyEnvironment, Deps: []string{"python3"}}},
		feedOf("debian.main", "debian", map[string]*Unit{
			"python3":         {Name: "python3", Environment: "debian", RuntimeDeps: []string{"python3.13"}},
			"python3.13":      {Name: "python3.13", Environment: "debian", RuntimeDeps: []string{"python3-minimal"}},
			"python3-minimal": {Name: "python3-minimal", Environment: "debian"},
			"unrelated":       {Name: "unrelated", Environment: "debian"},
		}))
	wantLoaded(t, proj, "debian", "python3", "python3.13", "python3-minimal")
	if proj.LookupUnit("debian", "unrelated") != nil {
		t.Error("a feed package nothing depends on must stay unmaterialized")
	}
}

// A lookup can return a unit under a name other than the one asked for.
// The unit's own dependencies are still followed.
func TestMaterializeBuildDeps_UnitAppearsUnderAnotherName(t *testing.T) {
	gawk := &Unit{Name: "gawk", Environment: "debian", RuntimeDeps: []string{"libsigsegv2"}}
	_, proj := buildDepsEngine(t, "debian",
		[]*Unit{{Name: "app", Class: "unit", Environment: AnyEnvironment, Deps: []string{"awk"}}},
		feedOf("debian.main", "debian", map[string]*Unit{
			"awk":         gawk,
			"gawk":        gawk,
			"libsigsegv2": {Name: "libsigsegv2", Environment: "debian"},
		}))
	wantLoaded(t, proj, "debian", "gawk", "libsigsegv2")
}

// A unit that one distro's lookup brings in and that serves another
// distro has its dependencies materialized for that distro too.
func TestMaterializeBuildDeps_AppearingUnitIsFollowedForEveryDistroItServes(t *testing.T) {
	units := []*Unit{
		{Name: "alpine-image", Class: "image", Environment: "alpine"},
		{Name: "debian-image", Class: "image", Environment: "debian"},
		{Name: "tool", Class: "unit", Environment: "alpine", Deps: []string{"shared"}},
	}
	_, proj := buildDepsEngine(t, "alpine", units,
		feedOf("alpine.main", "alpine", map[string]*Unit{
			"shared": {Name: "shared", Environment: AnyEnvironment, RuntimeDeps: []string{"extra"}},
			"extra":  {Name: "extra", Environment: "alpine"},
		}),
		feedOf("debian.main", "debian", map[string]*Unit{
			"extra": {Name: "extra", Environment: "debian"},
		}))
	wantLoaded(t, proj, "alpine", "shared", "extra")
	wantLoaded(t, proj, "debian", "shared", "extra")
	if a, d := proj.LookupUnit("alpine", "extra"), proj.LookupUnit("debian", "extra"); a == d {
		t.Error("each distro should have its own extra")
	}
}

// A distro no image targets is still covered when an output dependency
// names it, however deep in that distro the feed package sits.
func TestMaterializeBuildDeps_CoversDistrosNamedByOutputDeps(t *testing.T) {
	units := []*Unit{
		{Name: "linux", Class: "unit", Environment: AnyEnvironment, OutputDeps: map[string][]string{"alpine": {"initramfs"}}},
		{Name: "initramfs", Class: "unit", Environment: "alpine", Deps: []string{"busybox"}},
	}
	_, proj := buildDepsEngine(t, "debian", units,
		feedOf("alpine.main", "alpine", map[string]*Unit{
			"busybox": {Name: "busybox", Environment: "alpine", RuntimeDeps: []string{"musl"}},
			"musl":    {Name: "musl", Environment: "alpine"},
		}))
	if got := fmt.Sprint(buildEnvironments(proj)); got != "[alpine debian]" {
		t.Errorf("buildEnvironments = %s, want [alpine debian]", got)
	}
	wantLoaded(t, proj, "alpine", "busybox", "musl")
}

// A dependency nothing provides is left for the build graph to report;
// a feed that fails is an error here.
func TestMaterializeBuildDeps_MissIsNotAnErrorButFeedFailureIs(t *testing.T) {
	units := []*Unit{{Name: "app", Class: "unit", Environment: AnyEnvironment, Deps: []string{"no-such-package"}}}
	buildDepsEngine(t, "debian", units, feedOf("debian.main", "debian", nil))

	e := NewEngine()
	proj := &Project{DefaultEnvironment: "debian", Provides: map[string]string{}}
	e.testProject(proj)
	e.testFeeds(&SyntheticModule{
		Name: "debian.main", Environment: "debian",
		Lookup: func(string) (*Unit, error) { return nil, fmt.Errorf("index unreadable") },
		Names:  func() []string { return nil },
	})
	e.catalog.Add(units[0])
	if err := materializeBuildDeps(e, proj); err == nil {
		t.Error("a feed that fails to answer must fail the load")
	}
}
