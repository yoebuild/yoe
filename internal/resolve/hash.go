package resolve

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// hashStringMap writes a deterministic representation of a string→string map
// into h: keys sorted, then "k=v" pairs joined by `,`. Used for fields like
// Environment where iteration order would otherwise destabilize the hash.
func hashStringMap(h io.Writer, label string, m map[string]string) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + m[k]
	}
	fmt.Fprintf(h, "%s:%s\n", label, strings.Join(parts, ","))
}

// UnitHash computes the content-addressed cache key for a unit.
// The hash includes:
//   - Unit fields (name, version, class, source, sha256, deps, build steps, etc.)
//   - Machine architecture and build flags
//   - Dependency hashes (transitive, via depHashes map)
//   - Source-state inputs (only for units in dev mode — pin units stay
//     cache-neutral; the line is gated on non-empty so adding the field
//     doesn't invalidate every unit's hash).
//   - Effective distro of the consuming image (only when non-empty, so
//     units built in a pre-distro context stay cache-neutral; once a
//     closure walk supplies an effective distro the same source unit
//     hashes differently for alpine vs debian builds).
//   - Project-level values (tmplVars, from Project.TemplateVars) that the
//     unit's templates use, such as the project version in os-release.
//   - For an image, the hashes of the packages it installs.
//
// This ensures any change to a unit, its source, or any of its dependencies
// produces a new hash and triggers a rebuild.
func UnitHash(unit *yoestar.Unit, arch string, depHashes map[string]string, srcInputs string, effectiveDistro yoestar.Environment, tmplVars map[string]string) string {
	// Without the other distro's graph there are no hashes for
	// cross-distro dependencies; they are still recorded by name.
	return unitHash(unit, arch, depHashes, srcInputs, effectiveDistro, unit.CrossDepsFor(effectiveDistro), nil, tmplVars, unit.Artifacts)
}

// crossKey identifies a cross-distro dependency in the hash map
// unitHash reads them from.
func crossKey(c yoestar.CrossDep) string { return string(c.Environment) + ":" + c.Unit }

