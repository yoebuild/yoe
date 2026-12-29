package tui

import (
	"fmt"
	"sort"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/yoebuild/yoe/internal/build"
	"github.com/yoebuild/yoe/internal/resolve"
	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// listing is everything the unit list shows for a set of distros: the
// rows, and the hash and build status of each. The single-distro list
// and the all-distros list are both a listing; they differ only in the
// distros passed to loadListing.
type listing struct {
	rows     []yoestar.UnitKey
	hashes   map[yoestar.UnitKey]string
	statuses map[yoestar.UnitKey]unitStatus
	dags     map[yoestar.Environment]*resolve.DAG
	// size and deps are the SIZE and DEPS columns. A background load
	// fills them in so the update loop does not have to walk every row's
	// runtime closure; a load on the update loop leaves them nil and the
	// caller recomputes.
	size map[yoestar.UnitKey]int64
	deps map[yoestar.UnitKey]int
}

// loadListing builds the listing for envs.
//
// A distro contributes one row for every unit it has, keyed by that
// distro, and one row for every unit its build graph reaches in another
// distro through an output dependency — the Alpine initramfs a Debian
// kernel embeds, and what that initramfs is built from. A name built for
// two distros is therefore two rows, each with its own hash and status.
//
// A unit that no listed distro has (it declares a distro that is not
// among envs) still gets a row, under the distro it declares, so the
// all-distros list never holds fewer units than a single distro's list.
func loadListing(proj *yoestar.Project, projectDir, arch string, envs []yoestar.Environment) (listing, error) {
	machine := proj.Defaults.Machine
	l := listing{
		hashes: map[yoestar.UnitKey]string{},
		dags:   map[yoestar.Environment]*resolve.DAG{},
	}
	names := allUnits(proj)
	seen := map[yoestar.UnitKey]bool{}
	listed := map[string]bool{}
	add := func(key yoestar.UnitKey) {
		listed[key.Name] = true
		if !seen[key] {
			seen[key] = true
			l.rows = append(l.rows, key)
		}
	}
	for _, env := range envs {
		dag, err := resolve.BuildDAG(proj, env)
		if err != nil {
			return listing{}, fmt.Errorf("building DAG for %s: %w", env, err)
		}
		hashes, err := resolve.ComputeAllHashes(dag, arch, machine, build.SrcInputsFn(projectDir, arch, machine))
		if err != nil {
			return listing{}, fmt.Errorf("computing hashes for %s: %w", env, err)
		}
		l.dags[env] = dag
		for key, h := range hashes {
			l.hashes[key] = h
		}
		for _, name := range names {
			if proj.LookupUnit(env, name) != nil {
				add(yoestar.UnitKey{Environment: env, Name: name})
			}
		}
		for _, key := range dag.Keys() {
			add(key)
		}
	}
	if len(envs) > 0 {
		for _, name := range names {
			if !listed[name] {
				add(rowKey(proj, envs[0], name))
			}
		}
	}
	resolve.SortKeys(l.rows)
	l.statuses = scanStatuses(proj, projectDir, arch, machine, l.rows, l.hashes)
	return l, nil
}

// rowKey returns the key of the row that stands for a unit distro does
// not have: the unit as built for its own distro when it declares one,
// and for distro otherwise.
func rowKey(proj *yoestar.Project, distro yoestar.Environment, name string) yoestar.UnitKey {
	if !distro.Decided() || proj.LookupUnit(distro, name) == nil {
		for _, u := range proj.Definitions(name) {
			if u.Environment.Decided() {
				return yoestar.UnitKey{Environment: u.Environment, Name: name}
			}
		}
	}
	return yoestar.UnitKey{Environment: distro, Name: name}
}

// imageEnvironments returns the distros the project's images are built
// for, sorted, with current always among them. This is the set the
// all-distros list covers: a distro no image uses has nothing to build.
func imageEnvironments(proj *yoestar.Project, current yoestar.Environment) []yoestar.Environment {
	set := map[yoestar.Environment]bool{}
	if current.Decided() {
		set[current] = true
	}
	for _, u := range proj.AllUnits() {
		if u.Class == "image" && u.Environment.Decided() {
			set[u.Environment] = true
		}
	}
	out := make([]yoestar.Environment, 0, len(set))
	for env := range set {
		out = append(out, env)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// listEnvironments returns the distros the list covers in its current
// mode: the selected distro, or every distro the project's images use.
func (m model) listEnvironments() []yoestar.Environment {
	if m.allDistros {
		return imageEnvironments(m.proj, m.distro)
	}
	return []yoestar.Environment{m.distro}
}

// setListing swaps in a freshly loaded listing, keeping the cursor on
// the row it was on when that row is still listed. Statuses of builds in
// flight are carried over: the scan reads what is on disk, and a build
// that is queued or running has not written anything yet.
func (m *model) setListing(l listing) {
	var selected yoestar.UnitKey
	hadSelection := m.cursor < len(m.rows)
	if hadSelection {
		selected = m.rows[m.cursor]
	}
	for key, st := range m.statuses {
		if st == statusWaiting || st == statusBuilding {
			if _, listed := l.statuses[key]; listed {
				l.statuses[key] = st
			}
		}
	}
	m.rows = l.rows
	m.hashes = l.hashes
	m.statuses = l.statuses
	m.dags = l.dags
	m.cursor = 0
	if hadSelection {
		for i, key := range m.rows {
			if key == selected {
				m.cursor = i
				break
			}
		}
	}
}

// allDistrosLoadedMsg delivers the listing a background load produced.
// allDistros records which list was asked for, so a result that arrives
// after the user toggled back is dropped instead of replacing the list.
type allDistrosLoadedMsg struct {
	allDistros bool
	listing    listing
	err        error
}

// toggleAllDistros switches the list between the selected distro and
// every distro the project's images use. It changes what is shown and
// nothing else: the project's default distro and local.star are left
// alone. Loading hashes one build graph per distro, so it runs in the
// background and the current list stays usable until the result arrives.
func (m model) toggleAllDistros() (tea.Model, tea.Cmd) {
	m.allDistros = !m.allDistros
	m.listLoading = true
	if m.allDistros {
		m.message = "Loading every distro's units…"
	} else {
		m.message = fmt.Sprintf("Loading %s units…", m.distro)
	}
	return m, m.loadListingCmd()
}

// loadListingCmd loads the listing for the list's current mode in the
// background.
func (m model) loadListingCmd() tea.Cmd {
	proj, projectDir, arch := m.proj, m.projectDir, m.arch
	envs := m.listEnvironments()
	all := m.allDistros
	return func() tea.Msg {
		l, err := loadListing(proj, projectDir, arch, envs)
		if err == nil {
			l.size, l.deps = unitMetrics(proj, projectDir, arch, l.rows)
		}
		return allDistrosLoadedMsg{allDistros: all, listing: l, err: err}
	}
}

// applyLoadedListing handles the result of a background load.
func (m model) applyLoadedListing(msg allDistrosLoadedMsg) (tea.Model, tea.Cmd) {
	if msg.allDistros != m.allDistros {
		return m, nil
	}
	m.listLoading = false
	if msg.err != nil {
		// The list still shows what it showed before; put the mode back
		// so the header and the list agree.
		m.allDistros = !m.allDistros
		m.message = fmt.Sprintf("Loading units: %v", msg.err)
		return m, nil
	}
	m.setListing(msg.listing)
	m.unitSize, m.unitDeps = msg.listing.size, msg.listing.deps
	m.listOffset = 0
	m.applyQuery()
	m.armWatcherFromInitialStates()
	if m.allDistros {
		m.message = "Showing every distro (A to return)"
	} else {
		m.message = ""
	}
	return m, nil
}
