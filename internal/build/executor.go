package build

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yoebuild/yoe/internal/arch"
	"github.com/yoebuild/yoe/internal/artifact"
	"github.com/yoebuild/yoe/internal/container"
	"github.com/yoebuild/yoe/internal/deb"
	"github.com/yoebuild/yoe/internal/fsutil"
	"github.com/yoebuild/yoe/internal/gitutil"
	"github.com/yoebuild/yoe/internal/repo"
	"github.com/yoebuild/yoe/internal/resolve"
	"github.com/yoebuild/yoe/internal/source"
	yoestar "github.com/yoebuild/yoe/internal/starlark"
	"go.starlark.net/starlark"
)

// DefaultParallel is the number of units BuildUnits builds concurrently
// when Options.Parallel is unset (<= 0) and local.star declares nothing.
const DefaultParallel = yoestar.DefaultParallelBuilds

// Options controls build behavior.
// BuildEvent is sent to Options.OnEvent during a build.
type BuildEvent struct {
	// Key is the unit the event is about. One build can report the same
	// unit name for two distros: a Debian kernel that embeds an
	// Alpine-built initramfs builds both distros' toolchains.
	Key    yoestar.UnitKey
	Status string // "cached", "building", "done", "failed"
}

type Options struct {
	Ctx        context.Context // optional; nil means background
	Force      bool            // rebuild even if cached
	Clean      bool            // delete build dir before rebuilding (implies Force)
	NoCache    bool            // skip all caches
	DryRun     bool            // show what would be built
	Verbose    bool            // show build output in console (default: log only)
	ProjectDir string          // project root
	Arch       string          // target architecture
	Machine    string          // target machine name
	// ProjectCommit is the git rev-parse HEAD of ProjectDir, captured once
	// per build so PKGINFO records build provenance. Empty means "not a git
	// repo" or "couldn't determine" — the apk omits the `commit` field then.
	ProjectCommit string
	// Signer holds the project's RSA signing key, loaded once per build so
	// each apk and the APKINDEX can be signed without per-call key I/O.
	// Nil means "build unsigned apks" — apk add then needs --allow-untrusted.
	Signer  *artifact.Signer
	OnEvent func(BuildEvent) // optional callback for build progress
	// Parallel caps how many units build concurrently. Values <= 0 fall
	// back to DefaultParallel; 1 forces fully sequential builds.
	Parallel int
	// Environment is the distro the build is for (the consuming image's
	// effective distro). It folds into every unit's input hash so an
	// untagged source unit consumed by both an alpine and a debian image
	// hashes differently per consumer. Empty falls back to the project-level
	// EffectiveEnvironment() (DefaultEnvironmentOverride -> DefaultEnvironment). Per-
	// image callers should pass the image's value explicitly via
	// proj.ResolveTarget(name).
	Environment yoestar.Environment
}

// syncWriter serializes concurrent writes from parallel unit builds so
// orchestration lines (and verbose subprocess output) stay intact rather
// than interleaving mid-line on the shared destination (stdout / a log).
type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// ScopeDir returns the build subdirectory for a unit based on its scope.
// "machine" → machine name, "noarch" → "noarch", default → arch.
//
// This drives where we keep build state under build/ — it's a per-build
// concept, not a packaging concept. Machine-scoped units need their own
// build dir so two machines targeting the same arch don't collide.
func ScopeDir(unit *yoestar.Unit, arch, machine string) string {
	switch unit.Scope {
	case "machine":
		return machine
	case "noarch":
		return "noarch"
	default:
		return arch
	}
}

// RepoArchDir returns the per-arch subdirectory under repo/ where a unit's
// .apk is published. apk-tools expects `<repo>/<arch>/APKINDEX.tar.gz` and
// derives <arch> from `apk --print-arch` (the kernel arch name). yoe's
// internal arch token is the Go-style "arm64", but apk reports "aarch64",
// so we translate at the apk boundary — the repo dir, the PKGINFO `arch =`
// field, and the APKINDEX `A:` field all need to match what apk-tools
// looks up at install time. Machine-scoped units are built for a specific
// arch and live alongside arch-scoped apks of the same arch; the unique
// pkgname (e.g., `linux-rpi4` vs `linux-imx6ul`) keeps them from colliding.
func RepoArchDir(unit *yoestar.Unit, a string) string {
	if unit.Scope == "noarch" {
		return "noarch"
	}
	return arch.Apk(a)
}

// BuildUnits builds the specified units (or all if names is empty).
func BuildUnits(proj *yoestar.Project, names []string, opts Options, w io.Writer) error {
	force := forceScope{all: len(names) == 0, names: map[string]bool{}}
	for _, n := range names {
		force.names[n] = true
	}
	_, err := buildUnits(proj, names, opts, w, force, false)
	return err
}

// forceScope is what --force and --clean apply to: everything when the
// user named no target, otherwise the named units only. It is decided
// once from the command line and carried into the nested builds of
// cross-distro dependencies, so a unit there is forced only when the
// user named it.
type forceScope struct {
	all   bool
	names map[string]bool
}

func (f forceScope) covers(name string) bool { return f.all || f.names[name] }

