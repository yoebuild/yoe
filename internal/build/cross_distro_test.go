package build

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yoebuild/yoe/internal/resolve"
	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// crossProject mirrors a Debian project whose kernel embeds an initramfs
// that only Alpine builds.
func crossProject() *yoestar.Project {
	task := []yoestar.Task{{Name: "build", Steps: []yoestar.Step{{Command: "true"}}}}
	toolchain := &yoestar.Unit{Environment: yoestar.AnyEnvironment, Name: "toolchain", Version: "1", Class: "unit", Tasks: task}
	busybox := &yoestar.Unit{Name: "busybox", Version: "1.37", Class: "unit", Environment: "alpine", Tasks: task}
	initramfs := &yoestar.Unit{
		Name: "yoe-initramfs", Version: "1.0.0", Class: "unit", Environment: "alpine",
		Scope: "machine", Deps: []string{"toolchain", "busybox"}, Tasks: task,
	}
	linux := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "linux", Version: "7.3", Class: "unit", Scope: "machine", Tasks: task,
		Deps:       []string{"toolchain"},
		OutputDeps: map[string][]string{"alpine": {"yoe-initramfs"}},
	}
	zlib := &yoestar.Unit{Environment: yoestar.AnyEnvironment, Name: "zlib", Version: "1.3", Class: "unit", Deps: []string{"toolchain"}, Tasks: task}
	return &yoestar.Project{
		Name:               "test",
		DefaultEnvironment: "debian",
		UnitsByModule: map[string]map[string]*yoestar.Unit{"": {
			"toolchain": toolchain, "busybox": busybox, "yoe-initramfs": initramfs,
			"linux": linux, "zlib": zlib,
		}},
		DistroViews: map[yoestar.Environment]map[string]*yoestar.Unit{
			"alpine": {"toolchain": toolchain, "busybox": busybox, "yoe-initramfs": initramfs, "linux": linux, "zlib": zlib},
			"debian": {"toolchain": toolchain, "linux": linux, "zlib": zlib},
		},
	}
}

func crossDryRun(t *testing.T, proj *yoestar.Project, names ...string) (string, error) {
	t.Helper()
	var buf bytes.Buffer
	err := BuildUnits(proj, names, Options{
		DryRun: true, ProjectDir: t.TempDir(), Arch: "x86_64", Machine: "qemu",
	}, &buf)
	return buf.String(), err
}

func TestBuildUnits_CrossDistroDryRun(t *testing.T) {
	out, err := crossDryRun(t, crossProject(), "linux")
	if err != nil {
		t.Fatal(err)
	}
	nested, main, ok := strings.Cut(out, "Dry run — would build in this order:")
	if !ok {
		t.Fatalf("missing main dry-run section:\n%s", out)
	}
	if !strings.Contains(nested, "would first build for alpine") {
		t.Errorf("nested build should be announced first:\n%s", out)
	}
	for _, u := range []string{"toolchain", "busybox", "yoe-initramfs"} {
		if !strings.Contains(nested, u) {
			t.Errorf("alpine section should list %s:\n%s", u, nested)
		}
	}
	if strings.Contains(nested, "linux") || strings.Contains(nested, "zlib") {
		t.Errorf("alpine section should hold only what the initramfs needs:\n%s", nested)
	}
	if !strings.Contains(main, "linux") || strings.Contains(main, "yoe-initramfs") {
		t.Errorf("debian section should list linux and not the initramfs:\n%s", main)
	}
}

// A unit without the field starts no nested build.
func TestBuildUnits_NoCrossBuildWhenNotNeeded(t *testing.T) {
	out, err := crossDryRun(t, crossProject(), "zlib")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "alpine") || strings.Contains(out, "busybox") {
		t.Errorf("building zlib must not touch the alpine build:\n%s", out)
	}
}

// A unit of the nested build can be named as a target.
func TestBuildUnits_CrossTargetByName(t *testing.T) {
	out, err := crossDryRun(t, crossProject(), "yoe-initramfs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "would first build for alpine") || !strings.Contains(out, "yoe-initramfs") {
		t.Errorf("yoe-initramfs should build as an alpine unit:\n%s", out)
	}
	_, main, _ := strings.Cut(out, "Dry run — would build in this order:")
	if strings.Contains(main, "linux") || strings.Contains(main, "zlib") {
		t.Errorf("naming only a nested unit must not build the debian units:\n%s", out)
	}

	if _, err := crossDryRun(t, crossProject(), "no-such-unit"); err == nil ||
		!strings.Contains(err.Error(), `"no-such-unit" not found`) {
		t.Errorf("unknown name should report not found, got %v", err)
	}
}

