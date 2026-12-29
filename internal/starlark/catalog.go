package starlark

import (
	"fmt"
	"sort"
	"sync"
)

// Catalog is the one structure that answers "which unit is (distro,
// name)". It holds every definition a project declared, grouped by the
// module that declared it, the feeds whose units are materialized on
// demand, and the unit each key has resolved to.
//
// The engine owns the catalog and is the only thing that adds
// definitions to it. A Project holds the same catalog as a read handle.
//
// A key always carries a decided environment. There is no lookup by name
// alone and no "any distro" key: an untagged definition used by an Alpine
// image and a Debian image is one definition reached through two keys.
//
// A Catalog is safe for concurrent use. Loading is single-threaded, but
// the tools read the catalog from background goroutines afterward, and a
// lookup may materialize a feed unit.
type Catalog struct {
	mu sync.Mutex

	// definitions is every unit declared or materialized, by the module
	// it came from. Same-named units from different modules coexist.
	definitions map[string]map[string]*Unit
	// byName lists the definitions of each name in the order they were
	// added, which is what makes every scan below reproducible.
	byName map[string][]*Unit
	// resolved is the unit each key resolves to. An entry is dropped
	// when a definition of its name is added, so the answer never
	// depends on when the key was first looked up.
	resolved map[UnitKey]*Unit
	// provides indexes, per environment, the unit that satisfies each
	// virtual name a unit tagged for that environment declares.
	provides map[Environment]map[string]*Unit
	pins     map[Environment]map[string]string

	// synthetic has its own lock: a feed's Lookup runs while mu is held
	// and reads the list of its sibling feeds.
	smu       sync.Mutex
	synthetic []*SyntheticModule
}

// NewCatalog returns an empty catalog.
func NewCatalog() *Catalog {
	return &Catalog{
		definitions: map[string]map[string]*Unit{},
		byName:      map[string][]*Unit{},
		resolved:    map[UnitKey]*Unit{},
		provides:    map[Environment]map[string]*Unit{},
	}
}

// CatalogOf returns a catalog holding the given definitions, for code
// that assembles a project by hand instead of loading one. Each unit is
// stored under its own Module and Name.
func CatalogOf(units ...*Unit) *Catalog {
	c := NewCatalog()
	for _, u := range units {
		c.Add(u)
	}
	return c
}

