package build

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func writeTestBundle(t *testing.T, dir string) (UpdateBundle, []byte) {
	t.Helper()
	// Mostly zeros with a little data, as an ext4 image is.
	rootfs := make([]byte, 3<<20)
	copy(rootfs[4096:], "root filesystem contents")
	rootfsPath := filepath.Join(dir, "rootfs.ext4")
	if err := os.WriteFile(rootfsPath, rootfs, 0o644); err != nil {
		t.Fatal(err)
	}
	kernel := filepath.Join(dir, "vmlinuz")
	conf := filepath.Join(dir, "extlinux.conf")
	os.WriteFile(kernel, []byte("kernel image"), 0o644)
	os.WriteFile(conf, []byte("DEFAULT yoe\n"), 0o644)

	b := UpdateBundle{
		Output:          filepath.Join(dir, "out.yupd"),
		Machine:         "board",
		Version:         "1.2.3",
		Layout:          "abc123",
		Rootfs:          rootfsPath,
		RootfsPartition: "rootfs",
		BootFiles: map[string]string{
			"vmlinuz":                kernel,
			"extlinux/extlinux.conf": conf,
		},
	}
	if err := WriteUpdateBundle(b); err != nil {
		t.Fatalf("WriteUpdateBundle: %v", err)
	}
	return b, rootfs
}

func TestWriteUpdateBundle(t *testing.T) {
	b, rootfs := writeTestBundle(t, t.TempDir())

	f, err := os.Open(b.Output)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var manifest bundleManifest
	var names []string
	entries := map[string][]byte{}
	tr := tar.NewReader(f)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(tr)
		names = append(names, h.Name)
		entries[h.Name] = data
		if !h.ModTime.IsZero() && h.ModTime.Unix() != 0 {
			t.Errorf("%s has a timestamp (%v); entries must be reproducible", h.Name, h.ModTime)
		}
	}

	// yoe-init reads the manifest before anything else.
	want := []string{"manifest.json", "rootfs.ext4.zst", "boot/extlinux/extlinux.conf", "boot/vmlinuz"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("entries = %v, want %v", names, want)
	}
	if err := json.Unmarshal(entries["manifest.json"], &manifest); err != nil {
		t.Fatalf("manifest: %v", err)
	}
	if manifest.Format != 1 || manifest.Machine != "board" || manifest.Version != "1.2.3" || manifest.Layout != "abc123" {
		t.Errorf("unexpected manifest header: %+v", manifest)
	}
	if len(manifest.Images) != len(want)-1 {
		t.Fatalf("manifest lists %d images, want %d", len(manifest.Images), len(want)-1)
	}

	// Every image's recorded size and hash match the bytes in the archive.
	for _, img := range manifest.Images {
		data, ok := entries[img.File]
		if !ok {
			t.Errorf("manifest image %s is not in the archive", img.File)
			continue
		}
		if int64(len(data)) != img.Size {
			t.Errorf("%s: size %d, manifest says %d", img.File, len(data), img.Size)
		}
		if sum := fmt.Sprintf("%x", sha256.Sum256(data)); sum != img.SHA256 {
			t.Errorf("%s: sha256 mismatch", img.File)
		}
	}

	root := manifest.Images[0]
	if root.Target["partition"] != "rootfs" || root.Compression != "zstd" || root.InstallSize != int64(len(rootfs)) {
		t.Errorf("unexpected rootfs image: %+v", root)
	}
	dec, err := zstd.NewReader(bytes.NewReader(entries["rootfs.ext4.zst"]), zstd.WithDecoderMaxWindow(bundleWindow))
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	got, err := io.ReadAll(dec)
	if err != nil {
		t.Fatalf("rootfs does not decompress within the %d byte window: %v", bundleWindow, err)
	}
	if !bytes.Equal(got, rootfs) {
		t.Errorf("decompressed rootfs differs from the input")
	}
	if manifest.Images[2].Target["file"] != "vmlinuz" {
		t.Errorf("unexpected boot file target: %+v", manifest.Images[2])
	}
}

func TestWriteUpdateBundleReproducible(t *testing.T) {
	a, _ := writeTestBundle(t, t.TempDir())
	b, _ := writeTestBundle(t, t.TempDir())
	x, _ := os.ReadFile(a.Output)
	y, _ := os.ReadFile(b.Output)
	if !bytes.Equal(x, y) {
		t.Errorf("equal inputs produced different bundles")
	}
}

func TestWriteUpdateBundleRejectsBadInput(t *testing.T) {
	dir := t.TempDir()
	good, _ := writeTestBundle(t, dir)

	missing := good
	missing.Layout = ""
	if err := WriteUpdateBundle(missing); err == nil || !strings.Contains(err.Error(), "layout is required") {
		t.Errorf("missing layout: error = %v", err)
	}

	for _, name := range []string{"/vmlinuz", "../vmlinuz", "a/../../b", ""} {
		bad := good
		bad.BootFiles = map[string]string{name: good.BootFiles["vmlinuz"]}
		if err := WriteUpdateBundle(bad); err == nil || !strings.Contains(err.Error(), "must be relative") {
			t.Errorf("boot file %q: error = %v", name, err)
		}
	}
}