// buildUnits is BuildUnits for one distro. A build whose units have
// cross-distro dependencies calls it again, with nested set, for each
// other distro before it schedules its own units. It returns the units
// it rebuilt.
func buildUnits(proj *yoestar.Project, names []string, opts Options, w io.Writer, force forceScope, nested bool) (map[string]bool, error) {
	// Capture project HEAD commit once for PKGINFO provenance. Failure is
	// non-fatal — apks just omit the `commit` field.
	if opts.ProjectCommit == "" {
		opts.ProjectCommit = readProjectCommit(opts.ProjectDir)
	}

	// Load (or auto-generate) the project signing key once per build.
	// Subsequent apk emissions and APKINDEX generation reuse the same
	// Signer so we don't re-read PEM bytes on every artifact.
	if opts.Signer == nil {
		signer, err := artifact.LoadOrGenerateSigner(proj.Name, proj.SigningKey)
		if err != nil {
			return nil, fmt.Errorf("loading signing key: %w", err)
		}
		opts.Signer = signer
	}

	// Make the project's public key available under
	// <repo>/<distro>/keys/ before any unit's tasks run. Units that ship
	// the key (base-files puts it under /etc/apk/keys/ in the rootfs)
	// need it on disk during their own build, not after the first apk
	// is published. Idempotent — Publish would rewrite the same bytes
	// later. The pubkey lives under the per-distro subtree so each
	// backend (apk + deb) owns its own key surface — Alpine's RSA key
	// here, Debian's GPG key under debian/. Effective distro derivation
	// moved up so it's available for this early bootstrap step.
	effectiveDistro := opts.Environment
	if effectiveDistro == "" {
		var derr error
		effectiveDistro, derr = proj.EffectiveEnvironment()
		if derr != nil {
			return nil, fmt.Errorf("resolving effective distro for build: %w", derr)
		}
		opts.Environment = effectiveDistro
	}

	// BuildDAG iterates the per-distro view so cross-distro same-name
	// collisions resolve to the variant the consuming distro expects.
	dag, err := resolve.BuildDAG(proj, effectiveDistro)
	if err != nil {
		return nil, err
	}

	// Determine build order
	order, err := dag.TopologicalSort()
	if err != nil {
		return nil, err
	}

	// Each distro's repo holds its own copy of the project's public key
	// (see above), so publish it for every distro this graph builds for.
	if err := publishPublicKeys(proj, opts, order); err != nil {
		return nil, err
	}

	// Machine/distro compatibility. An image whose distro the selected
	// machine's kernel can't boot was registered inert during evaluation
	// (see image() in module-core), and must never reach a build.
	//
	// Two entry paths, two behaviors. A named target is a hard error —
	// the user asked for this image, so the answer is "not on this
	// machine," loudly, with the reason. That check is here, before any
	// hashing, so it fails fast. The sweep case is handled after the
	// build order is filtered, below.
	for _, n := range names {
		if u := proj.LookupUnit(effectiveDistro, n); u.NotBuildable() {
			return nil, errors.New(u.UnbuildableReason())
		}
	}

	// Compute hashes for cache. Pin units pass empty (cache-neutral);
	// dev units fold in HEAD sha and, when the work tree is dirty,
	// the dirty diff sha so an in-place edit invalidates the cache.
	//
	// The persisted BuildMeta.SourceState only ever records the
	// toggle decision ("dev"); the dev-mod / dev-dirty refinement is
	// a live observation. We therefore read the persisted state to
	// decide *whether* the unit is under user control, and then run
	// source.DetectState on the actual src dir to discover the live
	// state — without that step, an uncommitted edit didn't change
	// the hash and the build was served from cache, silently
	// dropping the user's edits.
	// effectiveDistro is already resolved above (the WritePublicKey
	// path needs it). Re-use the pinned value rather than re-deriving.
	srcInputs := SrcInputsFn(opts.ProjectDir, opts.Arch, opts.Machine)
	hashes, err := resolve.ComputeAllHashes(dag, opts.Arch, opts.Machine, srcInputs, effectiveDistro)
	if err != nil {
		return nil, err
	}

	// Filter to requested units (and their deps). A name may also be a
	// unit of another distro's build that this one depends on (the
	// initramfs a Debian kernel embeds is an Alpine unit); those are
	// built by the nested build below rather than this one.
	var crossNamed map[yoestar.Environment][]string
	if len(names) > 0 {
		var mainNames []string
		mainNames, crossNamed = splitCrossTargets(dag, names)
		mainKeys := make([]yoestar.UnitKey, len(mainNames))
		for i, n := range mainNames {
			mainKeys[i] = dag.Key(n)
		}
		order, err = filterBuildOrder(dag, order, mainKeys)
		if err != nil {
			return nil, err
		}
	}

	// Any image left in the build order that the machine can't boot got
	// here by being swept into an unnamed full build (a named one already
	// errored above). Erroring here too would make full builds impossible
	// in any mixed-distro project — the evaluation-time failure, one
	// level up — so skip it and say so. A silent skip would be exactly
	// the silent failure we forbid. Runs after the filter so the notice
	// only fires for images this invocation would actually have built.
	order = skipUnbuildable(w, proj, order)

	// Decide once per unit what this build intends to do with it. The
	// cache check behind this is not cheap — on the apt path it globs
	// three levels into the pool — and it was previously recomputed by
	// the pre-scan, by each worker, and again by the dry-run.
	plans := planUnits(proj, order, hashes, opts, force)

	// Units this build needs from another distro's build come first:
	// their output is staged into the consumers' sysroots. Runs before
	// the dry-run report so that lists the nested builds too.
	crossRebuilt, err := buildCrossDeps(proj, dag, order, crossNamed, opts, w, force, nested)
	if err != nil {
		return nil, err
	}

	if opts.DryRun {
		// The user named only units of another distro's build; the
		// nested dry run above already listed everything.
		if len(order) == 0 && len(crossNamed) > 0 {
			return nil, nil
		}
		return nil, dryRun(w, effectiveDistro, nested, order, plans)
	}

	notify := func(key yoestar.UnitKey, status string) {
		if opts.OnEvent != nil {
			opts.OnEvent(BuildEvent{Key: key, Status: status})
		}
	}

	// Pre-scan: emit cached/waiting status for all units so the TUI
	// can show the full build queue before any work starts.
	for _, key := range order {
		if plans[key].reuseCache() {
			notify(key, "cached")
		} else {
			notify(key, "waiting")
		}
	}

	ctx := opts.Ctx
	if ctx == nil {
		ctx = context.Background()
	}

	parallel := opts.Parallel
	if parallel <= 0 {
		parallel = DefaultParallel
	}

	// Serialize the shared destination so parallel workers don't interleave
	// mid-line. buildOne layers its own per-unit executor.log on top of this.
	sw := &syncWriter{w: w}

	// orderSet bounds dependency accounting to units actually in this build
	// (a filtered build only includes a unit and its transitive deps).
	orderSet := make(map[yoestar.UnitKey]bool, len(order))
	for _, key := range order {
		orderSet[key] = true
	}

	// indeg[name] = number of not-yet-finished deps that are part of this
	// build. A unit becomes schedulable when it reaches zero — that is the
	// parallel analogue of the old topological for-loop.
	indeg := make(map[yoestar.UnitKey]int, len(order))
	for _, key := range order {
		c := 0
		for _, d := range dag.Nodes[key].Deps {
			if orderSet[d] {
				c++
			}
		}
		indeg[key] = c
	}

	var (
		mu sync.Mutex
		// rebuilt: units actually rebuilt this run, so dependents invalidate
		// their cache even when input hashes are unchanged. Read/written by
		// workers, so guarded by mu.
		rebuilt = map[yoestar.UnitKey]bool{}
		started = map[yoestar.UnitKey]bool{}
		// publishedPkg: a non-image unit published a package into that
		// distro's repo this run. imageRefreshed: an image unit of that
		// distro ran its own pre-assembly index regen. Together they
		// decide whether a distro's repo needs a single end-of-build
		// index refresh (package published but no image rebuilt it).
		// Each distro has its own repo and index. Guarded by mu.
		publishedPkg   = map[yoestar.Environment]bool{}
		imageRefreshed = map[yoestar.Environment]bool{}
		firstErr       error
		stop           bool // set on first failure or ctx cancel; no new work scheduled
		// progress counts units reached (cached or built) for the
		// "[building 34/133]" position indicator in the build log.
		progress atomic.Int64
	)
	total := len(order)

	sem := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	var launchReady func() // declared first; recurses via worker completion

	worker := func(key yoestar.UnitKey) {
		name := key.Name
		defer wg.Done()
		// Bound concurrent *work* here, not goroutine creation, so the
		// scheduler never blocks holding mu (which would deadlock).
		sem <- struct{}{}
		defer func() { <-sem }()

		mu.Lock()
		if stop {
			mu.Unlock()
			return
		}
		depRebuilt := false
		for _, d := range dag.Nodes[key].Deps {
			if rebuilt[d] {
				depRebuilt = true
				break
			}
		}
		for _, c := range dag.Nodes[key].Cross {
			if crossRebuilt[crossRebuiltKey(c.Environment, c.Unit)] {
				depRebuilt = true
				break
			}
		}
		mu.Unlock()

		plan := plans[key]
		unit, hash := plan.unit, plan.hash

		if err := ctx.Err(); err != nil {
			mu.Lock()
			if firstErr == nil {
				firstErr = fmt.Errorf("build cancelled")
			}
			stop = true
			mu.Unlock()
			return
		}

		built := false
		n := progress.Add(1)
		// depRebuilt is the one input the plan can't carry: a dependency
		// rebuilt during this run invalidates this unit even though its
		// own inputs are unchanged.
		if plan.reuseCache() && !depRebuilt {
			fmt.Fprintf(sw, "%-20s ⚡ [cached %d/%d units] %s\n", name, n, total, hash[:12])
		} else {
			fmt.Fprintf(sw, "%-20s 🔨 [building %d/%d units]\n", name, n, total)
			notify(key, "building")
			if err := buildOne(ctx, proj, dag, key, unit, hash, opts, sw); err != nil {
				notify(key, "failed")
				fmt.Fprintf(sw, "%-20s ❌ [failed] %v\n", name, err)
				blocked := blockedUnits(dag, key, order)
				if len(blocked) > 0 {
					fmt.Fprintf(sw, "  the following units depend on %s and cannot be built:\n", name)
					for _, b := range blocked {
						fmt.Fprintf(sw, "    - %s\n", b.Name)
					}
				}
				mu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("building %s: %w", name, err)
				}
				stop = true
				mu.Unlock()
				return
			}
			fmt.Fprintf(sw, "%-20s ✅ [done] %s\n", name, hash[:12])
			notify(key, "done")
			built = true
		}

		// Mark finished, release dependents, and schedule whatever that
		// unblocked. Done under mu so indeg/rebuilt stay consistent.
		mu.Lock()
		if built {
			rebuilt[key] = true
			switch unit.Class {
			case "image":
				// buildOne regenerated the index from the pool before
				// assembly, so the on-disk index is already current.
				imageRefreshed[key.Environment] = true
			case "container":
				// containers don't publish packages
			default:
				publishedPkg[key.Environment] = true
			}
		}
		for _, rd := range dag.Nodes[key].Rdeps {
			if orderSet[rd] {
				indeg[rd]--
			}
		}
		launchReady()
		mu.Unlock()
	}

	// launchReady starts every not-yet-started unit whose deps are all
	// finished. Caller must hold mu. Goroutines are cheap; the semaphore in
	// worker() is what actually bounds concurrency.
	launchReady = func() {
		if stop {
			return
		}
		for _, key := range order {
			if !started[key] && indeg[key] == 0 {
				started[key] = true
				wg.Add(1)
				go worker(key)
			}
		}
	}

	mu.Lock()
	launchReady()
	mu.Unlock()
	wg.Wait()

	if firstErr != nil {
		// The failing unit and its blocked dependents were already
		// reported to the writer by the worker that hit the error.
		return nil, firstErr
	}

	// If packages were published but no image rebuilt this run, the on-disk
	// index would otherwise lag the repo (an image refreshes it before
	// assembly; a direct package build has no such step). Regenerate it once
	// from what is on disk — O(repo), paid a single time, versus the former
	// per-publish regen that was O(units²).
	for _, env := range orderEnvironments(order) {
		if publishedPkg[env] && !imageRefreshed[env] {
			if err := refreshRepoIndex(proj, opts.ProjectDir, env, opts.Signer); err != nil {
				return nil, err
			}
		}
	}
	// Every unit here was built for this call's one distro, so the
	// caller, which knows that distro, needs only the names.
	rebuiltNames := make(map[string]bool, len(rebuilt))
	for k := range rebuilt {
		rebuiltNames[k.Name] = true
	}
	return rebuiltNames, nil
}

