package build

import (
	"crypto/ed25519"
	"encoding/binary"
	"fmt"
	"image"
	"image/draw"
	_ "image/png" // the splash logo is a PNG file
	"os"
	"path/filepath"
	"strings"

	yoestar "github.com/yoebuild/yoe/internal/starlark"
	"go.starlark.net/starlark"
)

// SplashLogoMagic starts a yoe-init logo file. It is followed by the width
// and height as little-endian uint16 and then the pixels as BGRA.
const SplashLogoMagic = "YLG1"

// projectPath resolves a path from a project setting.
func projectPath(cfg *SandboxConfig, p string) string {
	return yoestar.ProjectPath(cfg.ProjectDir, p)
}

// destPath resolves a builtin's output path, which is relative to $DESTDIR.
func destPath(thread *starlark.Thread, fn, rel string) (*SandboxConfig, string, error) {
	cfgVal := thread.Local(sandboxKey)
	if cfgVal == nil {
		return nil, "", fmt.Errorf("%s() can only be called at build time", fn)
	}
	cfg := cfgVal.(*SandboxConfig)
	if cfg.DestDir == "" {
		return nil, "", fmt.Errorf("%s: build has no destdir configured", fn)
	}
	clean := filepath.Clean(rel)
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
		return nil, "", fmt.Errorf("%s: path %q must be relative to $DESTDIR", fn, rel)
	}
	return cfg, filepath.Join(cfg.DestDir, clean), nil
}

func writeDestFile(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, mode)
}

// fnInstallHostFile implements install_host_file(src, dest, mode = 0o644):
// copy a file from the host, named by absolute path, to dest under $DESTDIR.
// Machines use it for files they declare, such as yoe-init hook scripts.
func fnInstallHostFile(thread *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var src, dest string
	mode := 0o644
	if err := starlark.UnpackArgs("install_host_file", args, kwargs, "src", &src, "dest", &dest, "mode?", &mode); err != nil {
		return nil, err
	}
	_, out, err := destPath(thread, "install_host_file", dest)
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(src) {
		return nil, fmt.Errorf("install_host_file: src %q must be an absolute path", src)
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return nil, fmt.Errorf("install_host_file: %w", err)
	}
	if err := writeDestFile(out, data, os.FileMode(mode)); err != nil {
		return nil, fmt.Errorf("install_host_file: %w", err)
	}
	return starlark.None, nil
}

// EncodeSplashLogo converts an image to yoe-init's logo format.
func EncodeSplashLogo(img image.Image) ([]byte, error) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w == 0 || h == 0 || w > 0xFFFF || h > 0xFFFF {
		return nil, fmt.Errorf("logo is %dx%d; each side must be 1 to 65535 pixels", w, h)
	}
	// NRGBA holds straight (not premultiplied) alpha, which is what
	// yoe-init blends with.
	rgba := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.Draw(rgba, rgba.Bounds(), img, b.Min, draw.Src)

	out := make([]byte, 0, 8+w*h*4)
	out = append(out, SplashLogoMagic...)
	out = binary.LittleEndian.AppendUint16(out, uint16(w))
	out = binary.LittleEndian.AppendUint16(out, uint16(h))
	for i := 0; i < len(rgba.Pix); i += 4 {
		out = append(out, rgba.Pix[i+2], rgba.Pix[i+1], rgba.Pix[i], rgba.Pix[i+3])
	}
	return out, nil
}

// fnSplashLogo implements splash_logo(src, dest): convert the PNG file at
// the absolute host path src to yoe-init's logo format at dest under
// $DESTDIR.
func fnSplashLogo(thread *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var src, dest string
	if err := starlark.UnpackArgs("splash_logo", args, kwargs, "src", &src, "dest", &dest); err != nil {
		return nil, err
	}
	_, out, err := destPath(thread, "splash_logo", dest)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(src)
	if err != nil {
		return nil, fmt.Errorf("splash_logo: %w", err)
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return nil, fmt.Errorf("splash_logo: %s: %w", src, err)
	}
	data, err := EncodeSplashLogo(img)
	if err != nil {
		return nil, fmt.Errorf("splash_logo: %s: %w", src, err)
	}
	if err := writeDestFile(out, data, 0o644); err != nil {
		return nil, fmt.Errorf("splash_logo: %w", err)
	}
	return starlark.None, nil
}

// fnUpdatePublicKey implements update_public_key(signing_key, dest): write
// the public half of the project's update signing key, as the 32 raw bytes
// yoe-init reads, to dest under $DESTDIR.
func fnUpdatePublicKey(thread *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var signingKey, dest string
	if err := starlark.UnpackArgs("update_public_key", args, kwargs, "signing_key", &signingKey, "dest", &dest); err != nil {
		return nil, err
	}
	cfg, out, err := destPath(thread, "update_public_key", dest)
	if err != nil {
		return nil, err
	}
	key, err := yoestar.LoadUpdateSigningKey(projectPath(cfg, signingKey))
	if err != nil {
		return nil, fmt.Errorf("update_public_key: %w", err)
	}
	if err := writeDestFile(out, key.Public().(ed25519.PublicKey), 0o644); err != nil {
		return nil, fmt.Errorf("update_public_key: %w", err)
	}
	return starlark.None, nil
}
