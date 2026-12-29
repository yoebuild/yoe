package build

import (
	"archive/tar"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/klauspost/compress/zstd"
	yoestar "github.com/yoebuild/yoe/internal/starlark"
	"go.starlark.net/starlark"
)

// bundleWindow caps the zstd window so yoe-init's decompression buffer stays
// bounded on small targets.
const bundleWindow = 8 << 20

// UpdateBundle describes a yoe-init update bundle (`.yupd`) to write.
type UpdateBundle struct {
	// Output is the bundle path.
	Output string
	// Machine, Version, and Layout go into the manifest; yoe-init rejects
	// a bundle whose machine or layout differs from its own.
	Machine string
	Version string
	Layout  string
	// Rootfs is the root filesystem image; it is stored zstd-compressed and
	// written to the partition labelled RootfsPartition.
	Rootfs          string
	RootfsPartition string
	// BootFiles maps a path on the boot partition to the source file.
	BootFiles map[string]string
	// SigningKey is the Ed25519 private key file that signs the manifest.
	// Empty writes an unsigned bundle.
	SigningKey string
}

type bundleImage struct {
	File        string         `json:"file"`
	Target      map[string]any `json:"target"`
	Compression string         `json:"compression,omitempty"`
	Size        int64          `json:"size"`
	InstallSize int64          `json:"install_size,omitempty"`
	SHA256      string         `json:"sha256"`
}

type bundleManifest struct {
	Format  int           `json:"format"`
	Machine string        `json:"machine"`
	Version string        `json:"version"`
	Layout  string        `json:"layout"`
	Images  []bundleImage `json:"images"`
}

// WriteUpdateBundle writes a bundle: a ustar archive with manifest.json
// first, then the compressed rootfs and the boot files. The manifest carries
// each image's size and SHA-256, so yoe-init can check the bundle before it
// writes anything.
func WriteUpdateBundle(b UpdateBundle) error {
	for name, v := range map[string]string{
		"output": b.Output, "machine": b.Machine, "version": b.Version,
		"layout": b.Layout, "rootfs": b.Rootfs, "rootfs_partition": b.RootfsPartition,
	} {
		if v == "" {
			return fmt.Errorf("package_update: %s is required", name)
		}
	}

	// Compress the rootfs to a temporary file first: its size and hash go
	// into the manifest, which precedes it in the archive.
	zpath := b.Output + ".rootfs.zst.tmp"
	defer os.Remove(zpath)
	zsize, zsum, rawSize, err := compressFile(b.Rootfs, zpath)
	if err != nil {
		return fmt.Errorf("package_update: compressing %s: %w", b.Rootfs, err)
	}

	m := bundleManifest{Format: 1, Machine: b.Machine, Version: b.Version, Layout: b.Layout}
	m.Images = append(m.Images, bundleImage{
		File:        "rootfs.ext4.zst",
		Target:      map[string]any{"partition": b.RootfsPartition},
		Compression: "zstd",
		Size:        zsize,
		InstallSize: rawSize,
		SHA256:      zsum,
	})

	names := make([]string, 0, len(b.BootFiles))
	for name := range b.BootFiles {
		if name == "" || strings.HasPrefix(name, "/") || strings.Contains("/"+name+"/", "/../") {
			return fmt.Errorf("package_update: boot file path %q must be relative and stay inside the boot partition", name)
		}
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		size, sum, err := hashFile(b.BootFiles[name])
		if err != nil {
			return fmt.Errorf("package_update: boot file %s: %w", name, err)
		}
		m.Images = append(m.Images, bundleImage{
			File:   "boot/" + name,
			Target: map[string]any{"file": name},
			Size:   size,
			SHA256: sum,
		})
	}

	manifest, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	manifest = append(manifest, '\n')

	tmp := b.Output + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	tw := tar.NewWriter(out)
	fail := func(err error) error {
		out.Close()
		return fmt.Errorf("package_update: writing %s: %w", b.Output, err)
	}

	if err := writeTarBytes(tw, "manifest.json", manifest); err != nil {
		return fail(err)
	}
	// The signature covers the exact manifest bytes, and the manifest holds
	// the hash of every image, so one signature covers the bundle.
	if b.SigningKey != "" {
		key, err := yoestar.LoadUpdateSigningKey(b.SigningKey)
		if err != nil {
			return fail(err)
		}
		if err := writeTarBytes(tw, "manifest.sig", ed25519.Sign(key, manifest)); err != nil {
			return fail(err)
		}
	}
	if err := writeTarFile(tw, "rootfs.ext4.zst", zpath, zsize); err != nil {
		return fail(err)
	}
	for i, name := range names {
		if err := writeTarFile(tw, "boot/"+name, b.BootFiles[name], m.Images[i+1].Size); err != nil {
			return fail(err)
		}
	}
	if err := tw.Close(); err != nil {
		return fail(err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("package_update: writing %s: %w", b.Output, err)
	}
	return os.Rename(tmp, b.Output)
}

// tarHeader gives every entry the same owner, mode, and zero timestamp, so
// equal inputs produce an identical archive.
func tarHeader(name string, size int64) *tar.Header {
	return &tar.Header{
		Name:     name,
		Size:     size,
		Mode:     0o644,
		Typeflag: tar.TypeReg,
		Format:   tar.FormatUSTAR,
	}
}

func writeTarBytes(tw *tar.Writer, name string, data []byte) error {
	if err := tw.WriteHeader(tarHeader(name, int64(len(data)))); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}

func writeTarFile(tw *tar.Writer, name, path string, size int64) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := tw.WriteHeader(tarHeader(name, size)); err != nil {
		return err
	}
	_, err = io.Copy(tw, f)
	return err
}