// unitPlan is what this build decided to do with one unit, computed once
// after hashing and read by everything downstream — the pre-scan that
// seeds the TUI, each worker, and the dry-run formatter.
//
// Deciding once matters for more than speed. When the cache check and
// the force rule are evaluated separately in three places, they can
// disagree: the pre-scan can report a unit cached while the worker
// rebuilds it, and the dry-run can promise something the real build does
// not do. Those disagreements read as caching bugs.
type unitPlan struct {
	unit *yoestar.Unit
	hash string
	// scopeDir is the build-tree subdirectory for this unit — an arch, a
	// machine name, or "noarch", per the unit's scope.
	scopeDir string
	// cached reports that a usable build already exists on disk.
	cached bool
	// forced reports that --force or --clean applies to this unit. Those
	// flags cover only what the user explicitly asked for; dependencies
	// pulled in behind a named target still use the cache.
	forced bool
	// noCache reports that this run was told to ignore the cache.
	noCache bool
}

// reuseCache reports whether the unit can be served from cache. A worker
// additionally rebuilds when one of the unit's own dependencies was
// rebuilt this run, which is not knowable until the build is underway.
func (p unitPlan) reuseCache() bool {
	return p.cached && !p.forced && !p.noCache
}

// planUnits computes the plan for every unit in the build order.
func planUnits(proj *yoestar.Project, order []yoestar.UnitKey, hashes map[yoestar.UnitKey]string, opts Options, force forceScope) map[yoestar.UnitKey]unitPlan {
	plans := make(map[yoestar.UnitKey]unitPlan, len(order))
	for _, key := range order {
		unit := proj.LookupUnit(key.Environment, key.Name)
		sd := ScopeDir(unit, opts.Arch, opts.Machine)
		plans[key] = unitPlan{
			unit:     unit,
			hash:     hashes[key],
			scopeDir: sd,
			cached:   CacheValid(proj, opts.ProjectDir, unit, sd, opts.Arch, hashes[key], key.Environment),
			forced:   (opts.Force || opts.Clean) && force.covers(key.Name),
			noCache:  opts.NoCache,
		}
	}
	return plans
}

// orderEnvironments returns the distros the units in order are built
// for, sorted.
func orderEnvironments(order []yoestar.UnitKey) []yoestar.Environment {
	seen := map[yoestar.Environment]bool{}
	var envs []yoestar.Environment
	for _, key := range order {
		if !seen[key.Environment] {
			seen[key.Environment] = true
			envs = append(envs, key.Environment)
		}
	}
	slices.Sort(envs)
	return envs
}

// publishPublicKeys writes the project's public key into the repo of
// every distro the units in order are built for.
func publishPublicKeys(proj *yoestar.Project, opts Options, order []yoestar.UnitKey) error {
	for _, env := range orderEnvironments(order) {
		repoDir := repo.RepoDistroDir(proj, opts.ProjectDir, env)
		if err := repo.WritePublicKey(repoDir, opts.Signer); err != nil {
			return fmt.Errorf("publishing project public key for %s: %w", env, err)
		}
	}
	return nil
}

// refreshRepoIndex regenerates the project repo's package index for distro
// from whatever is currently on disk. Both backends defer index generation
// out of the publish path, so this is what makes a freshly published package
// visible to apk/apt; it runs at the end of a build and again before image
// assembly consumes the repo.
func refreshRepoIndex(proj *yoestar.Project, projectDir string, distro yoestar.Environment, signer *artifact.Signer) error {
	format, err := distro.PackageFormat()
	if err != nil {
		return fmt.Errorf("refresh index: %w", err)
	}
	if format == yoestar.PackageNone {
		return nil
	}
	repoDir := repo.RepoDistroDir(proj, projectDir, distro)
	switch format {
	case yoestar.PackageDeb:
		codename, err := proj.CodenameForDistro(distro)
		if err != nil {
			return fmt.Errorf("refresh %s index: %w", distro, err)
		}
		if err := repo.GenerateDebianIndex(repo.DebRepoOptions{
			RepoDir:    repoDir,
			Codename:   codename,
			Components: []string{"main"},
			Arches:     arch.DebRepoArches(),
		}); err != nil {
			return fmt.Errorf("refresh %s index: %w", distro, err)
		}
	case yoestar.PackageAPK:
		if err := repo.GenerateAllIndexes(repoDir, signer); err != nil {
			return fmt.Errorf("refresh %s index: %w", distro, err)
		}
	default:
		return fmt.Errorf("refresh %s index: no index generator for package format %q", distro, format)
	}
	return nil
}

// buildLogTailLines bounds how much of a failed unit's build.log is echoed
// inline. Enough to capture the compiler/configure error and its context
// without burying the terminal (or a CI log) in the full transcript; the
// path is always printed so the complete log stays one open away.
const buildLogTailLines = 50

// reportBuildFailure surfaces a failed unit's build.log at the point of
// failure. In verbose mode the log was already streamed to the terminal as
// it ran, so only the path is noted. Otherwise the log lived only on disk —
// useless when the build ran somewhere ephemeral like CI, where the runner
// (and its filesystem) is discarded after the job — so echo the tail inline
// so the actual error is visible from stdout alone.
func reportBuildFailure(w io.Writer, unitName, taskName, logPath string, verbose bool) {
	// Lead with the failing unit and task. Parallel builds interleave task
	// lines from several units on the shared writer, and the log path names a
	// scope dir that may not obviously match the unit, so without this header
	// the reader cannot tell which unit actually failed.
	fmt.Fprintf(w, "  ❌ FAILED: %s task: %s\n", unitName, taskName)
	fmt.Fprintf(w, "  build log: %s\n", logPath)
	if verbose {
		return
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		return
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return
	}
	if len(lines) > buildLogTailLines {
		lines = lines[len(lines)-buildLogTailLines:]
		fmt.Fprintf(w, "  ── build.log (last %d lines) ──\n", buildLogTailLines)
	} else {
		fmt.Fprintf(w, "  ── build.log ──\n")
	}
	for _, ln := range lines {
		fmt.Fprintf(w, "  │ %s\n", ln)
	}
	fmt.Fprintf(w, "  ──\n")
}

