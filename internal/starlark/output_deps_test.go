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

	// An output dependency is not a sysroot dependency, whichever distro
	// the unit is built for.
	if got, want := u.DepsForDistro("alpine"), []string{"toolchain", "zstd"}; !reflect.DeepEqual(got, want) {
		t.Errorf("DepsForDistro(alpine) = %v, want %v", got, want)
	}
	if got, want := u.DepsForDistro("debian"), []string{"toolchain"}; !reflect.DeepEqual(got, want) {
		t.Errorf("DepsForDistro(debian) = %v, want %v", got, want)
	}
	if got, want := u.OutputDepKeys(), []UnitKey{{Environment: "alpine", Name: "yoe-initramfs"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("OutputDepKeys = %v, want %v", got, want)
	}
}