func hashFile(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, "", err
	}
	return n, fmt.Sprintf("%x", h.Sum(nil)), nil
}

// compressFile writes src to dst as zstd. It returns the compressed size and
// SHA-256, and the size of the source.
func compressFile(src, dst string) (zsize int64, zsum string, rawSize int64, err error) {
	in, err := os.Open(src)
	if err != nil {
		return 0, "", 0, err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return 0, "", 0, err
	}
	defer out.Close()

	h := sha256.New()
	counter := &countWriter{}
	enc, err := zstd.NewWriter(io.MultiWriter(out, h, counter), zstd.WithWindowSize(bundleWindow))
	if err != nil {
		return 0, "", 0, err
	}
	rawSize, err = io.Copy(enc, in)
	if err != nil {
		enc.Close()
		return 0, "", 0, err
	}
	if err := enc.Close(); err != nil {
		return 0, "", 0, err
	}
	if err := out.Sync(); err != nil {
		return 0, "", 0, err
	}
	return counter.n, fmt.Sprintf("%x", h.Sum(nil)), rawSize, nil
}

type countWriter struct{ n int64 }

func (c *countWriter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	return len(p), nil
}

// fnPackageUpdate implements the package_update() Starlark builtin.
//
//	package_update(output, machine, version, layout, rootfs,
//	               rootfs_partition, boot_files = {}, signing_key = "")
//
// output, rootfs, and the boot_files values are paths relative to $DESTDIR.
// It runs on the host: the bundle is assembled from files the earlier image
// tasks left in the destdir.
func fnPackageUpdate(thread *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var output, machine, version, layout, rootfs, rootfsPartition string
	var signingKey string
	bootFiles := &starlark.Dict{}
	if err := starlark.UnpackArgs("package_update", args, kwargs,
		"output", &output,
		"machine", &machine,
		"version", &version,
		"layout", &layout,
		"rootfs", &rootfs,
		"rootfs_partition", &rootfsPartition,
		"boot_files?", &bootFiles,
		"signing_key?", &signingKey,
	); err != nil {
		return nil, err
	}

	cfgVal := thread.Local(sandboxKey)
	if cfgVal == nil {
		return nil, fmt.Errorf("package_update() can only be called at build time")
	}
	cfg := cfgVal.(*SandboxConfig)
	if cfg.DestDir == "" {
		return nil, fmt.Errorf("package_update: build has no destdir configured")
	}
	inDest := func(rel string) (string, error) {
		clean := filepath.Clean(rel)
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
			return "", fmt.Errorf("package_update: path %q must be relative to $DESTDIR", rel)
		}
		return filepath.Join(cfg.DestDir, clean), nil
	}

	b := UpdateBundle{
		Machine: machine, Version: version, Layout: layout,
		RootfsPartition: rootfsPartition,
		BootFiles:       map[string]string{},
	}
	if signingKey != "" {
		b.SigningKey = projectPath(cfg, signingKey)
	}
	var err error
	if b.Output, err = inDest(output); err != nil {
		return nil, err
	}
	if b.Rootfs, err = inDest(rootfs); err != nil {
		return nil, err
	}
	for _, item := range bootFiles.Items() {
		name, ok1 := starlark.AsString(item[0])
		src, ok2 := starlark.AsString(item[1])
		if !ok1 || !ok2 {
			return nil, fmt.Errorf("package_update: boot_files must map strings to strings")
		}
		if b.BootFiles[name], err = inDest(src); err != nil {
			return nil, err
		}
	}
	if err := WriteUpdateBundle(b); err != nil {
		return nil, err
	}
	return starlark.None, nil
}