func buildOne(ctx context.Context, proj *yoestar.Project, dag *resolve.DAG, key yoestar.UnitKey, unit *yoestar.Unit, hash string, opts Options, w io.Writer) (buildErr error) {
	sd := ScopeDir(unit, opts.Arch, opts.Machine)
	// The unit is built for the environment its key names. opts is this
	// call's own copy, so everything below reads the unit's environment
	// from it.
	opts.Environment = key.Environment
	distro := key.Environment
	buildDir := UnitBuildDir(opts.ProjectDir, sd, unit.Name, distro)
	EnsureDir(buildDir)

	// Write initial build metadata; update on completion.
	buildStart := time.Now()
	meta := initBuildMeta(buildDir, hash, buildStart)
	WriteMeta(buildDir, meta)
	defer func() {
		now := time.Now()
		meta.Finished = &now
		meta.Duration = now.Sub(buildStart).Seconds()
		meta.DiskBytes = DirSize(buildDir)
		// For non-image units this is the destdir (what goes into the .apk).
		// For image units the destdir contains both `rootfs/` (actual file
		// content) and `<name>.img` (the assembled disk image, sized by the
		// machine's partition spec); we report just the rootfs walk so the
		// TUI's SIZE column reflects "what's installed" rather than the
		// partition's reserved free space.
		installedRoot := filepath.Join(buildDir, "destdir")
		if unit.Class == "image" {
			installedRoot = filepath.Join(installedRoot, "rootfs")
		}
		meta.InstalledBytes = DirSize(installedRoot)
		// Persist live source state so the TUI can render pin/dev
		// Persist the toggle decision, not a live observation. The
		// build itself runs configure/make/etc. which sprinkles
		// untracked artifacts in the src tree — DetectState would see
		// those as dev-dirty, but the user never toggled to dev, so
		// the persisted state should stay pin. Only DevToUpstream and
		// DevToPin change the toggle decision; the build write just
		// records whichever was already in effect.
		cachedState := source.State(meta.SourceState)
		if cachedState == source.StateEmpty {
			cachedState = source.StatePin
		}
		if next := finalizeSourceState(filepath.Join(buildDir, "src"), cachedState); next != source.StateEmpty {
			meta.SourceState = string(next)
		}
		// For dev units, capture `git describe --dirty --always` so the
		// TUI's SOURCE line and the build log can show a meaningful
		// reference (e.g. v3.4.1-3-gabc1234-dirty). Empty for pin units
		// — there's nothing useful to describe against the upstream tag.
		if source.IsDev(source.State(meta.SourceState)) {
			meta.SourceDescribe = source.SrcDescribe(filepath.Join(buildDir, "src"))
		}
		if ctx.Err() != nil {
			meta.Status = "cancelled"
		} else if buildErr != nil {
			meta.Status = "failed"
			meta.Error = buildErr.Error()
		} else {
			meta.Status = "complete"
		}
		WriteMeta(buildDir, meta)
	}()

	// Write executor output to executor.log so TUI detail view can show it
	// even for CLI builds.
	outputPath := filepath.Join(buildDir, "executor.log")
	outputFile, err := os.Create(outputPath)
	if err != nil {
		return fmt.Errorf("creating output log: %w", err)
	}
	defer outputFile.Close()
	w = io.MultiWriter(w, outputFile)

	// Open build log. In verbose mode, tee to terminal + log file.
	// In normal mode, log only — on error, print the log path.
	logPath := filepath.Join(buildDir, "build.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		return fmt.Errorf("creating build log: %w", err)
	}
	defer logFile.Close()

	var logW io.Writer
	if opts.Verbose {
		logW = io.MultiWriter(w, logFile)
	} else {
		logW = logFile
	}

	srcDir := filepath.Join(buildDir, "src")
	destDir := filepath.Join(buildDir, "destdir")

	// Resolve container image early so destdir cleanup can recover from
	// root-owned files left by a previous failed image build.
	containerImage := containerImageFor(proj, unit, unit.Container, opts.Arch, opts.Environment)

	// No post-image chown-back-to-host defer. The image class deliberately
	// preserves per-file ownership from each apk's tar headers so that
	// destdir/rootfs inspects with the same uid/gid the booted system
	// sees — see docs/security.md and docs/comparisons.md. The next
	// build's container.RemoveDir below handles cleanup via the container if
	// host-side RemoveAll hits EACCES on root- or service-user-owned
	// files; that's slower than a plain rm but correct, and it's what
	// makes the visibility-vs-cleanup tradeoff workable.

	if opts.Clean {
		if err := container.RemoveDir(ctx, srcDir, opts.ProjectDir, containerImage); err != nil {
			return fmt.Errorf("removing srcdir: %w", err)
		}
	}

	// Always start with an empty destdir.
	if err := container.RemoveDir(ctx, destDir, opts.ProjectDir, containerImage); err != nil {
		return fmt.Errorf("removing destdir: %w", err)
	}
	if err := EnsureDir(destDir); err != nil {
		return fmt.Errorf("creating destdir: %w", err)
	}

	// Prepare source (fetch + extract + patch, or reuse dev source).
	// Units without a source field (e.g., musl) skip this step.
	if unit.Source != "" {
		// Look up the unit's previous BuildMeta so Prepare can honor
		// dev-mode state without re-running source.DetectState
		// itself — the cache is the trusted signal here, set by the
		// internal/dev.go toggle.
		var cachedSourceState string
		if meta := ReadMeta(buildDir); meta != nil {
			cachedSourceState = meta.SourceState
		}
		if _, err := source.Prepare(opts.ProjectDir, sd, opts.Environment, unit, cachedSourceState, proj.SourceMirrors, w); err != nil {
			return fmt.Errorf("preparing source: %w", err)
		}
	} else {
		EnsureDir(srcDir)
	}

	// Skip only when there's genuinely nothing to produce. Companion
	// units with no tasks but services=[...] need to fall through to
	// CreateAPK so materializeServiceSymlinks bakes the runlevel
	// symlinks; the task loop below tolerates an empty Tasks slice.
	if len(unit.Tasks) == 0 && len(unit.Services) == 0 {
		fmt.Fprintf(w, "  (no tasks for %s class %q)\n", unit.Name, unit.Class)
		return nil
	}

	// Assemble per-unit sysroot from transitive deps. An image installs
	// its packages from $REPO and runs only the build container's own
	// tools (apk, mkfs.ext4, sfdisk), so it gets an empty sysroot: staging
	// its closure there would put the image's libraries on the tools'
	// LD_LIBRARY_PATH, and a source-built libext2fs older than the
	// container's e2fsprogs breaks mkfs.ext4.
	sysroot := filepath.Join(buildDir, "sysroot")
	if unit.Class == "image" {
		if err := os.RemoveAll(sysroot); err != nil {
			return fmt.Errorf("clearing sysroot: %w", err)
		}
		if err := os.MkdirAll(sysroot, 0o755); err != nil {
			return fmt.Errorf("creating sysroot: %w", err)
		}
	} else if err := AssembleSysroot(sysroot, dag, key, opts.ProjectDir, opts.Arch, opts.Machine); err != nil {
		return fmt.Errorf("assembling sysroot: %w", err)
	}
	projVars := proj.TemplateVars(opts.Machine, opts.Environment)

	env := map[string]string{
		"PREFIX":  "/usr",
		"DESTDIR": "/build/destdir",
		"NPROC":   NProc(),
		"ARCH":    opts.Arch,
		"MACHINE": opts.Machine,
		// The consuming image's effective distro, so a build-twice
		// source unit can branch on it (e.g. base-files giving root a
		// bash login shell on Debian but the busybox /bin/sh on
		// Alpine). Already a unit-hash input, so this only surfaces what
		// the cache key already distinguishes.
		"DISTRO":  string(opts.Environment),
		"CONSOLE": projVars["console"],
		"HOME":    "/tmp",
		"PATH":    "/build/sysroot/usr/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		// Debian's multiarch layout puts arch-specific libs, .pc files,
		// and the core dynamic loader under /usr/lib/<tuple>/ and
		// /lib/<tuple>/. Include those alongside the legacy /usr/lib
		// paths so debian-feed deps (liblzma-dev's liblzma.pc,
		// libssl-dev's libssl.pc, libc6's ld-linux) are visible to
		// pkg-config / ld / rtld during builds. Alpine ignores the
		// multiarch paths since they don't exist in its sysroot.
		"PKG_CONFIG_PATH": fmt.Sprintf("/build/sysroot/usr/lib/pkgconfig:/build/sysroot/usr/lib/%s/pkgconfig:/usr/lib/pkgconfig:/usr/lib/%s/pkgconfig", arch.Multiarch(opts.Arch), arch.Multiarch(opts.Arch)),
		// Debian/Ubuntu put arch-specific headers (e.g. openssl's
		// opensslconf.h) under /usr/include/<tuple>/, the include-side
		// analog of the multiarch lib dirs below. Add it so dep -dev
		// headers resolve; alpine ignores the path (it doesn't exist).
		"CFLAGS":          fmt.Sprintf("-I/build/sysroot/usr/include -I/build/sysroot/usr/include/%s", arch.Multiarch(opts.Arch)),
		"CPPFLAGS":        fmt.Sprintf("-I/build/sysroot/usr/include -I/build/sysroot/usr/include/%s", arch.Multiarch(opts.Arch)),
		"LDFLAGS":         fmt.Sprintf("-L/build/sysroot/usr/lib -L/build/sysroot/usr/lib/%s -L/build/sysroot/lib/%s", arch.Multiarch(opts.Arch), arch.Multiarch(opts.Arch)),
		"LD_LIBRARY_PATH": fmt.Sprintf("/build/sysroot/usr/lib:/build/sysroot/usr/lib/%s:/build/sysroot/lib/%s", arch.Multiarch(opts.Arch), arch.Multiarch(opts.Arch)),
		"PYTHONPATH":      "/build/sysroot/usr/lib/python3.12/site-packages",
		"REPO":            filepath.Join("/project", repoRelPath(proj, opts.ProjectDir), string(opts.Environment)),
	}

	// Expose the release codename to the build as $CODENAME so the image
	// class's mmdebstrap invocation targets the same release the repo
	// emitter stamps, both sourced from the project's apt_feed. Only
	// meaningful for deb distros (Debian, Ubuntu); an alpine build
	// has no apt_feed and skips it. Errors loudly if an apt build can't
	// resolve a codename — the rootfs assembly can't proceed without one.
	format, err := opts.Environment.PackageFormat()
	if err != nil {
		return fmt.Errorf("building %s: %w", unit.Name, err)
	}
	if format == yoestar.PackageDeb {
		codename, serr := proj.CodenameForDistro(opts.Environment)
		if serr != nil {
			return fmt.Errorf("resolving %s release: %w", opts.Environment, serr)
		}
		env["CODENAME"] = codename
	}

	// Expose the project's signing key info so units that need to ship the
	// public key (e.g., base-files installs it under /etc/apk/keys/) can
	// find it without hard-coding paths. YOE_KEYS_DIR is a directory; the
	// key file is YOE_KEY_NAME inside it. Both are unset when the build
	// runs without a Signer (apk add then needs --allow-untrusted).
	if opts.Signer != nil {
		env["YOE_KEYS_DIR"] = filepath.Join("/project", repoRelPath(proj, opts.ProjectDir), string(opts.Environment), "keys")
		env["YOE_KEY_NAME"] = opts.Signer.KeyName
	}

	// Merge unit-level environment variables (from classes like go_binary)
	for k, v := range unit.EnvVars {
		env[k] = v
	}

	// For container units, set the host working directory to the .star file's
	// directory so docker build can find the Dockerfile.
	hostDir := ""
	if unit.Class == "container" && unit.DefinedIn != "" {
		hostDir = unit.DefinedIn
	}

	// Resolve cache dir mounts: unit's cache_dirs maps container paths to
	// subdirectory names under the project's cache directory.
	var cacheDirs map[string]string
	if len(unit.CacheDirs) > 0 {
		cacheDirs = make(map[string]string, len(unit.CacheDirs))
		for containerPath, subdir := range unit.CacheDirs {
			hostPath := filepath.Join(opts.ProjectDir, "cache", subdir)
			os.MkdirAll(hostPath, 0755)
			cacheDirs[hostPath] = containerPath
		}
	}

	// Build the template context data map for install_file / install_template.
	// Unit identity fields + auto-populated machine/arch/console/project,
	// with unit.Extra kwargs overriding on collision.
	tctxData := BuildTemplateContext(unit, opts.Arch, opts.Machine, projVars["console"], projVars["project"], projVars["project_version"], string(opts.Environment), projVars["base_version"])

	// Image assembly reads the project repo's package index (apt's
	// Packages, apk's APKINDEX). Regenerate it from what is on disk
	// before assembling so the index can never lag the repo: index
	// generation is deferred out of the publish path, so an image-only
	// rebuild (nothing published) would otherwise reuse whatever the last
	// refresh left. A stale stanza for a package that has since been
	// removed makes the solver resolve to a version whose file no longer
	// exists and abort the whole rootfs ("Failed to stat ... No such file
	// or directory"). Both generators scan the tree, so a refresh here
	// always matches what is actually on disk.
	// A unit that sets needs_repo installs from the repo the same way.
	if unit.Class == "image" || unit.NeedsRepo {
		if err := refreshRepoIndex(proj, opts.ProjectDir, opts.Environment, opts.Signer); err != nil {
			return err
		}
	}

	// Architecture the build container runs as. A unit with
	// container_arch="host" (e.g. go_binary, which cross-compiles via GOARCH
	// inside a host-native toolchain) always runs the container at the host
	// arch regardless of the target arch; container_arch="target" runs a
	// foreign-arch container under QEMU. This must match the arch baked into
	// the resolved image name for yoe-local containers (containerImageFor)
	// and decides the explicit --platform passed to docker.
	sandboxArch := opts.Arch
	if unit.ContainerArch == "host" {
		sandboxArch = Arch()
	}

	// Tasks tagged for other distros are not this build's work. Filter
	// first so the "[n/N] task:" counter reflects what actually runs.
	tasks := make([]yoestar.Task, 0, len(unit.Tasks))
	for _, t := range unit.Tasks {
		if t.AppliesToDistro(opts.Environment) {
			tasks = append(tasks, t)
		}
	}

	// Execute tasks
	for ti, t := range tasks {
		// Lead with the unit name (same column as the [building]/[done]
		// status lines): parallel builds interleave these task lines from
		// several units on the shared writer, so the name is what tells you
		// which unit a given task line belongs to.
		fmt.Fprintf(w, "%-20s [%d/%d] task: %s\n", unit.Name, ti+1, len(tasks), t.Name)
		fmt.Fprintf(logW, "  task: %s (%d steps)\n", t.Name, len(t.Steps))

		// Per-task container override
		taskContainer := containerImage
		if t.Container != "" {
			taskContainer = containerImageFor(proj, unit, t.Container, opts.Arch, opts.Environment)
		}

		for i, step := range t.Steps {
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("build cancelled")
			}

			if step.Install != nil {
				fmt.Fprintf(logW, "    [%d/%d] %s\n", i+1, len(t.Steps), installStepLabel(step.Install))
				// doInstallStep runs on the host, not in the sandbox, so
				// override path-valued env vars that would otherwise point
				// at container-side bind mounts (/build/...).
				hostEnv := make(map[string]string, len(env)+3)
				for k, v := range env {
					hostEnv[k] = v
				}
				hostEnv["DESTDIR"] = destDir
				hostEnv["SRCDIR"] = srcDir
				hostEnv["SYSROOT"] = sysroot
				if err := doInstallStep(unit, step.Install, tctxData, hostEnv); err != nil {
					reportBuildFailure(w, unit.Name, t.Name, logPath, opts.Verbose)
					return fmt.Errorf("task %s: %w", t.Name, err)
				}
				continue
			}

			if step.Command != "" {
				fmt.Fprintf(logW, "    [%d/%d] %s\n", i+1, len(t.Steps), step.Command)
				cfg := &SandboxConfig{
					Ctx:        ctx,
					Arch:       sandboxArch,
					Container:  taskContainer,
					Sandbox:    unit.Sandbox,
					Shell:      unit.Shell,
					SrcDir:     srcDir,
					DestDir:    destDir,
					Sysroot:    sysroot,
					Env:        env,
					ProjectDir: opts.ProjectDir,
					HostDir:    hostDir,
					CacheDirs:  cacheDirs,
					Stdout:     logW,
					Stderr:     logW,
				}
				if err := RunInSandbox(cfg, step.Command); err != nil {
					reportBuildFailure(w, unit.Name, t.Name, logPath, opts.Verbose)
					return err
				}
			} else if step.Fn != nil {
				fmt.Fprintf(logW, "    [%d/%d] fn: %s\n", i+1, len(t.Steps), step.Fn.Name())
				cfg := &SandboxConfig{
					Ctx:        ctx,
					Arch:       sandboxArch,
					Container:  taskContainer,
					Sandbox:    unit.Sandbox,
					Shell:      unit.Shell,
					SrcDir:     srcDir,
					DestDir:    destDir,
					Sysroot:    sysroot,
					Env:        env,
					ProjectDir: opts.ProjectDir,
					HostDir:    hostDir,
					CacheDirs:  cacheDirs,
					Stdout:     logW,
					Stderr:     logW,
				}
				thread := NewBuildThread(ctx, cfg, RealExecer{})
				if _, err := starlark.Call(thread, step.Fn, nil, nil); err != nil {
					reportBuildFailure(w, unit.Name, t.Name, logPath, opts.Verbose)
					return fmt.Errorf("task %s: %w", t.Name, err)
				}
			}
		}
	}

	// Package the output and publish to the local repo. Then stage
	// destdir for downstream units' per-unit sysroots.
	//
	// Branch by the consuming image's effective distro, not the unit's
	// own Distro tag. A source unit visible to every distro (Distro
	// unset) builds once per distro that reaches it (the build-twice
	// model) and packages in that distro's native format: .deb for a
	// Debian image, .apk otherwise — so module-core's bash becomes a
	// .deb in a Debian closure and a .apk in an Alpine closure. Feed
	// passthrough units only ever appear in their own distro's closure,
	// so EffectiveDistro matches their tag and the branch is unchanged
	// for them.
	if unit.Class != "image" && unit.Class != "container" {
		switch format {
		case yoestar.PackageDeb:
			if err := packageDeb(unit, destDir, srcDir, buildDir, opts, proj, w); err != nil {
				return fmt.Errorf("packaging deb: %w", err)
			}
		case yoestar.PackageAPK:
			if err := packageAPK(unit, destDir, sysroot, srcDir, buildDir, opts, proj, w); err != nil {
				return err
			}
		case yoestar.PackageNone:
			// Nothing to publish; the staged output below is the result.
		default:
			return fmt.Errorf("packaging %s: no packager for package format %q", unit.Name, format)
		}

		if err := StageSysroot(destDir, buildDir); err != nil {
			fmt.Fprintf(w, "  ⚠️  (warning: sysroot staging failed: %v)\n", err)
		}
	}

	return nil
}

