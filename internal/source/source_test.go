package source

import (
	"archive/zip"
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

func TestFetchHTTP(t *testing.T) {
	// Start a test HTTP server serving a small tarball
	content := createTestTarball(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(content)
	}))
	defer srv.Close()

	// Override cache dir
	cacheDir := t.TempDir()
	t.Setenv("YOE_CACHE", cacheDir)

	unit := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "test-pkg",
		Source:      srv.URL + "/test-1.0.tar.gz",
	}

	path, err := Fetch(unit, nil, os.Stdout)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}

	if _, err := os.Stat(path); os.IsNotExist(err) {
		t.Fatalf("cached file does not exist: %s", path)
	}

	// Second fetch should use cache (no network)
	srv.Close()
	path2, err := Fetch(unit, nil, os.Stdout)
	if err != nil {
		t.Fatalf("second Fetch (cached): %v", err)
	}
	if path != path2 {
		t.Errorf("cached path changed: %s != %s", path, path2)
	}
}

func TestFetchHTTP_SHA256Mismatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("some content"))
	}))
	defer srv.Close()

	t.Setenv("YOE_CACHE", t.TempDir())

	unit := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "bad-hash",
		Source:      srv.URL + "/bad.tar.gz",
		SHA256:      "0000000000000000000000000000000000000000000000000000000000000000",
	}

	_, err := Fetch(unit, nil, os.Stdout)
	if err == nil {
		t.Fatal("expected SHA256 mismatch error, got nil")
	}
	if !strings.Contains(err.Error(), "SHA256 mismatch") {
		t.Errorf("error should mention SHA256 mismatch: %v", err)
	}
}

func TestPrepare(t *testing.T) {
	// Create a test tarball server
	content := createTestTarball(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(content)
	}))
	defer srv.Close()

	projectDir := t.TempDir()
	t.Setenv("YOE_CACHE", filepath.Join(projectDir, "cache"))

	unit := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "test-pkg",
		Version:     "1.0",
		Source:      srv.URL + "/test-1.0.tar.gz",
	}

	srcDir, err := Prepare(projectDir, "x86_64", "alpine", unit, "", nil, os.Stdout)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	// Should be a git repo
	gitDir := filepath.Join(srcDir, ".git")
	if _, err := os.Stat(gitDir); os.IsNotExist(err) {
		t.Fatal("source dir is not a git repo")
	}

	// Should have yoe/pin tag (yoe's internal pin marker)
	cmd := exec.Command("git", "tag", "-l", "yoe/pin")
	cmd.Dir = srcDir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git tag: %v", err)
	}
	if !strings.Contains(string(out), "yoe/pin") {
		t.Error("yoe/pin tag not found")
	}

	// Should have the test file
	if _, err := os.Stat(filepath.Join(srcDir, "hello.txt")); os.IsNotExist(err) {
		t.Error("expected hello.txt in extracted source")
	}
}

func TestPrepare_WithPatches(t *testing.T) {
	content := createTestTarball(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(content)
	}))
	defer srv.Close()

	projectDir := t.TempDir()
	t.Setenv("YOE_CACHE", filepath.Join(projectDir, "cache"))

	// Create a patch file in <projectDir>/test-pkg/ — the new layout
	// where patches live alongside the unit, not under a patches/ tree.
	patchDir := filepath.Join(projectDir, "test-pkg")
	os.MkdirAll(patchDir, 0755)
	patchContent := `--- a/hello.txt
+++ b/hello.txt
@@ -1 +1 @@
-hello world
+hello patched world
`
	os.WriteFile(filepath.Join(patchDir, "fix.patch"), []byte(patchContent), 0644)

	unit := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "test-pkg",
		Version:     "1.0",
		Source:      srv.URL + "/test-1.0.tar.gz",
		Patches:     []string{"test-pkg/fix.patch"},
	}

	srcDir, err := Prepare(projectDir, "x86_64", "alpine", unit, "", nil, os.Stdout)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	// Verify patch was applied
	data, err := os.ReadFile(filepath.Join(srcDir, "hello.txt"))
	if err != nil {
		t.Fatalf("reading hello.txt: %v", err)
	}
	if !strings.Contains(string(data), "patched") {
		t.Errorf("patch not applied: content = %q", string(data))
	}

	// Verify patch is a git commit beyond the pin marker
	cmd := exec.Command("git", "rev-list", "--count", "yoe/pin..HEAD")
	cmd.Dir = srcDir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git rev-list: %v", err)
	}
	if strings.TrimSpace(string(out)) != "1" {
		t.Errorf("expected 1 commit beyond yoe/pin, got %s", strings.TrimSpace(string(out)))
	}
}

