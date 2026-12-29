package tui

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/progress"
	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/yoebuild/yoe/internal/device"
	"github.com/yoebuild/yoe/internal/source"
	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// writeMeta is a test helper that mirrors build.WriteMeta's on-disk
// layout without dragging the build package in for what we want to
// test (TUI's read side of the same file).
func writeMeta(t *testing.T, buildDir string, installedBytes int64) {
	t.Helper()
	if err := os.MkdirAll(buildDir, 0o755); err != nil {
		t.Fatalf("mkdir buildDir: %v", err)
	}
	data, _ := json.Marshal(map[string]any{
		"status":          "complete",
		"installed_bytes": installedBytes,
		"hash":            "deadbeef",
	})
	if err := os.WriteFile(filepath.Join(buildDir, "build.json"), data, 0o644); err != nil {
		t.Fatalf("write build.json: %v", err)
	}
}

func TestInstalledSize_ReadsMeta(t *testing.T) {
	dir := t.TempDir()
	writeMeta(t, dir, 12345)

	got := installedSize(dir)
	if got != 12345 {
		t.Fatalf("installedSize = %d, want 12345", got)
	}
}

func TestInstalledSize_Unbuilt_ReturnsZero(t *testing.T) {
	dir := t.TempDir()
	if got := installedSize(dir); got != 0 {
		t.Fatalf("installedSize = %d, want 0", got)
	}
}

// TestRenderQueryCompletions_Vertical confirms the completion list
// renders as a vertical column under the query bar (one candidate
// per line) rather than the previous horizontal "tab: a  b  c"
// blob at the bottom of the screen.
// TestUpdateSearch_CtrlU_ClearsInput verifies the readline-style
// kill-line shortcut wipes the query input back to empty in one
// keystroke.
func TestUpdateSearch_CtrlU_ClearsInput(t *testing.T) {
	m := model{
		queryEditing:     true,
		queryInput:       "in:base-image type:image status:failed",
		queryCompletions: []string{"in:", "module:"},
		proj: &yoestar.Project{
			Defaults:      yoestar.Defaults{Machine: "qemu-x86_64"},
			UnitsByModule: map[string]map[string]*yoestar.Unit{"": {}},
		},
	}
	updated, _ := m.updateSearch(tea.KeyMsg{Type: tea.KeyCtrlU})
	got := updated.(model)
	if got.queryInput != "" {
		t.Errorf("queryInput = %q, want empty after Ctrl+U", got.queryInput)
	}
	if got.queryCompletions != nil {
		t.Errorf("queryCompletions should be cleared, got %v", got.queryCompletions)
	}
}

func TestRenderQueryCompletions_Vertical(t *testing.T) {
	m := model{
		queryCompletions: []string{"openssh", "openssl"},
	}
	got := m.renderQueryCompletions()
	if !strings.Contains(got, "openssh") || !strings.Contains(got, "openssl") {
		t.Errorf("expected both candidates: %q", got)
	}
	// Each candidate should land on its own line.
	if strings.Count(got, "\n") < 2 {
		t.Errorf("expected one newline per candidate, got %q", got)
	}
}

func TestRenderQueryCompletions_TruncatesLongList(t *testing.T) {
	cands := make([]string, 20)
	for i := range cands {
		cands[i] = fmt.Sprintf("cand%02d", i)
	}
	m := model{queryCompletions: cands}
	got := m.renderQueryCompletions()
	if !strings.Contains(got, "more") {
		t.Errorf("expected '(N more)' truncation hint, got %q", got)
	}
}

func TestRenderQueryCompletions_EmptyReturnsNothing(t *testing.T) {
	m := model{}
	if got := m.renderQueryCompletions(); got != "" {
		t.Errorf("expected empty render for nil completions, got %q", got)
	}
}

// TestViewUnitsTab_CompletionsRenderUnderQueryLine verifies layout
// order: the completion candidates land between the Query line and
// the column header, not above the Query line nor at the bottom of
// the screen.
func TestViewModulesTab_RendersSyntheticModules(t *testing.T) {
	m := model{
		proj: &yoestar.Project{
			Defaults:      yoestar.Defaults{Machine: "qemu-x86_64", Image: "base-image"},
			UnitsByModule: map[string]map[string]*yoestar.Unit{"": {}},
			ResolvedModules: []yoestar.ResolvedModule{
				{Name: "module-core", URL: "https://example.com/core.git"},
			},
			SyntheticModules: []*yoestar.SyntheticModule{
				{
					Name:   "alpine.main",
					Parent: "alpine",
					Names:  func() []string { return []string{"musl", "openssh", "zlib"} },
					Lookup: func(string) (*yoestar.Unit, error) { return nil, nil },
				},
				{
					Name:   "alpine.community",
					Parent: "alpine",
					Names:  func() []string { return []string{"docker", "nginx"} },
					Lookup: func(string) (*yoestar.Unit, error) { return nil, nil },
				},
			},
		},
		width: 120, height: 40,
	}
	got := m.viewModulesTab()
	for _, want := range []string{"FEEDS", "alpine.main", "alpine.community", "feed", "alpine", "3", "2"} {
		if !strings.Contains(got, want) {
			t.Errorf("modules tab missing %q in:\n%s", want, got)
		}
	}
	// Should keep showing the real module too.
	if !strings.Contains(got, "module-core") {
		t.Errorf("modules tab dropped real module-core:\n%s", got)
	}
}

// TestViewModulesTab_FeedsDoNotPushTopOffScreen guards the bug where
// modulesViewportHeight() failed to account for the FEEDS section
// (rendered after the navigable rows), causing total output to exceed
// m.height and scroll the title/header off the top.
func TestViewModulesTab_FeedsDoNotPushTopOffScreen(t *testing.T) {
	mods := make([]yoestar.ResolvedModule, 0, 10)
	for i := range 10 {
		mods = append(mods, yoestar.ResolvedModule{
			Name: fmt.Sprintf("module-%02d", i),
			URL:  fmt.Sprintf("https://example.com/m%02d.git", i),
		})
	}
	m := model{
		proj: &yoestar.Project{
			Defaults:        yoestar.Defaults{Machine: "qemu-x86_64", Image: "base-image"},
			UnitsByModule:   map[string]map[string]*yoestar.Unit{"": {}},
			ResolvedModules: mods,
			SyntheticModules: []*yoestar.SyntheticModule{
				{Name: "alpine.main", Parent: "alpine",
					Names:  func() []string { return []string{"musl"} },
					Lookup: func(string) (*yoestar.Unit, error) { return nil, nil }},
				{Name: "alpine.community", Parent: "alpine",
					Names:  func() []string { return []string{"nginx"} },
					Lookup: func(string) (*yoestar.Unit, error) { return nil, nil }},
			},
		},
		width: 120, height: 30,
	}
	got := m.viewModulesTab()
	// Count newlines as a proxy for visual line count (lipgloss styles
	// don't add lines). Allow the rendered output to equal m.height but
	// never exceed it.
	lines := strings.Count(got, "\n")
	if lines > m.height {
		t.Fatalf("viewModulesTab produced %d lines but m.height=%d — content overflows and the top scrolls off:\n%s",
			lines, m.height, got)
	}
}

// TestUnitFromFeed checks the synthetic-module detection: units
// registered by a SyntheticModule are flagged, units defined by a
// regular module (or the project root) are not.
func TestUnitFromFeed(t *testing.T) {
	m := model{
		proj: &yoestar.Project{
			UnitsByModule: map[string]map[string]*yoestar.Unit{"": {
				"musl":     {Environment: yoestar.AnyEnvironment, Name: "musl", Module: "alpine.main"},
				"hello":    {Environment: yoestar.AnyEnvironment, Name: "hello", Module: "module-core", DefinedIn: "/tmp/module-core"},
				"rootunit": {Environment: yoestar.AnyEnvironment, Name: "rootunit"},
			}},
			SyntheticModules: []*yoestar.SyntheticModule{
				{Name: "alpine.main", Parent: "alpine"},
			},
		},
	}
	if !m.unitFromFeed(ak("musl")) {
		t.Errorf("musl came from alpine.main feed but unitFromFeed returned false")
	}
	if m.unitFromFeed(ak("hello")) {
		t.Errorf("hello came from regular module-core but unitFromFeed returned true")
	}
	if m.unitFromFeed(ak("rootunit")) {
		t.Errorf("rootunit has no Module but unitFromFeed returned true")
	}
	if m.unitFromFeed(ak("nonexistent")) {
		t.Errorf("nonexistent name unitFromFeed returned true")
	}
}

// TestViewUnitsTab_HelpBarOmitsEditForFeedUnits checks that the
// "e edit" shortcut is dropped from the units-tab help bar when the
// cursor is on a feed-materialized unit (no .star file to open).
func TestViewUnitsTab_HelpBarOmitsEditForFeedUnits(t *testing.T) {
	m := model{
		proj: &yoestar.Project{
			Defaults: yoestar.Defaults{Machine: "qemu-x86_64", Image: "base-image"},
			UnitsByModule: map[string]map[string]*yoestar.Unit{"": {
				"musl":  {Environment: yoestar.AnyEnvironment, Name: "musl", Class: "unit", Module: "alpine.main"},
				"hello": {Environment: yoestar.AnyEnvironment, Name: "hello", Class: "unit", Module: "module-core", DefinedIn: "/tmp/module-core"},
			}},
			SyntheticModules: []*yoestar.SyntheticModule{
				{Name: "alpine.main", Parent: "alpine"},
			},
		},
		rows:    []yoestar.UnitKey{ak("musl"), ak("hello")},
		visible: []int{0, 1},
		width:   120, height: 30,
	}

	// Cursor on a regular unit — edit must appear.
	m.cursor = 1
	got := m.viewUnitsTab()
	if !strings.Contains(got, "edit") {
		t.Errorf("regular unit help bar missing 'edit':\n%s", got)
	}

	// Cursor on a feed unit — edit must NOT appear.
	m.cursor = 0
	got = m.viewUnitsTab()
	// The help bar renders "<key> <label>" pairs; look for the label.
	// "edit" appears nowhere else in the rendered output for this fixture.
	if strings.Contains(got, "edit") {
		t.Errorf("feed unit help bar still advertises 'edit':\n%s", got)
	}
}