// packageAPK is the alpine-side packaging branch — extracted from the
// inline body when the deb branch was added. Repacks the upstream apk
// when PassthroughAPK is set, else builds a fresh apk from destdir.
func packageAPK(unit *yoestar.Unit, destDir, sysroot, srcDir, buildDir string, opts Options, proj *yoestar.Project, w io.Writer) error {
	archDir := RepoArchDir(unit, opts.Arch)
	var (
		apkPath string
		err     error
	)
	if unit.PassthroughAPK != "" {
		srcAPK := filepath.Join(srcDir, unit.PassthroughAPK)
		apkPath, err = artifact.RepackAPK(unit, srcAPK, filepath.Join(buildDir, "pkg"), opts.Signer)
		if err != nil {
			return fmt.Errorf("repacking upstream apk: %w", err)
		}
		if a, aerr := artifact.ReadAPKArch(srcAPK); aerr == nil && a != "" {
			archDir = a
		}
	} else {
		apkPath, err = artifact.CreateAPK(unit, destDir, sysroot, filepath.Join(buildDir, "pkg"), archDir, opts.ProjectCommit, opts.Signer)
		if err != nil {
			return fmt.Errorf("creating apk: %w", err)
		}
	}
	fmt.Fprintf(w, "  📦 %s\n", filepath.Base(apkPath))

	repoDir := repo.RepoDistroDir(proj, opts.ProjectDir, opts.Environment)
	if err := repo.Publish(apkPath, repoDir, archDir, opts.Signer); err != nil {
		return fmt.Errorf("publishing to repo: %w", err)
	}
	return nil
}