// Add stores a definition under its module. A unit added again under the
// same module and name replaces the earlier one. Every definition
// carries a tag: a distro, or AnyEnvironment for one that serves all of
// them; the zero value would make the unit invisible to every lookup, so
// it is rejected here, where units enter the catalog.
func (c *Catalog) Add(u *Unit) {
	if u == nil {
		return
	}
	if u.Environment == "" {
		panic(fmt.Sprintf("starlark: unit %q (module %q) registered with no environment tag", u.Name, u.Module))
	}
	if u.Name == "" {
		panic(fmt.Sprintf("starlark: unit with no name registered (module %q)", u.Module))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.addLocked(u)
}

func (c *Catalog) addLocked(u *Unit) {
	byName := c.definitions[u.Module]
	if byName == nil {
		byName = map[string]*Unit{}
		c.definitions[u.Module] = byName
	}
	if old, ok := byName[u.Name]; ok {
		defs := c.byName[u.Name]
		for i, d := range defs {
			if d == old {
				defs[i] = u
				break
			}
		}
		byName[u.Name] = u
		c.reindexProvidesLocked()
	} else {
		c.byName[u.Name] = append(c.byName[u.Name], u)
		byName[u.Name] = u
		c.indexProvidesLocked(u)
	}
	for key := range c.resolved {
		if key.Name == u.Name {
			delete(c.resolved, key)
		}
	}
}

// indexProvidesLocked records the virtual names a tagged unit declares.
// When several units tagged for one environment declare the same name,
// the highest-priority module's unit holds it, then the first by name.
func (c *Catalog) indexProvidesLocked(u *Unit) {
	if !u.Environment.Decided() {
		return
	}
	for _, v := range u.Provides {
		if v == "" {
			continue
		}
		view := c.provides[u.Environment]
		if view == nil {
			view = map[string]*Unit{}
			c.provides[u.Environment] = view
		}
		cur := view[v]
		if cur == nil || u.ModuleIndex > cur.ModuleIndex ||
			(u.ModuleIndex == cur.ModuleIndex && u.Name < cur.Name) {
			view[v] = u
		}
	}
}

func (c *Catalog) reindexProvidesLocked() {
	c.provides = map[Environment]map[string]*Unit{}
	for _, defs := range c.byName {
		for _, u := range defs {
			c.indexProvidesLocked(u)
		}
	}
}

// SetPins records the project's prefer_modules pins: per environment,
// the module a name resolves from when that module has it.
func (c *Catalog) SetPins(pins map[Environment]map[string]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pins = pins
	c.resolved = map[UnitKey]*Unit{}
}

// addSynthetic registers a feed. Feeds rank below every real module, and
// an earlier feed above a later one, so the first registered gets
// priority 0 and each later one a lower value; real modules start at 1.
func (c *Catalog) addSynthetic(sm *SyntheticModule) error {
	c.smu.Lock()
	defer c.smu.Unlock()
	for _, existing := range c.synthetic {
		if existing.Name == sm.Name {
			return &duplicateSyntheticModuleError{Name: sm.Name}
		}
	}
	sm.Priority = -len(c.synthetic)
	c.synthetic = append(c.synthetic, sm)
	return nil
}

// Synthetic returns the registered feeds in registration order.
func (c *Catalog) Synthetic() []*SyntheticModule {
	if c == nil {
		return nil
	}
	c.smu.Lock()
	defer c.smu.Unlock()
	out := make([]*SyntheticModule, len(c.synthetic))
	copy(out, c.synthetic)
	return out
}

// Lookup returns the unit key resolves to, or nil when no module and no
// feed has one. A key that is not held yet is resolved, which
// materializes a feed's unit when a feed is what satisfies it, and the
// answer is kept.
//
// Resolution filters the definitions of the name to those that serve the
// key's environment, then takes the prefer_modules pin when the pinned
// module has one, and otherwise the definition from the highest-priority
// module. Only when no definition serves the key are the environment's
// feeds asked, in registration order.
func (c *Catalog) Lookup(key UnitKey) (*Unit, error) {
	if c == nil {
		return nil, nil
	}
	if !key.Environment.Decided() {
		return nil, fmt.Errorf("looking up %q: no distro was decided for the lookup", key.Name)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.resolveLocked(key, true)
}

// Loaded returns the unit key resolves to among the definitions the
// catalog already holds, without asking a feed. It is the read used by
// code that inspects a loaded project: a feed's unit is visible to it
// once something that needed the unit has materialized it.
//
// An undecided environment is a programming error, not a miss.
func (c *Catalog) Loaded(key UnitKey) *Unit {
	if c == nil {
		return nil
	}
	if !key.Environment.Decided() {
		panic(fmt.Sprintf("starlark: lookup of %q with no distro decided", key.Name))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	u, _ := c.resolveLocked(key, false)
	return u
}

func (c *Catalog) resolveLocked(key UnitKey, materialize bool) (*Unit, error) {
	if u, ok := c.resolved[key]; ok {
		return u, nil
	}
	u, pending, err := c.pinnedLocked(key, materialize)
	if err != nil {
		return nil, err
	}
	if u == nil {
		u = c.bestLocked(key)
	}
	if u == nil && materialize {
		if u, err = c.materializeLocked(key, ""); err != nil {
			return nil, err
		}
	}
	// A pin on a feed that has not been asked yet may still change the
	// answer, so an answer found without asking is not kept.
	if u != nil && !pending {
		c.resolved[key] = u
	}
	return u, nil
}

// pinnedLocked returns the unit the prefer_modules pin for key selects,
// or nil when there is no pin or the pinned module has no unit that
// serves the key's environment, in which case resolution falls through
// to module priority. pending reports a pin on a feed that was not asked
// because materialize is false.
func (c *Catalog) pinnedLocked(key UnitKey, materialize bool) (u *Unit, pending bool, err error) {
	pinned := c.pins[key.Environment][key.Name]
	if pinned == "" {
		return nil, false, nil
	}
	if u := c.definitions[pinned][key.Name]; u != nil {
		if u.Environment.Serves(key.Environment) {
			return u, false, nil
		}
		return nil, false, nil
	}
	if !materialize {
		for _, sm := range c.Synthetic() {
			if sm.Name == pinned {
				return nil, true, nil
			}
		}
		return nil, false, nil
	}
	u, err = c.materializeLocked(key, pinned)
	return u, false, err
}

// bestLocked returns the definition serving key from the highest-priority
// module, ignoring pins. Among equal priorities the earliest added wins.
func (c *Catalog) bestLocked(key UnitKey) *Unit {
	var best *Unit
	for _, u := range c.byName[key.Name] {
		if !u.Environment.Serves(key.Environment) {
			continue
		}
		if best == nil || u.ModuleIndex > best.ModuleIndex {
			best = u
		}
	}
	return best
}

// materializeLocked asks the feeds for key and stores the first unit that
// serves the key's environment. only, when set, restricts the search to
// the feed of that name. A feed that declares another environment is not
// asked at all.
func (c *Catalog) materializeLocked(key UnitKey, only string) (*Unit, error) {
	for _, sm := range c.Synthetic() {
		if only != "" && sm.Name != only {
			continue
		}
		if sm.Environment.Decided() && sm.Environment != key.Environment {
			continue
		}
		if u := c.definitions[sm.Name][key.Name]; u != nil {
			if u.Environment.Serves(key.Environment) {
				return u, nil
			}
			continue
		}
		u, err := sm.Lookup(key.Name)
		if err != nil {
			return nil, fmt.Errorf("synthetic module %q lookup %q: %w", sm.Name, key.Name, err)
		}
		if u == nil {
			continue
		}
		if u.Environment == "" {
			panic(fmt.Sprintf("starlark: feed %q returned unit %q with no environment tag", sm.Name, u.Name))
		}
		if !u.Environment.Serves(key.Environment) {
			continue
		}
		u.Module = sm.Name
		u.ModuleIndex = sm.Priority
		c.addLocked(u)
		return u, nil
	}
	return nil, nil
}

// primary returns the definition a bare name stands for where no distro
// applies: when registering a unit, to decide whether a new definition
// collides with an existing one, and when filling the project-wide
// provides table. It is the highest-priority definition of the name;
// definitions tagged for different distros do not compete, so among
// those the first one added keeps the role. A feed's unit takes it only
// when no module declared the name.
func (c *Catalog) primary(name string) *Unit {
	c.mu.Lock()
	defer c.mu.Unlock()
	var holder *Unit
	for _, u := range c.byName[name] {
		if holder == nil {
			holder = u
			continue
		}
		if u.Environment.Decided() && holder.Environment.Decided() && u.Environment != holder.Environment {
			continue
		}
		if u.ModuleIndex > holder.ModuleIndex && u.ModuleIndex > 0 {
			holder = u
		}
	}
	return holder
}

// Names returns every name the catalog holds a definition for, sorted.
func (c *Catalog) Names() []string {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.namesLocked()
}

func (c *Catalog) namesLocked() []string {
	names := make([]string, 0, len(c.byName))
	for name := range c.byName {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Definitions returns every definition the catalog holds, sorted by name
// and, within a name, in the order they were added. The same name
// appears more than once when several modules define it.
func (c *Catalog) Definitions() []*Unit {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []*Unit
	for _, name := range c.namesLocked() {
		out = append(out, c.byName[name]...)
	}
	return out
}

// DefinitionsOf returns the definitions of one name, in the order they
// were added.
func (c *Catalog) DefinitionsOf(name string) []*Unit {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*Unit(nil), c.byName[name]...)
}

// Visible returns the unit each held name resolves to for env, sorted by
// name: everything a build for env can use without asking a feed.
func (c *Catalog) Visible(env Environment) []*Unit {
	if c == nil {
		return nil
	}
	if !env.Decided() {
		panic("starlark: listing the units of an undecided distro")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []*Unit
	for _, name := range c.namesLocked() {
		if u, _ := c.resolveLocked(UnitKey{Environment: env, Name: name}, false); u != nil {
			out = append(out, u)
		}
	}
	return out
}

// Environments returns every environment the catalog knows of, sorted:
// those a definition is tagged for, those a feed serves, and those a
// prefer_modules pin names.
func (c *Catalog) Environments() []Environment {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	set := map[Environment]bool{}
	for _, defs := range c.byName {
		for _, u := range defs {
			if u.Environment.Decided() {
				set[u.Environment] = true
			}
		}
	}
	for _, sm := range c.Synthetic() {
		if sm.Environment.Decided() {
			set[sm.Environment] = true
		}
	}
	for env := range c.pins {
		if env.Decided() {
			set[env] = true
		}
	}
	out := make([]Environment, 0, len(set))
	for env := range set {
		out = append(out, env)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// Provider returns the name of the unit tagged for env that declares
// virtual, or "".
func (c *Catalog) Provider(env Environment, virtual string) string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if u := c.provides[env][virtual]; u != nil {
		return u.Name
	}
	return ""
}

// highest returns the definition of key's name that serves key's
// environment from the highest-priority module, without consulting
// prefer_modules pins and without asking a feed.
func (c *Catalog) highest(key UnitKey) *Unit {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bestLocked(key)
}

// serves reports whether name has any definition, and whether one of
// them serves env.
func (c *Catalog) serves(env Environment, name string) (defined, serves bool) {
	if c == nil {
		return false, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	defs := c.byName[name]
	for _, u := range defs {
		if u.Environment.Serves(env) {
			return true, true
		}
	}
	return len(defs) > 0, false
}