func TestViewUnitsTab_CompletionsRenderUnderQueryLine(t *testing.T) {
	m := model{
		proj: &yoestar.Project{
			Defaults:      yoestar.Defaults{Machine: "qemu-x86_64", Image: "base-image"},
			UnitsByModule: map[string]map[string]*yoestar.Unit{"": {}},
		},
		queryEditing:     true,
		queryInput:       "o",
		queryCompletions: []string{"openrc", "openssh", "openssl"},
		width:            120, height: 40,
	}
	got := m.viewUnitsTab()
	queryIdx := strings.Index(got, "Query:")
	candIdx := strings.Index(got, "openrc")
	colIdx := strings.Index(got, "NAME")
	if queryIdx < 0 || candIdx < 0 || colIdx < 0 {
		t.Fatalf("missing landmark — Query=%d candidate=%d NAME=%d\n%s", queryIdx, candIdx, colIdx, got)
	}
	if !(queryIdx < candIdx && candIdx < colIdx) {
		t.Errorf("expected order Query → candidate → NAME header, got positions %d %d %d:\n%s",
			queryIdx, candIdx, colIdx, got)
	}
}

func TestRefreshUnitSize_PicksUpFreshlyWrittenMeta(t *testing.T) {
	projDir := t.TempDir()
	// build/<distro>/foo.x86_64/build.json per R14a.
	buildDir := filepath.Join(projDir, "build", "alpine", "foo.x86_64")
	writeMeta(t, buildDir, 4096)

	m := &model{
		projectDir: projDir,
		arch:       "x86_64",
		distro:     "alpine",
		proj: &yoestar.Project{
			Defaults: yoestar.Defaults{Machine: "qemu-x86_64"},
			UnitsByModule: map[string]map[string]*yoestar.Unit{"": {
				"foo": {Environment: yoestar.AnyEnvironment, Name: "foo", Class: "unit"},
			}},
		},
	}
	if m.unitSize[ak("foo")] != 0 {
		t.Fatalf("expected empty initial size, got %d", m.unitSize[ak("foo")])
	}

	m.refreshUnitSize(ak("foo"))
	if m.unitSize[ak("foo")] != 4096 {
		t.Fatalf("after refresh: unitSize[foo] = %d, want 4096", m.unitSize[ak("foo")])
	}
}

func TestRefreshUnitSize_UnknownUnit_NoOp(t *testing.T) {
	m := &model{
		projectDir: t.TempDir(),
		arch:       "x86_64",
		distro:     "alpine",
		proj: &yoestar.Project{
			Defaults:      yoestar.Defaults{Machine: "qemu-x86_64"},
			UnitsByModule: map[string]map[string]*yoestar.Unit{"": {}},
		},
	}
	// Should not panic, should not allocate spurious entries.
	m.refreshUnitSize(ak("does-not-exist"))
	if _, ok := m.unitSize[ak("does-not-exist")]; ok {
		t.Fatalf("refreshUnitSize created entry for unknown unit")
	}
}

// writeMetaWithSourceState mirrors writeMeta but sets the source_state
// field used by the SRC column.
func writeMetaWithSourceState(t *testing.T, buildDir, state, describe string) {
	t.Helper()
	if err := os.MkdirAll(buildDir, 0o755); err != nil {
		t.Fatalf("mkdir buildDir: %v", err)
	}
	data, _ := json.Marshal(map[string]any{
		"status":          "complete",
		"installed_bytes": 0,
		"hash":            "deadbeef",
		"source_state":    state,
		"source_describe": describe,
	})
	if err := os.WriteFile(filepath.Join(buildDir, "build.json"), data, 0o644); err != nil {
		t.Fatalf("write build.json: %v", err)
	}
}

func TestSrcStateToken_AllStates(t *testing.T) {
	cases := []struct {
		state source.State
		want  string
	}{
		{source.StateEmpty, ""},
		{source.StatePin, "pin"},
		{source.StateDev, "dev"},
		{source.StateDevMod, "dev-mod"},
		{source.StateDevDirty, "dev-dirty"},
		{source.StateLocal, "local"},
	}
	for _, c := range cases {
		if got := srcStateToken(c.state); got != c.want {
			t.Errorf("srcStateToken(%q) = %q, want %q", c.state, got, c.want)
		}
	}
}

func TestUnitSourceState_ReadsBuildMeta(t *testing.T) {
	projDir := t.TempDir()
	buildDir := filepath.Join(projDir, "build", "alpine", "foo.x86_64")
	writeMetaWithSourceState(t, buildDir, "dev-mod", "v1.0-3-gabc1234")

	m := model{
		projectDir: projDir,
		arch:       "x86_64",
		distro:     "alpine",
		proj: &yoestar.Project{
			Defaults: yoestar.Defaults{Machine: "qemu-x86_64"},
			UnitsByModule: map[string]map[string]*yoestar.Unit{"": {
				"foo": {Environment: yoestar.AnyEnvironment, Name: "foo", Class: "unit"},
			}},
		},
		unitSrcStates: map[yoestar.UnitKey]source.State{},
	}
	if got := m.unitSourceState(ak("foo")); got != source.StateDevMod {
		t.Errorf("unitSourceState = %q, want dev-mod", got)
	}
	// Subsequent call should hit cache (same answer).
	if got := m.unitSourceState(ak("foo")); got != source.StateDevMod {
		t.Errorf("cached call returned %q, want dev-mod", got)
	}
}

func TestUnitSourceState_NoBuildMeta_ReturnsEmpty(t *testing.T) {
	m := model{
		projectDir: t.TempDir(),
		arch:       "x86_64",
		distro:     "alpine",
		proj: &yoestar.Project{
			Defaults: yoestar.Defaults{Machine: "qemu-x86_64"},
			UnitsByModule: map[string]map[string]*yoestar.Unit{"": {
				"foo": {Environment: yoestar.AnyEnvironment, Name: "foo", Class: "unit"},
			}},
		},
		unitSrcStates: map[yoestar.UnitKey]source.State{},
	}
	if got := m.unitSourceState(ak("foo")); got != source.StateEmpty {
		t.Errorf("unitSourceState = %q, want empty", got)
	}
}

func TestRenderSrcCell_DevMod_RendersYellow(t *testing.T) {
	projDir := t.TempDir()
	buildDir := filepath.Join(projDir, "build", "alpine", "foo.x86_64")
	writeMetaWithSourceState(t, buildDir, "dev-mod", "")
	m := model{
		projectDir: projDir,
		arch:       "x86_64",
		distro:     "alpine",
		proj: &yoestar.Project{
			Defaults: yoestar.Defaults{Machine: "qemu-x86_64"},
			UnitsByModule: map[string]map[string]*yoestar.Unit{"": {
				"foo": {Environment: yoestar.AnyEnvironment, Name: "foo", Class: "unit"},
			}},
		},
		unitSrcStates: map[yoestar.UnitKey]source.State{},
	}
	got := m.renderSrcCell(ak("foo"))
	if !strings.Contains(got, "dev-mod") {
		t.Errorf("expected token in cell, got %q", got)
	}
	// Width is fixed at 9 cells (matches the SRC column width); the
	// padded form is `"dev-mod  "` (7 char token + 2 spaces). Lipgloss
	// may or may not wrap it in SGR escapes depending on the test
	// environment's terminal profile, so assert layout, not styling.
	if !strings.Contains(got, "dev-mod  ") {
		t.Errorf("expected token padded to width 9, got %q", got)
	}
}

func TestRenderSrcCell_Image_RendersBlank(t *testing.T) {
	m := model{
		projectDir: t.TempDir(),
		arch:       "x86_64",
		distro:     "alpine",
		proj: &yoestar.Project{
			Defaults: yoestar.Defaults{Machine: "qemu-x86_64"},
			UnitsByModule: map[string]map[string]*yoestar.Unit{"": {
				"my-img": {Environment: yoestar.AnyEnvironment, Name: "my-img", Class: "image"},
			}},
		},
		unitSrcStates: map[yoestar.UnitKey]source.State{},
	}
	got := m.renderSrcCell(ak("my-img"))
	// Should be 9 spaces, no SGR escapes.
	if strings.TrimSpace(got) != "" {
		t.Errorf("image SRC cell should be blank, got %q", got)
	}
	if strings.Contains(got, "\x1b[") {
		t.Errorf("image SRC cell should carry no styling, got %q", got)
	}
}

func TestModuleSourceState_LocalAlwaysReturnsLocal(t *testing.T) {
	m := model{moduleSrcStates: map[string]source.State{}}
	rm := yoestar.ResolvedModule{Name: "foo", Local: "../foo"}
	if got := m.moduleSourceState(rm); got != source.StateLocal {
		t.Errorf("moduleSourceState = %q, want local", got)
	}
}