// packageDeb is the debian-side packaging branch. PassthroughDeb units
// (mirror-verbatim from a apt_feed) copy the upstream .deb into the
// project pool. Project source units run dpkg-deb --build over destDir.
func packageDeb(unit *yoestar.Unit, destDir, srcDir, buildDir string, opts Options, proj *yoestar.Project, w io.Writer) error {
	pkgDir := filepath.Join(buildDir, "pkg")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		return fmt.Errorf("mkdir pkg: %w", err)
	}

	var debPath string
	if unit.PassthroughDeb != "" {
		// Mirror-verbatim: copy the upstream .deb out of srcDir to
		// the project pool. R15 SHA256 verification fires here.
		src := filepath.Join(srcDir, unit.PassthroughDeb)
		if unit.SHA256 != "" {
			if err := repo.VerifyMirrorSHA256(src, unit.SHA256); err != nil {
				return err
			}
		}
		debPath = filepath.Join(pkgDir, unit.PassthroughDeb)
		if err := fsutil.CopyFileAtomic(src, debPath, 0644); err != nil {
			return fmt.Errorf("copy passthrough deb: %w", err)
		}
	} else {
		// Build from destDir. Derive control fields from the unit's
		// metadata; for v1 we use the unit name, version, runtime
		// deps, and project maintainer.
		debArch := arch.Deb(opts.Arch)
		fname := fmt.Sprintf("%s_%s_%s.deb", unit.Name, unit.Version, debArch)
		debPath = filepath.Join(pkgDir, fname)

		c := deb.Control{
			Package:      unit.Name,
			Version:      unit.Version,
			Architecture: debArch,
			Maintainer:   "Yoe <build@yoe.local>",
			Description:  unit.Description,
			Depends:      strings.Join(unit.RuntimeDeps, ", "),
			Provides:     debProvides(unit.Provides, unit.Version),
		}
		if c.Description == "" {
			c.Description = unit.Name
		}
		// Bake systemd service wants symlinks before dpkg-deb sees
		// destDir (yoe's "services follow packages" pattern).
		if err := deb.MaterializeSystemdServiceSymlinks(destDir, "", unit.Services); err != nil {
			return fmt.Errorf("service symlinks: %w", err)
		}
		// Record the unit's config files so dpkg preserves locally
		// modified copies across upgrades.
		if err := deb.WriteConffiles(destDir, unit.Conffiles); err != nil {
			return err
		}
		if err := deb.BuildDeb(destDir, c, debPath, ""); err != nil {
			return fmt.Errorf("BuildDeb: %w", err)
		}
	}
	fmt.Fprintf(w, "  📦 %s\n", filepath.Base(debPath))

	// Publish into the project pool. The per-arch Packages + Release +
	// InRelease are regenerated once the build finishes, or just before an
	// image consumes the repo.
	codename, err := proj.CodenameForDistro(opts.Environment)
	if err != nil {
		return fmt.Errorf("packaging deb: %w", err)
	}
	repoDir := repo.RepoDistroDir(proj, opts.ProjectDir, opts.Environment)
	publishOpts := repo.DebRepoOptions{
		RepoDir:    repoDir,
		Codename:   codename,
		Components: []string{"main"},
		Arches:     arch.DebRepoArches(),
	}
	if err := repo.PublishDeb(debPath, publishOpts, "main"); err != nil {
		return fmt.Errorf("PublishDeb: %w", err)
	}
	return nil
}

