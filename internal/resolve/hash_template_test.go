package resolve

import (
	"os"
	"path/filepath"
	"testing"

	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// TestComputeAllHashes_TemplateVars confirms that a project-level value
// invalidates the units whose templates use it, and only those.
func TestComputeAllHashes_TemplateVars(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"os-release.tmpl": "VERSION={{.project_version}}\nBASE={{.base_version}}\n",
		"inittab.tmpl":    "{{.console}}::respawn:/sbin/getty\n",
		"plain.tmpl":      "name={{.name}}\n",
		"static.conf":     "project_version console\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	unit := func(name, kind, src string) *yoestar.Unit {
		return &yoestar.Unit{Environment: yoestar.AnyEnvironment, Name: name, Version: "1", Class: "unit", Tasks: []yoestar.Task{{
			Name: "build",
			Steps: []yoestar.Step{{Install: &yoestar.InstallStep{
				Kind: kind, Src: src, Dest: "$DESTDIR/etc/" + src, Mode: 0o644, BaseDir: dir,
			}}},
		}}}
	}
	compute := func(change func(*yoestar.Project)) map[string]string {
		t.Helper()
		proj := makeProject(map[string]*yoestar.Unit{
			"release": unit("release", "template", "os-release.tmpl"),
			"inittab": unit("inittab", "template", "inittab.tmpl"),
			"plain":   unit("plain", "template", "plain.tmpl"),
			"static":  unit("static", "file", "static.conf"),
		})
		proj.Name = "demo"
		proj.Version = "0.1.0"
		proj.Machines = map[string]*yoestar.Machine{
			"board": {Name: "board", Kernel: yoestar.KernelConfig{Cmdline: "console=ttyS0,115200"}},
		}
		proj.SyntheticModules = []*yoestar.SyntheticModule{{Environment: "alpine", Release: "v3.21"}}
		change(proj)
		dag, err := BuildDAG(proj, "")
		if err != nil {
			t.Fatalf("BuildDAG: %v", err)
		}
		hashes, err := ComputeAllHashes(dag, "arm64", "board", nil, "alpine")
		if err != nil {
			t.Fatalf("ComputeAllHashes: %v", err)
		}
		return hashes
	}

	base := compute(func(*yoestar.Project) {})
	for _, tc := range []struct {
		name    string
		change  func(*yoestar.Project)
		changed string // the one unit expected to rebuild
	}{
		{"project version", func(p *yoestar.Project) { p.Version = "0.1.1" }, "release"},
		{"base version", func(p *yoestar.Project) { p.SyntheticModules[0].Release = "v3.25" }, "release"},
		{"console", func(p *yoestar.Project) { p.Machines["board"].Kernel.Cmdline = "console=ttyAMA0" }, "inittab"},
		{"project name", func(p *yoestar.Project) { p.Name = "other" }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := compute(tc.change)
			for unit := range base {
				if changed := got[unit] != base[unit]; changed != (unit == tc.changed) {
					t.Errorf("unit %s: hash changed = %v, want %v", unit, changed, unit == tc.changed)
				}
			}
		})
	}
}
