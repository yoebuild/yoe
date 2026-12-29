package build

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/yoebuild/yoe/internal/resolve"
	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// crossProject mirrors a project whose kernel embeds an initramfs that
// only Alpine builds. Units are containers so a build needs no published
// package to count as cached.
func crossProject() *yoestar.Project {
	task := []yoestar.Task{{Name: "build", Steps: []yoestar.Step{{Command: "true"}}}}
	toolchain := &yoestar.Unit{Environment: yoestar.AnyEnvironment, Name: "toolchain", Version: "1", Class: "container", Tasks: task}
	busybox := &yoestar.Unit{Name: "busybox", Version: "1.37", Class: "container", Environment: "alpine", Tasks: task}
	initramfs := &yoestar.Unit{
		Name: "yoe-initramfs", Version: "1.0.0", Class: "container", Environment: "alpine",
		Scope: "machine", Deps: []string{"toolchain", "busybox"}, Tasks: task,
	}
	linux := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "linux", Version: "7.3", Class: "container", Scope: "machine", Tasks: task,
		Deps:       []string{"toolchain"},
		OutputDeps: map[string][]string{"alpine": {"yoe-initramfs"}},
	}
	zlib := &yoestar.Unit{Environment: yoestar.AnyEnvironment, Name: "zlib", Version: "1.3", Class: "container", Deps: []string{"toolchain"}, Tasks: task}
	all := map[string]*yoestar.Unit{
		"toolchain": toolchain, "busybox": busybox, "yoe-initramfs": initramfs, "linux": linux, "zlib": zlib,
	}
	return &yoestar.Project{
		Name:               "test",
		DefaultEnvironment: "debian",
		UnitsByModule:      map[string]map[string]*yoestar.Unit{"": all},
		DistroViews: map[yoestar.Environment]map[string]*yoestar.Unit{
			"alpine": all,
			"debian": {"toolchain": toolchain, "linux": linux, "zlib": zlib},
		},
	}
}

func on(env yoestar.Environment, name string) yoestar.UnitKey {
	return yoestar.UnitKey{Environment: env, Name: name}
}

func crossDryRun(t *testing.T, proj *yoestar.Project, targets ...yoestar.UnitKey) (string, error) {
	t.Helper()
	var buf bytes.Buffer
	err := BuildUnits(proj, targets, Options{
		DryRun: true, ProjectDir: t.TempDir(), Arch: "x86_64", Machine: "qemu",
	}, &buf)
	return buf.String(), err
}

// listed returns the unit labels a dry run printed, in order.
func listed(out string) []string {
	var names []string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "  ") {
			names = append(names, strings.Fields(line)[0])
		}
	}
	return names
}