// debProvides emits a unit's Provides as versioned self-provides:
// "libssl3" with unit version 3.4.1 becomes "libssl3 (= 3.4.1)". apt
// enforces that an unversioned Provides cannot satisfy a versioned
// Depends (e.g. a feed package's "libssl3 (>= 3.0.0)"), so a
// source-built unit that owns a SONAME-style virtual must declare the
// version it provides or apt rejects the closure as unmet. An entry
// that already carries an explicit "(...)" version is passed through
// untouched. The Alpine path is intentionally not versioned this way —
// apk resolves library deps through auto-generated SONAME provides, and
// the manual names there only claim Alpine's package names to avoid
// file conflicts.
func debProvides(provides []string, version string) string {
	if len(provides) == 0 {
		return ""
	}
	out := make([]string, 0, len(provides))
	for _, p := range provides {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if strings.Contains(p, "(") {
			out = append(out, p) // already versioned/qualified
			continue
		}
		out = append(out, fmt.Sprintf("%s (= %s)", p, version))
	}
	return strings.Join(out, ", ")
}

func copyDebFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func filterBuildOrder(dag *resolve.DAG, fullOrder []yoestar.UnitKey, targets []yoestar.UnitKey) ([]yoestar.UnitKey, error) {
	needed := make(map[yoestar.UnitKey]bool)
	for _, key := range targets {
		if _, ok := dag.Nodes[key]; !ok {
			return nil, fmt.Errorf("unit %q not found", key.Name)
		}
		needed[key] = true
		deps, _ := dag.DepsOf(key)
		for _, d := range deps {
			needed[d] = true
		}
	}

	var filtered []yoestar.UnitKey
	for _, key := range fullOrder {
		if needed[key] {
			filtered = append(filtered, key)
		}
	}
	return filtered, nil
}

// splitCrossTargets separates the named targets this distro's graph has
// from those that exist only in another distro's graph that this one
// depends on, keyed by that distro. A name found in neither stays with
// the first group, so the usual "not found" error reports it.
func splitCrossTargets(dag *resolve.DAG, names []string) (mainNames []string, crossNamed map[yoestar.Environment][]string) {
	crossNamed = map[yoestar.Environment][]string{}
	for _, name := range names {
		if _, ok := dag.Nodes[dag.Key(name)]; ok {
			mainNames = append(mainNames, name)
			continue
		}
		found := false
		for _, d := range dag.CrossDistros(nil) {
			cdag, err := dag.CrossDAG(d)
			if err != nil {
				continue
			}
			if _, ok := cdag.Nodes[cdag.Key(name)]; ok {
				crossNamed[d] = append(crossNamed[d], name)
				found = true
				break
			}
		}
		if !found {
			mainNames = append(mainNames, name)
		}
	}
	return mainNames, crossNamed
}

func crossRebuiltKey(distro yoestar.Environment, unit string) string {
	return string(distro) + ":" + unit
}

// buildCrossDeps builds what the units in order need from other distros'
// builds, plus any target the user named in those builds, as one nested
// build per distro. It returns the units those builds rebuilt, keyed by
// crossRebuiltKey, so a consumer rebuilds when its dependency did even
// if no input hash changed.
//
// The nested build uses the same signer, machine, arch, context, and
// parallelism, and writes to its own distro's build tree and repo —
// including the public key and index a unit that installs from the repo
// needs, which buildUnits sets up for whichever distro it runs.
func buildCrossDeps(proj *yoestar.Project, dag *resolve.DAG, order []yoestar.UnitKey, crossNamed map[yoestar.Environment][]string, opts Options, w io.Writer, force forceScope, nested bool) (map[string]bool, error) {
	targets := map[yoestar.Environment][]string{}
	seen := map[string]bool{}
	add := func(distro yoestar.Environment, unit string) {
		if k := crossRebuiltKey(distro, unit); !seen[k] {
			seen[k] = true
			targets[distro] = append(targets[distro], unit)
		}
	}
	for _, key := range order {
		name := key.Name
		node := dag.Nodes[key]
		if len(node.Cross) == 0 {
			continue
		}
		if nested {
			return nil, fmt.Errorf("%s needs %s from %s in turn; cross-distro dependencies go one level deep",
				name, node.Cross[0].Unit, node.Cross[0].Environment)
		}
		if err := dag.CheckCross(key); err != nil {
			return nil, err
		}
		for _, c := range node.Cross {
			add(c.Environment, c.Unit)
		}
	}
	for d, names := range crossNamed {
		for _, n := range names {
			add(d, n)
		}
	}
	if len(targets) == 0 {
		return nil, nil
	}

	distros := make([]yoestar.Environment, 0, len(targets))
	for d := range targets {
		distros = append(distros, d)
	}
	slices.Sort(distros)

	rebuilt := map[string]bool{}
	for _, d := range distros {
		sub := opts
		sub.Environment = d
		if !opts.DryRun {
			fmt.Fprintf(w, "building %s for %s, needed by this %s build\n",
				strings.Join(targets[d], ", "), d, opts.Environment)
		}
		rb, err := buildUnits(proj, targets[d], sub, w, force, true)
		if err != nil {
			return nil, fmt.Errorf("%s build: %w", d, err)
		}
		for n := range rb {
			rebuilt[crossRebuiltKey(d, n)] = true
		}
	}
	return rebuilt, nil
}

// skipUnbuildable drops images the selected machine cannot boot from the
// build order, printing one notice per skipped image.
func skipUnbuildable(w io.Writer, proj *yoestar.Project, order []yoestar.UnitKey) []yoestar.UnitKey {
	kept := make([]yoestar.UnitKey, 0, len(order))
	for _, name := range order {
		if u := proj.LookupUnit(name.Environment, name.Name); u.NotBuildable() {
			fmt.Fprintf(w, "note: skipping image %q (distro %q) — not buildable on %s\n",
				u.Name, u.Environment.Tag(), u.UnbuildableMachineClause())
			continue
		}
		kept = append(kept, name)
	}
	return kept
}

// blockedUnits returns units remaining in the build order that transitively
// depend on the failed unit.
func blockedUnits(dag *resolve.DAG, failed yoestar.UnitKey, order []yoestar.UnitKey) []yoestar.UnitKey {
	rdeps, err := dag.RdepsOf(failed)
	if err != nil {
		return nil
	}
	rdepSet := make(map[yoestar.UnitKey]bool, len(rdeps))
	for _, r := range rdeps {
		rdepSet[r] = true
	}
	// Return in build order for clarity
	var blocked []yoestar.UnitKey
	for _, name := range order {
		if rdepSet[name] {
			blocked = append(blocked, name)
		}
	}
	return blocked
}

// dryRun formats the plan the executor would carry out. It decides
// nothing: everything it prints was settled by planUnits, so what the
// user is shown cannot disagree with what a real build would do.
func dryRun(w io.Writer, distro yoestar.Environment, nested bool, order []yoestar.UnitKey, plans map[yoestar.UnitKey]unitPlan) error {
	if nested {
		fmt.Fprintf(w, "Dry run — would first build for %s, for units that depend on that build:\n", distro)
	} else {
		fmt.Fprintln(w, "Dry run — would build in this order:")
	}
	for _, key := range order {
		p := plans[key]
		cached := ""
		if p.reuseCache() {
			cached = " [cached, skip]"
		}
		fmt.Fprintf(w, "  %-20s [%s] %s%s\n", key.Name, p.unit.Class, p.hash[:12], cached)
	}
	return nil
}

// containerImageFor returns the docker image tag to run `ref` in on
// behalf of `unit`. Resolution goes through resolve.ResolveContainer, so
// the image this runs is the one the DAG scheduled a build for.
//
// A project container unit becomes yoe/<name>:<version>-<arch>. An
// external reference, or a name this project does not define, is used
// verbatim.
func containerImageFor(proj *yoestar.Project, unit *yoestar.Unit, ref, targetArch string, effectiveDistro yoestar.Environment) string {
	r := resolve.ResolveContainer(proj, unit, ref, effectiveDistro)
	if r.Name == "" || r.External || r.Unit == nil {
		return r.Name
	}
	// container_arch="host" runs a host-native container regardless of
	// the target arch (go_binary cross-compiles via GOARCH inside one),
	// so the tag has to name the host's image.
	imageArch := targetArch
	if unit.ContainerArch == "host" {
		imageArch = Arch()
	}
	return fmt.Sprintf("yoe/%s:%s-%s", r.Name, r.Unit.Version, imageArch)
}

// --- Simple file-based cache ---