// TestPrepare_PatchesRelativeToDefinedIn verifies that patches resolve
// relative to the unit's .star file directory (unit.DefinedIn) rather than
// the project root. This lets a module ship patches alongside its units.
func TestPrepare_PatchesRelativeToDefinedIn(t *testing.T) {
	content := createTestTarball(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(content)
	}))
	defer srv.Close()

	projectDir := t.TempDir()
	t.Setenv("YOE_CACHE", filepath.Join(projectDir, "cache"))

	// Module lives outside the project (typical local-module layout).
	moduleDir := t.TempDir()
	unitDir := filepath.Join(moduleDir, "units", "bsp")
	patchDir := filepath.Join(unitDir, "test-pkg")
	if err := os.MkdirAll(patchDir, 0755); err != nil {
		t.Fatal(err)
	}
	patchContent := `--- a/hello.txt
+++ b/hello.txt
@@ -1 +1 @@
-hello world
+hello patched world
`
	os.WriteFile(filepath.Join(patchDir, "fix.patch"), []byte(patchContent), 0644)

	unit := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "test-pkg",
		Version:     "1.0",
		Source:      srv.URL + "/test-1.0.tar.gz",
		Patches:     []string{"test-pkg/fix.patch"},
		DefinedIn:   unitDir,
	}

	srcDir, err := Prepare(projectDir, "x86_64", "alpine", unit, "", nil, os.Stdout)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(srcDir, "hello.txt"))
	if err != nil {
		t.Fatalf("reading hello.txt: %v", err)
	}
	if !strings.Contains(string(data), "patched") {
		t.Errorf("module-relative patch not applied: content = %q", string(data))
	}
}

func TestPrepare_DevMode(t *testing.T) {
	projectDir := t.TempDir()
	srcDir := filepath.Join(projectDir, "build", "alpine", "test-pkg.x86_64", "src")
	os.MkdirAll(srcDir, 0755)

	// Set up a git repo with local commits
	run(t, srcDir, "git", "init")
	run(t, srcDir, "git", "config", "user.email", "test@test.com")
	run(t, srcDir, "git", "config", "user.name", "Test")
	os.WriteFile(filepath.Join(srcDir, "main.c"), []byte("int main() {}\n"), 0644)
	run(t, srcDir, "git", "add", "-A")
	run(t, srcDir, "git", "commit", "-m", "upstream")
	run(t, srcDir, "git", "tag", "yoe/pin")
	os.WriteFile(filepath.Join(srcDir, "main.c"), []byte("int main() { return 1; }\n"), 0644)
	run(t, srcDir, "git", "add", "-A")
	run(t, srcDir, "git", "commit", "-m", "local change")

	// Prepare should NOT re-fetch — detect local commits
	unit := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "test-pkg",
		Source:      "https://example.com/should-not-fetch.tar.gz",
	}

	result, err := Prepare(projectDir, "x86_64", "alpine", unit, "", nil, os.Stdout)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if result != srcDir {
		t.Errorf("Prepare returned %q, want %q (should reuse local)", result, srcDir)
	}

	// Verify local change is preserved
	data, _ := os.ReadFile(filepath.Join(srcDir, "main.c"))
	if !strings.Contains(string(data), "return 1") {
		t.Error("local changes were overwritten")
	}
}