func TestSplitCrossTargets(t *testing.T) {
	dag, err := resolve.BuildDAG(crossProject(), "debian")
	if err != nil {
		t.Fatal(err)
	}
	main, cross := splitCrossTargets(dag, []string{"linux", "busybox", "nope"})
	if strings.Join(main, ",") != "linux,nope" {
		t.Errorf("main = %v, want [linux nope]", main)
	}
	if strings.Join(cross["alpine"], ",") != "busybox" {
		t.Errorf("cross = %v, want alpine:[busybox]", cross)
	}
}

// --force reaches a unit of the nested build only when the user named it.
func TestForceScope_NestedUnits(t *testing.T) {
	proj := crossProject()
	plan := func(force forceScope) map[string]unitPlan {
		opts := Options{Force: true, ProjectDir: t.TempDir(), Arch: "x86_64", Machine: "qemu", Environment: "alpine"}
		var order []yoestar.UnitKey
		for _, n := range []string{"toolchain", "busybox", "yoe-initramfs"} {
			order = append(order, yoestar.UnitKey{Environment: "alpine", Name: n})
		}
		plans := map[string]unitPlan{}
		for k, p := range planUnits(proj, order, map[yoestar.UnitKey]string{}, opts, force) {
			plans[k.Name] = p
		}
		return plans
	}
	named := func(names ...string) forceScope {
		f := forceScope{names: map[string]bool{}}
		for _, n := range names {
			f.names[n] = true
		}
		return f
	}
	if p := plan(named("linux")); p["yoe-initramfs"].forced || p["busybox"].forced {
		t.Errorf("--force linux must not force the nested build")
	}
	if p := plan(named("linux", "yoe-initramfs")); !p["yoe-initramfs"].forced || p["busybox"].forced {
		t.Errorf("--force linux yoe-initramfs must force the initramfs and only it")
	}
	if p := plan(forceScope{all: true}); !p["yoe-initramfs"].forced || !p["busybox"].forced {
		t.Errorf("--force with no target forces everything")
	}
}

func TestBuildUnits_CrossDistroErrors(t *testing.T) {
	proj := crossProject()
	delete(proj.DistroViews["alpine"], "busybox")
	// The error belongs to a build that includes the consumer.
	if _, err := crossDryRun(t, proj, "zlib"); err != nil {
		t.Errorf("building a unit without the field should succeed: %v", err)
	}
	_, err := crossDryRun(t, proj, "linux")
	if err == nil || !strings.Contains(err.Error(), "add module-alpine to the project") {
		t.Errorf("want a missing-module error, got %v", err)
	}
}

// Only the named unit's output reaches the consumer's sysroot.
func TestAssembleSysroot_CrossDistroStagesOnlyTarget(t *testing.T) {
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
	stage("alpine", "x86_64", "toolchain", "usr/lib/libc.musl.so")
	stage("debian", "x86_64", "toolchain", "usr/lib/libc.so.6")

	dag, err := resolve.BuildDAG(proj, "debian")
	if err != nil {
		t.Fatal(err)
	}
	sysroot := filepath.Join(dir, "sysroot")
	if err := AssembleSysroot(sysroot, dag, dag.Key("linux"), dir, "x86_64", "qemu"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"usr/share/yoe-init/initramfs.cpio", "usr/lib/libc.so.6"} {
		if _, err := os.Stat(filepath.Join(sysroot, want)); err != nil {
			t.Errorf("sysroot should hold %s: %v", want, err)
		}
	}
	for _, not := range []string{"bin/busybox", "usr/lib/libc.musl.so"} {
		if _, err := os.Stat(filepath.Join(sysroot, not)); err == nil {
			t.Errorf("sysroot must not hold %s from the alpine build", not)
		}
	}

	// A target that staged nothing is an error, not an empty sysroot.
	if err := os.RemoveAll(UnitBuildDir(dir, "qemu", "yoe-initramfs", "alpine")); err != nil {
		t.Fatal(err)
	}
	if err := AssembleSysroot(sysroot, dag, dag.Key("linux"), dir, "x86_64", "qemu"); err == nil {
		t.Error("missing cross-distro output should be an error")
	}
}
