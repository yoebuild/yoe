package resolve

import (
	"strings"
	"testing"

	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// crossProject is a two-distro project in which the kernel embeds an
// initramfs that only Alpine builds, and an image installs the kernel.
// Both distros' kernels name the initramfs as an output dependency.
func crossProject() *yoestar.Project {
	toolchain := &yoestar.Unit{Environment: yoestar.AnyEnvironment, Name: "toolchain", Version: "1", Class: "unit"}
	busybox := &yoestar.Unit{Name: "busybox", Version: "1.37", Class: "unit", Environment: "alpine"}
	initramfs := &yoestar.Unit{
		Name: "yoe-initramfs", Version: "1.0.0", Class: "unit", Environment: "alpine",
		Scope: "machine", Deps: []string{"toolchain", "busybox"},
	}
	linux := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "linux", Version: "7.3", Class: "unit", Scope: "machine",
		Deps:       []string{"toolchain"},
		OutputDeps: map[string][]string{"alpine": {"yoe-initramfs"}},
	}
	zlib := &yoestar.Unit{Environment: yoestar.AnyEnvironment, Name: "zlib", Version: "1.3", Class: "unit", Deps: []string{"toolchain"}}
	image := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "base-image", Version: "1", Class: "image", Scope: "machine",
		Artifacts: []string{"linux", "zlib"},
	}
	all := map[string]*yoestar.Unit{
		"toolchain": toolchain, "busybox": busybox, "yoe-initramfs": initramfs,
		"linux": linux, "zlib": zlib, "base-image": image,
	}
	return &yoestar.Project{
		Name:               "test",
		DefaultEnvironment: "debian",
		UnitsByModule:      map[string]map[string]*yoestar.Unit{"": all},
		DistroViews: map[yoestar.Environment]map[string]*yoestar.Unit{
			"alpine": all,
			"debian": {"toolchain": toolchain, "linux": linux, "zlib": zlib, "base-image": image},
		},
	}
}

func on(env yoestar.Environment, name string) yoestar.UnitKey {
	return yoestar.UnitKey{Environment: env, Name: name}
}

func graphOf(t *testing.T, proj *yoestar.Project, targets ...yoestar.UnitKey) *DAG {
	t.Helper()
	dag, err := BuildGraph(proj, targets)
	if err != nil {
		t.Fatalf("BuildGraph: %v", err)
	}
	return dag
}

func hashesOf(t *testing.T, dag *DAG) map[yoestar.UnitKey]string {
	t.Helper()
	h, err := ComputeAllHashes(dag, "x86_64", "qemu", nil)
	if err != nil {
		t.Fatalf("ComputeAllHashes: %v", err)
	}
	return h
}

func hasKey(keys []yoestar.UnitKey, want yoestar.UnitKey) bool {
	for _, k := range keys {
		if k == want {
			return true
		}
	}
	return false
}

