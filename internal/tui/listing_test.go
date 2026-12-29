package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/yoebuild/yoe/internal/source"
	yoestar "github.com/yoebuild/yoe/internal/starlark"
	"github.com/yoebuild/yoe/internal/tui/query"
)

func dk(name string) yoestar.UnitKey {
	return yoestar.UnitKey{Environment: "debian", Name: name}
}

// crossDistroProject is a Debian project whose kernel embeds an Alpine
// initramfs: busybox exists in both distros, the initramfs only in
// Alpine, and the Debian image reaches the Alpine units through the
// kernel's output dependency.
func crossDistroProject() *yoestar.Project {
	alpineBusybox := &yoestar.Unit{Name: "busybox", Class: "unit", Environment: "alpine", Module: "alpine.main"}
	debianBusybox := &yoestar.Unit{Name: "busybox", Class: "unit", Environment: "debian", Module: "debian.main"}
	initramfs := &yoestar.Unit{Name: "yoe-initramfs", Class: "unit", Environment: "alpine", Module: "core", Deps: []string{"busybox"}}
	linux := &yoestar.Unit{Name: "linux", Class: "unit", Environment: yoestar.AnyEnvironment, Module: "core",
		OutputDeps: map[string][]string{"alpine": {"yoe-initramfs"}}}
	image := &yoestar.Unit{Name: "dev-image", Class: "image", Environment: "debian", Module: "core",
		Artifacts: []string{"linux", "busybox"}}
	return &yoestar.Project{
		Name:               "test",
		Defaults:           yoestar.Defaults{Machine: "qemu-x86_64", Image: "dev-image"},
		DefaultEnvironment: "debian",
		UnitsByModule: map[string]map[string]*yoestar.Unit{
			"alpine.main": {"busybox": alpineBusybox},
			"debian.main": {"busybox": debianBusybox},
			"core":        {"yoe-initramfs": initramfs, "linux": linux, "dev-image": image},
		},
		DistroViews: map[yoestar.Environment]map[string]*yoestar.Unit{
			"alpine": {"busybox": alpineBusybox, "yoe-initramfs": initramfs, "linux": linux},
			"debian": {"busybox": debianBusybox, "linux": linux, "dev-image": image},
		},
		Provides: map[string]string{},
	}
}

// crossDistroModel is a model over crossDistroProject listing the given
// distros, built the way newModel builds its list.
func crossDistroModel(t *testing.T, envs ...yoestar.Environment) model {
	t.Helper()
	proj := crossDistroProject()
	projectDir := t.TempDir()
	list, err := loadListing(proj, projectDir, "x86_64", envs)
	if err != nil {
		t.Fatalf("loadListing: %v", err)
	}
	m := model{
		proj:          proj,
		projectDir:    projectDir,
		arch:          "x86_64",
		distro:        "debian",
		rows:          list.rows,
		hashes:        list.hashes,
		statuses:      list.statuses,
		dags:          list.dags,
		building:      map[yoestar.UnitKey]bool{},
		cancels:       map[yoestar.UnitKey]context.CancelFunc{},
		buildPending:  map[yoestar.UnitKey]bool{},
		unitSrcStates: map[yoestar.UnitKey]source.State{},
		width:         140,
		height:        40,
	}
	m.applyQuery()
	return m
}

func hasRow(m model, key yoestar.UnitKey) bool {
	for _, k := range m.rows {
		if k == key {
			return true
		}
	}
	return false
}

func selectRow(t *testing.T, m *model, key yoestar.UnitKey) {
	t.Helper()
	for i, k := range m.rows {
		if k == key {
			m.cursor = i
			return
		}
	}
	t.Fatalf("row %s is not listed; rows: %v", key, m.rows)
}

func runeKey(s string) tea.KeyMsg {
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
}

// The list for one distro holds that distro's units and the units its
// build reaches in another distro, so a name built for both is two rows
// with separate hashes.
func TestListing_IncludesForeignUnitsReachedThroughOutputEdges(t *testing.T) {
	m := crossDistroModel(t, "debian")

	for _, want := range []yoestar.UnitKey{
		dk("dev-image"), dk("linux"), dk("busybox"),
		ak("yoe-initramfs"), ak("busybox"),
	} {
		if !hasRow(m, want) {
			t.Errorf("list is missing %s; rows: %v", want, m.rows)
		}
	}
	// The Alpine kernel is not something the Debian build needs.
	if hasRow(m, ak("linux")) {
		t.Errorf("list holds alpine:linux, which the Debian build never reaches")
	}
	if m.hashes[ak("busybox")] == "" || m.hashes[dk("busybox")] == "" {
		t.Fatalf("both busybox rows need a hash: %v", m.hashes)
	}
	if m.hashes[ak("busybox")] == m.hashes[dk("busybox")] {
		t.Errorf("the two busybox rows share a hash; they are different builds")
	}
}