// unitHash is UnitHash plus the hashes of the unit's cross-distro
// dependencies, keyed by crossKey. cross is the resolved list for the
// distro being built (Node.Cross). imageDeps is what an image is assembled
// from, by resolved unit name (Node.Deps); other units ignore it.
func unitHash(unit *yoestar.Unit, arch string, depHashes map[string]string, srcInputs string, effectiveDistro yoestar.Environment, cross []yoestar.CrossDep, crossHashes, tmplVars map[string]string, imageDeps []string) string {
	h := sha256.New()

	// Unit identity
	fmt.Fprintf(h, "name:%s\n", unit.Name)
	fmt.Fprintf(h, "version:%s\n", unit.Version)
	fmt.Fprintf(h, "release:%d\n", unit.Release)
	fmt.Fprintf(h, "class:%s\n", unit.Class)
	fmt.Fprintf(h, "scope:%s\n", unit.Scope)
	fmt.Fprintf(h, "arch:%s\n", arch)

	// Apk metadata that lands in PKGINFO — editing must invalidate cache.
	fmt.Fprintf(h, "description:%s\n", unit.Description)
	fmt.Fprintf(h, "license:%s\n", unit.License)

	// Source
	fmt.Fprintf(h, "source:%s\n", unit.Source)
	fmt.Fprintf(h, "sha256:%s\n", unit.SHA256)
	// Gate on non-empty per the CLAUDE.md hash-gating rule. Units
	// without an upstream APKINDEX checksum (i.e., everything that
	// isn't an alpine_pkg or feed-materialized synthetic) stays
	// cache-neutral when the field is absent — adding the write
	// unconditionally would invalidate every unit's hash. The cutover
	// to feeds-as-modules (U13) starts from `yoe clean` anyway, so
	// the one-time invalidation cost of gating this line is moot.
	if unit.APKChecksum != "" {
		fmt.Fprintf(h, "apk_checksum:%s\n", unit.APKChecksum)
	}
	fmt.Fprintf(h, "passthrough_apk:%s\n", unit.PassthroughAPK)
	fmt.Fprintf(h, "tag:%s\n", unit.Tag)
	fmt.Fprintf(h, "branch:%s\n", unit.Branch)
	fmt.Fprintf(h, "patches:%s\n", strings.Join(unit.Patches, "|"))
	hashSharedPatches(h, unit)

	// Dev-mode source state. Gated on non-empty so pin units stay
	// cache-neutral — adding this hash input must not invalidate every
	// unit's cache the moment it lands. The caller (ComputeAllHashes
	// via the executor) returns a non-empty string only for units in
	// dev mode; the value captures HEAD sha and any dirty diff sha so
	// in-place edits invalidate the cache.
	if srcInputs != "" {
		fmt.Fprintf(h, "src_state:%s\n", srcInputs)
	}
	// Effective distro of the consuming image. Gated on non-empty per
	// the CLAUDE.md hash-gating rule: a unit hashed without effective
	// distro (pre-walker-threading) stays cache-neutral, and the line
	// flips on once a closure walk supplies the value. Drives toolchain
	// selection through U5's virtual-container resolution; the cache
	// key must reflect it so alpine-built and debian-built versions of
	// the same source unit don't collide.
	if effectiveDistro != "" {
		fmt.Fprintf(h, "effective_distro:%s\n", effectiveDistro)
	}

	// Tasks — hash command text, callable name, and install-step payload so
	// any change to a build step invalidates the cache.
	for _, t := range unit.Tasks {
		fmt.Fprintf(h, "task:%s:%s\n", t.Name, t.Container)
		// Distro-tagged tasks. Gated on non-empty so a unit whose tasks
		// all run everywhere stays cache-neutral. The tag needs no
		// effectiveDistro comparison here: every task the unit declares
		// is hashed whether or not this build runs it, and the builds
		// that run different subsets are already distinguished by the
		// effective_distro line above.
		if len(t.Distros) > 0 {
			fmt.Fprintf(h, "task_distros:%s\n", strings.Join(t.Distros, ","))
		}
		for _, s := range t.Steps {
			if s.Command != "" {
				fmt.Fprintf(h, "step:cmd:%s\n", s.Command)
			}
			if s.Fn != nil {
				fmt.Fprintf(h, "step:fn:%s\n", s.Fn.Name())
			}
			if s.Install != nil {
				fmt.Fprintf(h, "step:install:%s:%s:%s:%o:%s\n",
					s.Install.Kind, s.Install.Src, s.Install.Dest,
					s.Install.Mode, s.Install.BaseDir)
				// Hash the source file content too — editing a template
				// or static file should invalidate the unit.
				if src := filepath.Join(s.Install.BaseDir, s.Install.Src); src != "" {
					if data, err := os.ReadFile(src); err == nil {
						sum := sha256.Sum256(data)
						fmt.Fprintf(h, "step:install:src-sha256:%x\n", sum[:])
						if s.Install.Kind == "template" {
							hashTemplateVars(h, data, tmplVars)
						}
					}
				}
			}
		}
	}
	fmt.Fprintf(h, "container:%s\n", unit.Container)
	fmt.Fprintf(h, "container_arch:%s\n", unit.ContainerArch)
	fmt.Fprintf(h, "sandbox:%v\n", unit.Sandbox)
	if unit.NeedsRepo {
		fmt.Fprintf(h, "needs_repo:true\n")
	}
	fmt.Fprintf(h, "shell:%s\n", unit.Shell)
	fmt.Fprintf(h, "provides:%s\n", strings.Join(unit.Provides, ","))
	fmt.Fprintf(h, "replaces:%s\n", strings.Join(unit.Replaces, ","))
	fmt.Fprintf(h, "runtime_deps:%s\n", strings.Join(unit.RuntimeDeps, ","))
	// Per-distro deps additions. Gated on the consuming
	// effectiveDistro entry being non-empty so units without any
	// distro_deps stay cache-neutral (and a unit that uses
	// distro_deps for alpine but not debian doesn't invalidate its
	// debian-side cache by adding an alpine entry later).
	if effectiveDistro != "" {
		if extra := unit.DistroDeps[string(effectiveDistro)]; len(extra) > 0 {
			fmt.Fprintf(h, "distro_deps:%s:%s\n", effectiveDistro, strings.Join(extra, ","))
		}
		if extra := unit.DistroRuntimeDeps[string(effectiveDistro)]; len(extra) > 0 {
			fmt.Fprintf(h, "distro_runtime_deps:%s:%s\n", effectiveDistro, strings.Join(extra, ","))
		}
	}
	fmt.Fprintf(h, "services:%s\n", strings.Join(unit.Services, ","))
	fmt.Fprintf(h, "conffiles:%s\n", strings.Join(unit.Conffiles, ","))
	hashStringMap(h, "environment", unit.EnvVars)

	// Extra kwargs — JSON-encoded with sorted keys for stability.
	// Go's encoding/json sorts map keys when marshaling map[string]any,
	// so the result is deterministic regardless of iteration order.
	if len(unit.Extra) > 0 {
		if b, err := json.Marshal(sortedMap(unit.Extra)); err == nil {
			fmt.Fprintf(h, "extra:%s\n", b)
		}
	}

	// Unit files directory: <DefinedIn>/<unit-name>/ — hash file contents
	// so template and static file edits invalidate the cache.
	if unit.DefinedIn != "" {
		filesDir := filepath.Join(unit.DefinedIn, unit.Name)
		hashFilesDir(h, filesDir)
	}

	// Dependencies — include their hashes for transitivity.
	// DepsForDistro folds in any distro_deps[effectiveDistro] so a
	// debian-only build dep contributes to the debian hash but not
	// the alpine one.
	deps := append([]string{}, unit.DepsForDistro(effectiveDistro)...)
	sort.Strings(deps)
	for _, dep := range deps {
		if dh, ok := depHashes[dep]; ok {
			fmt.Fprintf(h, "dep:%s:%s\n", dep, dh)
		}
	}

	// Units built for another distro. Written only for a unit that has
	// such a dependency, so every other unit stays cache-neutral. The
	// other build's hash carries its whole input closure, so a change
	// anywhere in it rebuilds this unit. A target the other distro's
	// graph lacks hashes as "missing"; the build reports that as an
	// error before anything runs.
	if len(unit.OutputDeps) > 0 {
		for _, c := range cross {
			ch, ok := crossHashes[crossKey(c)]
			if !ok {
				ch = "missing"
			}
			fmt.Fprintf(h, "cross_dep:%s:%s:%s\n", c.Environment, c.Unit, ch)
		}
	}

	// Image-specific fields
	if unit.Class == "image" {
		pkgs := make([]string, len(unit.Artifacts))
		copy(pkgs, unit.Artifacts)
		sort.Strings(pkgs)
		fmt.Fprintf(h, "packages:%s\n", strings.Join(pkgs, ","))
		// The names above do not change when a package is rebuilt, so
		// hash what each one was built from. Without this an image stays
		// cached when a package changed in an earlier run.
		installed := append([]string{}, imageDeps...)
		sort.Strings(installed)
		for _, dep := range installed {
			if dh, ok := depHashes[dep]; ok {
				fmt.Fprintf(h, "image-dep:%s:%s\n", dep, dh)
			}
		}
		fmt.Fprintf(h, "exclude:%s\n", strings.Join(unit.Exclude, ","))
		fmt.Fprintf(h, "hostname:%s\n", unit.Hostname)
		fmt.Fprintf(h, "timezone:%s\n", unit.Timezone)
		fmt.Fprintf(h, "locale:%s\n", unit.Locale)
		for i, p := range unit.Partitions {
			fmt.Fprintf(h, "partition:%d:%s:%s:%s:%v:%s\n",
				i, p.Label, p.Type, p.Size, p.Root,
				strings.Join(p.Contents, ","))
			if p.Role != "" {
				fmt.Fprintf(h, "partition-role:%d:%s\n", i, p.Role)
			}
			if len(p.Features) > 0 {
				fmt.Fprintf(h, "partition-features:%d:%s\n", i, strings.Join(p.Features, ","))
			}
		}
	}

	return fmt.Sprintf("%x", h.Sum(nil))
}

