package starlark

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

// TestMachineConfigDistroUnit: a per-distro machine (Kernel.DistroUnit set,
// Unit empty) still emits ctx.machine_config.kernel, exposing distro_unit as
// a dict so image() can resolve the kernel per effective distro.
func TestMachineConfigDistroUnit(t *testing.T) {
	m := &Machine{
		Name: "qemu-x86_64",
		Arch: "x86_64",
		Kernel: KernelConfig{
			Provides:   "linux",
			DistroUnit: map[string]string{"alpine": "linux-qemu", "debian": "linux-image-amd64"},
		},
	}
	mc := buildMachineConfigStruct(m)
	kv, err := mc.Attr("kernel")
	if err != nil {
		t.Fatalf("machine_config has no kernel attr: %v", err)
	}
	ks, ok := kv.(*starlarkstruct.Struct)
	if !ok {
		t.Fatalf("kernel attr is %T, want *starlarkstruct.Struct", kv)
	}
	duv, err := ks.Attr("distro_unit")
	if err != nil {
		t.Fatalf("kernel has no distro_unit attr: %v", err)
	}
	du, ok := duv.(*starlark.Dict)
	if !ok {
		t.Fatalf("distro_unit is %T, want *starlark.Dict", duv)
	}
	got, _, _ := du.Get(starlark.String("debian"))
	if got != starlark.String("linux-image-amd64") {
		t.Errorf("distro_unit[debian] = %v, want linux-image-amd64", got)
	}
}

// TestMachineConfigDistroPackages: a machine with DistroPackages set exposes
// machine_config.distro_packages as a dict-of-lists so image() can merge the
// board's per-distro packages for its effective distro. Machines without it
// omit the attr entirely (image() falls back via getattr).
func TestMachineConfigDistroPackages(t *testing.T) {
	m := &Machine{
		Name:           "qemu-x86_64",
		Arch:           "x86_64",
		Kernel:         KernelConfig{Unit: "linux-qemu", Provides: "linux"},
		DistroPackages: map[string][]string{"alpine": {"syslinux"}},
	}
	mc := buildMachineConfigStruct(m)
	dpv, err := mc.Attr("distro_packages")
	if err != nil {
		t.Fatalf("machine_config has no distro_packages attr: %v", err)
	}
	dp, ok := dpv.(*starlark.Dict)
	if !ok {
		t.Fatalf("distro_packages is %T, want *starlark.Dict", dpv)
	}
	got, _, _ := dp.Get(starlark.String("alpine"))
	lst, ok := got.(*starlark.List)
	if !ok || lst.Len() != 1 || lst.Index(0) != starlark.String("syslinux") {
		t.Errorf("distro_packages[alpine] = %v, want [syslinux]", got)
	}

	// No DistroPackages → attr is absent, not an empty dict.
	plain := buildMachineConfigStruct(&Machine{Name: "rpi5", Arch: "arm64", Kernel: KernelConfig{Unit: "linux-rpi5", Provides: "linux"}})
	if _, err := plain.Attr("distro_packages"); err == nil {
		t.Error("distro_packages attr should be absent on a machine that doesn't set it")
	}
}

// countAllUnits returns the count of distinct unit names in the
// project's catalog — deduplicated across modules so a name
// registered for multiple distros yields one count, matching the
// flat-catalog cardinality tests historically asserted against.
func countAllUnits(p *Project) int {
	seen := map[string]struct{}{}
	for name := range p.AllUnits() {
		seen[name] = struct{}{}
	}
	return len(seen)
}

