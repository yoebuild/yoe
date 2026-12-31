package source

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// A pin checkout is reused only while it carries the unit's current patches.
// Changing the list without changing the tag must prepare the source again.
func TestPrepare_PatchChangesReachPinCheckout(t *testing.T) {
	projectDir := t.TempDir()
	t.Setenv("YOE_CACHE", filepath.Join(projectDir, "cache"))

	work := initRepo(t)
	run(t, work, "git", "tag", "v1")
	bare := filepath.Join(t.TempDir(), "upstream.git")
	run(t, work, "git", "clone", "-q", "--bare", work, bare)

	const original = "int main() {}\n"
	writePatch := func(replacement string) {
		t.Helper()
		patch := "--- a/main.c\n+++ b/main.c\n@@ -1 +1 @@\n-" + original + "+" + replacement
		if err := os.WriteFile(filepath.Join(projectDir, "fix.patch"), []byte(patch), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	unit := &yoestar.Unit{Environment: yoestar.AnyEnvironment, Name: "t", Version: "1", Source: bare, Tag: "v1"}

	// prepare returns the src dir and whether the existing tree was kept,
	// going by an untracked file left in it.
	prepare := func(want string) (string, bool) {
		t.Helper()
		var log strings.Builder
		srcDir, err := Prepare(projectDir, "x86_64", "alpine", unit, string(StatePin), nil, &log)
		if err != nil {
			t.Fatalf("Prepare: %v\n%s", err, log.String())
		}
		got, err := os.ReadFile(filepath.Join(srcDir, "main.c"))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Errorf("main.c = %q, want %q", got, want)
		}
		marker := filepath.Join(srcDir, "marker")
		_, err = os.Stat(marker)
		if werr := os.WriteFile(marker, nil, 0o644); werr != nil {
			t.Fatal(werr)
		}
		return srcDir, err == nil
	}
	expect := func(step, want string, wantKept bool) string {
		t.Helper()
		srcDir, kept := prepare(want)
		if kept != wantKept {
			t.Errorf("%s: tree kept = %v, want %v", step, kept, wantKept)
		}
		return srcDir
	}

	const one, two = "int main() { return 1; }\n", "int main() { return 2; }\n"
	expect("first prepare", original, false)
	expect("no patches, unchanged", original, true)

	writePatch(one)
	unit.Patches = []string{"fix.patch"}
	expect("patch added", one, false)
	expect("patch unchanged", one, true)

	writePatch(two)
	srcDir := expect("patch edited", two, false)

	// A checkout from before patches were recorded is prepared once more.
	run(t, srcDir, "git", "config", "--unset", patchesConfigKey)
	srcDir = expect("no record, patched", two, false)

	run(t, srcDir, "git", "config", "--unset", patchesConfigKey)
	unit.Patches = nil
	srcDir = expect("no record, patch removed", original, false)

	run(t, srcDir, "git", "config", "--unset", patchesConfigKey)
	expect("no record, never patched", original, true)

	// A missing patch file is an error, not a silent reuse.
	unit.Patches = []string{"missing.patch"}
	if _, err := Prepare(projectDir, "x86_64", "alpine", unit, string(StatePin), nil, &strings.Builder{}); err == nil {
		t.Error("Prepare with a missing patch file succeeded")
	}
}
