package starlark

import (
	"fmt"
	"sort"
	"strings"
	"testing"
)

func key(env Environment, name string) UnitKey { return UnitKey{Environment: env, Name: name} }

func mustLookup(t *testing.T, c *Catalog, k UnitKey) *Unit {
	t.Helper()
	u, err := c.Lookup(k)
	if err != nil {
		t.Fatalf("Lookup(%s): %v", k, err)
	}
	return u
}

// Two feeds each have a unit named libssl3; each distro's key resolves
// to its own.
func TestCatalog_SameNameInTwoDistros(t *testing.T) {
	c := moduleCatalog(map[string]map[string]*Unit{
		"alpine.main": {"libssl3": {Environment: "alpine", ModuleIndex: 0}},
		"debian.main": {"libssl3": {Environment: "debian", ModuleIndex: -1}},
	})
	if got := mustLookup(t, c, key("alpine", "libssl3")); got == nil || got.Module != "alpine.main" {
		t.Errorf("alpine key should resolve to alpine.main's unit; got %+v", got)
	}
	if got := mustLookup(t, c, key("debian", "libssl3")); got == nil || got.Module != "debian.main" {
		t.Errorf("debian key should resolve to debian.main's unit; got %+v", got)
	}
}

// A lookup for one distro never returns a unit tagged for another, even
// when that unit is the only definition of the name.
func TestCatalog_NeverReturnsAnotherDistrosUnit(t *testing.T) {
	c := moduleCatalog(map[string]map[string]*Unit{
		"alpine.main": {"apk-tools": {Environment: "alpine"}},
	})
	if got := mustLookup(t, c, key("debian", "apk-tools")); got != nil {
		t.Errorf("Lookup(debian:apk-tools) = %+v, want nil", got)
	}
	if got := c.Loaded(key("debian", "apk-tools")); got != nil {
		t.Errorf("Loaded(debian:apk-tools) = %+v, want nil", got)
	}
	if got := mustLookup(t, c, key("alpine", "apk-tools")); got == nil {
		t.Error("Lookup(alpine:apk-tools) should find the unit")
	}
}

// An untagged definition is one unit reached through every distro's key,
// not a copy per distro.
func TestCatalog_UntaggedUnitIsOnePointer(t *testing.T) {
	openssl := &Unit{Environment: AnyEnvironment, ModuleIndex: 5}
	c := moduleCatalog(map[string]map[string]*Unit{"module-core": {"openssl": openssl}})
	a := mustLookup(t, c, key("alpine", "openssl"))
	d := mustLookup(t, c, key("debian", "openssl"))
	if a != openssl || d != openssl {
		t.Errorf("both keys should resolve to the one definition; alpine=%p debian=%p want %p", a, d, openssl)
	}
}

// A unit tagged for the key's distro and an untagged one of the same
// name compete on module priority alone.
func TestCatalog_PriorityDecidesAmongServingDefinitions(t *testing.T) {
	c := moduleCatalog(map[string]map[string]*Unit{
		"module-core":   {"xz": {Environment: AnyEnvironment, ModuleIndex: 2}},
		"module-alpine": {"xz": {Environment: "alpine", ModuleIndex: 5}},
		"alpine.main":   {"xz": {Environment: "alpine", ModuleIndex: 0}},
	})
	if got := mustLookup(t, c, key("alpine", "xz")); got.Module != "module-alpine" {
		t.Errorf("alpine:xz should come from the highest-priority module; got %q", got.Module)
	}
	if got := mustLookup(t, c, key("debian", "xz")); got.Module != "module-core" {
		t.Errorf("debian:xz should come from the only module that serves debian; got %q", got.Module)
	}
}

// A prefer_modules pin selects its module for its distro only, and falls
// through to priority when the pinned module has no unit of that name.
func TestCatalog_PreferModulesPin(t *testing.T) {
	c := moduleCatalog(map[string]map[string]*Unit{
		"module-core": {
			"xz":   {Environment: AnyEnvironment, ModuleIndex: 5},
			"zstd": {Environment: AnyEnvironment, ModuleIndex: 5},
		},
		"alpine.main": {"xz": {Environment: "alpine", ModuleIndex: 0}},
	})
	c.SetPins(map[Environment]map[string]string{
		"alpine": {"xz": "alpine.main", "zstd": "alpine.main"},
	})
	if got := mustLookup(t, c, key("alpine", "xz")); got.Module != "alpine.main" {
		t.Errorf("the pin should select alpine.main for alpine:xz; got %q", got.Module)
	}
	if got := mustLookup(t, c, key("debian", "xz")); got.Module != "module-core" {
		t.Errorf("an alpine pin must not affect debian:xz; got %q", got.Module)
	}
	if got := mustLookup(t, c, key("alpine", "zstd")); got == nil || got.Module != "module-core" {
		t.Errorf("a pin on a module without the unit falls through to priority; got %+v", got)
	}
}

