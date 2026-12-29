// Package startest builds unit catalogs for tests that assemble a
// project by hand instead of loading one.
package startest

import (
	"sort"

	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// Catalog returns a catalog holding units, added in the order given.
// A unit literal that names no distro is taken as one that serves every
// distro, which is what the `distro` kwarg records for a unit declared
// in Starlark.
func Catalog(units ...*yoestar.Unit) *yoestar.Catalog {
	for _, u := range units {
		if u != nil && u.Environment == "" {
			u.Environment = yoestar.AnyEnvironment
		}
	}
	return yoestar.CatalogOf(units...)
}

// Named returns a catalog of the units in a name-keyed map, added in
// name order. A unit with no Name takes its key.
func Named(units map[string]*yoestar.Unit) *yoestar.Catalog {
	names := make([]string, 0, len(units))
	for name := range units {
		names = append(names, name)
	}
	sort.Strings(names)
	list := make([]*yoestar.Unit, 0, len(units))
	for _, name := range names {
		u := units[name]
		if u == nil {
			continue
		}
		if u.Name == "" {
			u.Name = name
		}
		list = append(list, u)
	}
	return Catalog(list...)
}

// ByModule returns a catalog of units grouped by the module that
// declares them, added in module order and then name order. Each unit
// takes its module from the outer key, and its key as Name when it has
// none.
func ByModule(modules map[string]map[string]*yoestar.Unit) *yoestar.Catalog {
	names := make([]string, 0, len(modules))
	for module := range modules {
		names = append(names, module)
	}
	sort.Strings(names)
	var list []*yoestar.Unit
	for _, module := range names {
		units := modules[module]
		keys := make([]string, 0, len(units))
		for name := range units {
			keys = append(keys, name)
		}
		sort.Strings(keys)
		for _, name := range keys {
			u := units[name]
			if u == nil {
				continue
			}
			if u.Name == "" {
				u.Name = name
			}
			u.Module = module
			list = append(list, u)
		}
	}
	return Catalog(list...)
}
