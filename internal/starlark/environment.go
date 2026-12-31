package starlark

import (
	"fmt"
	"sort"
	"strings"
)

// Environment is the axis a unit is built along: a libc and ABI, a
// toolchain, and a package format or none. Every environment in the tree
// today is a Linux distribution ("alpine", "debian", "ubuntu"), which is
// why the Starlark surface and the on-disk layout still say "distro".
//
// The zero value means "not decided" and is never valid where a build
// environment is needed. A function that receives one must report it
// rather than treat it as a default or as "every environment".
type Environment string

// AnyEnvironment is the tag of a unit definition that serves every
// environment. It is only ever a tag on a definition: a unit is always
// built for a decided environment, so this value must not reach a hash
// input, a path, a persisted file, or a Starlark value. Use Tag for those.
const AnyEnvironment Environment = "any"

// Decided reports whether e names one environment a unit can be built for.
func (e Environment) Decided() bool {
	return e != "" && e != AnyEnvironment
}

// Tag returns the environment as it is written outside Go memory: the
// name of a decided environment, and "" for AnyEnvironment or the zero
// value. This is the `distro` value a unit declares in Starlark.
func (e Environment) Tag() string {
	if !e.Decided() {
		return ""
	}
	return string(e)
}

// TagEnvironment converts a `distro` value from Starlark or a persisted
// file into a unit's tag: "" is a unit that serves every environment.
func TagEnvironment(distro string) Environment {
	if distro == "" {
		return AnyEnvironment
	}
	return Environment(distro)
}

// Serves reports whether a unit tagged e may be used in a build for env.
func (e Environment) Serves(env Environment) bool {
	if e == "" {
		panic("starlark: unit has no environment tag; a unit that serves every distro is tagged AnyEnvironment")
	}
	return e == AnyEnvironment || e == env
}

// PackageFormat is the kind of package an environment's units are
// published as and its images are assembled from.
type PackageFormat string

const (
	PackageAPK  PackageFormat = "apk"
	PackageDeb  PackageFormat = "deb"
	PackageNone PackageFormat = "none"
)

// environmentProperties is what each environment declares about itself.
// It is the one place that maps an environment to its packaging; code
// that needs to choose a backend reads it through PackageFormat and never
// compares an environment's name.
var environmentProperties = map[Environment]struct {
	packageFormat PackageFormat
}{
	"alpine": {packageFormat: PackageAPK},
	"debian": {packageFormat: PackageDeb},
	"ubuntu": {packageFormat: PackageDeb},
}

// PackageFormat returns the package format e declares. An environment
// with no declaration is an error, so an unknown one is never built with
// another environment's packaging.
func (e Environment) PackageFormat() (PackageFormat, error) {
	if p, ok := environmentProperties[e]; ok {
		return p.packageFormat, nil
	}
	switch e {
	case "":
		return "", fmt.Errorf("no distro was decided, so there is no package format to use")
	case AnyEnvironment:
		return "", fmt.Errorf("a unit that serves every distro has no package format until it is built for one")
	}
	known := make([]string, 0, len(environmentProperties))
	for k := range environmentProperties {
		known = append(known, string(k))
	}
	sort.Strings(known)
	return "", fmt.Errorf("distro %q declares no package format (known distros: %s)", string(e), strings.Join(known, ", "))
}

// BuildFor returns the environment a unit tagged e has to be built for:
// e itself when it names one, and the zero value when the tag leaves the
// choice to the consumer.
func (e Environment) BuildFor() Environment {
	if e == "" {
		panic("starlark: unit has no environment tag; a unit that serves every distro is tagged AnyEnvironment")
	}
	if e.Decided() {
		return e
	}
	return ""
}