// A pin on a feed materializes that feed's unit even though a module
// with higher priority defines the name.
func TestCatalog_PinOnFeedMaterializes(t *testing.T) {
	c := moduleCatalog(map[string]map[string]*Unit{
		"module-core": {"xz": {Environment: AnyEnvironment, ModuleIndex: 5}},
	})
	if err := c.addSynthetic(&SyntheticModule{
		Name: "alpine.main", Environment: "alpine",
		Lookup: func(name string) (*Unit, error) {
			if name != "xz" {
				return nil, nil
			}
			return &Unit{Name: "xz", Environment: "alpine"}, nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	c.SetPins(map[Environment]map[string]string{"alpine": {"xz": "alpine.main"}})
	// Before anything asked the feed, the loaded answer is the module's
	// unit; it is not kept, so the pin still decides afterward.
	if got := c.Loaded(key("alpine", "xz")); got == nil || got.Module != "module-core" {
		t.Errorf("Loaded before materialization = %+v, want module-core's unit", got)
	}
	if got := mustLookup(t, c, key("alpine", "xz")); got.Module != "alpine.main" {
		t.Errorf("Lookup should materialize the pinned feed's unit; got %q", got.Module)
	}
	if got := c.Loaded(key("alpine", "xz")); got.Module != "alpine.main" {
		t.Errorf("Loaded after materialization = %q, want alpine.main", got.Module)
	}
}

// A miss asks the feeds of the key's distro, in registration order, and
// keeps the answer: the second lookup returns the same unit without
// asking again. A feed of another distro is never asked.
func TestCatalog_MaterializesOnDemandAndKeepsTheAnswer(t *testing.T) {
	asked := map[string]int{}
	feed := func(name string, env Environment, has ...string) *SyntheticModule {
		return &SyntheticModule{
			Name: name, Environment: env,
			Lookup: func(n string) (*Unit, error) {
				asked[name]++
				for _, h := range has {
					if h == n {
						return &Unit{Name: n, Environment: env}, nil
					}
				}
				return nil, nil
			},
			Names: func() []string { return has },
		}
	}
	c := NewCatalog()
	for _, sm := range []*SyntheticModule{
		feed("alpine.main", "alpine", "busybox"),
		feed("alpine.community", "alpine", "busybox", "htop"),
		feed("debian.main", "debian", "busybox"),
	} {
		if err := c.addSynthetic(sm); err != nil {
			t.Fatal(err)
		}
	}
	if got := c.Loaded(key("alpine", "busybox")); got != nil {
		t.Fatalf("nothing is loaded before the first lookup; got %+v", got)
	}
	first := mustLookup(t, c, key("alpine", "busybox"))
	if first == nil || first.Module != "alpine.main" || first.ModuleIndex != 0 {
		t.Fatalf("the first registered feed should answer; got %+v", first)
	}
	if again := mustLookup(t, c, key("alpine", "busybox")); again != first {
		t.Error("a second lookup should return the unit the first one stored")
	}
	if asked["alpine.main"] != 1 || asked["alpine.community"] != 0 || asked["debian.main"] != 0 {
		t.Errorf("feeds asked: %v; want alpine.main once and no other", asked)
	}
	if got := mustLookup(t, c, key("alpine", "htop")); got == nil || got.Module != "alpine.community" || got.ModuleIndex != -1 {
		t.Errorf("a later feed answers what an earlier one lacks; got %+v", got)
	}
	if got := c.Loaded(key("alpine", "busybox")); got != first {
		t.Error("a materialized unit is visible to Loaded")
	}
	if got := mustLookup(t, c, key("debian", "htop")); got != nil {
		t.Errorf("debian has no htop; got %+v", got)
	}
}

// A definition added after a key was resolved changes the answer when it
// outranks the earlier one: the answer does not depend on when the key
// was first looked up. This is what lets an image defined late, or a
// feed unit materialized late, be found.
func TestCatalog_LateDefinitionIsSeen(t *testing.T) {
	c := moduleCatalog(map[string]map[string]*Unit{
		"alpine.main": {"python3": {Environment: "alpine"}},
	})
	if got := mustLookup(t, c, key("alpine", "libexpat")); got != nil {
		t.Fatalf("libexpat is not defined yet; got %+v", got)
	}
	late := &Unit{Name: "libexpat", Environment: "alpine", Module: "alpine.main"}
	c.Add(late)
	if got := c.Loaded(key("alpine", "libexpat")); got != late {
		t.Errorf("a unit added after a miss should be found; got %+v", got)
	}
	override := &Unit{Name: "python3", Environment: AnyEnvironment, Module: "project", ModuleIndex: 9}
	mustLookup(t, c, key("alpine", "python3"))
	c.Add(override)
	if got := mustLookup(t, c, key("alpine", "python3")); got != override {
		t.Errorf("a higher-priority definition added later should win; got %+v", got)
	}
}

// A feed that fails to answer is an error, not a miss.
func TestCatalog_FeedErrorIsReported(t *testing.T) {
	c := NewCatalog()
	if err := c.addSynthetic(&SyntheticModule{
		Name: "debian.main", Environment: "debian",
		Lookup: func(string) (*Unit, error) { return nil, fmt.Errorf("index unreadable") },
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Lookup(key("debian", "bash")); err == nil || !strings.Contains(err.Error(), "index unreadable") {
		t.Errorf("Lookup should report the feed's error; got %v", err)
	}
}

// A lookup needs a decided distro: the zero value and "any" are errors.
func TestCatalog_UndecidedEnvironmentIsAnError(t *testing.T) {
	c := namedCatalog(map[string]*Unit{"zlib": {}})
	for _, env := range []Environment{"", AnyEnvironment} {
		if _, err := c.Lookup(key(env, "zlib")); err == nil {
			t.Errorf("Lookup with environment %q should be an error", env)
		}
	}
}

// Listing is sorted, whatever order the definitions were added in.
func TestCatalog_ListingIsSorted(t *testing.T) {
	c := NewCatalog()
	for _, u := range []*Unit{
		{Name: "zlib", Environment: AnyEnvironment, Module: "core"},
		{Name: "libssl3", Environment: "debian", Module: "debian.main"},
		{Name: "busybox", Environment: "alpine", Module: "alpine.main"},
		{Name: "libssl3", Environment: "alpine", Module: "alpine.main"},
	} {
		c.Add(u)
	}
	if got := c.Names(); !sort.StringsAreSorted(got) || len(got) != 3 {
		t.Errorf("Names() = %v, want three sorted names", got)
	}
	var visible []string
	for _, u := range c.Visible("alpine") {
		visible = append(visible, u.Name+"@"+u.Module)
	}
	want := "busybox@alpine.main libssl3@alpine.main zlib@core"
	if got := strings.Join(visible, " "); got != want {
		t.Errorf("Visible(alpine) = %q, want %q", got, want)
	}
	if got := fmt.Sprint(c.Environments()); got != "[alpine debian]" {
		t.Errorf("Environments() = %s", got)
	}
	if got := len(c.Definitions()); got != 4 {
		t.Errorf("Definitions() holds %d units, want every definition (4)", got)
	}
}

// The project reads the catalog: LookupUnit sees what is loaded, and
// AllUnits yields every definition once.
func TestProject_ReadsTheCatalog(t *testing.T) {
	proj := &Project{
		DefaultEnvironment: "alpine",
		Catalog: moduleCatalog(map[string]map[string]*Unit{
			"module-core": {"openssl": {}, "zlib": {}},
			"alpine.main": {"libssl3": {Environment: "alpine"}},
			"debian.main": {"libc6": {Environment: "debian"}},
		}),
	}
	if proj.LookupUnit("alpine", "openssl") == nil {
		t.Error("LookupUnit(alpine, openssl) should return the untagged unit")
	}
	if got := proj.LookupUnit("alpine", "missing"); got != nil {
		t.Errorf("LookupUnit(alpine, missing) = %+v, want nil", got)
	}
	if got := proj.LookupUnit("alpine", "libc6"); got != nil {
		t.Errorf("LookupUnit(alpine, libc6) = %+v, want nil: the unit is Debian's", got)
	}
	seen := map[string]int{}
	for name := range proj.AllUnits() {
		seen[name]++
	}
	if len(seen) != 4 || seen["openssl"] != 1 || seen["libssl3"] != 1 {
		t.Errorf("AllUnits should yield each definition once; got %v", seen)
	}
}

// A virtual name resolves to the provider for the distro of the lookup.
// A provider tagged for another distro is not an answer, while an
// untagged provider serves every distro.
func TestResolveProvidesForDistro(t *testing.T) {
	proj := &Project{
		Catalog: moduleCatalog(map[string]map[string]*Unit{
			"module-alpine": {"toolchain-musl": {Environment: "alpine", Provides: []string{"toolchain"}, ModuleIndex: 2}},
			"module-debian": {"toolchain-glibc": {Environment: "debian", Provides: []string{"toolchain"}, ModuleIndex: 3}},
			"module-core": {
				"linux-rpi4": {Provides: []string{"linux"}, ModuleIndex: 1},
				"apk-tools":  {Environment: "alpine", Provides: []string{"package-mgr"}, ModuleIndex: 1},
			},
		}),
		// The project-wide table holds one provider per virtual.
		Provides: map[string]string{
			"toolchain":   "toolchain-musl",
			"linux":       "linux-rpi4",
			"package-mgr": "apk-tools",
		},
	}
	for _, tc := range []struct {
		env     Environment
		virtual string
		want    string
	}{
		{"alpine", "toolchain", "toolchain-musl"},
		{"debian", "toolchain", "toolchain-glibc"},
		{"alpine", "linux", "linux-rpi4"},
		{"debian", "linux", "linux-rpi4"},
		{"alpine", "package-mgr", "apk-tools"},
		// Only Alpine's unit declares package-mgr; for Debian the
		// project-wide entry names a unit of another distro.
		{"debian", "package-mgr", ""},
		{"ubuntu", "toolchain", ""},
		{"alpine", "no-such-virtual", ""},
	} {
		if got := proj.ResolveProvidesForDistro(tc.virtual, tc.env); got != tc.want {
			t.Errorf("ResolveProvidesForDistro(%q, %s) = %q, want %q", tc.virtual, tc.env, got, tc.want)
		}
	}
}