func TestLoadProject(t *testing.T) {
	dir := filepath.Join("..", "..", "testdata", "valid-project")
	proj, err := LoadProject(dir)
	if err != nil {
		t.Fatalf("LoadProject: %v", err)
	}

	if proj.Name != "test-distro" {
		t.Errorf("Name = %q, want %q", proj.Name, "test-distro")
	}
	if proj.Defaults.Machine != "qemu-x86_64" {
		t.Errorf("Defaults.Machine = %q, want %q", proj.Defaults.Machine, "qemu-x86_64")
	}

	// Machines
	if len(proj.Machines) != 2 {
		t.Errorf("got %d machines, want 2", len(proj.Machines))
	}
	if m, ok := proj.Machines["beaglebone-black"]; !ok {
		t.Error("expected machine 'beaglebone-black'")
	} else if m.Arch != "arm64" {
		t.Errorf("bbb arch = %q, want %q", m.Arch, "arm64")
	}
	if m, ok := proj.Machines["qemu-x86_64"]; !ok {
		t.Error("expected machine 'qemu-x86_64'")
	} else if m.QEMU == nil {
		t.Error("expected QEMU config on qemu-x86_64")
	}

	// Units
	if countAllUnits(proj) != 7 {
		t.Errorf("got %d units, want 7", countAllUnits(proj))
	}
	if anyDefinition(proj, "testlib") == nil {
		t.Error("expected unit 'testlib' from units/libs/ subdirectory")
	}
	if r := anyDefinition(proj, "openssh"); r == nil {
		t.Error("expected unit 'openssh'")
	} else if r.Class != "unit" {
		t.Errorf("openssh class = %q, want %q", r.Class, "unit")
	}
	if r := anyDefinition(proj, "myapp"); r == nil {
		t.Error("expected unit 'myapp'")
	} else if r.Class != "unit" {
		t.Errorf("myapp class = %q, want %q", r.Class, "unit")
	}
	if r := anyDefinition(proj, "base-image"); r == nil {
		t.Error("expected unit 'base-image'")
	} else {
		if r.Class != "image" {
			t.Errorf("base-image class = %q, want %q", r.Class, "image")
		}
		if len(r.Partitions) != 2 {
			t.Errorf("base-image partitions = %d, want 2", len(r.Partitions))
		}
	}
}

// TestLoadProject_MachinesOnly: the machines-only load returns the project's
// defaults and machines, applies the machine override, and evaluates no
// units or images.
func TestLoadProject_MachinesOnly(t *testing.T) {
	dir := filepath.Join("..", "..", "testdata", "valid-project")
	proj, err := LoadProject(dir, WithMachinesOnly(), WithMachine("beaglebone-black"))
	if err != nil {
		t.Fatalf("LoadProject: %v", err)
	}
	if proj.Name != "test-distro" {
		t.Errorf("Name = %q, want %q", proj.Name, "test-distro")
	}
	if proj.Defaults.Machine != "beaglebone-black" {
		t.Errorf("Defaults.Machine = %q, want %q", proj.Defaults.Machine, "beaglebone-black")
	}
	if len(proj.Machines) != 2 {
		t.Errorf("got %d machines, want 2", len(proj.Machines))
	}
	if n := countAllUnits(proj); n != 0 {
		t.Errorf("got %d units, want 0", n)
	}
}

func TestLoadMinimalProject(t *testing.T) {
	dir := filepath.Join("..", "..", "testdata", "minimal-project")
	proj, err := LoadProject(dir)
	if err != nil {
		t.Fatalf("LoadProject: %v", err)
	}
	if proj.Name != "minimal" {
		t.Errorf("Name = %q, want %q", proj.Name, "minimal")
	}
}

func TestLoadProject_NotFound(t *testing.T) {
	_, err := LoadProject("/tmp")
	if err == nil {
		t.Fatal("expected error when no PROJECT.star found, got nil")
	}
}

func TestLoadProject_ProvidesDuplicate(t *testing.T) {
	dir := filepath.Join("..", "..", "testdata", "provides-conflict")
	_, err := LoadProject(dir)
	if err == nil {
		t.Fatal("expected error for duplicate provides in same module, got nil")
	}
	if !strings.Contains(err.Error(), "virtual package") {
		t.Errorf("error = %q, want it to contain 'virtual package'", err)
	}
}

func TestLoadProject_ProvidesOverride(t *testing.T) {
	dir := filepath.Join("..", "..", "testdata", "provides-override")
	proj, err := LoadProject(dir)
	if err != nil {
		t.Fatalf("LoadProject: %v", err)
	}
	// Both units should exist
	if anyDefinition(proj, "base-files") == nil {
		t.Error("expected unit 'base-files'")
	}
	if anyDefinition(proj, "base-files-custom") == nil {
		t.Error("expected unit 'base-files-custom'")
	}
	// base-files-custom should have higher module index than base-files
	bf := anyDefinition(proj, "base-files")
	bfc := anyDefinition(proj, "base-files-custom")
	if bfc.ModuleIndex <= bf.ModuleIndex {
		t.Errorf("base-files-custom ModuleIndex=%d should be > base-files ModuleIndex=%d",
			bfc.ModuleIndex, bf.ModuleIndex)
	}
}

