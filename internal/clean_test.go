package internal

import (
	yoestar "github.com/yoebuild/yoe/internal/starlark"
	"os"
	"path/filepath"
	"testing"
)

func TestRunClean_Default(t *testing.T) {
	proj := t.TempDir()
	buildDir := filepath.Join(proj, "build")
	repoDir := filepath.Join(proj, "repo")

	// Create build and repo dirs with some content.
	for _, d := range []string{
		filepath.Join(buildDir, "foo"),
		filepath.Join(repoDir, "bar"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Default clean removes build but preserves repo.
	if err := RunClean(proj, false, true, nil); err != nil {
		t.Fatalf("RunClean default: %v", err)
	}

	if _, err := os.Stat(buildDir); !os.IsNotExist(err) {
		t.Error("expected build dir to be removed")
	}
	if _, err := os.Stat(repoDir); err != nil {
		t.Error("expected repo dir to still exist")
	}
}

func TestRunClean_All(t *testing.T) {
	proj := t.TempDir()
	buildDir := filepath.Join(proj, "build")
	repoDir := filepath.Join(proj, "repo")

	for _, d := range []string{buildDir, repoDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if err := RunClean(proj, true, true, nil); err != nil {
		t.Fatalf("RunClean all: %v", err)
	}

	for _, d := range []string{buildDir, repoDir} {
		if _, err := os.Stat(d); !os.IsNotExist(err) {
			t.Errorf("expected %s to be removed", d)
		}
	}
}

func TestRunClean_Units(t *testing.T) {
	proj := t.TempDir()
	buildDir := filepath.Join(proj, "build")

	// Two units, each built for two distros, and openssl built in two
	// scopes of Alpine: build/<distro>/<unit>.<scope>/.
	for _, dir := range []string{
		"alpine/openssl.x86_64", "alpine/openssl.arm64", "alpine/busybox.x86_64",
		"debian/openssl.x86_64", "debian/busybox.x86_64",
	} {
		if err := os.MkdirAll(filepath.Join(buildDir, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Cleaning the Alpine openssl removes every scope of that distro's
	// build and nothing else: not the Debian build of the same name, and
	// not another unit.
	key := yoestar.UnitKey{Environment: "alpine", Name: "openssl"}
	if err := RunClean(proj, false, true, []yoestar.UnitKey{key}); err != nil {
		t.Fatalf("RunClean units: %v", err)
	}

	for _, gone := range []string{"alpine/openssl.x86_64", "alpine/openssl.arm64"} {
		if _, err := os.Stat(filepath.Join(buildDir, gone)); !os.IsNotExist(err) {
			t.Errorf("expected %s to be removed", gone)
		}
	}
	for _, kept := range []string{"alpine/busybox.x86_64", "debian/openssl.x86_64", "debian/busybox.x86_64"} {
		if _, err := os.Stat(filepath.Join(buildDir, kept)); err != nil {
			t.Errorf("expected %s to still exist", kept)
		}
	}
}

func TestRunClean_NoBuildDir(t *testing.T) {
	proj := t.TempDir()

	// Should succeed even when build dir does not exist.
	if err := RunClean(proj, false, true, nil); err != nil {
		t.Fatalf("RunClean on missing build dir: %v", err)
	}
}

// The serial console's log and socket live under build/serial/, so the
// default clean removes them; this pins the path so it stays covered if
// the build layout moves.
func TestRunClean_RemovesSerialCapture(t *testing.T) {
	proj := t.TempDir()
	serialDir := filepath.Join(proj, "build", "serial")
	if err := os.MkdirAll(serialDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"raspberrypi5.log", "raspberrypi5.sock"} {
		if err := os.WriteFile(filepath.Join(serialDir, f), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := RunClean(proj, false, true, nil); err != nil {
		t.Fatalf("RunClean: %v", err)
	}
	if _, err := os.Stat(serialDir); !os.IsNotExist(err) {
		t.Error("expected build/serial to be removed")
	}
}
