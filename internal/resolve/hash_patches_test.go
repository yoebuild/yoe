package resolve

import (
	"os"
	"path/filepath"
	"testing"

	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// Editing a patch must change the unit's hash wherever the patch lives,
// including in a sibling unit's directory.
func TestUnitHash_PatchContents(t *testing.T) {
	for _, dir := range []string{"app", "sibling"} {
		t.Run(dir, func(t *testing.T) {
			root := t.TempDir()
			patch := filepath.Join(root, dir, "fix.patch")
			if err := os.MkdirAll(filepath.Dir(patch), 0o755); err != nil {
				t.Fatal(err)
			}
			unit := &yoestar.Unit{Environment: yoestar.AnyEnvironment, Name: "app", Version: "1", Class: "unit", DefinedIn: root,
				Patches: []string{dir + "/fix.patch"}}
			hash := func(content string) string {
				t.Helper()
				if err := os.WriteFile(patch, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
				return UnitHash(unit, "arm64", nil, "", "", nil)
			}
			one := hash("one")
			if hash("two") == one {
				t.Error("editing the patch did not change the hash")
			}
			if hash("one") != one {
				t.Error("the same patch contents gave a different hash")
			}
		})
	}
}
