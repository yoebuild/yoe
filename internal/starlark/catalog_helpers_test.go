package starlark

import "sort"

// moduleCatalog returns a catalog of units grouped by the module that
// declares them, added in module order and then name order. Each unit
// takes its module from the outer key and, when it has no Name, its key.
// A unit literal that names no distro is taken as serving every distro.
func moduleCatalog(modules map[string]map[string]*Unit) *Catalog {
	c := NewCatalog()
	names := make([]string, 0, len(modules))
	for module := range modules {
		names = append(names, module)
	}
	sort.Strings(names)
	for _, module := range names {
		keys := make([]string, 0, len(modules[module]))
		for name := range modules[module] {
			keys = append(keys, name)
		}
		sort.Strings(keys)
		for _, name := range keys {
			u := modules[module][name]
			if u.Name == "" {
				u.Name = name
			}
			if u.Environment == "" {
				u.Environment = AnyEnvironment
			}
			u.Module = module
			c.Add(u)
		}
	}
	return c
}

// namedCatalog returns a catalog of project-root units from a name-keyed
// map.
func namedCatalog(units map[string]*Unit) *Catalog {
	return moduleCatalog(map[string]map[string]*Unit{"": units})
}

// testUnits returns the definition each name stands for where no distro
// applies, for tests that evaluate a few units and read them back.
func (e *Engine) testUnits() map[string]*Unit {
	out := map[string]*Unit{}
	for _, name := range e.catalog.Names() {
		out[name] = e.catalog.primary(name)
	}
	return out
}

// testByModule returns the engine's definitions grouped by module.
func (e *Engine) testByModule() map[string]map[string]*Unit {
	out := map[string]map[string]*Unit{}
	for _, u := range e.catalog.Definitions() {
		if out[u.Module] == nil {
			out[u.Module] = map[string]*Unit{}
		}
		out[u.Module][u.Name] = u
	}
	return out
}

// testProject gives the engine a hand-built project that reads the
// engine's own catalog, as project() does when a PROJECT.star is loaded.
func (e *Engine) testProject(p *Project) {
	p.Catalog = e.catalog
	e.catalog.SetPins(p.PreferModules)
	e.project = p
}

// testFeeds registers feeds in order, as MODULE.star evaluation would.
func (e *Engine) testFeeds(feeds ...*SyntheticModule) {
	for _, sm := range feeds {
		if err := e.RegisterSyntheticModule(sm); err != nil {
			panic(err)
		}
	}
}

// anyDefinition returns the highest-priority definition of name, for
// tests that only ask whether a project loaded a unit.
func anyDefinition(p *Project, name string) *Unit {
	var best *Unit
	for _, u := range p.Definitions(name) {
		if best == nil || u.ModuleIndex > best.ModuleIndex {
			best = u
		}
	}
	return best
}