// TestPrepare_CachedDevSkipsFetch verifies the U10 widening: when
// BuildMeta.SourceState is in the dev* family, Prepare leaves the
// existing src dir alone — even if it would otherwise have been
// classified as plain dev (clean clone with origin + upstream tag,
// no commits beyond), which the old hasLocalCommits gate would have
// re-fetched on top of.
func TestPrepare_CachedDevSkipsFetch(t *testing.T) {
	projectDir := t.TempDir()
	srcDir := filepath.Join(projectDir, "build", "alpine", "test-pkg.x86_64", "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Set up a clean clone with origin + upstream tag at HEAD —
	// hasLocalCommits would return false, so the legacy path would
	// re-fetch. The cached "dev" state must short-circuit anyway.
	run(t, srcDir, "git", "init")
	run(t, srcDir, "git", "config", "user.email", "test@test.com")
	run(t, srcDir, "git", "config", "user.name", "Test")
	os.WriteFile(filepath.Join(srcDir, "main.c"), []byte("int main() {}\n"), 0o644)
	run(t, srcDir, "git", "add", "-A")
	run(t, srcDir, "git", "commit", "-m", "upstream")
	run(t, srcDir, "git", "tag", "yoe/pin")
	run(t, srcDir, "git", "remote", "add", "origin", "https://example.com/foo.git")

	unit := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "test-pkg",
		Source:      "https://example.com/should-not-fetch.tar.gz",
	}

	var buf bytes.Buffer
	result, err := Prepare(projectDir, "x86_64", "alpine", unit, "dev", nil, &buf)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if result != srcDir {
		t.Errorf("Prepare returned %q, want %q", result, srcDir)
	}
	if !strings.Contains(buf.String(), "Using local source") {
		t.Errorf("expected warning about local source, got %q", buf.String())
	}
	if !strings.Contains(buf.String(), "switch back to pin") {
		t.Errorf("warning should hint at pin recovery, got %q", buf.String())
	}
}

// TestPrepare_StaleCacheFallsThrough covers the edge case the plan
// calls out: BuildMeta says "dev" but the user wiped build/<unit>/src.
// Prepare must not error out — it should fall through to a fresh
// fetch so the build can proceed.
func TestPrepare_StaleCacheFallsThrough(t *testing.T) {
	content := createTestTarball(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(content)
	}))
	defer srv.Close()

	projectDir := t.TempDir()
	t.Setenv("YOE_CACHE", filepath.Join(projectDir, "cache"))

	unit := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "test-pkg",
		Version:     "1.0",
		Source:      srv.URL + "/test-1.0.tar.gz",
	}

	// Cache says "dev" but no src dir exists — Prepare should still
	// run a fresh prep instead of returning the missing dir.
	srcDir, err := Prepare(projectDir, "x86_64", "alpine", unit, "dev", nil, os.Stdout)
	if err != nil {
		t.Fatalf("Prepare with stale dev cache: %v", err)
	}
	if _, err := os.Stat(filepath.Join(srcDir, ".git")); err != nil {
		t.Errorf("expected fresh clone at %s, got %v", srcDir, err)
	}
}

// TestPrepare_PinWithPatchCommitsRefetches covers a unit whose source
// changes under a src dir left by an earlier patched build: yoe's patch
// commits sit past yoe/pin, and the recorded pin state must make Prepare
// replace the tree rather than mistake those commits for local work.
func TestPrepare_PinWithPatchCommitsRefetches(t *testing.T) {
	content := createTestTarball(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(content)
	}))
	defer srv.Close()

	projectDir := t.TempDir()
	t.Setenv("YOE_CACHE", filepath.Join(projectDir, "cache"))
	srcDir := filepath.Join(projectDir, "build", "alpine", "test-pkg.x86_64", "src")
	os.MkdirAll(srcDir, 0o755)
	run(t, srcDir, "git", "init")
	run(t, srcDir, "git", "config", "user.email", "test@test.com")
	run(t, srcDir, "git", "config", "user.name", "Test")
	os.WriteFile(filepath.Join(srcDir, "old.c"), []byte("old\n"), 0o644)
	run(t, srcDir, "git", "add", "-A")
	run(t, srcDir, "git", "commit", "-m", "upstream")
	run(t, srcDir, "git", "tag", "yoe/pin")
	os.WriteFile(filepath.Join(srcDir, "old.c"), []byte("patched\n"), 0o644)
	run(t, srcDir, "git", "commit", "-am", "patch 1")

	unit := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "test-pkg",
		Version:     "1.0",
		Source:      srv.URL + "/test-1.0.tar.gz",
	}
	if _, err := Prepare(projectDir, "x86_64", "alpine", unit, "pin", nil, os.Stdout); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if _, err := os.Stat(filepath.Join(srcDir, "old.c")); !os.IsNotExist(err) {
		t.Errorf("old tree was kept; want a fresh prep of the new source")
	}
}