// An output dependency is an edge of the one graph: the unit it names is
// a node built for the distro the entry names, with its own closure.
func TestBuildGraph_OutputDepIsAnEdge(t *testing.T) {
	dag := graphOf(t, crossProject(), on("debian", "linux"))

	linux := dag.Nodes[on("debian", "linux")]
	if len(linux.Outputs) != 1 || linux.Outputs[0] != on("alpine", "yoe-initramfs") {
		t.Errorf("debian linux Outputs = %v, want [alpine:yoe-initramfs]", linux.Outputs)
	}
	if hasKey(linux.Deps, on("alpine", "yoe-initramfs")) || hasKey(linux.Deps, on("debian", "yoe-initramfs")) {
		t.Errorf("an output dependency must not be a sysroot dependency: %v", linux.Deps)
	}
	want := []yoestar.UnitKey{
		on("alpine", "busybox"), on("alpine", "toolchain"), on("alpine", "yoe-initramfs"),
		on("debian", "linux"), on("debian", "toolchain"),
	}
	if got := dag.Keys(); len(got) != len(want) {
		t.Fatalf("graph holds %v, want %v", got, want)
	}
	for _, k := range want {
		if _, ok := dag.Nodes[k]; !ok {
			t.Errorf("graph is missing %s", k)
		}
	}
	if !hasKey(dag.Nodes[on("alpine", "yoe-initramfs")].Rdeps, on("debian", "linux")) {
		t.Errorf("the initramfs should list the kernel as a dependent")
	}

	// The same field on the distro that builds the named unit is an
	// output dependency too, not a sysroot one.
	alp := graphOf(t, crossProject(), on("alpine", "linux"))
	linux = alp.Nodes[on("alpine", "linux")]
	if len(linux.Outputs) != 1 || linux.Outputs[0] != on("alpine", "yoe-initramfs") {
		t.Errorf("alpine linux Outputs = %v, want [alpine:yoe-initramfs]", linux.Outputs)
	}
	if hasKey(linux.Deps, on("alpine", "yoe-initramfs")) {
		t.Errorf("alpine linux must not stage the initramfs's closure: %v", linux.Deps)
	}
	if hasKey(alp.TransitiveDeps(on("alpine", "linux")), on("alpine", "busybox")) {
		t.Errorf("what the initramfs was built from must not reach the kernel's sysroot")
	}
	if deps, _ := alp.DepsOf(on("alpine", "linux")); !hasKey(deps, on("alpine", "busybox")) {
		t.Errorf("busybox still has to be built before the kernel: %v", deps)
	}
}

// The same unit name built for two distros is two nodes with two hashes.
func TestBuildGraph_SameNameTwoDistros(t *testing.T) {
	dag := graphOf(t, crossProject(), on("debian", "linux"))
	a, d := on("alpine", "toolchain"), on("debian", "toolchain")
	if dag.Nodes[a] == nil || dag.Nodes[d] == nil {
		t.Fatalf("both toolchains should be nodes: %v", dag.Keys())
	}
	if dag.Nodes[a].Unit != dag.Nodes[d].Unit {
		t.Errorf("an untagged unit is one definition built twice")
	}
	h := hashesOf(t, dag)
	if h[a] == "" || h[a] == h[d] {
		t.Errorf("toolchain hashes for alpine and debian must differ: %q, %q", h[a], h[d])
	}
	// Each hash is the one that distro's own build computes.
	if alone := hashesOf(t, graphOf(t, crossProject(), a)); alone[a] != h[a] {
		t.Errorf("alpine toolchain hashes differently inside a debian build")
	}
}

// Debian needs an Alpine unit that needs another Debian unit: a valid
// chain, to any depth, and not a cycle.
func TestBuildGraph_ChainAcrossDistros(t *testing.T) {
	proj := crossProject()
	proj.DistroViews["alpine"]["busybox"].OutputDeps = map[string][]string{"debian": {"zlib"}}

	dag := graphOf(t, proj, on("debian", "linux"))
	order, err := dag.TopologicalSort()
	if err != nil {
		t.Fatalf("a chain across distros must sort: %v", err)
	}
	pos := map[yoestar.UnitKey]int{}
	for i, k := range order {
		pos[k] = i
	}
	chain := []yoestar.UnitKey{
		on("debian", "toolchain"), on("debian", "zlib"), on("alpine", "busybox"),
		on("alpine", "yoe-initramfs"), on("debian", "linux"),
	}
	for i := 1; i < len(chain); i++ {
		a, b := chain[i-1], chain[i]
		if _, ok := pos[b]; !ok {
			t.Fatalf("%s is not in the build order %v", b, order)
		}
		if pos[a] >= pos[b] {
			t.Errorf("%s must build before %s: %v", a, b, order)
		}
	}
	if len(dag.Unbuildable()) != 0 {
		t.Errorf("nothing in the chain is unbuildable: %+v", dag.Unbuildable())
	}
}

// A unit that ends up needing itself is a cycle, reported with its path.
func TestBuildGraph_CycleAcrossDistros(t *testing.T) {
	proj := crossProject()
	proj.DistroViews["alpine"]["busybox"].OutputDeps = map[string][]string{"debian": {"linux"}}

	dag := graphOf(t, proj, on("debian", "linux"))
	_, err := dag.TopologicalSort()
	if err == nil {
		t.Fatal("a unit that needs itself through another distro is a cycle")
	}
	for _, want := range []string{"dependency cycle", "debian:linux", "alpine:yoe-initramfs", "alpine:busybox"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q should contain %q", err, want)
		}
	}
	if _, err := ComputeAllHashes(dag, "x86_64", "qemu", nil); err == nil {
		t.Error("hashing a graph with a cycle should fail")
	}
}

