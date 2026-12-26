package source

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A release tarball's generated autotools files must keep their archive
// mtimes after extraction, or make sees configure as older than its inputs
// and tries to rerun autoconf/aclocal.
func TestExtractTarballPreservesMtime(t *testing.T) {
	dir := t.TempDir()
	tarPath := filepath.Join(dir, "pkg.tar.gz")

	older := time.Date(2025, 4, 19, 8, 56, 0, 0, time.UTC)
	newer := time.Date(2025, 4, 20, 8, 8, 0, 0, time.UTC)

	f, err := os.Create(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, e := range []struct {
		name string
		mod  time.Time
	}{
		{"pkg-1.0/configure", newer},
		{"pkg-1.0/configure.ac", older},
	} {
		body := []byte("x")
		if err := tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(body)), ModTime: e.mod, Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	gz.Close()
	f.Close()

	dest := filepath.Join(dir, "src")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := extractTarball(tarPath, dest); err != nil {
		t.Fatal(err)
	}

	for name, want := range map[string]time.Time{"configure": newer, "configure.ac": older} {
		fi, err := os.Stat(filepath.Join(dest, name))
		if err != nil {
			t.Fatal(err)
		}
		if !fi.ModTime().Equal(want) {
			t.Errorf("%s mtime = %v, want %v", name, fi.ModTime().UTC(), want)
		}
	}
}
