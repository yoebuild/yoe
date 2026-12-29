package build

import (
	"path/filepath"
	"strings"
	"testing"

	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// twoDistroProject has busybox in Alpine and in Debian, a Debian image,
// and a machine-scoped kernel. Debian is the project's default distro.
func twoDistroProject() *yoestar.Project {
	alpineBusybox := &yoestar.Unit{Name: "busybox", Class: "unit", Environment: "alpine"}
	debianBusybox := &yoestar.Unit{Name: "busybox", Class: "unit", Environment: "debian"}
	linux := &yoestar.Unit{Name: "linux", Class: "unit", Environment: yoestar.AnyEnvironment, Scope: "machine"}
	alpineImage := &yoestar.Unit{Name: "rescue-image", Class: "image", Environment: "alpine", Scope: "machine"}
	return &yoestar.Project{
		DefaultEnvironment: "debian",
		UnitsByModule: map[string]map[string]*yoestar.Unit{
			"alpine.main": {"busybox": alpineBusybox},
			"debian.main": {"busybox": debianBusybox},
			"core":        {"linux": linux, "rescue-image": alpineImage},
		},
		DistroViews: map[yoestar.Environment]map[string]*yoestar.Unit{
			"alpine": {"busybox": alpineBusybox, "linux": linux, "rescue-image": alpineImage},
			"debian": {"busybox": debianBusybox, "linux": linux},
		},
	}
}

// A command that names a unit reaches the build directory of the distro
// the name resolves to: the named distro when qualified, the image's own
// distro for an image, and the project's distro otherwise.
func TestTargetBuildDir(t *testing.T) {
	proj := twoDistroProject()
	for _, c := range []struct {
		target string
		want   string
	}{
		{"busybox", "build/debian/busybox.x86_64"},
		{"debian:busybox", "build/debian/busybox.x86_64"},
		{"alpine:busybox", "build/alpine/busybox.x86_64"},
		{"linux", "build/debian/linux.qemu-x86_64"},
		{"alpine:linux", "build/alpine/linux.qemu-x86_64"},
		{"rescue-image", "build/alpine/rescue-image.qemu-x86_64"},
	} {
		key, dir, err := TargetBuildDir(proj, "/proj", "x86_64", "qemu-x86_64", c.target)
		if err != nil {
			t.Errorf("TargetBuildDir(%q): %v", c.target, err)
			continue
		}
		if want := filepath.Join("/proj", c.want); dir != want {
			t.Errorf("TargetBuildDir(%q) = %s, want %s", c.target, dir, want)
		}
		if got := UnitBuildDir("/proj", KeyScopeDir(proj, key, "x86_64", "qemu-x86_64"), key.Name, key.Environment); got != dir {
			t.Errorf("TargetBuildDir(%q): key %s does not lead back to %s", c.target, key, dir)
		}
	}
}

// A name the resolved distro does not have is an error that names where
// the unit does exist, and never another distro's directory.
func TestTargetBuildDir_UnknownInDistro(t *testing.T) {
	proj := twoDistroProject()
	_, dir, err := TargetBuildDir(proj, "/proj", "x86_64", "qemu-x86_64", "debian:rescue-image")
	if err == nil {
		t.Fatalf("expected an error, got directory %s", dir)
	}
	if !strings.Contains(err.Error(), "alpine:rescue-image") {
		t.Errorf("error should point at alpine:rescue-image, got: %v", err)
	}
}