// One dry-run list holds both distros' units, each named with its distro.
func TestBuildUnits_OutputDepDryRun(t *testing.T) {
	out, err := crossDryRun(t, crossProject(), on("debian", "linux"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(out, "Dry run") != 1 {
		t.Errorf("a build across distros is one list:\n%s", out)
	}
	got := listed(out)
	want := []string{"alpine:busybox", "alpine:toolchain", "alpine:yoe-initramfs", "debian:toolchain", "debian:linux"}
	if !slices.Equal(got, want) {
		t.Errorf("dry run lists %v, want %v", got, want)
	}
}

// A build that stays in one distro prints bare names and touches no
// other distro.
func TestBuildUnits_OneDistroStaysBare(t *testing.T) {
	out, err := crossDryRun(t, crossProject(), on("debian", "zlib"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := listed(out), []string{"toolchain", "zlib"}; !slices.Equal(got, want) {
		t.Errorf("dry run lists %v, want %v", got, want)
	}
}

// A unit of another distro is a target like any other.
func TestBuildUnits_ForeignTarget(t *testing.T) {
	out, err := crossDryRun(t, crossProject(), on("alpine", "yoe-initramfs"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := listed(out), []string{"busybox", "toolchain", "yoe-initramfs"}; !slices.Equal(got, want) {
		t.Errorf("dry run lists %v, want %v", got, want)
	}

	if _, err := crossDryRun(t, crossProject(), on("debian", "no-such-unit")); err == nil ||
		!strings.Contains(err.Error(), `"no-such-unit" not found`) {
		t.Errorf("unknown name should report not found, got %v", err)
	}
}

// With no target, the build covers every unit visible to the distro and
// what those need from other distros.
func TestBuildUnits_NoTargetIncludesForeignUnits(t *testing.T) {
	out, err := crossDryRun(t, crossProject())
	if err != nil {
		t.Fatal(err)
	}
	got := listed(out)
	for _, want := range []string{"debian:linux", "debian:zlib", "debian:toolchain", "alpine:yoe-initramfs", "alpine:busybox", "alpine:toolchain"} {
		if !slices.Contains(got, want) {
			t.Errorf("dry run should list %s: %v", want, got)
		}
	}
	if slices.Contains(got, "alpine:zlib") || slices.Contains(got, "alpine:linux") {
		t.Errorf("only what the debian units need is built for alpine: %v", got)
	}
}

// --force reaches a unit behind a target only when the user named it,
// whichever distro it is built for.
func TestForceScope_NamedKeysOnly(t *testing.T) {
	proj := crossProject()
	plan := func(targets ...yoestar.UnitKey) map[yoestar.UnitKey]unitPlan {
		dag, err := resolve.BuildGraph(proj, []yoestar.UnitKey{on("debian", "linux")})
		if err != nil {
			t.Fatal(err)
		}
		order, err := dag.TopologicalSort()
		if err != nil {
			t.Fatal(err)
		}
		force := forceScope{all: len(targets) == 0, keys: map[yoestar.UnitKey]bool{}}
		for _, k := range targets {
			force.keys[k] = true
		}
		opts := Options{Force: true, ProjectDir: t.TempDir(), Arch: "x86_64", Machine: "qemu"}
		return planUnits(proj, dag, order, map[yoestar.UnitKey]string{}, opts, force)
	}
	initramfs, busybox := on("alpine", "yoe-initramfs"), on("alpine", "busybox")
	if p := plan(on("debian", "linux")); !p[on("debian", "linux")].forced || p[initramfs].forced || p[busybox].forced {
		t.Errorf("--force linux must force linux and nothing behind it")
	}
	if p := plan(on("debian", "linux"), initramfs); !p[initramfs].forced || p[busybox].forced {
		t.Errorf("--force linux alpine:yoe-initramfs must force the initramfs and not busybox")
	}
	if p := plan(on("debian", "toolchain")); p[on("alpine", "toolchain")].forced {
		t.Errorf("--force debian:toolchain must not force the alpine toolchain")
	}
	if p := plan(); !p[initramfs].forced || !p[busybox].forced {
		t.Errorf("--force with no target forces everything")
	}
}

// A target that needs a unit with a dependency that names no unit fails
// before anything builds, naming the unit, its distro, and the dependency.
func TestBuildUnits_UnresolvableDependencyUnderTarget(t *testing.T) {
	proj := crossProject()
	delete(proj.DistroViews["alpine"], "busybox")

	built := stubBuilds(t)
	run := func(targets ...yoestar.UnitKey) error {
		return BuildUnits(proj, targets, Options{ProjectDir: t.TempDir(), Arch: "x86_64", Machine: "qemu"}, io.Discard)
	}
	err := run(on("debian", "linux"))
	if err == nil {
		t.Fatal("a target that needs an unbuildable unit must fail")
	}
	for _, want := range []string{"yoe-initramfs (alpine)", `"busybox"`, "add module-alpine to the project"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q should contain %q", err, want)
		}
	}
	if len(built.keys()) != 0 {
		t.Errorf("nothing may build before the error: %v", built.keys())
	}

	// The error belongs to a build that needs the unit.
	if err := run(on("debian", "zlib")); err != nil {
		t.Errorf("building a unit that does not need it should succeed: %v", err)
	}
}

// With no target, a unit that cannot be built is left out with a notice,
// together with what depends on it, and the rest still builds.
func TestBuildUnits_NoTargetSkipsUnbuildable(t *testing.T) {
	proj := crossProject()
	delete(proj.DistroViews["alpine"], "busybox")

	out, err := crossDryRun(t, proj)
	if err != nil {
		t.Fatalf("a build of everything must not fail on a unit it can leave out: %v", err)
	}
	for _, want := range []string{
		`note: skipping yoe-initramfs (alpine) depends on "busybox"`,
		"note: skipping linux (debian) needs yoe-initramfs (alpine), which cannot be built",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output should contain %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "note: skipping") != 2 {
		t.Errorf("one notice per skipped unit:\n%s", out)
	}
	if got, want := listed(out), []string{"toolchain", "zlib"}; !slices.Equal(got, want) {
		t.Errorf("dry run lists %v, want %v", got, want)
	}
}

// builds records what the scheduler built when buildUnit is stubbed.
type builds struct {
	mu   sync.Mutex
	done []yoestar.UnitKey
}

func (b *builds) keys() []yoestar.UnitKey {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := slices.Clone(b.done)
	resolve.SortKeys(out)
	return out
}

func (b *builds) reset() {
	b.mu.Lock()
	b.done = nil
	b.mu.Unlock()
}

// stubBuilds replaces the build of one unit with a stand-in that records
// the unit and marks it complete, so a later run finds it cached.
func stubBuilds(t *testing.T) *builds {
	t.Helper()
	b := &builds{}
	orig := buildUnit
	t.Cleanup(func() { buildUnit = orig })
	buildUnit = func(_ context.Context, _ *yoestar.Project, dag *resolve.DAG, key yoestar.UnitKey, unit *yoestar.Unit, hash string, opts Options, _ io.Writer) error {
		// Everything the unit needs must be finished by now: built in
		// this run, or complete on disk from an earlier one.
		b.mu.Lock()
		for _, dep := range dag.Edges(key) {
			depDir := UnitBuildDir(opts.ProjectDir, ScopeDir(dag.Nodes[dep].Unit, opts.Arch, opts.Machine), dep.Name, dep.Environment)
			if meta := ReadMeta(depDir); !slices.Contains(b.done, dep) && (meta == nil || meta.Status != "complete") {
				t.Errorf("%s started before %s finished", key, dep)
			}
		}
		b.mu.Unlock()
		dir := UnitBuildDir(opts.ProjectDir, ScopeDir(unit, opts.Arch, opts.Machine), unit.Name, key.Environment)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := WriteMeta(dir, &BuildMeta{Status: "complete", Hash: hash}); err != nil {
			return err
		}
		b.mu.Lock()
		b.done = append(b.done, key)
		b.mu.Unlock()
		return nil
	}
	return b
}

// One scheduler runs both distros' units, and a unit rebuilt in one
// distro rebuilds its consumer in another.
func TestBuildUnits_RebuildCrossesOutputEdge(t *testing.T) {
	proj := crossProject()
	dir := t.TempDir()
	built := stubBuilds(t)
	run := func() {
		t.Helper()
		built.reset()
		opts := Options{ProjectDir: dir, Arch: "x86_64", Machine: "qemu", Parallel: 4}
		if err := BuildUnits(proj, []yoestar.UnitKey{on("debian", "linux"), on("debian", "zlib")}, opts, io.Discard); err != nil {
			t.Fatalf("BuildUnits: %v", err)
		}
	}

	run()
	all := []yoestar.UnitKey{
		on("alpine", "busybox"), on("alpine", "toolchain"), on("alpine", "yoe-initramfs"),
		on("debian", "linux"), on("debian", "toolchain"), on("debian", "zlib"),
	}
	if got := built.keys(); !slices.Equal(got, all) {
		t.Fatalf("first run built %v, want %v", got, all)
	}

	run()
	if got := built.keys(); len(got) != 0 {
		t.Fatalf("second run should find everything cached, built %v", got)
	}

	// Lose the Alpine busybox build. Its inputs are unchanged, so only
	// the rebuild itself tells the units above it to build again.
	if err := os.RemoveAll(UnitBuildDir(dir, "x86_64", "busybox", "alpine")); err != nil {
		t.Fatal(err)
	}
	run()
	want := []yoestar.UnitKey{on("alpine", "busybox"), on("alpine", "yoe-initramfs"), on("debian", "linux")}
	if got := built.keys(); !slices.Equal(got, want) {
		t.Errorf("after busybox was rebuilt, built %v, want %v", got, want)
	}
}

// Only the named unit's output reaches the consumer's sysroot, whether
// the unit is built for another distro or for the consumer's own.
func TestAssembleSysroot_OutputDepStagesOnlyTheNamedUnit(t *testing.T) {
	for _, env := range []yoestar.Environment{"debian", "alpine"} {
		t.Run(string(env), func(t *testing.T) {
			proj := crossProject()
			dir := t.TempDir()
			stage := func(distro yoestar.Environment, scope, unit, file string) {
				p := filepath.Join(UnitBuildDir(dir, scope, unit, distro), "sysroot-stage", file)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(unit), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			stage("alpine", "qemu", "yoe-initramfs", "usr/share/yoe-init/initramfs.cpio")
			stage("alpine", "x86_64", "busybox", "bin/busybox")
			stage(env, "x86_64", "toolchain", "usr/lib/libc.so")

			linux := on(env, "linux")
			dag, err := resolve.BuildGraph(proj, []yoestar.UnitKey{linux})
			if err != nil {
				t.Fatal(err)
			}
			sysroot := filepath.Join(dir, "sysroot")
			if err := AssembleSysroot(sysroot, dag, linux, dir, "x86_64", "qemu"); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"usr/share/yoe-init/initramfs.cpio", "usr/lib/libc.so"} {
				if _, err := os.Stat(filepath.Join(sysroot, want)); err != nil {
					t.Errorf("sysroot should hold %s: %v", want, err)
				}
			}
			if _, err := os.Stat(filepath.Join(sysroot, "bin/busybox")); err == nil {
				t.Errorf("sysroot must not hold what the initramfs was built from")
			}

			// A unit that staged nothing is an error, not an empty sysroot.
			if err := os.RemoveAll(UnitBuildDir(dir, "qemu", "yoe-initramfs", "alpine")); err != nil {
				t.Fatal(err)
			}
			if err := AssembleSysroot(sysroot, dag, linux, dir, "x86_64", "qemu"); err == nil {
				t.Error("an output dependency that staged nothing should be an error")
			}
		})
	}
}

// Targets of different distros in one command share one graph: each
// image's closure is built for its own distro, and a unit both closures
// need from one distro is built once.
func TestBuildUnits_TargetsOfTwoDistros(t *testing.T) {
	proj := crossProject()
	edge := &yoestar.Unit{
		Name: "edge-image", Version: "1", Class: "image", Environment: "alpine", Scope: "machine",
		Artifacts: []string{"busybox", "zlib"},
	}
	gateway := &yoestar.Unit{
		Name: "gateway-image", Version: "1", Class: "image", Environment: "debian", Scope: "machine",
		Artifacts: []string{"linux", "zlib"},
	}
	proj.UnitsByModule[""]["edge-image"] = edge
	proj.UnitsByModule[""]["gateway-image"] = gateway
	proj.DistroViews["debian"]["gateway-image"] = gateway
	targets := []yoestar.UnitKey{on("alpine", "edge-image"), on("debian", "gateway-image")}

	out, err := crossDryRun(t, proj, targets...)
	if err != nil {
		t.Fatal(err)
	}
	want := []yoestar.UnitKey{
		on("alpine", "busybox"), on("alpine", "edge-image"), on("alpine", "toolchain"),
		on("alpine", "yoe-initramfs"), on("alpine", "zlib"),
		on("debian", "gateway-image"), on("debian", "linux"), on("debian", "toolchain"), on("debian", "zlib"),
	}
	got := listed(out)
	slices.Sort(got)
	var wantLabels []string
	for _, k := range want {
		wantLabels = append(wantLabels, k.String())
	}
	if !slices.Equal(got, wantLabels) {
		t.Errorf("dry run lists %v, want %v", got, wantLabels)
	}

	// One scheduler builds both closures, each unit once, and each
	// distro's repo gets the project's public key.
	dir := t.TempDir()
	built := stubBuilds(t)
	if err := BuildUnits(proj, targets, Options{ProjectDir: dir, Arch: "x86_64", Machine: "qemu", Parallel: 4}, io.Discard); err != nil {
		t.Fatalf("BuildUnits: %v", err)
	}
	if got := built.keys(); !slices.Equal(got, want) {
		t.Errorf("built %v, want %v", got, want)
	}
	for _, env := range []yoestar.Environment{"alpine", "debian"} {
		keys, err := os.ReadDir(filepath.Join(dir, "repo", proj.Name, string(env), "keys"))
		if err != nil || len(keys) == 0 {
			t.Errorf("%s repo should hold the project's public key: %v", env, err)
		}
	}
}