var templateWord = regexp.MustCompile(`\w+`)

// hashTemplateVars writes the project-level values that a template names. A
// value the template does not mention stays out of the hash, so units are
// still shared between projects that differ only in, say, their version. The
// match is on whole words anywhere in the file: a mention outside an action
// costs at most an unneeded rebuild.
func hashTemplateVars(h io.Writer, tmpl []byte, vars map[string]string) {
	used := make(map[string]string)
	for _, word := range templateWord.FindAll(tmpl, -1) {
		if v := vars[string(word)]; v != "" {
			used[string(word)] = v
		}
	}
	if len(used) > 0 {
		hashStringMap(h, "template_vars", used)
	}
}

// ComputeAllHashes computes hashes for all units in build order.
// Returns a map of unit name -> hash.
//
// `srcInputs` returns the source-state hash component for a unit.
// Pass nil to skip — every unit gets an empty source-state input,
// preserving pre-dev-mode hashing behaviour. Production callers
// (the build executor) supply a function that reads BuildMeta and
// runs source.SrcHashInputs against the unit's src dir.
//
// `effectiveDistro` is the distro driving the closure (an image's
// effective distro). Pass "" when the caller has no image scope —
// the hash line is gated on non-empty, so passing "" leaves every
// unit cache-neutral. Production callers walking from an image
// supply the image's effective distro per R20a/R21.
func ComputeAllHashes(dag *DAG, arch, machine string, srcInputs SrcInputs, effectiveDistro yoestar.Environment) (map[yoestar.UnitKey]string, error) {
	order, err := dag.TopologicalSort()
	if err != nil {
		return nil, err
	}
	cross, err := crossHashes(dag, order, arch, machine, srcInputs)
	if err != nil {
		return nil, err
	}
	return hashOrder(dag, order, arch, machine, srcInputs, effectiveDistro, cross), nil
}

