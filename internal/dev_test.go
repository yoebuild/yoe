package internal

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yoebuild/yoe/internal/gitutil"
	"github.com/yoebuild/yoe/internal/source"
	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// mustLoadProject loads the project the caller set up, failing the test if
// it can't be read — the Dev* entry points take an already-loaded project.
func mustLoadProject(t *testing.T, dir string) *yoestar.Project {
	t.Helper()
	proj, err := yoestar.LoadProject(dir)
	if err != nil {
		t.Fatalf("LoadProject(%s): %v", dir, err)
	}
	return proj
}

func TestDevExtract(t *testing.T) {
	// Create a temp project with a unit
	dir := t.TempDir()
	setupDevTestProject(t, dir)

	// Create a fake build/openssh/src git repo simulating a fetched source
	srcDir := filepath.Join(dir, "build", "alpine", "openssh.x86_64", "src")
	os.MkdirAll(srcDir, 0755)

	// Init git repo with upstream content
	run(t, srcDir, "git", "init")
	run(t, srcDir, "git", "config", "user.email", "test@test.com")
	run(t, srcDir, "git", "config", "user.name", "Test")
	os.WriteFile(filepath.Join(srcDir, "main.c"), []byte("int main() { return 0; }\n"), 0644)
	run(t, srcDir, "git", "add", "-A")
	run(t, srcDir, "git", "commit", "-m", "upstream source")
	run(t, srcDir, "git", "tag", "yoe/pin")

	// Make a local change (simulating developer edits)
	os.WriteFile(filepath.Join(srcDir, "main.c"), []byte("int main() { return 42; }\n"), 0644)
	run(t, srcDir, "git", "add", "-A")
	run(t, srcDir, "git", "commit", "-m", "fix return value")

	// Extract patches
	var buf bytes.Buffer
	if err := DevExtract(mustLoadProject(t, dir), dir, "x86_64", alpineOpenSSH, &buf); err != nil {
		t.Fatalf("DevExtract: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "1 patch") {
		t.Errorf("output should mention 1 patch, got: %s", output)
	}

	// Verify patch file was created next to the unit's .star file
	// (units/openssh.star → units/openssh/*.patch).
	patches, _ := filepath.Glob(filepath.Join(dir, "units", "openssh", "*.patch"))
	if len(patches) != 1 {
		t.Errorf("expected 1 patch file under units/openssh/, got %d", len(patches))
	}

	// Verify patch content
	if len(patches) > 0 {
		content, _ := os.ReadFile(patches[0])
		if !strings.Contains(string(content), "return 42") {
			t.Error("patch should contain the change")
		}
	}
}

func TestDevExtract_NoCommits(t *testing.T) {
	dir := t.TempDir()
	setupDevTestProject(t, dir)

	srcDir := filepath.Join(dir, "build", "alpine", "openssh.x86_64", "src")
	os.MkdirAll(srcDir, 0755)

	run(t, srcDir, "git", "init")
	run(t, srcDir, "git", "config", "user.email", "test@test.com")
	run(t, srcDir, "git", "config", "user.name", "Test")
	os.WriteFile(filepath.Join(srcDir, "main.c"), []byte("int main() {}\n"), 0644)
	run(t, srcDir, "git", "add", "-A")
	run(t, srcDir, "git", "commit", "-m", "upstream")
	run(t, srcDir, "git", "tag", "yoe/pin")

	var buf bytes.Buffer
	if err := DevExtract(mustLoadProject(t, dir), dir, "x86_64", alpineOpenSSH, &buf); err != nil {
		t.Fatalf("DevExtract: %v", err)
	}

	if !strings.Contains(buf.String(), "No local commits") {
		t.Errorf("should report no local commits, got: %s", buf.String())
	}
}

func TestDevDiff(t *testing.T) {
	dir := t.TempDir()
	setupDevTestProject(t, dir)

	srcDir := filepath.Join(dir, "build", "alpine", "openssh.x86_64", "src")
	os.MkdirAll(srcDir, 0755)

	run(t, srcDir, "git", "init")
	run(t, srcDir, "git", "config", "user.email", "test@test.com")
	run(t, srcDir, "git", "config", "user.name", "Test")
	os.WriteFile(filepath.Join(srcDir, "main.c"), []byte("int main() {}\n"), 0644)
	run(t, srcDir, "git", "add", "-A")
	run(t, srcDir, "git", "commit", "-m", "upstream")
	run(t, srcDir, "git", "tag", "yoe/pin")

	os.WriteFile(filepath.Join(srcDir, "main.c"), []byte("int main() { return 1; }\n"), 0644)
	run(t, srcDir, "git", "add", "-A")
	run(t, srcDir, "git", "commit", "-m", "my change")

	var buf bytes.Buffer
	if err := DevDiff(dir, "x86_64", alpineOpenSSH, &buf); err != nil {
		t.Fatalf("DevDiff: %v", err)
	}

	if !strings.Contains(buf.String(), "my change") {
		t.Errorf("should show commit message, got: %s", buf.String())
	}
}

func TestDevStatus(t *testing.T) {
	dir := t.TempDir()
	setupDevTestProject(t, dir)

	// openssh: has local commits
	srcDir := filepath.Join(dir, "build", "alpine", "openssh.x86_64", "src")
	os.MkdirAll(srcDir, 0755)
	run(t, srcDir, "git", "init")
	run(t, srcDir, "git", "config", "user.email", "test@test.com")
	run(t, srcDir, "git", "config", "user.name", "Test")
	os.WriteFile(filepath.Join(srcDir, "main.c"), []byte("orig\n"), 0644)
	run(t, srcDir, "git", "add", "-A")
	run(t, srcDir, "git", "commit", "-m", "upstream")
	run(t, srcDir, "git", "tag", "yoe/pin")
	os.WriteFile(filepath.Join(srcDir, "main.c"), []byte("changed\n"), 0644)
	run(t, srcDir, "git", "add", "-A")
	run(t, srcDir, "git", "commit", "-m", "local fix")

	var buf bytes.Buffer
	if err := DevStatus(dir, &buf); err != nil {
		t.Fatalf("DevStatus: %v", err)
	}

	if !strings.Contains(buf.String(), "openssh") {
		t.Errorf("should list openssh as modified, got: %s", buf.String())
	}
}

// alpineOpenSSH names the Alpine build of the fixture unit, the checkout
// the tests above create under build/alpine/.
var alpineOpenSSH = yoestar.UnitKey{Environment: "alpine", Name: "openssh"}

// commitInSrc creates a checkout at build/<distro>/<unit>.x86_64/src with
// a pinned upstream commit and one local commit carrying subject.
func commitInSrc(t *testing.T, projectDir, distro, unit, subject string) {
	t.Helper()
	srcDir := filepath.Join(projectDir, "build", distro, unit+".x86_64", "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, srcDir, "git", "init", "-q")
	run(t, srcDir, "git", "config", "user.email", "test@test.com")
	run(t, srcDir, "git", "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(srcDir, "main.c"), []byte("orig\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, srcDir, "git", "add", "-A")
	run(t, srcDir, "git", "commit", "-q", "-m", "upstream")
	run(t, srcDir, "git", "tag", source.PinTag)
	if err := os.WriteFile(filepath.Join(srcDir, "main.c"), []byte(subject+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, srcDir, "git", "add", "-A")
	run(t, srcDir, "git", "commit", "-q", "-m", subject)
}

// A unit built for two distros has a checkout in each build tree. The
// dev commands read the one the key names, so local work in the Alpine
// checkout is never reported as the Debian unit's.
func TestDevDiff_ReadsTheNamedDistrosCheckout(t *testing.T) {
	dir := t.TempDir()
	commitInSrc(t, dir, "alpine", "busybox", "alpine-only change")
	commitInSrc(t, dir, "debian", "busybox", "debian-only change")

	for distro, want := range map[string]string{"alpine": "alpine-only change", "debian": "debian-only change"} {
		var buf bytes.Buffer
		key := yoestar.UnitKey{Environment: yoestar.Environment(distro), Name: "busybox"}
		if err := DevDiff(dir, "x86_64", key, &buf); err != nil {
			t.Fatalf("DevDiff(%s): %v", key, err)
		}
		if !strings.Contains(buf.String(), want) {
			t.Errorf("DevDiff(%s) = %q, want it to show %q", key, buf.String(), want)
		}
		for _, other := range []string{"alpine-only change", "debian-only change"} {
			if other != want && strings.Contains(buf.String(), other) {
				t.Errorf("DevDiff(%s) shows the other distro's commit %q", key, other)
			}
		}
	}

	// A distro the unit was never built for is reported, not answered
	// from another distro's checkout.
	var buf bytes.Buffer
	err := DevDiff(dir, "x86_64", yoestar.UnitKey{Environment: "ubuntu", Name: "busybox"}, &buf)
	if err == nil || !strings.Contains(err.Error(), "ubuntu:busybox") {
		t.Errorf("DevDiff for an unbuilt distro: err = %v, want one naming ubuntu:busybox", err)
	}
}

// DevStatus lists each distro's checkout, and names the distro only when
// the listing covers more than one.
func TestDevStatus_OneLinePerDistro(t *testing.T) {
	dir := t.TempDir()
	commitInSrc(t, dir, "alpine", "busybox", "a")
	commitInSrc(t, dir, "alpine", "python3.12", "b")

	var one bytes.Buffer
	if err := DevStatus(dir, &one); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(one.String(), "alpine:") {
		t.Errorf("one distro should list bare names, got:\n%s", one.String())
	}
	if !strings.Contains(one.String(), "python3.12 ") {
		t.Errorf("a unit name with a dot should be listed whole, got:\n%s", one.String())
	}

	commitInSrc(t, dir, "debian", "busybox", "c")
	var two bytes.Buffer
	if err := DevStatus(dir, &two); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"alpine:busybox", "debian:busybox", "alpine:python3.12"} {
		if !strings.Contains(two.String(), want) {
			t.Errorf("two distros should list %s, got:\n%s", want, two.String())
		}
	}
}

func setupDevTestProject(t *testing.T, dir string) {
	t.Helper()
	// Create a minimal project with an openssh unit
	os.MkdirAll(filepath.Join(dir, "units"), 0755)
	os.MkdirAll(filepath.Join(dir, "machines"), 0755)

	os.WriteFile(filepath.Join(dir, "PROJECT.star"), []byte(
		`project(name = "test", version = "0.1.0")`+"\n",
	), 0644)

	os.WriteFile(filepath.Join(dir, "units", "openssh.star"), []byte(
		`unit(name = "openssh", version = "9.6p1", source = "https://example.com/openssh.tar.gz", build = ["make"])`+"\n",
	), 0644)
}

func run(t *testing.T, dir string, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
}

// --- U3: DevToUpstream / DevToPin --------------------------------------
//
// Tests cover the toggle library functions in isolation. Use a local
// file:// URL as the "upstream" so `git fetch` works without network.

// setupPinnedSrc creates a stub upstream git repo plus a src/ checkout
// that's been clone'd from it shallow-style: working tree at the
// upstream commit, `upstream` tag, no `origin` remote configured. This
// matches what source.Prepare leaves behind and is what pin state means
// at the git-state level.
func setupPinnedSrc(t *testing.T, projectDir, unitName string) (srcDir, upstreamURL string) {
	t.Helper()
	// Upstream git repo (the "remote" we'll fetch from). Suffix `.git`
	// so the test URL passes devIsGitURL.
	upstream := filepath.Join(projectDir, "_upstream", unitName+".git")
	if err := os.MkdirAll(upstream, 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, upstream, "git", "init", "-q", "-b", "main")
	run(t, upstream, "git", "config", "user.email", "test@test.com")
	run(t, upstream, "git", "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(upstream, "main.c"), []byte("int main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, upstream, "git", "add", "-A")
	run(t, upstream, "git", "commit", "-q", "-m", "upstream commit")

	// Yoe-style pinned src: clone, tag upstream, drop origin.
	srcDir = filepath.Join(projectDir, "build", "alpine", unitName+".x86_64", "src")
	if err := os.MkdirAll(filepath.Dir(srcDir), 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, projectDir, "git", "clone", "-q", "--depth=1", "file://"+upstream, srcDir)
	run(t, srcDir, "git", "config", "user.email", "test@test.com")
	run(t, srcDir, "git", "config", "user.name", "Test")
	run(t, srcDir, "git", "tag", "yoe/pin")
	// A real yoe pin clone checks out a tag (detached HEAD), it does
	// not leave a local branch named after the upstream default
	// branch. Detach and drop `main` so the test fixture matches —
	// otherwise DevToUpstream's "reuse existing local branch" path
	// would (correctly) reuse this stale clone-default branch.
	run(t, srcDir, "git", "checkout", "-q", "--detach", "HEAD")
	run(t, srcDir, "git", "branch", "-D", "main")
	run(t, srcDir, "git", "remote", "remove", "origin")

	return srcDir, "file://" + upstream
}

func TestDevToUpstream_PinToDev(t *testing.T) {
	dir := t.TempDir()
	srcDir, upstreamURL := setupPinnedSrc(t, dir, "openssh")

	unit := &yoestar.Unit{Environment: yoestar.AnyEnvironment, Name: "openssh", Source: upstreamURL}
	if err := DevToUpstream(dir, "x86_64", "alpine", unit, DevUpstreamOpts{}); err != nil {
		t.Fatalf("DevToUpstream: %v", err)
	}
	// Origin set?
	out, err := gitutil.Run(srcDir, "remote", "get-url", "origin")
	if err != nil {
		t.Fatalf("get-url after DevToUpstream: %v", err)
	}
	if got := strings.TrimSpace(out); got != upstreamURL {
		t.Errorf("origin = %q, want %q", got, upstreamURL)
	}
	// State persisted?
	if state := readUnitState(t, dir, "openssh"); state != "dev" {
		t.Errorf("source_state = %q, want dev", state)
	}
}

func TestDevToUpstream_NonGitSource(t *testing.T) {
	dir := t.TempDir()
	setupPinnedSrc(t, dir, "openssh")

	unit := &yoestar.Unit{Environment: yoestar.AnyEnvironment, Name: "openssh", Source: "https://example.com/openssh.tar.gz"}
	err := DevToUpstream(dir, "x86_64", "alpine", unit, DevUpstreamOpts{})
	if err == nil {
		t.Fatal("expected DevToUpstream to refuse a non-git source")
	}
	if !strings.Contains(err.Error(), "non-git") {
		t.Errorf("error %v should mention non-git", err)
	}
}

func TestDevToUpstream_Idempotent(t *testing.T) {
	dir := t.TempDir()
	srcDir, upstreamURL := setupPinnedSrc(t, dir, "openssh")
	// Pre-existing origin pointing somewhere else.
	run(t, srcDir, "git", "remote", "add", "origin", "https://stale.example.com/x.git")

	unit := &yoestar.Unit{Environment: yoestar.AnyEnvironment, Name: "openssh", Source: upstreamURL}
	if err := DevToUpstream(dir, "x86_64", "alpine", unit, DevUpstreamOpts{}); err != nil {
		t.Fatalf("DevToUpstream: %v", err)
	}
	out, _ := gitutil.Run(srcDir, "remote", "get-url", "origin")
	if got := strings.TrimSpace(out); got != upstreamURL {
		t.Errorf("stale origin not replaced: got %q, want %q", got, upstreamURL)
	}
}

func TestDevToPin_CleanDev(t *testing.T) {
	dir := t.TempDir()
	srcDir, upstreamURL := setupPinnedSrc(t, dir, "openssh")
	unit := &yoestar.Unit{Environment: yoestar.AnyEnvironment, Name: "openssh", Source: upstreamURL, Tag: "yoe/pin"}
	if err := DevToUpstream(dir, "x86_64", "alpine", unit, DevUpstreamOpts{}); err != nil {
		t.Fatalf("DevToUpstream: %v", err)
	}
	if err := DevToPin(dir, "x86_64", "alpine", unit, false); err != nil {
		t.Fatalf("DevToPin: %v", err)
	}
	// Src dir should exist and be a fresh pin clone (re-cloned by Prepare).
	if _, err := os.Stat(filepath.Join(srcDir, ".git")); err != nil {
		t.Errorf("src dir should be re-cloned after DevToPin, got err=%v", err)
	}
	gotState, _ := source.DetectState(srcDir, source.StatePin)
	if gotState != source.StatePin {
		t.Errorf("DetectState after DevToPin = %q, want pin", gotState)
	}
	if state := readUnitState(t, dir, "openssh"); state != "pin" {
		t.Errorf("persisted source_state = %q, want pin", state)
	}
}

func TestDevToPin_RefusesDevModWithoutForce(t *testing.T) {
	dir := t.TempDir()
	srcDir, upstreamURL := setupPinnedSrc(t, dir, "openssh")
	unit := &yoestar.Unit{Environment: yoestar.AnyEnvironment, Name: "openssh", Source: upstreamURL}
	if err := DevToUpstream(dir, "x86_64", "alpine", unit, DevUpstreamOpts{}); err != nil {
		t.Fatalf("DevToUpstream: %v", err)
	}
	// Add a local commit beyond upstream.
	if err := os.WriteFile(filepath.Join(srcDir, "extra.c"), []byte("// extra\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, srcDir, "git", "add", "-A")
	run(t, srcDir, "git", "commit", "-q", "-m", "local")

	err := DevToPin(dir, "x86_64", "alpine", unit, false)
	if err == nil {
		t.Fatal("expected DevToPin to refuse dev-mod without force=true")
	}
	if _, statErr := os.Stat(srcDir); statErr != nil {
		t.Errorf("src dir should still exist after refusal, got err=%v", statErr)
	}
}

func TestDevToPin_ForceDiscardsDevMod(t *testing.T) {
	dir := t.TempDir()
	srcDir, upstreamURL := setupPinnedSrc(t, dir, "openssh")
	unit := &yoestar.Unit{Environment: yoestar.AnyEnvironment, Name: "openssh", Source: upstreamURL, Tag: "yoe/pin"}
	if err := DevToUpstream(dir, "x86_64", "alpine", unit, DevUpstreamOpts{}); err != nil {
		t.Fatalf("DevToUpstream: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "extra.c"), []byte("// extra\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, srcDir, "git", "add", "-A")
	run(t, srcDir, "git", "commit", "-q", "-m", "local")

	if err := DevToPin(dir, "x86_64", "alpine", unit, true); err != nil {
		t.Fatalf("DevToPin force=true: %v", err)
	}
	// Src dir re-clones at the pinned ref; the local commit is gone.
	if _, err := os.Stat(filepath.Join(srcDir, ".git")); err != nil {
		t.Errorf("src dir should be re-cloned after force pin, got err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(srcDir, "extra.c")); !os.IsNotExist(err) {
		t.Errorf("local commit's file should be gone after force pin, got err=%v", err)
	}
}

// readUnitState reads the persisted SourceState directly so the test
// doesn't depend on import paths from the build package.
func readUnitState(t *testing.T, projectDir, unitName string) string {
	t.Helper()
	path := filepath.Join(projectDir, "build", "alpine", unitName+".x86_64", "build.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	type metaShape struct {
		SourceState string `json:"source_state"`
	}
	var m metaShape
	_ = jsonUnmarshalTest(data, &m)
	return m.SourceState
}

func jsonUnmarshalTest(data []byte, v any) error {
	return json.Unmarshal(data, v)
}

// --- U5: DevPromoteToPin --------------------------------------------------

// setupDevModUnit produces the same shape as setupPinnedSrc → DevToUpstream
// → add a local commit, so the unit ends up in StateDevMod with a .star
// file the rewriter can target. Returns the .star file path so tests can
// read it back after the rewrite.
func setupDevModUnit(t *testing.T, dir, unitName, starBody string) (srcDir, starPath string, unit *yoestar.Unit) {
	t.Helper()
	srcDir, upstreamURL := setupPinnedSrc(t, dir, unitName)

	// Write the .star file in a definition dir alongside the upstream.
	defDir := filepath.Join(dir, "_units")
	if err := os.MkdirAll(defDir, 0o755); err != nil {
		t.Fatal(err)
	}
	starPath = filepath.Join(defDir, unitName+".star")
	if err := os.WriteFile(starPath, []byte(starBody), 0o644); err != nil {
		t.Fatal(err)
	}

	unit = &yoestar.Unit{Environment: yoestar.AnyEnvironment, Name: unitName, Source: upstreamURL, DefinedIn: defDir}
	if err := DevToUpstream(dir, "x86_64", "alpine", unit, DevUpstreamOpts{}); err != nil {
		t.Fatalf("DevToUpstream: %v", err)
	}
	// Add a local commit beyond upstream → state is dev-mod.
	if err := os.WriteFile(filepath.Join(srcDir, "patch.c"), []byte("// patch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, srcDir, "git", "add", "-A")
	run(t, srcDir, "git", "commit", "-q", "-m", "local fix")
	return
}

func TestDevPromoteToPin_HEADWithoutTag_WritesSHA(t *testing.T) {
	dir := t.TempDir()
	starBody := `unit(
    name = "openssh",
    version = "9.6p1",
    tag = "v9.6p1",
    source = "https://example.com/openssh.git",
)
`
	srcDir, starPath, unit := setupDevModUnit(t, dir, "openssh", starBody)
	if err := DevPromoteToPin(dir, "x86_64", "alpine", unit); err != nil {
		t.Fatalf("DevPromoteToPin: %v", err)
	}
	headSha, _ := gitutil.Run(srcDir, "rev-parse", "HEAD")
	wantSha := strings.TrimSpace(headSha)
	got, _ := os.ReadFile(starPath)
	if !strings.Contains(string(got), `tag = "`+wantSha+`"`) {
		t.Errorf(".star tag should be HEAD sha %q, got:\n%s", wantSha, got)
	}
	// State should be pin (working tree now matches the new pin in .star).
	state, _ := source.DetectState(srcDir, source.StatePin)
	if state != source.StatePin {
		t.Errorf("post-pin state = %q, want %q", state, source.StatePin)
	}
}

func TestDevPromoteToPin_HEADWithTag_WritesTagName(t *testing.T) {
	dir := t.TempDir()
	starBody := `unit(
    name = "foo",
    tag = "v1.0",
    source = "https://example.com/foo.git",
)
`
	srcDir, starPath, unit := setupDevModUnit(t, dir, "foo", starBody)
	// HEAD has a real upstream-style tag at it — P should pick the
	// tag name (more readable than a SHA).
	run(t, srcDir, "git", "tag", "v1.1.0")

	if err := DevPromoteToPin(dir, "x86_64", "alpine", unit); err != nil {
		t.Fatalf("DevPromoteToPin: %v", err)
	}
	got, _ := os.ReadFile(starPath)
	if !strings.Contains(string(got), `tag = "v1.1.0"`) {
		t.Errorf(".star tag should be v1.1.0 (real upstream tag), got:\n%s", got)
	}
}

func TestDevPromoteToPin_SkipsYoePinMarker(t *testing.T) {
	dir := t.TempDir()
	starBody := `unit(
    name = "foo",
    tag = "v1.0",
    source = "https://example.com/foo.git",
)
`
	srcDir, starPath, unit := setupDevModUnit(t, dir, "foo", starBody)
	// HEAD has yoe/pin (the internal marker) and a real tag pointing
	// at it. P should skip yoe/pin and pick the real tag.
	run(t, srcDir, "git", "tag", "-f", "yoe/pin")
	run(t, srcDir, "git", "tag", "v1.1.0")

	if err := DevPromoteToPin(dir, "x86_64", "alpine", unit); err != nil {
		t.Fatalf("DevPromoteToPin: %v", err)
	}
	got, _ := os.ReadFile(starPath)
	if !strings.Contains(string(got), `tag = "v1.1.0"`) {
		t.Errorf(".star tag should be v1.1.0, not yoe/pin:\n%s", got)
	}
	if strings.Contains(string(got), `tag = "yoe/pin"`) {
		t.Errorf(".star tag must not be the yoe-internal marker:\n%s", got)
	}
}

func TestDevPromoteToPin_PreservesBranchField(t *testing.T) {
	dir := t.TempDir()
	starBody := `unit(
    name = "foo",
    tag = "v1.0",
    branch = "main",
    source = "https://example.com/foo.git",
)
`
	srcDir, starPath, unit := setupDevModUnit(t, dir, "foo", starBody)
	headSha, _ := gitutil.Run(srcDir, "rev-parse", "HEAD")
	wantSha := strings.TrimSpace(headSha)

	if err := DevPromoteToPin(dir, "x86_64", "alpine", unit); err != nil {
		t.Fatalf("DevPromoteToPin: %v", err)
	}
	got, _ := os.ReadFile(starPath)
	if !strings.Contains(string(got), `tag = "`+wantSha+`"`) {
		t.Errorf(".star tag should be HEAD sha %q, got:\n%s", wantSha, got)
	}
	// branch line must be left untouched — pin command never writes branch.
	if !strings.Contains(string(got), `branch = "main"`) {
		t.Errorf("branch field should be preserved, got:\n%s", got)
	}
}

func TestDevPromoteToPin_RefusesNonDev(t *testing.T) {
	dir := t.TempDir()
	srcDir, upstreamURL := setupPinnedSrc(t, dir, "foo")
	defDir := filepath.Join(dir, "_units")
	os.MkdirAll(defDir, 0o755)
	os.WriteFile(filepath.Join(defDir, "foo.star"), []byte(`unit(name = "foo", tag = "v1", source = "https://example.com/foo.git")`), 0o644)
	unit := &yoestar.Unit{Environment: yoestar.AnyEnvironment, Name: "foo", Source: upstreamURL, DefinedIn: defDir}
	// Stay in pin state — DevToUpstream not called.

	err := DevPromoteToPin(dir, "x86_64", "alpine", unit)
	if err == nil {
		t.Fatal("expected error pinning from pin state")
	}
	if !strings.Contains(err.Error(), "dev") {
		t.Errorf("error should mention dev requirement: %v", err)
	}
	// Also test from dev-dirty (uncommitted edits).
	if err := DevToUpstream(dir, "x86_64", "alpine", unit, DevUpstreamOpts{}); err != nil {
		t.Fatalf("DevToUpstream: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "dirty.c"), []byte("// dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = DevPromoteToPin(dir, "x86_64", "alpine", unit)
	if err == nil {
		t.Fatal("expected error pinning from dev-dirty")
	}
	if !strings.Contains(err.Error(), "uncommitted") {
		t.Errorf("dev-dirty error should mention uncommitted edits: %v", err)
	}
}

func TestFindUnitStarFile_PrefersConvention(t *testing.T) {
	dir := t.TempDir()
	// Write two files: foo.star (matching convention) and bar.star
	// (also defines foo). Convention path wins.
	os.WriteFile(filepath.Join(dir, "foo.star"), []byte(`unit(name = "foo")`), 0o644)
	os.WriteFile(filepath.Join(dir, "other.star"), []byte(`unit(name = "foo", tag = "v0")`), 0o644)
	got, err := findUnitStarFile(dir, "foo")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(got) != "foo.star" {
		t.Errorf("convention path should win, got %s", got)
	}
}

func TestFindUnitStarFile_FallsBackToScan(t *testing.T) {
	dir := t.TempDir()
	// foo.star doesn't exist; bar.star defines foo.
	os.WriteFile(filepath.Join(dir, "bar.star"), []byte(`
def helper():
    unit(name = "foo", tag = "v1")
`), 0o644)
	got, err := findUnitStarFile(dir, "foo")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(got) != "bar.star" {
		t.Errorf("fallback scan should find bar.star, got %s", got)
	}
}

// --- Branch-aware dev mode ---------------------------------------------
//
// Tests that DevToUpstream advances the working tree to origin/<branch>
// when the unit declares a branch, and re-points the local `upstream`
// tag accordingly.

// runOut runs a command and returns its trimmed stdout, fataling on
// failure. Same shape as `run` but for cases that need the output.
func runOut(t *testing.T, dir, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// setupPinnedSrcWithBranch is setupPinnedSrc plus two more commits on
// the upstream's branch beyond the pin. The pin clone still sits at
// the first commit (tagged `upstream`); origin/<branch> in the
// upstream repo is two commits ahead.
func setupPinnedSrcWithBranch(t *testing.T, projectDir, unitName, branch string) (srcDir, upstreamURL, branchHead string) {
	t.Helper()
	srcDir, upstreamURL = setupPinnedSrc(t, projectDir, unitName)

	// The upstream repo was initialized with main; if the test wants a
	// different branch, create it here. Either way, add two commits.
	upstream := filepath.Join(projectDir, "_upstream", unitName+".git")
	if branch != "main" {
		run(t, upstream, "git", "checkout", "-q", "-b", branch)
	}
	if err := os.WriteFile(filepath.Join(upstream, "feat.c"), []byte("/* new */\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, upstream, "git", "add", "-A")
	run(t, upstream, "git", "commit", "-q", "-m", "branch commit 1")
	if err := os.WriteFile(filepath.Join(upstream, "feat2.c"), []byte("/* more */\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, upstream, "git", "add", "-A")
	run(t, upstream, "git", "commit", "-q", "-m", "branch commit 2")

	out, err := gitutil.Run(upstream, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return srcDir, upstreamURL, strings.TrimSpace(out)
}

func TestDevToUpstream_BranchDeclared_ChecksOutBranchHead(t *testing.T) {
	dir := t.TempDir()
	srcDir, upstreamURL, branchHead := setupPinnedSrcWithBranch(t, dir, "openssh", "main")
	// Capture the pin commit before the toggle so we can verify the
	// `upstream` tag stays anchored at it.
	pinCommit, err := gitutil.Run(srcDir, "rev-parse", "yoe/pin")
	if err != nil {
		t.Fatal(err)
	}
	pinCommit = strings.TrimSpace(pinCommit)

	unit := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "openssh",
		Source:      upstreamURL,
		Tag:         "yoe/pin", // the local yoe-pin marker stands in for the pin tag
		Branch:      "main",
	}
	if err := DevToUpstream(dir, "x86_64", "alpine", unit, DevUpstreamOpts{}); err != nil {
		t.Fatalf("DevToUpstream: %v", err)
	}

	// Working tree should be at branch HEAD (two commits past the pin).
	head := strings.TrimSpace(runOut(t, srcDir, "git", "rev-parse", "HEAD"))
	if head != branchHead {
		t.Errorf("HEAD = %s, want branch HEAD %s", head, branchHead)
	}
	// yoe/pin tag should stay at the pin commit so dev-mod counts
	// commits past pin — surfacing "build would differ from pin" at a
	// glance.
	upstreamSha := strings.TrimSpace(runOut(t, srcDir, "git", "rev-parse", "yoe/pin"))
	if upstreamSha != pinCommit {
		t.Errorf("yoe/pin tag = %s, want pin commit %s (must stay at pin, not move to branch HEAD)", upstreamSha, pinCommit)
	}
	// rev-list yoe/pin..HEAD should now be 2 (two commits past pin)
	// → DetectState returns dev-mod, signalling divergence from pin.
	count := strings.TrimSpace(runOut(t, srcDir, "git", "rev-list", "--count", "yoe/pin..HEAD"))
	if count != "2" {
		t.Errorf("rev-list yoe/pin..HEAD = %s, want 2 (branch is 2 commits past pin)", count)
	}
	// User should land on a local branch named `main`, not detached HEAD,
	// so `git pull`/`git push` work in the $-shell.
	branch := strings.TrimSpace(runOut(t, srcDir, "git", "rev-parse", "--abbrev-ref", "HEAD"))
	if branch != "main" {
		t.Errorf("HEAD is on %q, want local branch main (not detached)", branch)
	}
}

// TestDevToUpstream_PreservesExistingLocalBranch verifies that when a
// local branch with the declared name already exists (e.g., the user
// committed work on it in a prior dev session, then toggled away and
// back), DevToUpstream checks it out as-is instead of force-resetting
// it to origin/<branch>. Local commits must survive the round trip.
func TestDevToUpstream_PreservesExistingLocalBranch(t *testing.T) {
	dir := t.TempDir()
	srcDir, upstreamURL, _ := setupPinnedSrcWithBranch(t, dir, "openssh", "main")

	// Simulate a prior dev session: a local `main` branch with a
	// commit that does NOT exist upstream.
	run(t, srcDir, "git", "checkout", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(srcDir, "local-work.c"), []byte("// my WIP\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, srcDir, "git", "add", "-A")
	run(t, srcDir, "git", "commit", "-q", "-m", "local WIP — must not be squashed")
	localTip := strings.TrimSpace(runOut(t, srcDir, "git", "rev-parse", "HEAD"))
	// Detach so the toggle has to re-select the branch.
	run(t, srcDir, "git", "checkout", "-q", "--detach", "HEAD")

	unit := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "openssh",
		Source:      upstreamURL,
		Tag:         "yoe/pin",
		Branch:      "main",
	}
	if err := DevToUpstream(dir, "x86_64", "alpine", unit, DevUpstreamOpts{}); err != nil {
		t.Fatalf("DevToUpstream: %v", err)
	}

	// HEAD must be the user's local commit, not origin/main.
	head := strings.TrimSpace(runOut(t, srcDir, "git", "rev-parse", "HEAD"))
	if head != localTip {
		t.Errorf("HEAD = %s, want preserved local tip %s (must not reset to origin/main)", head, localTip)
	}
	if _, err := os.Stat(filepath.Join(srcDir, "local-work.c")); err != nil {
		t.Errorf("local WIP file was squashed away: %v", err)
	}
	branch := strings.TrimSpace(runOut(t, srcDir, "git", "rev-parse", "--abbrev-ref", "HEAD"))
	if branch != "main" {
		t.Errorf("HEAD is on %q, want local branch main", branch)
	}
}

func TestDevToUpstream_TagOnly_LeavesWorkingTreeAtPin(t *testing.T) {
	dir := t.TempDir()
	srcDir, upstreamURL, _ := setupPinnedSrcWithBranch(t, dir, "openssh", "main")
	pinHead := strings.TrimSpace(runOut(t, srcDir, "git", "rev-parse", "HEAD"))

	unit := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "openssh",
		Source:      upstreamURL,
		Tag:         "upstream",
		// No Branch — today's behavior preserved.
	}
	if err := DevToUpstream(dir, "x86_64", "alpine", unit, DevUpstreamOpts{}); err != nil {
		t.Fatalf("DevToUpstream: %v", err)
	}

	head := strings.TrimSpace(runOut(t, srcDir, "git", "rev-parse", "HEAD"))
	if head != pinHead {
		t.Errorf("HEAD = %s, want pinned commit %s (unchanged)", head, pinHead)
	}
}

func TestDevToUpstream_BranchWithoutTag_Rejects(t *testing.T) {
	dir := t.TempDir()
	_, upstreamURL := setupPinnedSrc(t, dir, "openssh")

	unit := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "openssh",
		Source:      upstreamURL,
		Branch:      "main",
		// No Tag — malformed.
	}
	err := DevToUpstream(dir, "x86_64", "alpine", unit, DevUpstreamOpts{})
	if err == nil {
		t.Fatal("expected DevToUpstream to refuse a branch-only unit")
	}
	if !strings.Contains(err.Error(), "branch") || !strings.Contains(err.Error(), "tag") {
		t.Errorf("error %v should mention branch and tag", err)
	}
}