// in:<image> follows output edges, so the image's closure shows the
// foreign units its kernel embeds and still leaves out unrelated rows.
func TestInFilter_FollowsOutputEdges(t *testing.T) {
	m := crossDistroModel(t, "debian", "alpine")
	q, err := query.Parse("in:dev-image")
	if err != nil {
		t.Fatal(err)
	}
	m.query = q
	m.applyQuery()

	shown := map[yoestar.UnitKey]bool{}
	for _, i := range m.visible {
		shown[m.rows[i]] = true
	}
	for _, want := range []yoestar.UnitKey{dk("dev-image"), dk("linux"), dk("busybox"), ak("yoe-initramfs"), ak("busybox")} {
		if !shown[want] {
			t.Errorf("in:dev-image should show %s; shown: %v", want, shown)
		}
	}
	if shown[ak("linux")] {
		t.Errorf("in:dev-image shows alpine:linux, which the image does not use")
	}
}

// The DISTRO column appears when the visible rows cover more than one
// distro, and not otherwise.
func TestDistroColumn_OnlyWithMoreThanOneDistro(t *testing.T) {
	m := crossDistroModel(t, "debian")
	if got := m.viewUnitsTab(); !strings.Contains(got, "DISTRO") {
		t.Errorf("rows of two distros are visible, so the DISTRO column should show:\n%s", got)
	}

	q, err := query.Parse("distro:debian")
	if err != nil {
		t.Fatal(err)
	}
	m.query = q
	m.applyQuery()
	if got := m.viewUnitsTab(); strings.Contains(got, "DISTRO") {
		t.Errorf("only Debian rows are visible, so the DISTRO column should be hidden:\n%s", got)
	}
}

// distro: narrows the list to one distro's rows, which is how the two
// rows of a shared name are told apart.
func TestDistroFilter(t *testing.T) {
	m := crossDistroModel(t, "debian")
	q, err := query.Parse("distro:alpine busybox")
	if err != nil {
		t.Fatal(err)
	}
	m.query = q
	m.applyQuery()

	if len(m.visible) != 1 || m.rows[m.visible[0]] != ak("busybox") {
		var got []yoestar.UnitKey
		for _, i := range m.visible {
			got = append(got, m.rows[i])
		}
		t.Fatalf("distro:alpine busybox should show only alpine:busybox, got %v", got)
	}
}

