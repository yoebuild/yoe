package starlark

import (
	"fmt"
	"sort"
	"strings"
)

// UnitKey identifies a unit in a build: the environment it is built for
// and its name. Environment is always a decided one, never AnyEnvironment;
// an untagged unit built for two distros is two keys from one definition.
//
// Treat a key as opaque. Code that needs the environment reads it from
// the key it was given; only ParseTarget and String convert between a key
// and the "alpine:busybox" form a user types and reads.
type UnitKey struct {
	Environment Environment
	Name        string
}

// String returns the distro-qualified form of the key, "alpine:busybox".
func (k UnitKey) String() string {
	return string(k.Environment) + ":" + k.Name
}

// ParseTarget splits a command-line target into the distro it names, if
// any, and the unit name. "alpine:busybox" names a distro; "busybox"
// does not, and comes back with the zero Environment.
func ParseTarget(arg string) (Environment, string) {
	if i := strings.IndexByte(arg, ':'); i > 0 {
		return Environment(arg[:i]), arg[i+1:]
	}
	return "", arg
}

// PeekImageEnvironment reports whether name is an image and, if so, the
// distro that image declares (AnyEnvironment when it declares none). It
// exists for one purpose: an image's own distro decides which distro the
// image is built for, so it has to be read before any distro is known.
//
// When several modules ship an image of this name for different distros,
// the one for the project's effective distro is the one a bare name
// means; only when that distro has none does the highest-priority
// module's image decide.
func (p *Project) PeekImageEnvironment(name string) (Environment, bool) {
	if p == nil {
		return "", false
	}
	var u *Unit
	if env, err := p.EffectiveEnvironment(); err == nil {
		u = p.LookupUnit(env, name)
	}
	if u == nil || u.Class != "image" {
		u = p.AnyUnit(name)
	}
	if u == nil || u.Class != "image" {
		return "", false
	}
	return u.Environment, true
}

// ResolveTarget decides which distro a command-line target is built for.
// It is the one place that makes that decision:
//
//   - "alpine:busybox" is built for the distro it states;
//   - an image is built for the distro it declares, or the project's
//     effective distro when it declares none;
//   - any other name is built for the project's effective distro.
//
// The unit must exist for the distro decided this way. A bare name is not
// searched for in other distros; when another distro has a unit of that
// name, the error gives its qualified form.
func (p *Project) ResolveTarget(arg string) (UnitKey, error) {
	env, name := ParseTarget(arg)
	if name == "" {
		return UnitKey{}, fmt.Errorf("target %q names no unit", arg)
	}
	if env == "" {
		if tag, isImage := p.PeekImageEnvironment(name); isImage && tag.Decided() {
			env = tag
		} else {
			var err error
			if env, err = p.EffectiveEnvironment(); err != nil {
				return UnitKey{}, fmt.Errorf("resolving the distro for %q: %w", arg, err)
			}
		}
	} else if !env.Decided() {
		return UnitKey{}, fmt.Errorf("target %q: %q is not a distro", arg, string(env))
	}
	key := UnitKey{Environment: env, Name: name}
	if p.LookupUnit(env, name) == nil {
		return UnitKey{}, p.targetNotFound(key)
	}
	return key, nil
}

// ResolveTargets resolves each command-line target in order.
func (p *Project) ResolveTargets(args []string) ([]UnitKey, error) {
	keys := make([]UnitKey, 0, len(args))
	for _, a := range args {
		k, err := p.ResolveTarget(a)
		if err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, nil
}

// targetNotFound explains that key has no unit, naming the qualified form
// for each other distro that does have a unit of that name.
func (p *Project) targetNotFound(key UnitKey) error {
	var others []string
	for env := range p.DistroViews {
		if env == key.Environment {
			continue
		}
		if p.LookupUnit(env, key.Name) != nil {
			others = append(others, UnitKey{Environment: env, Name: key.Name}.String())
		}
	}
	sort.Strings(others)
	switch len(others) {
	case 0:
		return fmt.Errorf("unit %q not found for %s", key.Name, key.Environment)
	case 1:
		return fmt.Errorf("unit %q not found for %s; %s has one: %s",
			key.Name, key.Environment, strings.SplitN(others[0], ":", 2)[0], others[0])
	}
	return fmt.Errorf("unit %q not found for %s; other distros have one: %s",
		key.Name, key.Environment, strings.Join(others, ", "))
}

// KeysFor returns the keys of the named units as built for env.
func KeysFor(env Environment, names []string) []UnitKey {
	keys := make([]UnitKey, len(names))
	for i, n := range names {
		keys[i] = UnitKey{Environment: env, Name: n}
	}
	return keys
}

// SingleEnvironment returns the one environment every key is built for,
// or an error naming the targets that differ.
func SingleEnvironment(keys []UnitKey) (Environment, error) {
	if len(keys) == 0 {
		return "", fmt.Errorf("no targets")
	}
	for _, k := range keys[1:] {
		if k.Environment != keys[0].Environment {
			return "", fmt.Errorf("targets build for different distros (%s, %s); build them in separate commands", keys[0], k)
		}
	}
	return keys[0].Environment, nil
}