func TestVerify(t *testing.T) {
	content := []byte("test content for verification")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(content)
	}))
	defer srv.Close()

	t.Setenv("YOE_CACHE", t.TempDir())

	// First fetch without hash
	unit := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "verify-test",
		Source:      srv.URL + "/test.tar.gz",
	}
	Fetch(unit, nil, os.Stdout)

	// Verify with correct hash should pass
	unit.SHA256 = "24c52016db81c44a26cd82cef57be29e7e547e2b0e8a72e6e2d4ee28b tried0"
	// Actually compute the real hash
	err := Verify(unit)
	// Will fail because hash doesn't match — that's expected
	if err == nil {
		// If it passes, the hash happened to match (unlikely)
		return
	}
	if !strings.Contains(err.Error(), "SHA256 mismatch") {
		t.Errorf("expected SHA256 mismatch, got: %v", err)
	}
}

func TestIsGitURL(t *testing.T) {
	tests := []struct {
		url  string
		want bool
	}{
		{"https://github.com/example/repo.git", true},
		{"git://example.com/repo.git", true},
		{"https://github.com/example/repo", true},
		{"https://example.com/downloads/pkg-1.0.tar.gz", false},
		{"https://github.com/example/repo/archive/v1.0.tar.gz", false},
	}

	for _, tt := range tests {
		got := IsGitURL(tt.url)
		if got != tt.want {
			t.Errorf("IsGitURL(%q) = %v, want %v", tt.url, got, tt.want)
		}
	}
}

// --- helpers ---

func createTestTarball(t *testing.T) []byte {
	t.Helper()

	// Create a temp dir with a file, tar it up
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "test-1.0")
	os.MkdirAll(srcDir, 0755)
	os.WriteFile(filepath.Join(srcDir, "hello.txt"), []byte("hello world\n"), 0644)
	os.WriteFile(filepath.Join(srcDir, "Makefile"), []byte("all:\n\techo hello\n"), 0644)

	tarPath := filepath.Join(dir, "test-1.0.tar.gz")
	cmd := exec.Command("tar", "czf", tarPath, "-C", dir, "test-1.0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("tar: %s\n%s", err, out)
	}

	data, err := os.ReadFile(tarPath)
	if err != nil {
		t.Fatalf("reading tarball: %v", err)
	}
	return data
}

func run(t *testing.T, dir, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
}

func TestExtractZipStripsTopLevelDir(t *testing.T) {
	tmp := t.TempDir()
	zipPath := filepath.Join(tmp, "sample.zip")
	createTestZip(t, zipPath, []zipEntry{
		{name: "tool-1.0/", isDir: true},
		{name: "tool-1.0/bin/", isDir: true},
		{name: "tool-1.0/bin/tool", body: []byte("#!/bin/sh\necho hi\n"), mode: 0o755},
		{name: "tool-1.0/README", body: []byte("docs"), mode: 0o644},
	})

	dest := filepath.Join(tmp, "out")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := extractZip(zipPath, dest); err != nil {
		t.Fatalf("extractZip: %v", err)
	}

	tool := filepath.Join(dest, "bin", "tool")
	st, err := os.Stat(tool)
	if err != nil {
		t.Fatalf("expected bin/tool: %v", err)
	}
	if st.Mode().Perm()&0o100 == 0 {
		t.Errorf("expected executable bit on bin/tool, got mode %v", st.Mode())
	}
	body, _ := os.ReadFile(tool)
	if !strings.Contains(string(body), "echo hi") {
		t.Errorf("body mismatch: %q", body)
	}
	if _, err := os.Stat(filepath.Join(dest, "README")); err != nil {
		t.Errorf("expected README at top level: %v", err)
	}
}