// SrcInputs reports a unit's source-state hash component for a build of
// the given distro. The distro matters because dev-mode state lives in
// the unit's build directory, which is per distro, and one hashing pass
// can cover two distros when a unit has cross-distro dependencies.
type SrcInputs func(u *yoestar.Unit, distro yoestar.Environment) string

// hashOrder hashes the units in order, which must list dependencies
// before dependents.
func hashOrder(dag *DAG, order []yoestar.UnitKey, arch, machine string, srcInputs SrcInputs, distro yoestar.Environment, cross map[string]string) map[yoestar.UnitKey]string {
	tmplVars := dag.proj.TemplateVars(machine, distro)
	hashes := make(map[yoestar.UnitKey]string, len(order))
	// A unit's hash inputs name its dependencies as the unit wrote them,
	// so the hasher looks them up by name. Every unit in order is built
	// for distro, which makes the name enough.
	byName := make(map[string]string, len(order))
	for _, key := range order {
		node := dag.Nodes[key]
		unitArch := arch
		// Machine-scoped units include the machine name in the hash
		// so the same unit built for different machines caches separately.
		if node.Unit.Scope == "machine" {
			unitArch = arch + ":" + machine
		}
		var src string
		if srcInputs != nil {
			src = srcInputs(node.Unit, distro)
		}
		h := unitHash(node.Unit, unitArch, byName, src, distro, node.Cross, cross, tmplVars, keyNames(node.Deps))
		hashes[key] = h
		byName[key.Name] = h
	}
	return hashes
}