// IsBuildCached reports whether the unit's build directory records a
// completed build at this input hash.
//
// build.json is the single record of what happened to a unit. There used
// to be a second one — a .yoe-hash marker file holding exactly
// meta.Hash whenever meta.Status was "complete" — and two records of one
// fact can disagree. Any .yoe-hash left over from an older yoe is simply
// ignored.
//
// This checks the marker only. A unit that also publishes a package
// needs CacheValid, which additionally confirms the package is still
// there.
func IsBuildCached(projectDir, arch, name, hash string, distro yoestar.Environment) bool {
	meta := ReadMeta(UnitBuildDir(projectDir, arch, name, distro))
	return meta != nil && meta.Status == "complete" && meta.Hash == hash
}

// CacheValid reports whether a unit's cached build is still usable. The cache
// marker alone is not sufficient: for units that publish an .apk, the marker
// can outlive the apk (deleted manually, or written racily by a parallel run
// while the actual build was cancelled). When the apk is gone, the cache is
// stale and the unit must be rebuilt. This is what the executor decides
// rebuilds on, so anything reporting a unit's status to the user (the TUI's
// units list) must use it rather than IsBuildCached — otherwise it shows
// "cached" for units the next build rebuilds.
//
// CacheValid takes both scopeDir (build-tree subdir, may be a machine name)
// and arch (the actual target architecture) because they diverge for
// machine-scoped units: the build cache lives under build/<machine>/, but
// the apk lives under repo/.../<arch>/.
func CacheValid(proj *yoestar.Project, projectDir string, unit *yoestar.Unit, scopeDir, a, hash string, distro yoestar.Environment) bool {
	if !IsBuildCached(projectDir, scopeDir, unit.Name, hash, distro) {
		return false
	}
	if unit.Class == "image" || unit.Class == "container" {
		return true
	}
	// An environment with no declared package format has no published
	// package to confirm; report the unit as not cached so the build runs
	// and reports the missing declaration.
	format, err := distro.PackageFormat()
	if err != nil {
		return false
	}
	if format == yoestar.PackageNone {
		return true
	}
	repoBase := repo.RepoDistroDir(proj, projectDir, distro)

	// Apt-family units (Debian, Ubuntu, …) publish a .deb into the pool,
	// not an .apk into an arch dir. Confirm the pooled .deb exists;
	// without this branch the .apk stat below always misses and every
	// passthrough (and every source .deb) looks stale, rebuilding on
	// every run. Keying this off the literal "debian" string instead of
	// the apt-family set let every Ubuntu package rebuild each run. The
	// pool layout is pool/<component>/<initial>/<source>/<file>, so glob
	// three levels deep for the package filename.
	switch format {
	case yoestar.PackageDeb:
		debName := filepath.Base(unit.PassthroughDeb)
		if debName == "." || debName == "" {
			debName = fmt.Sprintf("%s_%s_%s.deb", unit.Name, unit.Version, arch.Deb(a))
		}
		matches, _ := filepath.Glob(filepath.Join(repoBase, "pool", "*", "*", "*", debName))
		return len(matches) > 0
	case yoestar.PackageAPK:
		// Checked below.
	default:
		// A package format with no check here cannot be confirmed
		// published, so the unit is built again.
		return false
	}

	archDir := RepoArchDir(unit, a)
	apkName := fmt.Sprintf("%s-%s-r%d.apk", unit.Name, unit.Version, unit.Release)
	if _, err := os.Stat(filepath.Join(repoBase, archDir, apkName)); err == nil {
		return true
	}
	// Passthrough alpine_pkg units with `arch = noarch` in upstream
	// PKGINFO publish to <repo>/noarch/ regardless of the build arch
	// (apk's solver constructs fetch URLs from PKGINFO arch). The unit's
	// Scope on the Starlark side stays empty/arch, so RepoArchDir
	// returns the build arch — fall back to noarch/ before declaring
	// the cache stale.
	if _, err := os.Stat(filepath.Join(repoBase, "noarch", apkName)); err == nil {
		return true
	}
	return false
}

// IsBuildInProgress reports that a build of this unit started and has not
// recorded an outcome.
//
// This reads build.json, the single record of what happened to a unit.
// There used to be a separate PID lock file alongside it, which existed
// only to make one process skip a unit another was building — and that
// skip was itself the bug, since the skipping process went on to record
// the unit as built. Nothing else consulted the lock, it only worked on
// Linux (it stat'd /proc/<pid>), and PID reuse could make it lie.
//
// A build killed outright leaves this reporting "in progress", since
// nothing ran to record the outcome. That only affects what a status
// display shows: the unit is not cached, so the next build rebuilds it.
func IsBuildInProgress(projectDir, arch, name string, distro yoestar.Environment) bool {
	meta := ReadMeta(UnitBuildDir(projectDir, arch, name, distro))
	return meta != nil && meta.Status == "building"
}

// readProjectCommit returns the trimmed output of `git rev-parse HEAD` run
// in projectDir. Returns "" if the directory isn't a git repo, git isn't
// installed, or the command fails for any other reason — apks just omit the
// `commit` PKGINFO field in that case.
func readProjectCommit(projectDir string) string {
	if projectDir == "" {
		return ""
	}
	cmd := gitutil.Command(projectDir, "rev-parse", "HEAD")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// repoRelPath returns the repo directory path relative to the project root.
func repoRelPath(proj *yoestar.Project, projectDir string) string {
	repoDir := repo.RepoDir(proj, projectDir)
	rel, err := filepath.Rel(projectDir, repoDir)
	if err != nil {
		return "repo"
	}
	return rel
}

// SrcInputsFn returns the srcInputs callback for ComputeAllHashes: a
// per-unit function that folds dev-state observations into the unit's
// content hash. Pin units (and any unit without a persisted dev
// SourceState) return empty so they're cache-neutral; dev units return
// source.SrcHashInputs against the live working tree.
//
// Shared between the executor (build path) and the TUI (startup +
// recomputeStatuses), so both compute the same hash and IsBuildCached
// agrees about what's cached. Without sharing, the TUI passing nil
// would treat dev units as cache-neutral at startup, never matching
// the executor-written marker, and dev units would always show as
// uncached on TUI restart.
//
// The callback takes the distro the unit is being hashed for, which
// drives the build-dir path: BuildMeta's pin-vs-dev state is per distro,
// and a unit with cross-distro dependencies has part of its hash
// computed for another distro than the build's own.
func SrcInputsFn(projectDir, arch, machine string) resolve.SrcInputs {
	return func(u *yoestar.Unit, distro yoestar.Environment) string {
		sd := ScopeDir(u, arch, machine)
		buildDir := UnitBuildDir(projectDir, sd, u.Name, distro)
		persisted := source.StateEmpty
		if meta := ReadMeta(buildDir); meta != nil {
			persisted = source.State(meta.SourceState)
		}
		if !source.IsDev(persisted) {
			return ""
		}
		srcDir := filepath.Join(buildDir, "src")
		liveState, _ := source.DetectState(srcDir, persisted)
		if !source.IsDev(liveState) {
			// Persisted says dev but the live dir disagrees (user
			// wiped it, no .git, etc.). Fall back to the persisted
			// state so we still produce a stable hash component.
			liveState = persisted
		}
		return source.SrcHashInputs(srcDir, liveState)
	}
}

// finalizeSourceState returns the toggle decision to persist into
// BuildMeta.SourceState after a successful build: pin or dev (never
// dev-mod / dev-dirty — those are live refinements the watcher
// computes from the working tree, not states yoe stores).
//
// Crucially, this does NOT call DetectState. A build runs configure,
// make, and other tools that leave untracked artifacts in the src
// tree; if we observed live state here, every pin build would flip to
// dev-dirty because of those artifacts. The toggle decision lives in
// the cached value — only DevToUpstream / DevToPin change it. We
// just preserve and project that into BuildMeta after the build,
// requiring only that the src dir still exists (build wasn't aborted
// before Prepare ran).
func finalizeSourceState(srcDir string, cached source.State) source.State {
	if _, err := os.Stat(filepath.Join(srcDir, ".git")); err != nil {
		return source.StateEmpty
	}
	if source.IsDev(cached) {
		return source.StateDev
	}
	if cached == source.StatePin {
		return source.StatePin
	}
	return source.StateEmpty
}