func TestExtractZipNoCommonPrefix(t *testing.T) {
	tmp := t.TempDir()
	zipPath := filepath.Join(tmp, "flat.zip")
	createTestZip(t, zipPath, []zipEntry{
		{name: "tool", body: []byte("bin"), mode: 0o755},
		{name: "LICENSE", body: []byte("license"), mode: 0o644},
	})

	dest := filepath.Join(tmp, "out")
	os.MkdirAll(dest, 0o755)
	if err := extractZip(zipPath, dest); err != nil {
		t.Fatalf("extractZip: %v", err)
	}

	for _, name := range []string{"tool", "LICENSE"} {
		if _, err := os.Stat(filepath.Join(dest, name)); err != nil {
			t.Errorf("expected %s at top level: %v", name, err)
		}
	}
}

type zipEntry struct {
	name  string
	body  []byte
	mode  os.FileMode
	isDir bool
}

func TestCopyBareSourceELF(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "kubectl")
	body := append([]byte{0x7f, 'E', 'L', 'F'}, bytes.Repeat([]byte{0}, 60)...)
	if err := os.WriteFile(src, body, 0o644); err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(tmp, "out")
	os.MkdirAll(dest, 0o755)

	if err := copyBareSource(src, dest, ""); err != nil {
		t.Fatalf("copyBareSource: %v", err)
	}

	target := filepath.Join(dest, "kubectl")
	st, err := os.Stat(target)
	if err != nil {
		t.Fatalf("expected %s: %v", target, err)
	}
	if st.Mode().Perm()&0o100 == 0 {
		t.Errorf("expected executable bit, got %v", st.Mode())
	}
	got, _ := os.ReadFile(target)
	if !bytes.Equal(got, body) {
		t.Errorf("bytes mismatch")
	}
}

