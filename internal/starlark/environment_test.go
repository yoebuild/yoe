package starlark

import (
	"strings"
	"testing"
)

func TestEnvironment_TagAndDecided(t *testing.T) {
	if got := AnyEnvironment.Tag(); got != "" {
		t.Errorf("AnyEnvironment.Tag() = %q, want \"\"", got)
	}
	if got := Environment("").Tag(); got != "" {
		t.Errorf("zero Environment.Tag() = %q, want \"\"", got)
	}
	if got := Environment("alpine").Tag(); got != "alpine" {
		t.Errorf("alpine.Tag() = %q", got)
	}
	if AnyEnvironment.Decided() || Environment("").Decided() {
		t.Error("AnyEnvironment and the zero value are not decided environments")
	}
	if !Environment("debian").Decided() {
		t.Error("debian is a decided environment")
	}
	if TagEnvironment("") != AnyEnvironment || TagEnvironment("ubuntu") != "ubuntu" {
		t.Error("TagEnvironment: \"\" is AnyEnvironment, a name is itself")
	}
}

func TestEnvironment_PackageFormat(t *testing.T) {
	for env, want := range map[Environment]PackageFormat{
		"alpine": PackageAPK, "debian": PackageDeb, "ubuntu": PackageDeb,
	} {
		got, err := env.PackageFormat()
		if err != nil || got != want {
			t.Errorf("%s: got %q, %v; want %q", env, got, err, want)
		}
	}
	// An environment that declares nothing is an error, never a fallback
	// to another environment's packaging.
	for _, env := range []Environment{"", AnyEnvironment, "fedora"} {
		if got, err := env.PackageFormat(); err == nil {
			t.Errorf("%q: got %q, want an error", string(env), got)
		}
	}
	if _, err := Environment("fedora").PackageFormat(); !strings.Contains(err.Error(), `"fedora"`) {
		t.Errorf("error should name the distro: %v", err)
	}
}

func TestBuiltin_PackageFormat(t *testing.T) {
	eng := NewEngine()
	src := `
def check():
    formats = [package_format("alpine"), package_format("debian"), package_format("ubuntu")]
    if formats != ["apk", "deb", "deb"]:
        fail("package_format: got %s" % formats)

check()
`
	if err := eng.ExecString("check.star", src); err != nil {
		t.Fatalf("ExecString: %v", err)
	}
	err := eng.ExecString("undeclared.star", `package_format("fedora")`)
	if err == nil || !strings.Contains(err.Error(), "declares no package format") {
		t.Fatalf("undeclared distro: got %v, want a package format error", err)
	}
}

// A unit that names no distro serves every one, and a unit that names one
// carries it; neither is left with the zero value.
func TestUnit_DistroKwargSetsEnvironment(t *testing.T) {
	eng := NewEngine()
	src := `
unit(name = "plain", version = "1")
unit(name = "tagged", version = "1", distro = "alpine")
`
	if err := eng.ExecString("units/u.star", src); err != nil {
		t.Fatalf("ExecString: %v", err)
	}
	units := eng.testUnits()
	if u := units["plain"]; u == nil || u.Environment != AnyEnvironment {
		t.Errorf("plain: got %+v, want AnyEnvironment", u)
	}
	if u := units["tagged"]; u == nil || u.Environment != "alpine" {
		t.Errorf("tagged: got %+v, want alpine", u)
	}
}