// crossHashes returns the hash of every cross-distro dependency of the
// units in order, keyed by crossKey. Each is the hash the unit has in its
// own distro's build, so it matches what that build caches under.
//
// Only the targets and what they depend on are hashed, not the other
// distro's whole graph. A target that cannot be resolved is left out;
// unitHash writes "missing" for it and DAG.CheckCross explains why when
// the consumer is built.
func crossHashes(dag *DAG, order []yoestar.UnitKey, arch, machine string, srcInputs SrcInputs) (map[string]string, error) {
	targets := map[yoestar.Environment][]string{}
	for _, key := range order {
		for _, c := range dag.Nodes[key].Cross {
			targets[c.Environment] = append(targets[c.Environment], c.Unit)
		}
	}
	if len(targets) == 0 {
		return nil, nil
	}
	out := map[string]string{}
	for distro, names := range targets {
		cdag, err := dag.CrossDAG(distro)
		if err != nil {
			continue
		}
		full, err := cdag.TopologicalSort()
		if err != nil {
			return nil, err
		}
		needed := map[yoestar.UnitKey]bool{}
		for _, n := range names {
			k := cdag.Key(n)
			if _, ok := cdag.Nodes[k]; !ok {
				continue
			}
			needed[k] = true
			for _, d := range cdag.TransitiveDeps(k) {
				needed[d] = true
			}
		}
		var sub []yoestar.UnitKey
		for _, n := range full {
			if needed[n] {
				sub = append(sub, n)
			}
		}
		hashes := hashOrder(cdag, sub, arch, machine, srcInputs, distro, nil)
		for _, n := range names {
			if h, ok := hashes[cdag.Key(n)]; ok {
				out[crossKey(yoestar.CrossDep{Environment: distro, Unit: n})] = h
			}
		}
	}
	return out, nil
}

// sortedMap walks a map[string]any recursively and returns a structurally
// identical value with nested map keys enumerated in a deterministic order.
// Go's encoding/json sorts top-level map keys already; this helper covers
// nested containers so the whole tree serializes deterministically.
func sortedMap(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = sortedMap(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = sortedMap(e)
		}
		return out
	default:
		return v
	}
}

// hashSharedPatches writes the contents of patches that live outside the
// unit's own files directory, such as one shared with a sibling unit.
// hashFilesDir covers the rest, so units without shared patches stay
// cache-neutral. A patch that cannot be read is left out here; applying it
// reports the error.
func hashSharedPatches(h io.Writer, unit *yoestar.Unit) {
	if unit.DefinedIn == "" {
		return
	}
	ownDir := filepath.Join(unit.DefinedIn, unit.Name) + string(filepath.Separator)
	for _, patch := range unit.Patches {
		path := filepath.Join(unit.DefinedIn, patch)
		if strings.HasPrefix(path, ownDir) {
			continue
		}
		if data, err := os.ReadFile(path); err == nil {
			fmt.Fprintf(h, "patch-sha256:%s:%x\n", patch, sha256.Sum256(data))
		}
	}
}

// hashFilesDir writes a deterministic digest of the files under dir into h.
// Paths are sorted so iteration order doesn't change the hash. Missing
// directories are silently skipped — not every unit has a files directory.
func hashFilesDir(h io.Writer, dir string) {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return
	}
	var paths []string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		paths = append(paths, p)
		return nil
	})
	sort.Strings(paths)
	for _, p := range paths {
		rel, _ := filepath.Rel(dir, p)
		content, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		sum := sha256.Sum256(content)
		fmt.Fprintf(h, "file:%s:%x\n", rel, sum[:])
	}
}
