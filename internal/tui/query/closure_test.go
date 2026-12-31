package query

import (
	"testing"

	yoestar "github.com/yoebuild/yoe/internal/starlark"
	"github.com/yoebuild/yoe/internal/starlark/startest"
)

func depProject() *yoestar.Project {
	return &yoestar.Project{
		// DefaultEnvironment must be set so the runtime-closure walker has
		// a distro to filter against (R21a). All test units are
		// untagged, so the filter is a no-op here.
		DefaultEnvironment: "alpine",
		Catalog: startest.Named(map[string]*yoestar.Unit{
			"toolchain-musl": {Environment: yoestar.AnyEnvironment, Name: "toolchain-musl", Class: "container"},
			"zlib":           {Environment: yoestar.AnyEnvironment, Name: "zlib", Class: "unit", Deps: []string{"toolchain-musl"}},
			"openssl":        {Environment: yoestar.AnyEnvironment, Name: "openssl", Class: "unit", Deps: []string{"zlib", "toolchain-musl"}, RuntimeDeps: []string{"zlib"}},
			"apk-tools":      {Environment: yoestar.AnyEnvironment, Name: "apk-tools", Class: "unit", Deps: []string{"openssl", "zlib", "toolchain-musl"}, RuntimeDeps: []string{"openssl", "zlib"}},
			"base-image":     {Environment: yoestar.AnyEnvironment, Name: "base-image", Class: "image", Artifacts: []string{"openssl", "apk-tools"}},
		}),
		Provides: map[string]string{},
	}
}

// closureNames resolves root the way a bare name on the command line is
// resolved, and returns the names in its closure with the distros
// dropped. The fixtures here keep every unit in one distro.
func closureNames(t *testing.T, proj *yoestar.Project, root string) map[string]bool {
	t.Helper()
	key, err := proj.ResolveTarget(root)
	if err != nil {
		return nil
	}
	closure := BuildInClosure(proj, key)
	if closure == nil {
		return nil
	}
	names := map[string]bool{}
	for k := range closure {
		names[k.Name] = true
	}
	return names
}

func TestClosure_Leaf(t *testing.T) {
	proj := depProject()
	got := closureNames(t, proj, "toolchain-musl")
	if !got["toolchain-musl"] || len(got) != 1 {
		t.Fatalf("toolchain-musl closure: %v", got)
	}
}

func TestClosure_BuildDeps(t *testing.T) {
	proj := depProject()
	got := closureNames(t, proj, "openssl")
	for _, want := range []string{"openssl", "zlib", "toolchain-musl"} {
		if !got[want] {
			t.Fatalf("missing %q in %v", want, got)
		}
	}
	if got["apk-tools"] {
		t.Fatalf("closure leaked upward: %v", got)
	}
}

func TestClosure_RuntimeDepsViaProvides(t *testing.T) {
	proj := depProject()
	proj.Catalog.Add(&yoestar.Unit{Environment: yoestar.AnyEnvironment, Name: "libcrypto3"})
	proj.Catalog.Add(&yoestar.Unit{Environment: yoestar.AnyEnvironment, Name: "consumer", RuntimeDeps: []string{"libcrypto3"}})
	proj.Provides["libcrypto3"] = "openssl"
	got := closureNames(t, proj, "consumer")
	if !got["openssl"] {
		t.Fatalf("expected libcrypto3 → openssl via Provides, got %v", got)
	}
	if got["libcrypto3"] {
		t.Fatalf("Provides routing should redirect, not include the virtual: %v", got)
	}
}

func TestClosure_ImageArtifacts(t *testing.T) {
	proj := depProject()
	got := closureNames(t, proj, "base-image")
	for _, want := range []string{"base-image", "openssl", "apk-tools", "zlib", "toolchain-musl"} {
		if !got[want] {
			t.Fatalf("base-image closure missing %q in %v", want, got)
		}
	}
}

func TestClosure_Cycle(t *testing.T) {
	proj := &yoestar.Project{DefaultEnvironment: "alpine", Catalog: startest.Named(map[string]*yoestar.Unit{
		"a": {Environment: yoestar.AnyEnvironment, Name: "a", Deps: []string{"b"}},
		"b": {Environment: yoestar.AnyEnvironment, Name: "b", Deps: []string{"a"}},
	})}
	got := closureNames(t, proj, "a")
	if !got["a"] || !got["b"] || len(got) != 2 {
		t.Fatalf("cycle: %v", got)
	}
}

func TestClosure_MissingRoot(t *testing.T) {
	proj := depProject()
	if got := closureNames(t, proj, "nonexistent"); got != nil {
		t.Fatalf("missing root: expected nil, got %v", got)
	}
}

