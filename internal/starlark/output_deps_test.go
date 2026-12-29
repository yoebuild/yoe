package starlark

import (
	"reflect"
	"testing"
)

func TestUnit_OutputDepsKwarg(t *testing.T) {
	eng := NewEngine()
	eng.SetCurrentModule("module-core", 1)
	if err := eng.ExecString("units/linux.star", `unit(
    name = "linux",
    version = "1.0",
    deps = ["toolchain"],
    distro_deps = {"alpine": ["zstd"]},
    output_deps = {"alpine": ["yoe-initramfs"]},
)
`); err != nil {
		t.Fatal(err)
	}
	u := eng.UnitsByModule()["module-core"]["linux"]
	if u == nil {
		t.Fatal("linux not registered")
	}
	if _, ok := u.Extra["output_deps"]; ok {
		t.Error("output_deps must be a typed field, not an Extra kwarg")
	}

	// Building for the keyed distro: an ordinary build dependency.
	if got, want := u.DepsForDistro("alpine"), []string{"toolchain", "zstd", "yoe-initramfs"}; !reflect.DeepEqual(got, want) {
		t.Errorf("DepsForDistro(alpine) = %v, want %v", got, want)
	}
	if got := u.CrossDepsFor("alpine"); len(got) != 0 {
		t.Errorf("CrossDepsFor(alpine) = %v, want none", got)
	}

	// Building for another distro: not a dependency of this build, but
	// one on the keyed distro's build.
	if got, want := u.DepsForDistro("debian"), []string{"toolchain"}; !reflect.DeepEqual(got, want) {
		t.Errorf("DepsForDistro(debian) = %v, want %v", got, want)
	}
	if got, want := u.CrossDepsFor("debian"), []CrossDep{{Environment: "alpine", Unit: "yoe-initramfs"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("CrossDepsFor(debian) = %v, want %v", got, want)
	}

	// Without a consuming distro there is no other build to depend on.
	if got := u.CrossDepsFor(""); len(got) != 0 {
		t.Errorf("CrossDepsFor(\"\") = %v, want none", got)
	}
}