// Every action on a row uses that row's key. With busybox listed for
// two distros, the build directory, clean, and build of the selected row
// touch that distro and leave the other row alone.
func TestRowActions_UseTheSelectedRowsKey(t *testing.T) {
	m := crossDistroModel(t, "debian")
	alpineDir := filepath.Join(m.projectDir, "build", "alpine", "busybox.x86_64")
	debianDir := filepath.Join(m.projectDir, "build", "debian", "busybox.x86_64")
	for _, dir := range []string{alpineDir, debianDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "build.log"), []byte("log\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Log and detail read the row's own build directory.
	if got := m.buildDir(ak("busybox")); got != alpineDir {
		t.Errorf("buildDir(alpine:busybox) = %s, want %s", got, alpineDir)
	}
	if got := m.buildDir(dk("busybox")); got != debianDir {
		t.Errorf("buildDir(debian:busybox) = %s, want %s", got, debianDir)
	}

	// Enter opens the detail view on the selected row's key.
	selectRow(t, &m, ak("busybox"))
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if got := updated.(model).detailUnit; got != ak("busybox") {
		t.Errorf("detail opened on %s, want alpine:busybox", got)
	}

	// Clean: confirm on the Alpine row removes the Alpine build only.
	selectRow(t, &m, ak("busybox"))
	m.statuses[ak("busybox")] = statusCached
	m.statuses[dk("busybox")] = statusCached
	updated, _ = m.Update(runeKey("c"))
	m = updated.(model)
	if m.confirm != "clean" || m.confirmKey != ak("busybox") {
		t.Fatalf("clean prompt is for %q/%s, want clean/alpine:busybox", m.confirm, m.confirmKey)
	}
	if !strings.Contains(m.message, "alpine:busybox") {
		t.Errorf("the prompt should say which busybox: %q", m.message)
	}
	updated, _ = m.Update(runeKey("y"))
	m = updated.(model)
	if _, err := os.Stat(alpineDir); !os.IsNotExist(err) {
		t.Errorf("the Alpine build directory should be gone")
	}
	if _, err := os.Stat(debianDir); err != nil {
		t.Errorf("the Debian build directory should be untouched: %v", err)
	}
	if m.statuses[ak("busybox")] != statusNone || m.statuses[dk("busybox")] != statusCached {
		t.Errorf("clean should reset only the Alpine row's status: alpine=%v debian=%v",
			m.statuses[ak("busybox")], m.statuses[dk("busybox")])
	}

	// Build: starting a build on the Debian row queues that key only.
	selectRow(t, &m, dk("busybox"))
	if cmd := m.startBuild(m.rows[m.cursor]); cmd == nil {
		t.Fatal("startBuild returned no command")
	}
	if !m.building[dk("busybox")] || m.building[ak("busybox")] {
		t.Errorf("only debian:busybox should be building: %v", m.building)
	}
	if m.statuses[dk("busybox")] != statusWaiting || m.statuses[ak("busybox")] != statusNone {
		t.Errorf("only the Debian row should be waiting: alpine=%v debian=%v",
			m.statuses[ak("busybox")], m.statuses[dk("busybox")])
	}
	for _, cancel := range m.cancels {
		cancel()
	}

	// A build event for one key updates that row and not its namesake.
	updated, _ = m.Update(buildEventMsg{key: ak("busybox"), status: "building"})
	m = updated.(model)
	if m.statuses[ak("busybox")] != statusBuilding || m.statuses[dk("busybox")] != statusWaiting {
		t.Errorf("the event should reach only the Alpine row: alpine=%v debian=%v",
			m.statuses[ak("busybox")], m.statuses[dk("busybox")])
	}
}

// A toggles the all-distros list: every unit of every distro the
// project's images use. It is a view, so the project's default distro
// and local.star are left exactly as they were.
func TestToggleAllDistros_IsAViewOnly(t *testing.T) {
	m := crossDistroModel(t, "debian")
	// A second image, built for Alpine, puts Alpine among the distros
	// the project's images use.
	rescue := &yoestar.Unit{Name: "rescue-image", Class: "image", Environment: "alpine", Module: "core", Artifacts: []string{"busybox"}}
	m.proj.UnitsByModule["core"]["rescue-image"] = rescue
	m.proj.DistroViews["alpine"]["rescue-image"] = rescue
	if hasRow(m, ak("linux")) {
		t.Fatal("alpine:linux should not be listed before the toggle")
	}

	updated, cmd := m.Update(runeKey("A"))
	m = updated.(model)
	if !m.allDistros || cmd == nil {
		t.Fatalf("A should switch to the all-distros list and start a load (allDistros=%v)", m.allDistros)
	}
	updated, _ = m.Update(cmd())
	m = updated.(model)

	for _, want := range []yoestar.UnitKey{
		ak("busybox"), dk("busybox"), ak("linux"), dk("linux"),
		ak("yoe-initramfs"), ak("rescue-image"), dk("dev-image"),
	} {
		if !hasRow(m, want) {
			t.Errorf("all-distros list is missing %s; rows: %v", want, m.rows)
		}
	}
	m.query, _ = query.Parse("distro:debian")
	m.applyQuery()
	if got := m.viewUnitsTab(); !strings.Contains(got, "DISTRO") {
		t.Errorf("the all-distros list always shows the DISTRO column:\n%s", got)
	}

	if m.distro != "debian" {
		t.Errorf("the selected distro changed to %q", m.distro)
	}
	if m.proj.DefaultEnvironmentOverride != "" || m.proj.DefaultEnvironment != "debian" {
		t.Errorf("the project's default distro changed: override=%q default=%q",
			m.proj.DefaultEnvironmentOverride, m.proj.DefaultEnvironment)
	}
	if _, err := os.Stat(filepath.Join(m.projectDir, "local.star")); !os.IsNotExist(err) {
		t.Errorf("toggling the view wrote local.star (err=%v)", err)
	}

	// A again returns to the selected distro's list.
	updated, cmd = m.Update(runeKey("A"))
	m = updated.(model)
	updated, _ = m.Update(cmd())
	m = updated.(model)
	if m.allDistros || hasRow(m, ak("linux")) {
		t.Errorf("A should return to the Debian list (allDistros=%v, rows=%v)", m.allDistros, m.rows)
	}
}