func TestModuleSourceState_ReadsStateFile(t *testing.T) {
	dir := t.TempDir()
	// .yoe-state.json with "dev" state.
	data, _ := json.Marshal(map[string]string{"state": "dev"})
	if err := os.WriteFile(filepath.Join(dir, ".yoe-state.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	m := model{moduleSrcStates: map[string]source.State{}}
	rm := yoestar.ResolvedModule{Name: "foo", Dir: dir, CloneDir: dir}
	if got := m.moduleSourceState(rm); got != source.StateDev {
		t.Errorf("moduleSourceState = %q, want dev", got)
	}
}

func TestDetailSourceLine_ImageReturnsEmpty(t *testing.T) {
	m := model{
		projectDir: t.TempDir(),
		arch:       "x86_64",
		distro:     "alpine",
		detailUnit: ak("my-img"),
		proj: &yoestar.Project{
			Defaults: yoestar.Defaults{Machine: "qemu-x86_64"},
			UnitsByModule: map[string]map[string]*yoestar.Unit{"": {
				"my-img": {Environment: yoestar.AnyEnvironment, Name: "my-img", Class: "image"},
			}},
		},
		unitSrcStates: map[yoestar.UnitKey]source.State{},
	}
	if got := m.detailSourceLine(); got != "" {
		t.Errorf("image detail SOURCE line should be empty, got %q", got)
	}
}

func TestDetailSourceLine_DevModSurfacesDescribe(t *testing.T) {
	projDir := t.TempDir()
	buildDir := filepath.Join(projDir, "build", "alpine", "foo.x86_64")
	writeMetaWithSourceState(t, buildDir, "dev-mod", "v3.4.1-3-gabc1234")
	m := model{
		projectDir: projDir,
		arch:       "x86_64",
		distro:     "alpine",
		detailUnit: ak("foo"),
		proj: &yoestar.Project{
			Defaults: yoestar.Defaults{Machine: "qemu-x86_64"},
			UnitsByModule: map[string]map[string]*yoestar.Unit{"": {
				"foo": {Environment: yoestar.AnyEnvironment, Name: "foo", Class: "unit", Source: "https://example.com/foo.git"},
			}},
		},
		unitSrcStates: map[yoestar.UnitKey]source.State{},
	}
	got := m.detailSourceLine()
	// Plain-text view of the rendered line — strip ANSI escapes.
	// Don't actually need to fully parse them, just check substrings
	// pass through.
	if !strings.Contains(got, "SOURCE") {
		t.Errorf("missing SOURCE label: %q", got)
	}
	if !strings.Contains(got, "dev-mod") {
		t.Errorf("missing dev-mod token: %q", got)
	}
	if !strings.Contains(got, "v3.4.1-3-gabc1234") {
		t.Errorf("missing source_describe: %q", got)
	}
}

func TestDetailSourceLine_BranchTrackingHint(t *testing.T) {
	projDir := t.TempDir()
	buildDir := filepath.Join(projDir, "build", "alpine", "foo.x86_64")
	srcDir := filepath.Join(buildDir, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Set up a git repo with a pin tag and two commits past it on main.
	gitRun := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = srcDir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	gitRun("init", "-q", "-b", "main")
	gitRun("config", "user.email", "test@test.com")
	gitRun("config", "user.name", "Test")
	os.WriteFile(filepath.Join(srcDir, "a.c"), []byte("a\n"), 0o644)
	gitRun("add", "-A")
	gitRun("commit", "-q", "-m", "v1")
	gitRun("tag", "v1.36.1")
	os.WriteFile(filepath.Join(srcDir, "b.c"), []byte("b\n"), 0o644)
	gitRun("add", "-A")
	gitRun("commit", "-q", "-m", "advance 1")
	os.WriteFile(filepath.Join(srcDir, "c.c"), []byte("c\n"), 0o644)
	gitRun("add", "-A")
	gitRun("commit", "-q", "-m", "advance 2")

	writeMetaWithSourceState(t, buildDir, "dev", "")
	m := model{
		projectDir: projDir,
		arch:       "x86_64",
		distro:     "alpine",
		detailUnit: ak("foo"),
		proj: &yoestar.Project{
			Defaults: yoestar.Defaults{Machine: "qemu-x86_64"},
			UnitsByModule: map[string]map[string]*yoestar.Unit{"": {
				"foo": {Environment: yoestar.AnyEnvironment, Name: "foo", Class: "unit", Source: "https://example.com/foo.git", Tag: "v1.36.1", Branch: "main"},
			}},
		},
		unitSrcStates: map[yoestar.UnitKey]source.State{},
	}
	got := m.detailSourceLine()
	if !strings.Contains(got, "tracking origin/main") {
		t.Errorf("missing branch tracking hint: %q", got)
	}
	if !strings.Contains(got, "2 commits past v1.36.1") {
		t.Errorf("missing commits-past-pin hint: %q", got)
	}
}

func TestDetailSourceLine_PinShowsTag(t *testing.T) {
	projDir := t.TempDir()
	buildDir := filepath.Join(projDir, "build", "alpine", "foo.x86_64")
	writeMetaWithSourceState(t, buildDir, "pin", "")
	m := model{
		projectDir: projDir,
		arch:       "x86_64",
		distro:     "alpine",
		detailUnit: ak("foo"),
		proj: &yoestar.Project{
			Defaults: yoestar.Defaults{Machine: "qemu-x86_64"},
			UnitsByModule: map[string]map[string]*yoestar.Unit{"": {
				"foo": {Environment: yoestar.AnyEnvironment, Name: "foo", Class: "unit", Source: "https://example.com/foo.git", Tag: "v1.36.1"},
			}},
		},
		unitSrcStates: map[yoestar.UnitKey]source.State{},
	}
	got := m.detailSourceLine()
	if !strings.Contains(got, "pin") {
		t.Errorf("missing pin token: %q", got)
	}
	if !strings.Contains(got, "pinned at v1.36.1") {
		t.Errorf("missing pin tag hint: %q", got)
	}
}

func TestRenderSrcCell_Pin_RendersPin(t *testing.T) {
	m := newModelWithUnit(t, t.TempDir(), "foo", source.StatePin)
	cell := m.renderSrcCell(ak("foo"))
	if !strings.Contains(cell, "pin") {
		t.Errorf("pin unit should render 'pin' in SRC column, got %q", cell)
	}
}

func TestRenderSrcCell_Empty_RendersBlank(t *testing.T) {
	m := newModelWithUnit(t, t.TempDir(), "foo", source.StateEmpty)
	cell := m.renderSrcCell(ak("foo"))
	// Blank cell is padded to width 9 of spaces; "pin" should not appear.
	if strings.Contains(cell, "pin") {
		t.Errorf("unbuilt unit should render blank, got %q", cell)
	}
}

// helper: build a model with one pinned unit and the source-state cache wired up.
func newModelWithUnit(t *testing.T, projDir, unitName string, state source.State) model {
	t.Helper()
	m := model{
		projectDir: projDir,
		arch:       "x86_64",
		distro:     "alpine",
		proj: &yoestar.Project{
			Defaults: yoestar.Defaults{Machine: "qemu-x86_64"},
			UnitsByModule: map[string]map[string]*yoestar.Unit{"": {
				unitName: {Environment: yoestar.AnyEnvironment, Name: unitName, Class: "unit", Source: "https://example.com/" + unitName + ".git"},
			}},
		},
		unitSrcStates:   map[yoestar.UnitKey]source.State{ak(unitName): state},
		moduleSrcStates: map[string]source.State{},
		view:            viewDetail,
	}
	return m
}

func TestOpenSourcePromptForUnit_Pin_OpensSSHHTTPSPicker(t *testing.T) {
	m := newModelWithUnit(t, t.TempDir(), "foo", source.StatePin)
	updated, _ := m.openSourcePromptForUnit(ak("foo"))
	got, ok := updated.(model)
	if !ok {
		t.Fatalf("expected model, got %T", updated)
	}
	if got.view != viewSourcePrompt {
		t.Errorf("view = %v, want viewSourcePrompt", got.view)
	}
	if got.sourcePrompt == nil {
		t.Fatal("expected sourcePrompt to be set")
	}
	if got.sourcePrompt.kind != promptSSHHTTPS {
		t.Errorf("kind = %v, want promptSSHHTTPS", got.sourcePrompt.kind)
	}
	// Three options: HTTPS, SSH, cancel.
	if len(got.sourcePrompt.options) != 3 {
		t.Errorf("options = %d, want 3", len(got.sourcePrompt.options))
	}
}

func TestOpenSourcePromptForUnit_DevDirty_OpensDiscardConfirm(t *testing.T) {
	m := newModelWithUnit(t, t.TempDir(), "foo", source.StateDevDirty)
	updated, _ := m.openSourcePromptForUnit(ak("foo"))
	got := updated.(model)
	if got.sourcePrompt == nil || got.sourcePrompt.kind != promptDiscardDev {
		t.Fatalf("expected discard-confirm prompt, got %+v", got.sourcePrompt)
	}
}

func TestOpenSourcePromptForUnit_Image_NoOpsWithMessage(t *testing.T) {
	m := model{
		projectDir: t.TempDir(),
		arch:       "x86_64",
		distro:     "alpine",
		proj: &yoestar.Project{
			Defaults: yoestar.Defaults{Machine: "qemu-x86_64"},
			UnitsByModule: map[string]map[string]*yoestar.Unit{"": {
				"my-img": {Environment: yoestar.AnyEnvironment, Name: "my-img", Class: "image"},
			}},
		},
		unitSrcStates:   map[yoestar.UnitKey]source.State{},
		moduleSrcStates: map[string]source.State{},
	}
	updated, _ := m.openSourcePromptForUnit(ak("my-img"))
	got := updated.(model)
	if got.sourcePrompt != nil {
		t.Errorf("image unit should not open a prompt")
	}
	if got.message == "" {
		t.Errorf("expected an explanatory message")
	}
}

func TestOpenPromotePrompt_PinHasHint(t *testing.T) {
	m := newModelWithUnit(t, t.TempDir(), "foo", source.StatePin)
	updated, _ := m.openPromotePrompt(ak("foo"))
	got := updated.(model)
	if got.sourcePrompt != nil {
		t.Errorf("promote should be a no-op outside dev-mod, got prompt")
	}
	if got.message == "" {
		t.Errorf("expected a hint message about state")
	}
}

func TestSourcePromptCursor_SkipsDisabled(t *testing.T) {
	m := model{
		sourcePrompt: &sourcePrompt{
			options: []sourcePromptOption{
				{label: "tag", value: "tag", disabled: true},
				{label: "hash", value: "hash"},
				{label: "branch", value: "branch", disabled: true},
				{label: "cancel", value: "cancel"},
			},
			cursor: 1, // start on hash
		},
	}
	m.moveSourcePromptCursor(1)
	// Should skip "branch" (disabled) and land on "cancel".
	if m.sourcePrompt.cursor != 3 {
		t.Errorf("cursor = %d, want 3", m.sourcePrompt.cursor)
	}
	m.moveSourcePromptCursor(1)
	// Wraps past the end, skips disabled "tag", lands on "hash" again.
	if m.sourcePrompt.cursor != 1 {
		t.Errorf("cursor wrap = %d, want 1", m.sourcePrompt.cursor)
	}
}

func TestApplySourcePromptChoice_Cancel_RestoresPrevView(t *testing.T) {
	m := model{
		view: viewSourcePrompt,
		sourcePrompt: &sourcePrompt{
			kind:     promptSSHHTTPS,
			prevView: viewDetail,
			options: []sourcePromptOption{
				{label: "cancel", value: "cancel"},
			},
		},
	}
	updated, _ := m.applySourcePromptChoice("cancel")
	got := updated.(model)
	if got.sourcePrompt != nil {
		t.Errorf("prompt should be cleared")
	}
	if got.view != viewDetail {
		t.Errorf("view should restore to viewDetail, got %v", got.view)
	}
}

func TestUpdateSourcePrompt_Esc_RestoresPrevView(t *testing.T) {
	m := model{
		view: viewSourcePrompt,
		sourcePrompt: &sourcePrompt{
			prevView: viewUnits,
			options: []sourcePromptOption{
				{label: "https", value: "https"},
				{label: "ssh", value: "ssh"},
			},
		},
	}
	updated, _ := m.updateSourcePrompt(tea.KeyMsg{Type: tea.KeyEsc})
	got := updated.(model)
	if got.view != viewUnits {
		t.Errorf("esc should restore viewUnits, got %v", got.view)
	}
	if got.sourcePrompt != nil {
		t.Errorf("prompt should be cleared after esc")
	}
}

// TestApplySourcePromptChoice_SSHOpensDepthStage verifies the
// two-stage flow: picking https/ssh in stage 1 doesn't fire the
// toggle, it opens the fetch-depth picker as stage 2.
func TestSchemePromptOptions_FromHTTPSRemote(t *testing.T) {
	opts := schemePromptOptions("https://github.com/openssl/openssl.git")
	if len(opts) != 3 {
		t.Fatalf("expected 3 options, got %d", len(opts))
	}
	if !strings.Contains(opts[0].desc, "https://github.com/openssl/openssl.git") {
		t.Errorf("HTTPS desc missing URL: %q", opts[0].desc)
	}
	if !strings.Contains(opts[0].desc, "(current)") {
		t.Errorf("HTTPS should be marked current: %q", opts[0].desc)
	}
	if !strings.Contains(opts[1].desc, "git@github.com:openssl/openssl.git") {
		t.Errorf("SSH desc missing rewritten URL: %q", opts[1].desc)
	}
	if opts[0].disabled || opts[1].disabled {
		t.Errorf("both schemes should be available: %+v", opts[:2])
	}
}

// A clone whose origin is already SSH — the state a module lands in
// after a dev → pin → dev cycle. Each option must name its own scheme's
// URL rather than describing the SSH remote as the HTTPS one.
func TestSchemePromptOptions_FromSSHRemote(t *testing.T) {
	opts := schemePromptOptions("git@github.com:yoebuild/module-alpine.git")
	if !strings.Contains(opts[0].desc, "https://github.com/yoebuild/module-alpine.git") {
		t.Errorf("HTTPS desc should show the https URL, got %q", opts[0].desc)
	}
	if strings.Contains(opts[0].desc, "git@") {
		t.Errorf("HTTPS desc should not show an SSH URL: %q", opts[0].desc)
	}
	if !strings.Contains(opts[1].desc, "git@github.com:yoebuild/module-alpine.git") {
		t.Errorf("SSH desc missing URL: %q", opts[1].desc)
	}
	if !strings.Contains(opts[1].desc, "(current)") {
		t.Errorf("SSH should be marked current: %q", opts[1].desc)
	}
	if opts[0].disabled || opts[1].disabled {
		t.Errorf("both schemes should be available from an SSH remote: %+v", opts[:2])
	}
}

func TestSchemePromptOptions_DisablesUnmappable(t *testing.T) {
	// http:// (not https) — neither rewrite applies.
	opts := schemePromptOptions("http://example.com/foo.git")
	if !opts[1].disabled {
		t.Errorf("SSH should be disabled for non-https URL, got %+v", opts[1])
	}
}

func TestApplySourcePromptChoice_SSHOpensDepthStage(t *testing.T) {
	m := model{
		view: viewSourcePrompt,
		sourcePrompt: &sourcePrompt{
			kind:     promptSSHHTTPS,
			ref:      unitRef(ak("foo")),
			prevView: viewDetail,
			options:  []sourcePromptOption{{label: "ssh", value: "ssh"}},
		},
	}
	updated, _ := m.applySourcePromptChoice("ssh")
	got := updated.(model)
	if got.sourcePrompt == nil {
		t.Fatal("expected stage-2 prompt to be open")
	}
	if got.sourcePrompt.kind != promptHistoryDepth {
		t.Errorf("kind = %v, want promptHistoryDepth", got.sourcePrompt.kind)
	}
	if !got.sourcePrompt.chosenSSH {
		t.Errorf("chosenSSH = false, want true (carried from stage 1)")
	}
	// Stage 2's options should include all/depth=N/since/cancel.
	labels := make([]string, 0, len(got.sourcePrompt.options))
	for _, o := range got.sourcePrompt.options {
		labels = append(labels, o.label)
	}
	if !strings.Contains(strings.Join(labels, " "), "all") {
		t.Errorf("expected an 'all' option, got %v", labels)
	}
}

func TestDepthOptionToFetch(t *testing.T) {
	cases := []struct {
		in   string
		want depthFetchSpec
	}{
		{"all", depthFetchSpec{}},
		{"depth=1000", depthFetchSpec{FetchDepth: 1000}},
		{"depth=100", depthFetchSpec{FetchDepth: 100}},
		{"unknown", depthFetchSpec{}},
	}
	for _, c := range cases {
		got := depthOptionToFetch(c.in)
		if got != c.want {
			t.Errorf("depthOptionToFetch(%q) = %+v, want %+v", c.in, got, c.want)
		}
	}
}

func TestDepthLabel_HumanForms(t *testing.T) {
	if got := depthLabel(depthFetchSpec{}); !strings.Contains(got, "full") {
		t.Errorf("zero spec should mention full history, got %q", got)
	}
	if got := depthLabel(depthFetchSpec{FetchDepth: 100}); !strings.Contains(got, "100") {
		t.Errorf("depth label should include the count, got %q", got)
	}
}

func TestRunDevToUpstream_ParksInProgressView(t *testing.T) {
	m := newModelWithUnit(t, t.TempDir(), "foo", source.StatePin)
	updated, cmd := m.runDevToUpstream(ak("foo"), false, depthFetchSpec{})
	got := updated.(model)
	if got.view != viewSourceProgress {
		t.Errorf("view = %v, want viewSourceProgress", got.view)
	}
	if got.sourceOp == nil {
		t.Fatal("expected sourceOp to be set")
	}
	if got.sourceOp.ref != unitRef(ak("foo")) {
		t.Errorf("op target/name = (%v, %s), want (unit, foo)",
			got.sourceOp.ref.target, got.sourceOp.ref.unit)
	}
	if !strings.Contains(got.sourceOp.label, "Fetching") {
		t.Errorf("label should mention fetching, got %q", got.sourceOp.label)
	}
	if cmd == nil {
		t.Fatal("expected a tea.Cmd to dispatch the goroutine work")
	}
}

func TestSourceOpDoneMsg_Success_RestoresPrevView(t *testing.T) {
	m := model{
		view: viewSourceProgress,
		sourceOp: &sourceOp{
			ref:      unitRef(ak("foo")),
			prevView: viewDetail,
		},
		unitSrcStates: map[yoestar.UnitKey]source.State{ak("foo"): source.StatePin},
	}
	updated, _ := m.Update(sourceOpDoneMsg{
		ref:        unitRef(ak("foo")),
		successMsg: "foo switched to dev mode",
	})
	got := updated.(model)
	if got.view != viewDetail {
		t.Errorf("view = %v, want viewDetail", got.view)
	}
	if got.sourceOp != nil {
		t.Errorf("sourceOp should be cleared after done")
	}
	if got.message != "foo switched to dev mode" {
		t.Errorf("message = %q, want success message", got.message)
	}
	if _, cached := got.unitSrcStates[ak("foo")]; cached {
		t.Errorf("unit cache entry should be invalidated after success")
	}
}

func TestSourceOpDoneMsg_Error_SurfacesError(t *testing.T) {
	m := model{
		view: viewSourceProgress,
		sourceOp: &sourceOp{
			ref:      unitRef(ak("foo")),
			prevView: viewDetail,
		},
	}
	updated, _ := m.Update(sourceOpDoneMsg{
		ref: unitRef(ak("foo")),
		err: fmt.Errorf("dev mode failed: network timeout"),
	})
	got := updated.(model)
	if got.view != viewDetail {
		t.Errorf("view = %v, want viewDetail (restore on error)", got.view)
	}
	if !strings.Contains(got.message, "network timeout") {
		t.Errorf("error message should be in status, got %q", got.message)
	}
}

func TestViewSourceProgress_RendersLabelAndSpinner(t *testing.T) {
	m := model{
		view: viewSourceProgress,
		sourceOp: &sourceOp{
			label:    "Fetching upstream history for foo",
			spinner:  spinner.New(),
			prevView: viewDetail,
		},
	}
	got := m.viewSourceProgress()
	if !strings.Contains(got, "Working") {
		t.Errorf("expected Working header: %q", got)
	}
	if !strings.Contains(got, "Fetching upstream history for foo") {
		t.Errorf("expected label: %q", got)
	}
}

func TestViewSourcePrompt_RendersHeaderAndOptions(t *testing.T) {
	m := model{
		view: viewSourcePrompt,
		sourcePrompt: &sourcePrompt{
			kind:   promptSSHHTTPS,
			header: "Switch foo to dev mode?",
			options: []sourcePromptOption{
				{label: "HTTPS", desc: "use https://", value: "https"},
				{label: "SSH", desc: "use git@", value: "ssh"},
				{label: "cancel", value: "cancel"},
			},
			cursor: 0,
		},
	}
	got := m.viewSourcePrompt()
	if !strings.Contains(got, "Switch foo to dev mode?") {
		t.Errorf("header missing: %q", got)
	}
	if !strings.Contains(got, "HTTPS") || !strings.Contains(got, "SSH") {
		t.Errorf("options missing: %q", got)
	}
	if !strings.Contains(got, "cancel") {
		t.Errorf("cancel option missing: %q", got)
	}
}

// TestRefreshDetailFiles_WalksDestdir verifies the Files tab walker:
// directories are skipped, regular files are listed with their byte
// size, and symlinks are flagged so the renderer can dim them.
func TestRefreshDetailFiles_WalksDestdir(t *testing.T) {
	projDir := t.TempDir()
	// build/<distro>/foo.x86_64/destdir/... per R14a.
	destDir := filepath.Join(projDir, "build", "alpine", "foo.x86_64", "destdir")
	if err := os.MkdirAll(filepath.Join(destDir, "usr", "bin"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(destDir, "usr", "lib"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(destDir, "usr", "bin", "foo"), make([]byte, 200), 0o755); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.WriteFile(filepath.Join(destDir, "usr", "lib", "libfoo.so.1"), make([]byte, 5000), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.Symlink("libfoo.so.1", filepath.Join(destDir, "usr", "lib", "libfoo.so")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	m := &model{
		projectDir: projDir,
		arch:       "x86_64",
		distro:     "alpine",
		detailUnit: ak("foo"),
		proj: &yoestar.Project{
			Defaults: yoestar.Defaults{Machine: "qemu-x86_64"},
			UnitsByModule: map[string]map[string]*yoestar.Unit{"": {
				"foo": {Environment: yoestar.AnyEnvironment, Name: "foo", Class: "unit"},
			}},
		},
	}
	m.refreshDetailFiles()

	if len(m.detailFiles) != 3 {
		t.Fatalf("got %d files, want 3: %+v", len(m.detailFiles), m.detailFiles)
	}
	// Default sort is by name ascending.
	want := []string{"/usr/bin/foo", "/usr/lib/libfoo.so", "/usr/lib/libfoo.so.1"}
	for i, w := range want {
		if m.detailFiles[i].Path != w {
			t.Fatalf("files[%d] = %q, want %q", i, m.detailFiles[i].Path, w)
		}
	}
	// Symlink flagged.
	if !m.detailFiles[1].Link {
		t.Fatalf("expected /usr/lib/libfoo.so to be flagged Link")
	}
	if m.detailFiles[0].Link || m.detailFiles[2].Link {
		t.Fatalf("regular files should not be flagged Link")
	}
	if m.detailFiles[0].Size != 200 || m.detailFiles[2].Size != 5000 {
		t.Fatalf("unexpected sizes: %d, %d", m.detailFiles[0].Size, m.detailFiles[2].Size)
	}

	// Sort by size descending — biggest first, ties broken by name.
	m.detailFilesSortCol = filesSortBySize
	m.detailFilesSortDesc = true
	m.sortDetailFiles()
	if m.detailFiles[0].Path != "/usr/lib/libfoo.so.1" {
		t.Fatalf("size-desc top = %q, want /usr/lib/libfoo.so.1", m.detailFiles[0].Path)
	}
	if m.detailFiles[len(m.detailFiles)-1].Path == "/usr/lib/libfoo.so.1" {
		t.Fatalf("size-desc should not put libfoo.so.1 last")
	}
}

// TestRefreshDetailFiles_ImageWalksRootfs verifies that the Files tab
// for an image unit walks destdir/rootfs/ rather than destdir/, so the
// listing matches the units-page SIZE column (BuildMeta.InstalledBytes,
// which is also DirSize(destdir/rootfs)). Walking destdir/ would
// include the assembled <name>.img artifact, whose apparent size is
// the partition size and would dominate the listing.
func TestRefreshDetailFiles_ImageWalksRootfs(t *testing.T) {
	projDir := t.TempDir()
	destDir := filepath.Join(projDir, "build", "alpine", "img.x86_64", "destdir")
	rootfs := filepath.Join(destDir, "rootfs")
	if err := os.MkdirAll(filepath.Join(rootfs, "etc"), 0o755); err != nil {
		t.Fatalf("mkdir rootfs: %v", err)
	}
	if err := os.WriteFile(filepath.Join(rootfs, "etc", "hostname"), []byte("jukebox\n"), 0o644); err != nil {
		t.Fatalf("write hostname: %v", err)
	}
	// The assembled disk image sits next to rootfs/ under destdir/; it
	// must NOT appear in the Files tab. Use a sentinel size much larger
	// than the rootfs contents so a regression would be obvious.
	if err := os.WriteFile(filepath.Join(destDir, "img.img"), make([]byte, 10_000_000), 0o644); err != nil {
		t.Fatalf("write img: %v", err)
	}

	m := &model{
		projectDir: projDir,
		arch:       "x86_64",
		distro:     "alpine",
		detailUnit: ak("img"),
		proj: &yoestar.Project{
			Defaults: yoestar.Defaults{Machine: "qemu-x86_64"},
			UnitsByModule: map[string]map[string]*yoestar.Unit{"": {
				"img": {Environment: yoestar.AnyEnvironment, Name: "img", Class: "image"},
			}},
		},
	}
	m.refreshDetailFiles()

	if len(m.detailFiles) != 1 {
		t.Fatalf("got %d files, want 1 (the .img must be excluded): %+v",
			len(m.detailFiles), m.detailFiles)
	}
	if m.detailFiles[0].Path != "/etc/hostname" {
		t.Fatalf("path = %q, want /etc/hostname", m.detailFiles[0].Path)
	}
}

// TestBuildProgress_TracksWaitingAndDone verifies the progress totals
// driven off the executor's pre-scan: each "waiting" event grows the
// queue, each "done"/"failed" advances the bar.
func TestBuildProgress_TracksWaitingAndDone(t *testing.T) {
	m := &model{
		buildProgress: progress.New(progress.WithoutPercentage()),
		buildPending:  make(map[yoestar.UnitKey]bool),
	}

	m.markBuildUnitWaiting(ak("a"))
	m.markBuildUnitWaiting(ak("b"))
	m.markBuildUnitWaiting(ak("c"))
	if m.buildTotal != 3 || m.buildDone != 0 {
		t.Fatalf("after 3 waiting: total=%d done=%d, want 3/0", m.buildTotal, m.buildDone)
	}

	// A duplicate "waiting" (e.g. from a second concurrent BuildUnits
	// pre-scan picking up the same dep) must not double-count.
	m.markBuildUnitWaiting(ak("a"))
	if m.buildTotal != 3 {
		t.Fatalf("duplicate waiting bumped total to %d, want 3", m.buildTotal)
	}

	m.markBuildUnitFinished(ak("a"))
	m.markBuildUnitFinished(ak("b"))
	if m.buildDone != 2 {
		t.Fatalf("after 2 finished: done=%d, want 2", m.buildDone)
	}
	if pct := m.buildPercent(); pct < 0.66 || pct > 0.67 {
		t.Fatalf("percent = %v, want ~0.666", pct)
	}

	// "done" for a unit that was never queued (e.g. cached) is a no-op.
	m.markBuildUnitFinished(ak("never-queued"))
	if m.buildDone != 2 {
		t.Fatalf("done for unqueued bumped done to %d, want 2", m.buildDone)
	}
}

// TestBuildProgress_ResetClearsSession ensures resetBuildProgress
// drops all per-session state so the next build starts at zero.
func TestBuildProgress_ResetClearsSession(t *testing.T) {
	m := &model{
		buildProgress: progress.New(progress.WithoutPercentage()),
		buildPending:  make(map[yoestar.UnitKey]bool),
	}
	m.markBuildUnitWaiting(ak("a"))
	m.markBuildUnitFinished(ak("a"))
	if !m.buildSessionActive() {
		t.Fatalf("session should be active after one waiting event")
	}
	m.resetBuildProgress()
	if m.buildSessionActive() {
		t.Fatalf("session should be inactive after reset")
	}
	if m.buildTotal != 0 || m.buildDone != 0 || len(m.buildPending) != 0 {
		t.Fatalf("reset left state behind: total=%d done=%d pending=%v",
			m.buildTotal, m.buildDone, m.buildPending)
	}
}

// TestRenderHomeHeader_ProgressReplacesFeed confirms the header swaps
// the feed banner for the progress bar while a build is active and
// puts the feed banner back once the session resets.
func TestRenderHomeHeader_ProgressReplacesFeed(t *testing.T) {
	m := model{
		proj: &yoestar.Project{
			Defaults: yoestar.Defaults{Machine: "qemu-x86_64", Image: "dev-image"},
		},
		feedStatus:    "serving http://host:8765",
		buildProgress: progress.New(progress.WithoutPercentage()),
		buildPending:  make(map[yoestar.UnitKey]bool),
		width:         120,
	}

	// No active build — feed banner is visible.
	if !strings.Contains(m.renderHomeHeader(), "feed: serving") {
		t.Fatalf("expected feed banner when no build active")
	}

	// Kick off a build session.
	m.markBuildUnitWaiting(ak("a"))
	m.markBuildUnitWaiting(ak("b"))
	m.markBuildUnitFinished(ak("a"))
	out := m.renderHomeHeader()
	if strings.Contains(out, "feed: serving") {
		t.Fatalf("feed banner should be hidden during build, got:\n%s", out)
	}
	for _, want := range []string{"50%", "1/2 done", "1 left"} {
		if !strings.Contains(out, want) {
			t.Fatalf("progress label missing %q in:\n%s", want, out)
		}
	}

	// Session ends — feed banner returns.
	m.resetBuildProgress()
	if !strings.Contains(m.renderHomeHeader(), "feed: serving") {
		t.Fatalf("feed banner should return after session reset")
	}
}

func TestStderrSummary(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{
			name: "error line wins",
			in:   "cloning module...\nError: host port 2222 is already in use — stop that guest\n",
			want: "host port 2222 is already in use — stop that guest",
		},
		{
			name: "error line plus wrapped detail",
			in:   "qemu: warning\nError: QEMU exited with an error: exit status 1\nqemu-system-x86_64: Failed to get write lock\n",
			want: "QEMU exited with an error: exit status 1 — qemu-system-x86_64: Failed to get write lock",
		},
		{
			name: "no error line falls back to last non-empty",
			in:   "starting up\nsomething odd happened\n\n",
			want: "something odd happened",
		},
		{name: "empty", in: "", want: ""},
		{name: "blank only", in: "\n  \n", want: ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := stderrSummary(c.in); got != c.want {
				t.Fatalf("stderrSummary(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

func TestWrapShellCommandText(t *testing.T) {
	// Wide enough — single line, no continuation.
	got := wrapShellCommandText("qemu-system-x86_64",
		[]string{"-m", "1G", "-nographic"},
		200, "  ")
	want := "  qemu-system-x86_64 -m 1G -nographic\n"
	if got != want {
		t.Fatalf("wide single line:\n got %q\nwant %q", got, want)
	}

	// Narrow width forces wrapping at argument boundaries with the standard
	// backslash continuation; every line should end either in " \\" or be
	// the terminating line.
	got = wrapShellCommandText("qemu-system-x86_64",
		[]string{"-m", "1G", "-nographic", "-enable-kvm"},
		25, "  ")
	lines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	for i, ln := range lines {
		if i < len(lines)-1 && !strings.HasSuffix(ln, " \\") {
			t.Fatalf("non-final line %d not continued: %q (full output: %q)", i, ln, got)
		}
	}
	if !strings.HasPrefix(lines[0], "  qemu-system-x86_64") {
		t.Fatalf("first line should start with the indented bin name: %q", lines[0])
	}
	// Every continuation line must start with the indent + 2 extra spaces.
	for i := 1; i < len(lines); i++ {
		if !strings.HasPrefix(lines[i], "    ") {
			t.Fatalf("continuation %d not indented: %q", i, lines[i])
		}
	}

	// Arg containing a space must be single-quoted.
	got = wrapShellCommandText("qemu-system-x86_64",
		[]string{"-append", "console=ttyS0 root=/dev/vda2 rw"},
		200, "  ")
	if !strings.Contains(got, "'console=ttyS0 root=/dev/vda2 rw'") {
		t.Fatalf("append arg not single-quoted: %q", got)
	}

	// Plain alphanumeric + comma args don't need quoting.
	got = wrapShellCommandText("qemu-system-x86_64",
		[]string{"-netdev", "user,id=net0,hostfwd=tcp::2222-:22"},
		200, "  ")
	if !strings.Contains(got, "user,id=net0,hostfwd=tcp::2222-:22") {
		t.Fatalf("netdev arg missing from output: %q", got)
	}
	if strings.Contains(got, "'user") {
		t.Fatalf("netdev arg unexpectedly quoted: %q", got)
	}
}

// qemuTestModel builds a model whose default machine declares the given
// forwards and whose local.star overrides start as localPorts. The QEMU
// settings sub-screen is active so the port-edit handlers can be driven
// directly.
func qemuTestModel(t *testing.T, machinePorts, localPorts []string) model {
	t.Helper()
	return model{
		projectDir:    t.TempDir(),
		qemuPorts:     append([]string(nil), localPorts...),
		qemuEditIndex: -1,
		proj: &yoestar.Project{
			Defaults: yoestar.Defaults{Machine: "qemu-x86"},
			Machines: map[string]*yoestar.Machine{
				"qemu-x86": {Name: "qemu-x86", QEMU: &yoestar.QEMUConfig{Ports: machinePorts}},
			},
		},
	}
}

func qemuKey(t *testing.T, m model, s string) model {
	t.Helper()
	var msg tea.KeyMsg
	switch s {
	case "enter":
		msg = tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		msg = tea.KeyMsg{Type: tea.KeyEsc}
	default:
		msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
	}
	updated, _ := m.updateSetupQEMU(msg)
	return updated.(model)
}

// TestQEMUPortEdit_RetargetsMachineForward exercises the Setup-screen flow the
// user hit: a machine-declared forward (8080) whose host port collides is
// edited to a free host port. The edit must land as a local override that
// replaces the machine entry, so the effective list — and local.star — carry
// the new host port.
func TestQEMUPortEdit_RetargetsMachineForward(t *testing.T) {
	m := qemuTestModel(t, []string{"2222:22", "8080:8080"}, nil)
	// Cursor onto the second port row (8080:8080).
	m.qemuCursor = numFixedQEMURows + 1
	m = qemuKey(t, m, "enter") // open the edit field, pre-filled
	if !m.qemuEditing || m.qemuEditIndex != 1 {
		t.Fatalf("expected editing row 1, got editing=%v index=%d", m.qemuEditing, m.qemuEditIndex)
	}
	if m.qemuEditBuffer != "8080:8080" {
		t.Fatalf("edit field not pre-filled: %q", m.qemuEditBuffer)
	}
	// Replace the buffer with a free host port and commit.
	m.qemuEditBuffer = "18080:8080"
	updated, _ := m.updateSetupQEMUPortInput(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(model)

	eff := m.effectivePorts()
	want := []string{"2222:22", "18080:8080"}
	if strings.Join(eff, ",") != strings.Join(want, ",") {
		t.Fatalf("effective ports = %v, want %v", eff, want)
	}
	if strings.Join(m.qemuPorts, ",") != "18080:8080" {
		t.Fatalf("local override = %v, want [18080:8080]", m.qemuPorts)
	}
	ov, _ := yoestar.LoadLocalOverrides(m.projectDir)
	if strings.Join(ov.QEMUPorts, ",") != "18080:8080" {
		t.Fatalf("saved local.star qemu_ports = %v, want [18080:8080]", ov.QEMUPorts)
	}
}

// TestQEMUPortEdit_BackToMachineDefaultDropsOverride checks that editing a
// forward back to exactly the machine default removes the override rather than
// leaving a redundant local entry.
func TestQEMUPortEdit_BackToMachineDefaultDropsOverride(t *testing.T) {
	m := qemuTestModel(t, []string{"8080:8080"}, []string{"18080:8080"})
	m.qemuCursor = numFixedQEMURows // the (overridden) 8080 row
	m = qemuKey(t, m, "enter")
	m.qemuEditBuffer = "8080:8080"
	updated, _ := m.updateSetupQEMUPortInput(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(model)
	if len(m.qemuPorts) != 0 {
		t.Fatalf("override should be dropped, got %v", m.qemuPorts)
	}
	if eff := m.effectivePorts(); strings.Join(eff, ",") != "8080:8080" {
		t.Fatalf("effective ports = %v, want [8080:8080]", eff)
	}
}

// TestQEMUPortDelete_RevertsOverride deletes an overridden forward and expects
// it to revert to the machine default, not vanish.
func TestQEMUPortDelete_RevertsOverride(t *testing.T) {
	m := qemuTestModel(t, []string{"8080:8080"}, []string{"18080:8080"})
	m.qemuCursor = numFixedQEMURows
	m = qemuKey(t, m, "d")
	if len(m.qemuPorts) != 0 {
		t.Fatalf("override not removed: %v", m.qemuPorts)
	}
	if eff := m.effectivePorts(); strings.Join(eff, ",") != "8080:8080" {
		t.Fatalf("effective ports = %v, want machine default [8080:8080]", eff)
	}
}

// TestQEMUPortDelete_MachineForwardRefused confirms a machine-declared forward
// with no override can't be deleted — it must be edited instead.
func TestQEMUPortDelete_MachineForwardRefused(t *testing.T) {
	m := qemuTestModel(t, []string{"8080:8080"}, nil)
	m.qemuCursor = numFixedQEMURows
	m = qemuKey(t, m, "d")
	if eff := m.effectivePorts(); strings.Join(eff, ",") != "8080:8080" {
		t.Fatalf("machine forward should survive delete, got %v", eff)
	}
	if m.message == "" {
		t.Fatalf("expected an explanatory message on refused delete")
	}
}

// TestQEMUPortAdd_AppendsNewForward checks the add-row path still appends a
// brand-new forward as a local override.
func TestQEMUPortAdd_AppendsNewForward(t *testing.T) {
	m := qemuTestModel(t, []string{"2222:22"}, nil)
	m = qemuKey(t, m, "a") // jump to add row, open empty field
	if !m.qemuEditing || m.qemuEditIndex != -1 {
		t.Fatalf("expected add mode, got editing=%v index=%d", m.qemuEditing, m.qemuEditIndex)
	}
	m.qemuEditBuffer = "9000:9000"
	updated, _ := m.updateSetupQEMUPortInput(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(model)
	if eff := m.effectivePorts(); strings.Join(eff, ",") != "2222:22,9000:9000" {
		t.Fatalf("effective ports = %v, want [2222:22 9000:9000]", eff)
	}
}

// TestQEMUPortEdit_ChangesGuestDropsStaleOverride covers the subtle edit path
// where both the host AND guest port change: editing an overridden forward
// (18080:8080) to a different guest (19090:9090) must drop the old override
// keyed to guest 8080, so no stale 8080 forward lingers behind the new one.
func TestQEMUPortEdit_ChangesGuestDropsStaleOverride(t *testing.T) {
	m := qemuTestModel(t, []string{"2222:22"}, []string{"18080:8080"})
	// Effective is [2222:22, 18080:8080]; edit the 8080 row (index 1).
	m.qemuCursor = numFixedQEMURows + 1
	m = qemuKey(t, m, "enter")
	if m.qemuEditBuffer != "18080:8080" {
		t.Fatalf("edit field not pre-filled: %q", m.qemuEditBuffer)
	}
	m.qemuEditBuffer = "19090:9090"
	updated, _ := m.updateSetupQEMUPortInput(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(model)

	if strings.Join(m.qemuPorts, ",") != "19090:9090" {
		t.Fatalf("override = %v, want [19090:9090] with no stale 8080 entry", m.qemuPorts)
	}
	if eff := m.effectivePorts(); strings.Join(eff, ",") != "2222:22,19090:9090" {
		t.Fatalf("effective ports = %v, want [2222:22 19090:9090]", eff)
	}
	ov, _ := yoestar.LoadLocalOverrides(m.projectDir)
	if strings.Join(ov.QEMUPorts, ",") != "19090:9090" {
		t.Fatalf("saved local.star qemu_ports = %v, want [19090:9090]", ov.QEMUPorts)
	}
}

// TestQEMUPortInput_InvalidRejected confirms a malformed mapping is refused:
// the editor stays open, an explanatory message is set, and no port changes.
func TestQEMUPortInput_InvalidRejected(t *testing.T) {
	m := qemuTestModel(t, []string{"2222:22"}, nil)
	m = qemuKey(t, m, "a") // open empty add field
	m.qemuEditBuffer = "notaport"
	updated, _ := m.updateSetupQEMUPortInput(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(model)
	if !m.qemuEditing {
		t.Fatalf("editor should stay open on invalid input")
	}
	if !strings.Contains(m.message, "invalid port mapping") {
		t.Fatalf("expected an invalid-mapping message, got %q", m.message)
	}
	if len(m.qemuPorts) != 0 {
		t.Fatalf("no override should be recorded, got %v", m.qemuPorts)
	}
}

// TestQEMUPortInput_EmptyCancels confirms committing an empty buffer just
// closes the editor without recording a forward.
func TestQEMUPortInput_EmptyCancels(t *testing.T) {
	m := qemuTestModel(t, []string{"2222:22"}, nil)
	m = qemuKey(t, m, "a")
	m.qemuEditBuffer = "   "
	updated, _ := m.updateSetupQEMUPortInput(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(model)
	if m.qemuEditing || m.qemuEditIndex != -1 {
		t.Fatalf("editor should be closed and reset, got editing=%v index=%d", m.qemuEditing, m.qemuEditIndex)
	}
	if len(m.qemuPorts) != 0 {
		t.Fatalf("no override should be recorded, got %v", m.qemuPorts)
	}
}

// TestQEMUPortInput_EscCancels confirms Esc abandons an in-progress edit,
// resets the edit index, and leaves the forwards untouched.
func TestQEMUPortInput_EscCancels(t *testing.T) {
	m := qemuTestModel(t, []string{"8080:8080"}, nil)
	m.qemuCursor = numFixedQEMURows // the 8080 row
	m = qemuKey(t, m, "enter")
	if !m.qemuEditing {
		t.Fatalf("expected to be editing the 8080 row")
	}
	m.qemuEditBuffer = "18080:8080"
	updated, _ := m.updateSetupQEMUPortInput(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(model)
	if m.qemuEditing || m.qemuEditIndex != -1 {
		t.Fatalf("editor should be closed and reset, got editing=%v index=%d", m.qemuEditing, m.qemuEditIndex)
	}
	if len(m.qemuPorts) != 0 {
		t.Fatalf("Esc must not record an override, got %v", m.qemuPorts)
	}
	if eff := m.effectivePorts(); strings.Join(eff, ",") != "8080:8080" {
		t.Fatalf("effective ports = %v, want unchanged [8080:8080]", eff)
	}
}

// TestQEMUPortDelete_RemovesPurelyLocalForward deletes a local-only forward
// (one the machine never declared); it must vanish entirely rather than
// reverting to a non-existent machine default.
func TestQEMUPortDelete_RemovesPurelyLocalForward(t *testing.T) {
	m := qemuTestModel(t, []string{"2222:22"}, []string{"9000:9000"})
	m.qemuCursor = numFixedQEMURows + 1 // the local 9000 row
	m = qemuKey(t, m, "d")
	if len(m.qemuPorts) != 0 {
		t.Fatalf("local forward not removed: %v", m.qemuPorts)
	}
	if eff := m.effectivePorts(); strings.Join(eff, ",") != "2222:22" {
		t.Fatalf("effective ports = %v, want [2222:22]", eff)
	}
}

// TestQEMUPortAdd_ViaEnterOnAddRow covers adding a forward by landing the
// cursor on the trailing "[+] add port" row and pressing Enter (the path that
// exercises qemuIsAddRow), as opposed to the `a` shortcut.
func TestQEMUPortAdd_ViaEnterOnAddRow(t *testing.T) {
	m := qemuTestModel(t, []string{"2222:22"}, nil)
	m.qemuCursor = numFixedQEMURows + len(m.effectivePorts()) // the add row
	if !m.qemuIsAddRow(m.qemuCursor) {
		t.Fatalf("cursor %d is not the add row", m.qemuCursor)
	}
	m = qemuKey(t, m, "enter")
	if !m.qemuEditing || m.qemuEditIndex != -1 {
		t.Fatalf("expected add mode, got editing=%v index=%d", m.qemuEditing, m.qemuEditIndex)
	}
	m.qemuEditBuffer = "9000:9000"
	updated, _ := m.updateSetupQEMUPortInput(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(model)
	if eff := m.effectivePorts(); strings.Join(eff, ",") != "2222:22,9000:9000" {
		t.Fatalf("effective ports = %v, want [2222:22 9000:9000]", eff)
	}
}

// TestQEMUSettingsSummary_CountsEffectiveNotDoubled guards the port-count
// regression this feature fixed: when a local override replaces a machine
// forward (same guest port), the summary must count one effective forward,
// not double-count machine + override.
func TestQEMUSettingsSummary_CountsEffectiveNotDoubled(t *testing.T) {
	m := qemuTestModel(t, []string{"8080:8080"}, []string{"18080:8080"})
	if got := m.qemuSettingsSummary(); !strings.Contains(got, "1 port(s)") {
		t.Fatalf("summary = %q, want it to report 1 port(s)", got)
	}
}

// Changing the machine or distro reloads the project and resets the
// cursor to row 0. focusDefaultImage puts it back on the target image
// so the units table reads the same way it does at startup.
func TestFocusDefaultImage_ParksCursorOnImage(t *testing.T) {
	m := &model{
		rows:    []yoestar.UnitKey{ak("busybox"), ak("base-image"), ak("openssl")},
		distro:  "alpine",
		visible: []int{0, 1, 2},
		cursor:  0,
		height:  40,
		width:   120,
		proj: &yoestar.Project{
			Defaults: yoestar.Defaults{Machine: "qemu-x86_64", Image: "base-image"},
		},
	}
	m.focusDefaultImage()
	if m.rows[m.cursor].Name != "base-image" {
		t.Errorf("cursor on %q, want base-image", m.rows[m.cursor])
	}
}

// No image configured, or an image the active query filters out, leaves
// the cursor where it was rather than jumping somewhere arbitrary.
func TestFocusDefaultImage_NoImageOrFilteredOut(t *testing.T) {
	base := func(image string, visible []int) *model {
		return &model{
			rows:    []yoestar.UnitKey{ak("busybox"), ak("base-image"), ak("openssl")},
			distro:  "alpine",
			visible: visible,
			cursor:  2,
			height:  40,
			width:   120,
			proj: &yoestar.Project{
				Defaults: yoestar.Defaults{Machine: "qemu-x86_64", Image: image},
			},
		}
	}
	for name, m := range map[string]*model{
		"no image":     base("", []int{0, 1, 2}),
		"filtered out": base("base-image", []int{0, 2}),
	} {
		m.focusDefaultImage()
		if m.cursor != 2 {
			t.Errorf("%s: cursor moved to %d, want it left at 2", name, m.cursor)
		}
	}
}

// Leaving Setup — with or without a settings change — returns to the
// unit list with the cursor on the target image.
func TestUpdateSetup_ExitFocusesTargetImage(t *testing.T) {
	keys := map[string]tea.KeyMsg{
		"esc": {Type: tea.KeyEsc},
		"q":   {Type: tea.KeyRunes, Runes: []rune("q")},
	}
	for name, key := range keys {
		m := model{
			view:    viewSetup,
			rows:    []yoestar.UnitKey{ak("busybox"), ak("base-image"), ak("openssl")},
			distro:  "alpine",
			visible: []int{0, 1, 2},
			cursor:  0,
			height:  40,
			width:   120,
			proj: &yoestar.Project{
				Defaults: yoestar.Defaults{Machine: "qemu-x86_64", Image: "base-image"},
			},
		}
		next, _ := m.updateSetup(key)
		got := next.(model)
		if got.view != viewUnits {
			t.Errorf("%s: view = %v, want viewUnits", name, got.view)
		}
		if got.rows[got.cursor].Name != "base-image" {
			t.Errorf("%s: cursor on %q, want base-image", name, got.rows[got.cursor])
		}
	}
}

// modelWithModule builds a model whose modules tab holds one module in
// the given source state, enough to exercise the `p` key's guards
// without touching a real clone.
func modelWithModule(rm yoestar.ResolvedModule, state source.State) model {
	return model{
		view: viewUnits,
		proj: &yoestar.Project{ResolvedModules: []yoestar.ResolvedModule{rm}},
		moduleSrcStates: map[string]source.State{
			rm.Name: state,
		},
	}
}

// A pinned module refuses the pull with a message pointing at `u`,
// rather than opening a progress view for work it will not do.
func TestRunModulePull_RefusesPinned(t *testing.T) {
	m := modelWithModule(yoestar.ResolvedModule{Name: "module-alpine", CloneDir: "/nonexistent"}, source.StatePin)
	updated, cmd := m.runModulePull("module-alpine")
	got := updated.(model)
	if cmd != nil {
		t.Errorf("expected no background command for a pinned module")
	}
	if got.view == viewSourceProgress {
		t.Errorf("should not open the progress view for a pinned module")
	}
	if !strings.Contains(got.message, "press u") {
		t.Errorf("message should point at the toggle, got %q", got.message)
	}
}

// A locally-overridden module is the user's checkout; yoe does not pull it.
func TestRunModulePull_RefusesLocal(t *testing.T) {
	m := modelWithModule(yoestar.ResolvedModule{Name: "mine", Local: "../mine"}, source.StateLocal)
	updated, cmd := m.runModulePull("mine")
	got := updated.(model)
	if cmd != nil {
		t.Errorf("expected no background command for a local module")
	}
	if !strings.Contains(got.message, "local") {
		t.Errorf("message should say the module is local, got %q", got.message)
	}
}

// A dev-mode module runs the pull in the background, showing the
// progress view rather than blocking the render loop.
func TestRunModulePull_DevRunsInBackground(t *testing.T) {
	for _, state := range []source.State{source.StateDev, source.StateDevMod, source.StateDevDirty} {
		m := modelWithModule(yoestar.ResolvedModule{Name: "module-alpine", CloneDir: "/nonexistent"}, state)
		updated, cmd := m.runModulePull("module-alpine")
		got := updated.(model)
		if cmd == nil {
			t.Errorf("state %q: expected a background command", state)
		}
		if got.view != viewSourceProgress {
			t.Errorf("state %q: view = %v, want viewSourceProgress", state, got.view)
		}
		if got.sourceOp == nil {
			t.Errorf("state %q: expected a source op to be recorded", state)
		}
	}
}

func TestRunModulePull_UnknownModule(t *testing.T) {
	m := modelWithModule(yoestar.ResolvedModule{Name: "module-alpine"}, source.StateDev)
	updated, _ := m.runModulePull("nope")
	if got := updated.(model); !strings.Contains(got.message, "not found") {
		t.Errorf("message = %q, want a not-found message", got.message)
	}
}

// The modules tab routes `p` to the pull action for the row under the
// cursor, so the binding is reachable and not shadowed.
func TestModulesTab_PKeyDispatchesPull(t *testing.T) {
	m := modelWithModule(yoestar.ResolvedModule{Name: "module-alpine", CloneDir: "/nonexistent"}, source.StatePin)
	updated, _ := m.updateModulesTab(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'p'}})
	// Pinned, so the guard fires — which is proof the key reached it.
	if got := updated.(model); !strings.Contains(got.message, "press u") {
		t.Errorf("p did not reach runModulePull; message = %q", got.message)
	}
}

// ----- Flash: do-not-use devices -----

func flashTestModel(t *testing.T) model {
	t.Helper()
	return model{
		projectDir: t.TempDir(),
		view:       viewFlash,
		flashStage: flashSelect,
		flashCandidates: []device.Candidate{
			{Path: "/dev/mmcblk0", ID: "serial:0x1234abcd", Size: 32 << 30, Bus: "mmc"},
			// No ID: this device falls back to path matching.
			{Path: "/dev/sdb", Size: 16 << 30, Bus: "usb", Vendor: "SanDisk"},
		},
		flashIgnored: map[string]bool{},
	}
}

func TestFlashIgnore_TogglePersistsToLocalStar(t *testing.T) {
	m := flashTestModel(t)

	next, _ := m.updateFlash(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("i")})
	m = next.(model)
	if !m.flashIgnored["serial:0x1234abcd"] {
		t.Fatal("i did not mark the highlighted device do-not-use")
	}
	ov, err := yoestar.LoadLocalOverrides(m.projectDir)
	if err != nil {
		t.Fatalf("load overrides: %v", err)
	}
	// The mark records the device identity, not /dev/mmcblk0, so it still
	// applies when the kernel hands the disk a different path next boot.
	if len(ov.IgnoredFlashDevices) != 1 || ov.IgnoredFlashDevices[0] != "serial:0x1234abcd" {
		t.Fatalf("local.star ignored list = %v, want [serial:0x1234abcd]", ov.IgnoredFlashDevices)
	}

	// Pressing i again allows the device and clears it from local.star.
	next, _ = m.updateFlash(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("i")})
	m = next.(model)
	if m.flashIgnored["serial:0x1234abcd"] {
		t.Fatal("second i did not allow the device again")
	}
	ov, err = yoestar.LoadLocalOverrides(m.projectDir)
	if err != nil {
		t.Fatalf("load overrides: %v", err)
	}
	if len(ov.IgnoredFlashDevices) != 0 {
		t.Fatalf("local.star ignored list = %v, want empty", ov.IgnoredFlashDevices)
	}
}

func TestFlashIgnore_MarksDeviceWithoutIdentityByPath(t *testing.T) {
	m := flashTestModel(t)
	m.flashCursor = 1 // /dev/sdb, which exposes no stable identity

	next, _ := m.updateFlash(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("i")})
	m = next.(model)

	ov, err := yoestar.LoadLocalOverrides(m.projectDir)
	if err != nil {
		t.Fatalf("load overrides: %v", err)
	}
	if len(ov.IgnoredFlashDevices) != 1 || ov.IgnoredFlashDevices[0] != "/dev/sdb" {
		t.Fatalf("local.star ignored list = %v, want [/dev/sdb]", ov.IgnoredFlashDevices)
	}
}

func TestFlashIgnore_EnterRefusesIgnoredDevice(t *testing.T) {
	m := flashTestModel(t)
	m.flashIgnored["serial:0x1234abcd"] = true

	next, _ := m.updateFlash(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(model)
	if m.flashStage != flashSelect {
		t.Fatalf("enter advanced past an ignored device: stage = %v", m.flashStage)
	}
	if !strings.Contains(m.message, "/dev/mmcblk0") {
		t.Fatalf("expected a message naming the ignored device, got %q", m.message)
	}

	// A device that is not ignored still advances to the confirm step.
	m.flashCursor = 1
	next, _ = m.updateFlash(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(model)
	if m.flashStage != flashConfirm {
		t.Fatalf("enter on an allowed device: stage = %v, want flashConfirm", m.flashStage)
	}
}

func TestFlashIgnore_ClearsRememberedTarget(t *testing.T) {
	m := flashTestModel(t)
	if msg := m.mutateOverrides(func(ov *yoestar.LocalOverrides) {
		ov.FlashDevice = "/dev/mmcblk0"
	}); msg != "" {
		t.Fatalf("seed overrides: %s", msg)
	}

	next, _ := m.updateFlash(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("i")})
	m = next.(model)

	ov, err := yoestar.LoadLocalOverrides(m.projectDir)
	if err != nil {
		t.Fatalf("load overrides: %v", err)
	}
	if ov.FlashDevice != "" {
		t.Fatalf("flash_device still points at the ignored device: %q", ov.FlashDevice)
	}
}

func TestFirstSelectableFlash(t *testing.T) {
	cands := []device.Candidate{
		{Path: "/dev/mmcblk0", ID: "serial:0x1234abcd"},
		{Path: "/dev/sdb"},
	}
	if got := firstSelectableFlash(cands, map[string]bool{"serial:0x1234abcd": true}); got != 1 {
		t.Fatalf("firstSelectableFlash = %d, want 1", got)
	}
	if got := firstSelectableFlash(cands, nil); got != 0 {
		t.Fatalf("firstSelectableFlash with nothing ignored = %d, want 0", got)
	}
	// Every device ignored: fall back to 0 so the row is still reachable
	// and Enter can explain why it cannot be used.
	all := map[string]bool{"serial:0x1234abcd": true, "/dev/sdb": true}
	if got := firstSelectableFlash(cands, all); got != 0 {
		t.Fatalf("firstSelectableFlash with all ignored = %d, want 0", got)
	}
}

func TestFlashView_RendersIgnoredDevice(t *testing.T) {
	m := flashTestModel(t)
	m.width = 100
	m.flashIgnored["serial:0x1234abcd"] = true
	out := m.viewFlash()
	if !strings.Contains(out, "/dev/mmcblk0") {
		t.Fatal("ignored device is missing from the list; it should stay visible")
	}
	if !strings.Contains(out, "do not use") {
		t.Fatalf("ignored device is not labelled:\n%s", out)
	}
}

func TestFlashIgnore_MarkSurvivesAPathChange(t *testing.T) {
	m := flashTestModel(t)
	next, _ := m.updateFlash(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("i")})
	m = next.(model)

	// Next boot the kernel hands the same physical disk a different path.
	// Reload the marks the way opening the flash page does, and confirm the
	// exclusion follows the device rather than the slot it used to occupy.
	ov, err := yoestar.LoadLocalOverrides(m.projectDir)
	if err != nil {
		t.Fatalf("load overrides: %v", err)
	}
	reloaded := map[string]bool{}
	for _, d := range ov.IgnoredFlashDevices {
		reloaded[d] = true
	}
	moved := device.Candidate{Path: "/dev/mmcblk1", ID: "serial:0x1234abcd"}
	if !reloaded[moved.IgnoreKey()] {
		t.Fatal("the mark did not follow the device to its new path")
	}
}

// ak names a fixture unit as built for Alpine, the distro the fixtures
// in this file use unless a test says otherwise.
func ak(name string) yoestar.UnitKey {
	return yoestar.UnitKey{Environment: "alpine", Name: name}
}