// A change deep in the foreign unit's inputs reaches its consumer and the
// image that installs the consumer, and nothing else.
func TestComputeAllHashes_OutputDeps(t *testing.T) {
	image := on("debian", "base-image")
	base := hashesOf(t, graphOf(t, crossProject(), image))

	// A unit without the field hashes exactly as it does on its own: its
	// hash is UnitHash over its own inputs.
	proj := crossProject()
	toolchain := UnitHash(proj.DistroViews["debian"]["toolchain"], "x86_64", nil, "", "debian", nil)
	if base[on("debian", "toolchain")] != toolchain {
		t.Errorf("toolchain hash changed by sharing a graph with another distro")
	}
	zlib := UnitHash(proj.DistroViews["debian"]["zlib"], "x86_64", map[string]string{"toolchain": toolchain}, "", "debian", nil)
	if base[on("debian", "zlib")] != zlib {
		t.Errorf("zlib hash changed by sharing a graph with another distro")
	}

	changed := crossProject()
	changed.DistroViews["alpine"]["busybox"].Version = "1.38"
	got := hashesOf(t, graphOf(t, changed, image))
	for _, k := range []yoestar.UnitKey{on("alpine", "busybox"), on("alpine", "yoe-initramfs"), on("debian", "linux"), image} {
		if got[k] == base[k] {
			t.Errorf("%s should change hash when the Alpine busybox changes", k)
		}
	}
	for _, k := range []yoestar.UnitKey{on("debian", "zlib"), on("debian", "toolchain"), on("alpine", "toolchain")} {
		if got[k] != base[k] {
			t.Errorf("%s must keep its hash", k)
		}
	}

	// The kernel records the hash the initramfs has in its own distro's
	// build, so the two builds agree on what is cached.
	initramfs := on("alpine", "yoe-initramfs")
	alone := hashesOf(t, graphOf(t, crossProject(), initramfs))
	if alone[initramfs] != base[initramfs] {
		t.Errorf("the initramfs hashes differently when built for a consumer")
	}
	u := crossProject().DistroViews["debian"]["linux"]
	want := unitHash(u, "x86_64:qemu", map[string]string{"toolchain": toolchain}, "", "debian",
		map[yoestar.UnitKey]string{initramfs: alone[initramfs]}, nil, nil)
	if base[on("debian", "linux")] != want {
		t.Errorf("debian linux hash does not use the Alpine build's hash of yoe-initramfs")
	}

	// A same-distro output dependency is recorded the same way, so the
	// Alpine kernel also follows the initramfs's hash.
	alp := hashesOf(t, graphOf(t, crossProject(), on("alpine", "linux")))
	alpChanged := hashesOf(t, graphOf(t, changed, on("alpine", "linux")))
	if alp[on("alpine", "linux")] == alpChanged[on("alpine", "linux")] {
		t.Errorf("alpine linux should change hash when the initramfs's inputs change")
	}
}

// Source state is read from each unit's own distro's build directory.
func TestComputeAllHashes_SrcInputsPerDistro(t *testing.T) {
	dag := graphOf(t, crossProject(), on("debian", "linux"))
	seen := map[string]bool{}
	src := func(u *yoestar.Unit, distro yoestar.Environment) string {
		seen[u.Name+"@"+string(distro)] = true
		return ""
	}
	if _, err := ComputeAllHashes(dag, "x86_64", "qemu", src); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"linux@debian", "yoe-initramfs@alpine", "busybox@alpine", "toolchain@alpine", "toolchain@debian"} {
		if !seen[want] {
			t.Errorf("source inputs not asked for %s; got %v", want, seen)
		}
	}
	if seen["yoe-initramfs@debian"] {
		t.Errorf("yoe-initramfs must be hashed for alpine only")
	}
}