// Two modules define a unit with the same real name. The later-listed module
// must win; the earlier one is silently dropped from the project's unit map.
func TestLoadProject_NameShadowing(t *testing.T) {
	dir := filepath.Join("..", "..", "testdata", "name-shadowing")
	proj, err := LoadProject(dir)
	if err != nil {
		t.Fatalf("LoadProject: %v", err)
	}
	u := anyDefinition(proj, "musl")
	if u == nil {
		t.Fatal("expected unit 'musl'")
	}
	if u.Version != "2.0.0-override" {
		t.Errorf("musl Version = %q, want %q (override module should win)",
			u.Version, "2.0.0-override")
	}
	if u.Module != "override" {
		t.Errorf("musl Module = %q, want %q", u.Module, "override")
	}
}

// A project-root unit must shadow same-named units from every included
// module — project priority is strictly higher than any module.
func TestLoadProject_ProjectShadowsModules(t *testing.T) {
	dir := filepath.Join("..", "..", "testdata", "project-shadow")
	proj, err := LoadProject(dir)
	if err != nil {
		t.Fatalf("LoadProject: %v", err)
	}
	u := anyDefinition(proj, "musl")
	if u == nil {
		t.Fatal("expected unit 'musl'")
	}
	if u.Version != "3.0.0-project" {
		t.Errorf("musl Version = %q, want %q (project root should win)",
			u.Version, "3.0.0-project")
	}
	if u.Module != "" {
		t.Errorf("musl Module = %q, want \"\" (project root)", u.Module)
	}
}

// writeImageProject writes a throwaway project with two image units so
// a test can exercise which one ends up as Defaults.Image.
func writeImageProject(t *testing.T, dir string) {
	t.Helper()
	proj := `project(
    name = "override-test",
    version = "0.1.0",
    defaults = defaults(machine = "qemu-x86_64", image = "base-image"),
)
`
	image := func(name string) string {
		return fmt.Sprintf(`image(
    name = %q,
    version = "1.0.0",
    artifacts = ["busybox"],
    container = "toolchain-musl",
    container_arch = "target",
    partitions = [
        partition(label="rootfs", type="ext4", size="fill", root=True),
    ],
)
`, name)
	}
	if err := os.MkdirAll(filepath.Join(dir, "units"), 0755); err != nil {
		t.Fatalf("mkdir units: %v", err)
	}
	files := map[string]string{
		"PROJECT.star":          proj,
		"units/base-image.star": image("base-image"),
		"units/dev-image.star":  image("dev-image"),
	}
	for rel, body := range files {
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(body), 0644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
}

// local.star's image override is layered onto the project's committed
// default by the loader itself, so every load path agrees on the target
// image — including the TUI, which reloads the project whenever the
// machine or distro changes.
func TestLoadProject_LocalImageOverride(t *testing.T) {
	dir := t.TempDir()
	writeImageProject(t, dir)
	if err := WriteLocalOverrides(dir, LocalOverrides{Image: "dev-image"}); err != nil {
		t.Fatalf("write local.star: %v", err)
	}

	proj, err := LoadProject(dir)
	if err != nil {
		t.Fatalf("LoadProject: %v", err)
	}
	if proj.Defaults.Image != "dev-image" {
		t.Errorf("Defaults.Image = %q, want dev-image (local.star override)", proj.Defaults.Image)
	}
}

// An override naming a unit the project no longer has leaves the
// committed default in place rather than pointing at nothing.
func TestLoadProject_LocalImageOverride_UnknownUnitIgnored(t *testing.T) {
	dir := t.TempDir()
	writeImageProject(t, dir)
	if err := WriteLocalOverrides(dir, LocalOverrides{Image: "image-that-was-deleted"}); err != nil {
		t.Fatalf("write local.star: %v", err)
	}

	proj, err := LoadProject(dir)
	if err != nil {
		t.Fatalf("LoadProject: %v", err)
	}
	if proj.Defaults.Image != "base-image" {
		t.Errorf("Defaults.Image = %q, want base-image (PROJECT.star default)", proj.Defaults.Image)
	}
}