// TestClosure_VirtualResolutionIsDistroAware: a virtual like "toolchain"
// has two distro-scoped providers; the closure walker must pick the
// provider whose Distro matches the walker's effective distro instead
// of whichever provider happens to win the global proj.Provides slot.
// Without distro-aware resolution, a debian dev-image closure would
// pull toolchain-musl through the global table's winner — exactly the
// shape that originally let alpine-tagged toolchains leak into debian
// closures.
func TestClosure_VirtualResolutionIsDistroAware(t *testing.T) {
	proj := &yoestar.Project{
		DefaultEnvironment: "debian",
		Catalog: startest.ByModule(map[string]map[string]*yoestar.Unit{
			"alpine.main": {
				"toolchain-musl": {Name: "toolchain-musl", Class: "container", Environment: "alpine", Module: "alpine.main", ModuleIndex: -1, Provides: []string{"toolchain"}},
			},
			"debian.main": {
				"toolchain-glibc": {Name: "toolchain-glibc", Class: "container", Environment: "debian", Module: "debian.main", ModuleIndex: -2, Provides: []string{"toolchain"}},
			},
			"module-core": {
				"consumer":  {Environment: yoestar.AnyEnvironment, Name: "consumer", Class: "unit", Deps: []string{"toolchain"}, ModuleIndex: 5},
				"dev-image": {Name: "dev-image", Class: "image", Environment: "debian", Artifacts: []string{"consumer"}, ModuleIndex: 5},
			},
		}),
		// Mimic the loader: the global wins by registration order;
		// here alpine.main loaded first leaves toolchain-musl in the
		// global slot. A naive (non-distro-aware) walker would then
		// pull toolchain-musl into the debian closure.
		Provides: map[string]string{"toolchain": "toolchain-musl"},
	}

	got := closureNames(t, proj, "dev-image")
	if !got["toolchain-glibc"] {
		t.Fatalf("debian closure should include toolchain-glibc; got %v", got)
	}
	if got["toolchain-musl"] {
		t.Fatalf("debian closure should NOT include toolchain-musl (it's alpine-tagged); got %v", got)
	}
}

// Reproduces the field report where an image's package list showed
// python3 but not python3's transitive runtime dep libexpat.
//
// image.Artifacts holds python3 but not its flattened runtime closure,
// and libexpat is a feed unit that was materialized late. The walk
// expands python3's runtime deps, and the lookup finds libexpat however
// late it entered the catalog.
func TestClosure_ImageArtifactRuntimeDeps_ViewMiss(t *testing.T) {
	libexpat := &yoestar.Unit{Name: "libexpat", Class: "unit", Environment: "alpine", Module: "alpine.main"}
	python3 := &yoestar.Unit{Name: "python3", Class: "unit", Environment: "alpine", Module: "alpine.main", RuntimeDeps: []string{"libexpat"}}
	baseImage := &yoestar.Unit{Name: "base-image", Class: "image", Environment: "alpine", Module: "core",
		// python3 present, but its runtime closure was NOT flattened in.
		Artifacts: []string{"python3"}}
	proj := &yoestar.Project{
		DefaultEnvironment: "alpine",
		Catalog: startest.ByModule(map[string]map[string]*yoestar.Unit{
			"alpine.main": {"python3": python3, "libexpat": libexpat},
			"core":        {"base-image": baseImage},
		}),
		Provides: map[string]string{},
	}

	got := closureNames(t, proj, "base-image")
	for _, want := range []string{"base-image", "python3", "libexpat"} {
		if !got[want] {
			t.Fatalf("base-image closure missing %q in %v", want, got)
		}
	}
}

// An output dependency names its own distro, so the closure of a Debian
// kernel that embeds an Alpine initramfs holds the Alpine units under
// Alpine keys — and never the Debian unit that shares a name with one.
func TestClosure_FollowsOutputEdgesIntoAnotherDistro(t *testing.T) {
	alpineBusybox := &yoestar.Unit{Name: "busybox", Class: "unit", Environment: "alpine"}
	debianBusybox := &yoestar.Unit{Name: "busybox", Class: "unit", Environment: "debian"}
	initramfs := &yoestar.Unit{Name: "yoe-initramfs", Class: "unit", Environment: "alpine", Deps: []string{"busybox"}}
	linux := &yoestar.Unit{Name: "linux", Class: "unit", Environment: yoestar.AnyEnvironment,
		OutputDeps: map[string][]string{"alpine": {"yoe-initramfs"}}}
	image := &yoestar.Unit{Name: "dev-image", Class: "image", Environment: "debian", Artifacts: []string{"linux"}}
	proj := &yoestar.Project{
		DefaultEnvironment: "debian",
		Catalog: startest.ByModule(map[string]map[string]*yoestar.Unit{
			"alpine.main": {"busybox": alpineBusybox},
			"debian.main": {"busybox": debianBusybox},
			"core":        {"yoe-initramfs": initramfs, "linux": linux, "dev-image": image},
		}),
		Provides: map[string]string{},
	}

	got := BuildInClosure(proj, yoestar.UnitKey{Environment: "debian", Name: "dev-image"})
	for _, want := range []yoestar.UnitKey{
		{Environment: "debian", Name: "dev-image"},
		{Environment: "debian", Name: "linux"},
		{Environment: "alpine", Name: "yoe-initramfs"},
		{Environment: "alpine", Name: "busybox"},
	} {
		if !got[want] {
			t.Errorf("closure is missing %s; got %v", want, got)
		}
	}
	for _, not := range []yoestar.UnitKey{
		{Environment: "debian", Name: "busybox"},
		{Environment: "alpine", Name: "linux"},
		{Environment: "debian", Name: "yoe-initramfs"},
	} {
		if got[not] {
			t.Errorf("closure should not hold %s; got %v", not, got)
		}
	}
}