// A dependency that names no unit makes the unit that wanted it, and
// everything above it, unbuildable. The graph still builds and hashes:
// what to do about it is the build's decision.
func TestUnbuildable_MissingDependencies(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(p *yoestar.Project)
		cause  yoestar.UnitKey
		want   []string
	}{
		{
			name:   "output dependency names no unit",
			mutate: func(p *yoestar.Project) { delete(p.DistroViews["alpine"], "yoe-initramfs") },
			cause:  on("debian", "linux"),
			want:   []string{"linux (debian) needs yoe-initramfs from alpine", "add module-alpine to the project"},
		},
		{
			name:   "dependency of the foreign unit names no unit",
			mutate: func(p *yoestar.Project) { delete(p.DistroViews["alpine"], "busybox") },
			cause:  on("alpine", "yoe-initramfs"),
			want:   []string{"yoe-initramfs (alpine) depends on", `"busybox"`, "add module-alpine to the project"},
		},
		{
			name: "sysroot dependency names no unit",
			mutate: func(p *yoestar.Project) {
				p.DistroViews["debian"]["zlib"].Deps = []string{"toolchain", "busybox"}
			},
			cause: on("debian", "zlib"),
			want:  []string{"zlib (debian) depends on", `"busybox"`, "debian does not provide"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			proj := crossProject()
			tc.mutate(proj)
			image := on("debian", "base-image")
			dag := graphOf(t, proj, image)
			hashesOf(t, dag)

			got := dag.Unbuildable()
			if len(got) == 0 || got[0].Key != tc.cause || !got[0].Cause {
				t.Fatalf("Unbuildable = %+v, want %s first as the cause", got, tc.cause)
			}
			for _, w := range tc.want {
				if !strings.Contains(got[0].Reason, w) {
					t.Errorf("reason %q should contain %q", got[0].Reason, w)
				}
			}
			var blocked bool
			for _, u := range got[1:] {
				if u.Cause {
					t.Errorf("%s is a dependent, not a cause", u.Key)
				}
				blocked = blocked || u.Key == image
			}
			if !blocked {
				t.Errorf("the image above %s must be unbuildable too: %+v", tc.cause, got)
			}

			// A unit that does not need the missing one is unaffected.
			if u := graphOf(t, proj, on("debian", "toolchain")).Unbuildable(); len(u) != 0 {
				t.Errorf("toolchain needs nothing that is missing: %+v", u)
			}
		})
	}
}

// A unit tagged for one distro is never the answer for another.
func TestBuildGraph_TargetOfAnotherDistro(t *testing.T) {
	_, err := BuildGraph(crossProject(), []yoestar.UnitKey{on("debian", "busybox")})
	if err == nil || !strings.Contains(err.Error(), `"busybox" not found for debian`) {
		t.Errorf("want a not-found error for debian:busybox, got %v", err)
	}
}

func TestGraph_QualifiesNamesAcrossDistros(t *testing.T) {
	var buf strings.Builder
	linux := on("debian", "linux")
	if err := Graph(&buf, crossProject(), "debian", "text", &linux); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"debian:linux → debian:toolchain, alpine:yoe-initramfs", "alpine:yoe-initramfs → alpine:toolchain, alpine:busybox"} {
		if !strings.Contains(out, want) {
			t.Errorf("graph output missing %q:\n%s", want, out)
		}
	}

	buf.Reset()
	zlib := on("debian", "zlib")
	if err := Graph(&buf, crossProject(), "debian", "text", &zlib); err != nil {
		t.Fatal(err)
	}
	if out := buf.String(); out != "toolchain\nzlib → toolchain\n" {
		t.Errorf("a one-distro graph prints bare names, got:\n%s", out)
	}

	buf.Reset()
	if err := Refs(&buf, crossProject(), on("alpine", "busybox"), false); err != nil {
		t.Fatal(err)
	}
	if out := buf.String(); !strings.Contains(out, "yoe-initramfs [unit]") || !strings.Contains(out, "linux [unit]") {
		t.Errorf("refs should follow output edges up to the kernel:\n%s", out)
	}
}