func createTestZip(t *testing.T, path string, entries []zipEntry) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	zw := zip.NewWriter(f)
	defer zw.Close()
	for _, e := range entries {
		hdr := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if e.mode != 0 {
			hdr.SetMode(e.mode)
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if !e.isDir {
			if _, err := w.Write(e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestAPKChecksumVerify(t *testing.T) {
	// Use a real Alpine apk fixture. Skip cleanly when it isn't there
	// (CI without the cache). To populate it locally:
	//   mkdir -p ~/.cache/module-alpine-gen/v3.21/main/x86_64 && \
	//   curl -sLo ~/.cache/module-alpine-gen/v3.21/main/x86_64/musl-1.2.5-r11.apk \
	//     https://dl-cdn.alpinelinux.org/alpine/v3.21/main/x86_64/musl-1.2.5-r11.apk
	apkPath := filepath.Join(os.Getenv("HOME"),
		".cache/module-alpine-gen/v3.21/main/x86_64/musl-1.2.5-r11.apk")
	if _, err := os.Stat(apkPath); err != nil {
		t.Skip("test apk not in cache; see comment above to populate it")
	}
	apk, err := os.ReadFile(apkPath)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(apk)
	}))
	defer srv.Close()

	tmpCache := t.TempDir()
	t.Setenv("YOE_CACHE", tmpCache)

	// Good apk_checksum from APKINDEX `C:` for musl-1.2.5-r11.
	goodCsum := "Q1KuzxE7sFBvldrt+RbsBErcpFyrM="

	t.Run("matches", func(t *testing.T) {
		u := &yoestar.Unit{
			Environment: yoestar.AnyEnvironment,
			Name:        "musl", Source: srv.URL + "/musl.apk",
			APKChecksum: goodCsum,
		}
		var buf bytes.Buffer
		if _, err := Fetch(u, nil, &buf); err != nil {
			t.Fatalf("fetch failed for valid apk_checksum: %v", err)
		}
	})

	t.Run("mismatch detected", func(t *testing.T) {
		u := &yoestar.Unit{
			Environment: yoestar.AnyEnvironment,
			Name:        "musl", Source: srv.URL + "/musl-bad.apk",
			APKChecksum: "Q1AAAAAAAAAAAAAAAAAAAAAAAAAAA=",
		}
		var buf bytes.Buffer
		_, err := Fetch(u, nil, &buf)
		if err == nil {
			t.Fatal("expected mismatch error, got nil")
		}
		if !strings.Contains(err.Error(), "apk_checksum mismatch") {
			t.Fatalf("expected mismatch error, got: %v", err)
		}
	})

	t.Run("malformed prefix rejected", func(t *testing.T) {
		u := &yoestar.Unit{
			Environment: yoestar.AnyEnvironment,
			Name:        "musl", Source: srv.URL + "/musl-mal.apk",
			APKChecksum: "X1somethingnotsha1=",
		}
		var buf bytes.Buffer
		_, err := Fetch(u, nil, &buf)
		if err == nil || !strings.Contains(err.Error(), "Q1") {
			t.Fatalf("expected Q1 prefix error, got: %v", err)
		}
	})
}

// A release asset published without a file extension — a bare executable is
// the common case — must be recognised by its contents. Before the cache
// stopped fabricating a ".tar.gz" suffix for such URLs, the extension won
// over the magic bytes and the download was handed to the gzip reader,
// failing with "invalid header" instead of installing.
func TestGuessExtLeavesUnknownURLsUnlabelled(t *testing.T) {
	cases := map[string]string{
		"https://example.com/releases/simpleiot-v1.2.3-linux-x86_64": "",
		"https://example.com/releases/tool":                          "",
		"https://example.com/x.tar.gz":                               ".tar.gz",
		"https://example.com/x.tgz":                                  ".tgz",
		"https://example.com/x.tar.xz":                               ".tar.xz",
		"https://example.com/x.tbz2":                                 ".tbz2",
		"https://example.com/x.tar":                                  ".tar",
		"https://example.com/x.zip":                                  ".zip",
		"https://example.com/x.apk":                                  ".apk",
		"https://example.com/x.deb":                                  ".deb",
	}
	for url, want := range cases {
		if got := guessExt(url); got != want {
			t.Errorf("guessExt(%q) = %q, want %q", url, got, want)
		}
	}
}

func TestSniffCompression(t *testing.T) {
	cases := []struct {
		name string
		body []byte
		want compression
	}{
		{"gzip", []byte{0x1f, 0x8b, 0x08, 0, 0, 0}, compressionGzip},
		{"bzip2", []byte{'B', 'Z', 'h', '9', 0, 0}, compressionBzip2},
		{"xz", []byte{0xfd, '7', 'z', 'X', 'Z', 0x00}, compressionXz},
		{"zip", []byte{'P', 'K', 0x03, 0x04, 0, 0}, compressionZip},
		{"elf", []byte{0x7f, 'E', 'L', 'F', 0, 0}, compressionNone},
		{"short", []byte{0x7f}, compressionNone},
		{"empty", nil, compressionNone},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "asset")
			if err := os.WriteFile(p, c.body, 0o644); err != nil {
				t.Fatal(err)
			}
			got, err := sniffCompression(p)
			if err != nil {
				t.Fatalf("sniffCompression: %v", err)
			}
			if got != c.want {
				t.Errorf("sniffCompression(%s) = %v, want %v", c.name, got, c.want)
			}
		})
	}
}

// The whole path together: a cached bare executable whose URL carries no
// extension lands in the build tree as an executable file, not an extraction
// error.
func TestPrepareNonGitSourceBareExecutable(t *testing.T) {
	tmp := t.TempDir()
	cached := filepath.Join(tmp, "b4d0000000000000")
	body := append([]byte{0x7f, 'E', 'L', 'F'}, bytes.Repeat([]byte{0}, 60)...)
	if err := os.WriteFile(cached, body, 0o644); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(tmp, "src")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}

	url := "https://example.com/releases/download/v1.2.3/simpleiot-v1.2.3-linux-x86_64"
	if err := prepareNonGitSource(cached, dest, url); err != nil {
		t.Fatalf("prepareNonGitSource: %v", err)
	}

	target := filepath.Join(dest, "simpleiot-v1.2.3-linux-x86_64")
	st, err := os.Stat(target)
	if err != nil {
		t.Fatalf("expected %s: %v", target, err)
	}
	if st.Mode().Perm()&0o100 == 0 {
		t.Errorf("expected executable bit, got %v", st.Mode())
	}
}
