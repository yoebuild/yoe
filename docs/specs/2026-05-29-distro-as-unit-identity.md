<!--
Spec: Distro as unit identity
Date: 2026-05-29
Revised: 2026-12-29 (build graph, mixed-distro builds, declared distro properties,
         the axis is named environment)
-->

# Distro as unit identity: collapse the dual unit model

## Summary

yoe now builds both Alpine (musl) and Debian (glibc) images, so "distro" is a
real configuration axis: one logical name (`python3`, `meson`, `dev-image`) must
resolve to a different built artifact depending on the distro consuming it. The
codebase grew that support incrementally and currently runs **two unit models at
once** — a legacy flat name-keyed catalog with distro applied as a post-hoc
filter, and a newer `(distro, name)`-keyed view. The reconciliation seam between
them (`lookupOrMaterialize`, `visibleToDistro`, `AnyUnit` shadow resolution) is
where the recent run of distro bug-fixes all landed. This spec proposes
finishing the migration to a single `(distro, name)`-keyed model, making distro
a typed value decided once at well-defined boundaries and flowed thereafter, and
deleting the flat model. The goal is a **net reduction** in distro-branching
code and an end to the per-call-site bug class — not a new feature.

**Revised 2026-12-29.** Since this spec was written, Ubuntu became a third
distro and `cross_distro_deps` let a unit use another distro's build of a unit
(a Debian kernel embedding an Alpine initramfs). That works through a second
graph and a nested build, which is the same dual-model shape one level up. The
spec now also covers the build graph: one graph whose nodes are identified by
distro and name, so a single build can hold units from several distros. R10–R16
and KD6–KD8 are the additions; R1, R2, R4, R6, R7, and R9 are amended. The
[implementation plan](../plans/2026-08-04-distro-as-unit-identity-plan.md)
carries the step order and verification.

**The axis is named `environment`.** A distro (Alpine, Debian, Ubuntu) is one
kind of environment, and the only kind in the tree today. The typed value and
the key use the new name (KD9). The prose below keeps "distro" where it means
one of those three, and in sections written before the decision.

## Problem Frame

### Distro is a configuration axis threaded by hand

`grep -ci distro` finds ~800 references across 37 non-test Go files. Most are
legitimate _consumers_ — cache marker paths, sysroot assembly, source prep, repo
subtrees, build dirs — that correctly need to know the distro. Threading a value
to consumers is not the problem. The problem is that the value is
stringly-typed, overloaded, and re-decided at the leaves.

### Two coexisting representations

1. **Flat model (legacy).** The engine holds `units map[string]*Unit` keyed on
   bare name. Distro is applied _after_ lookup as a visibility filter
   (`visibleToDistro`), backed by a ~60-line `lookupOrMaterialize` that walks
   synthetic feed modules in priority order, probes `prefer_modules` pins, and
   reconciles cross-distro name collisions. Its own comments record that the
   "probe every synthetic on every lookup" approach was tried and pulled because
   it became "a multi-GB hot loop." `Project.AnyUnit` mirrors this flat
   shadow-resolution (highest module priority wins).

2. **Keyed model (newer).** `Project.DistroViews map[string]map[string]*Unit` is
   a precomputed `(distro, name) → *Unit` map, read via
   `LookupUnit(distro, name)` — O(1), no priority rescan, no synthetic walk.
   This is the correct shape; it just isn't the source of truth yet.

`lookupOrMaterialize` exists only to bridge the two. Every recent distro fix is
friction at this seam:

| Commit    | Symptom                                                                 | Seam                                                                      |
| --------- | ----------------------------------------------------------------------- | ------------------------------------------------------------------------- |
| `ff50f6b` | virtual deps resolved via global `Provides`                             | distro applied after resolution, not in the key                           |
| `1d1a8a1` | image built in project default distro, not its own                      | flat model has no per-target distro concept                               |
| `3532ca8` | same-named images collide; module priority picks wrong variant          | `AnyUnit` shadow resolution decides distro at a leaf                      |
| `39c122e` | `python3` materialized once with empty distro, shadowing the other feed | `""` distro flowing into `lookupOrMaterialize`                            |
| `147994d` | split-deb runtime closure missing from sysroot                          | _not_ a distro-identity bug — provider/closure propagation (out of scope) |

### Two specific smells

- **`distro` is a bare `string` with an overloaded `""` sentinel.** Empty means
  three different things depending on context: on a non-image unit's `Distro`
  field it means "visible to every distro" (a legitimate value); as a function
  argument it means "default / not yet decided"; in resolution it triggers a
  fallthrough. A typed value with a loud zero would have made `39c122e`
  impossible at compile time.
- **Distro is decided at the leaves, not once at the top.** Three resolvers
  exist — `EffectiveDistro()`, `EffectiveDistroForImage(name)`, and the bare
  `DefaultDistroOverride → DefaultDistro` chain duplicated inline in several
  places. `3532ca8` was a leaf calling the wrong one. Every new leaf that
  re-derives distro is a fresh chance to derive it wrong.

### Why not just keep patching

The number of distro touchpoints is not the disease and will not shrink — a
configuration axis legitimately reaches many consumers. The disease is (a) two
models with a hand-written reconciler between them, and (b) a value that is
decided in N places instead of one. Both are fixable structurally, and the fix
removes code rather than adding it.

## Goals

- One authoritative `(distro, name)`-keyed unit catalog; the flat model and its
  reconciliation seam deleted.
- Distro represented as a typed value whose zero state is invalid and fails
  loudly, with "visible to all distros" expressed as a distinct explicit value
  rather than `""`.
- Distro **decided once** per top-level target at enumerated boundaries, then
  flowed as a typed argument; leaf functions consume it and never re-derive it.
- Feed laziness preserved — working memory tracks closure size, not catalog
  size.
- A documented governance rule (consume vs decide) that prevents re-sprawl.
- One build graph for every distro a build touches, replacing the nested build
  behind `cross_distro_deps`, with no limit on how deep such dependencies go.
- Packaging behavior looked up from declared distro properties, so an unknown
  distro is an error instead of being treated as Alpine.
- The catalog reconciliation seam retires more distro-branching code than the
  keyed catalog adds.

## Non-Goals

- **No `select()` / configuration-transition DSL.** Importing Bazel/Buck2's
  configurable-attribute language would be the over-engineering this spec exists
  to avoid; it fights "explicit over implicit" and "one unit, one .apk; resolve
  variation at runtime."
- **No change to cache/hash semantics.** musl and glibc variants still build
  separately — that is correct, not a regression. `UnitHash` continues to key on
  the image's effective distro, so existing caches stay valid, apart from the
  two corrections listed in R9.
- **No new distros.** Scope is Alpine, Debian, and Ubuntu as they exist today.
  The design must not preclude another, including a build world with no package
  format, but adding one is out of scope.
- **No container class or firmware units.** The `container(...)` class, OCI
  output, and Zephyr units each need their own plan. This spec provides what
  they build on.
- **One machine and one release per distro.** Several machines or architectures
  in one build, and two releases of one distro in one project, stay out.
- **Split-package runtime-closure propagation** (`147994d`) is a separate
  concern (provider/closure semantics) and is not addressed here.

## Requirements

**R1 — Typed `Environment` value.** Replace bare `string` distro parameters and
fields with an `Environment` type. The zero value is invalid: using it in a
resolution or path-building context must fail loudly (error or panic at the
boundary), never silently mean "default" or "all." The legitimate "this unit is
compatible with every distro" tag is a _distinct, explicit_ value (e.g.
`AnyEnvironment`), separated from "no distro has been decided." This single
change makes the `39c122e` empty-string bug class unrepresentable.
`AnyEnvironment` is a tag on a unit definition only. It never appears in a hash
input, a build directory, or a `UnitKey` (R10).

**R2 — Single keyed catalog as source of truth.** Collapse the engine's flat
`units map[string]*Unit` and `Project.DistroViews` into one authoritative
`(distro, name) → *Unit` structure with a single owner. Lookup is a direct keyed
read. Delete `lookupOrMaterialize`'s priority walk / pin-probe / visibility
reconciliation, the `visibleToDistro` post-filter, and `AnyUnit`'s
shadow-resolution fallback (except the narrow bootstrap case in R4). The lookup
distro is always a decided build distro. A lookup returns the unit tagged for
that distro, or else the `AnyEnvironment` unit of that name, so an untagged unit
is one definition that serves every distro. The unfiltered fallback in
`ResolveProvidesForDistro` goes too: a provider tagged for another distro is a
miss.

**R3 — Lazy population preserved.** The keyed catalog populates on miss by
materializing the synthetic feed's unit for that specific `(distro, name)`. No
eager full-feed materialization. This preserves the
closure-size-not-catalog-size property and resolves the multi-GB hot-loop
concern that originally shaped `lookupOrMaterialize` (the precomputed/lazy keyed
read is the O(1) structure that concern called for).

**R4 — Decide distro once, at enumerated boundaries.** The only sanctioned
places that _decide_ a distro are: the project default/override, and an image's
own `Distro` field (per-target). Resolve the consuming distro once per top-level
target and pass it down as a typed value. There is a genuine chicken-and-egg:
reading an image's own `Distro` to choose its closure's distro requires a
distro-agnostic peek at one unit. Define a single narrow, explicitly named API
for that bootstrap peek (the only sanctioned descendant of `AnyUnit`); it is not
a general escape hatch. The result is one target key per name on the command
line, each with its own distro: a named image uses its own distro, any other
name uses the project's effective distro, and a distro-qualified name
(`alpine:busybox`) uses the one it states. A bare name is never searched for in
other distros, because the graph is built from the target keys (R14) and does
not exist yet; the "not found" error suggests the qualified name when another
loaded distro has a unit of that name. An image the selected machine cannot boot
keeps today's behavior: an error when named, a notice when swept into an unnamed
build.

**R5 — Collapse the three resolvers.** `EffectiveDistro`,
`EffectiveDistroForImage`, and the inline
`DefaultDistroOverride → DefaultDistro` chain reduce to one place that owns
precedence, with image-effective delegating to it. No other site re-implements
the cascade.

**R6 — No compatibility shims (pre-1.0).** Delete the flat model outright.
Migrate tests off `SetFlatUnits` to keyed construction (provide a keyed test
helper if needed). No legacy conversion path. Tests move in the same change that
removes what they depend on, so every step passes the full suite.

**R7 — Net-negative brittleness budget.** The catalog change retires more
distro-branching code than it adds. The budget applies to the catalog and the
resolvers; the single graph (R10–R14) is new capability and is measured by the
nested-build code it deletes. Concretely, `lookupOrMaterialize`'s
reconciliation, `visibleToDistro`, and `AnyUnit`'s shadow fallback are gone, and
the count of distro _decision_ sites drops from ~3-smeared-across-leaves to the
boundaries in R4.

**R8 — Governance rule documented.** Record the durable guard in the appropriate
project doc / CLAUDE.md: a new distro touchpoint may _consume_ a carried
`Environment` freely; it may _decide_ a distro only at the R4 boundaries. Count
decision points, not usage points.

**R9 — Hash and cache neutrality.** The cutover must not change unit input
hashes; existing caches stay valid. Verify `UnitHash` still keys on the image's
effective distro and not on the unit compatibility tag. Two corrections change
hashes once, and each is a fix to what the hash covers:

- An image's hash includes the hashes of the packages it installs, so an image
  rebuilds when a package was rebuilt on its own. Every image hash changed once
  (landed 2026-12-29).
- A `cross_distro_deps` entry naming the distro being built becomes an output
  dependency (R11) and is hashed as one. Alpine kernels that embed the initramfs
  rebuild once.

Unit counts are part of neutrality: a unit missing from the catalog has no hash
to compare, so every step compares the number of units as well as their hashes.

**R10 — A unit in a build is identified by environment and name.** The graph,
hashes, build plans, events, and tool state use one
`UnitKey{Environment, Name}`, where `Environment` is the one the unit is built
for. An untagged unit built for two distros is two nodes from one definition.
Code treats the key as opaque: it reads the distro from the key it was given and
never splits or assembles a string.

**R11 — Two kinds of dependency.** A sysroot dependency (`deps`) stages the
dependency and everything it depends on, and stays within one distro. An output
dependency (`cross_distro_deps`) stages only the files the named unit produced,
and may cross distros. Both order the build, contribute the dependency's hash,
and cause a rebuild. A dependency between distros is always an output
dependency, so no library or header from one libc reaches the other's sysroot.
An output dependency within one distro behaves the same way.

**R12 — A closure stays in one distro.** `runtime_deps` and an image's
`artifacts` never cross. Foreign output enters an image inside a package native
to the image's distro: a container archive or a firmware file is the payload of
a `.deb` or `.apk`, so the device's package manager owns it.

**R13 — One graph, one scheduler.** Units reached through output dependencies
are ordinary nodes with their own distro. The scheduler runs every ready unit
under one parallelism limit. State the build keeps per distro (the published
public key, the package index and its end-of-build refresh) is set up for each
distro in the graph no later than the change that lets the scheduler run foreign
nodes. Cycles are detected between units, not distros, and there is no depth
limit: Debian to Alpine and back to Debian is valid when no unit depends on
itself.

**R14 — Only what the targets need is in the graph.** The graph is built outward
from the target keys. A dependency that cannot be resolved is an error that
names the unit, the distro, and the module to add. A build with no targets
starts from every unit visible to the project's distro and skips, with a
message, those that cannot build there.

**R15 — Packaging is looked up, never inferred.** Each distro declares its
properties, starting with its package format: apk, deb, or none. Go code and
`image.star` read the same table, and a distro with no declaration is an error
everywhere. `IsAptFamily` and its copies are deleted. Backend selection in Go
never compares a distro's name. Units and build steps may still branch on
`$DISTRO` and key `distro_deps` by name; that is variation along an axis the
build key already carries.

**R16 — Tools act on the key.** The TUI and the `desc`, `refs`, `graph`, `log`,
`dev`, `clean`, and `build --dry-run` commands accept and print distro-qualified
names, and act on the build directory of the key that was selected. A name that
exists in two distros in one build must not be ambiguous. The TUI can also list
every unit of every distro the project's images use, one row per key.

## Key Decisions

- **KD1 — Distro is modeled as identity, not a post-hoc filter.** This is the
  "configured target" idea (one node per `(label, config)`) borrowed from
  Bazel/Buck2 — but borrowed as a _data-model_ decision only, without their
  configuration-language machinery.
- **KD2 — Reject `select()` / transitions DSL.** Explicitly out, as the
  complexity this effort is meant to remove.
- **KD3 — Single keyed catalog, lazily populated.** Simultaneously kills the
  collision/shadowing bug class and satisfies the performance constraint that
  produced `lookupOrMaterialize`.
- **KD4 — Typed `Environment`, loud zero, explicit `AnyEnvironment`.** The
  overloaded `""` is the root of the empty-distro bugs; splitting "any" from
  "undecided" removes it.
- **KD5 — Decide-once-then-flow, with a codified governance rule.** Caps
  decision points structurally and keeps them capped over time.
- **KD6 — `type Environment string`, with libc fused into the environment.** The
  migration is compiler-driven and mechanical, and nothing in the tree wants
  glibc on Alpine.
- **KD7 — The `Engine` owns the catalog.** It materializes units, which is the
  only thing that changes the catalog. `Project` keeps a read handle.
  `Project.PeekImageEnvironment(name) (Environment, error)` is the bootstrap
  peek of R4.
- **KD8 — The graph comes before the catalog.** `CrossDAG` shows a graph can be
  built over today's per-distro views, so the graph does not wait for the
  catalog. Containers, firmware, and the TUI depend on the graph, and it can be
  compared against a working nested build.
- **KD9 — The axis is named `environment`.** Chosen from the
  [axis naming spec](2026-06-29-distro-axis-naming.md). The type lands under
  that name (`Environment`, `AnyEnvironment`, `UnitKey{Environment, Name}`) so
  the tree is touched once. "Distro" stays the word for an actual Linux
  distribution: module names, `alpine_feed` / `apt_feed`, and prose about
  Alpine, Debian, or Ubuntu. Hash input lines keep their current text (R9).

## Scope Boundaries

**In scope:** the engine/project unit catalog and lookup path
(`internal/starlark/{engine,closure,loader,types}.go`), the `Environment` type
and its threading through build/resolve/image/source/device call sites, the
three resolver functions, the test fixtures that construct catalogs, the build
graph and scheduler (`internal/resolve/{dag,hash}.go`,
`internal/build/executor.go`), the distro property table, and the TUI and CLI
surfaces that name a unit.

**Out of scope:** split-package runtime-closure propagation (`147994d`); adding
a distro; any change to packaging format, toolchain selection, or repo layout
beyond what the type change mechanically touches; the cache hash algorithm
beyond the two corrections in R9; load time, whose cost is parsing feed indexes.

## Success Criteria

- All five recent distro bug scenarios are either unrepresentable by
  construction (collisions, empty-distro shadowing) or covered by a regression
  test (per-image distro, variant selection).
- `lookupOrMaterialize`, `visibleToDistro`, and `AnyUnit` shadow fallback are
  deleted; lookup is a single keyed read with one lazy-materialize-on-miss path.
- Distro decision sites are limited to the R4 boundaries; no leaf calls an
  `EffectiveDistro*` resolver.
- `go build ./...` and the full test suite pass; the e2e project produces
  unchanged input hashes and unit counts for Alpine, Debian, and Ubuntu, except
  for the two corrections in R9, and one image per distro still boots in QEMU
  and accepts SSH.
- `buildCrossDeps`, `CrossDAG`, `crossHashes`, and `splitCrossTargets` are
  deleted. A Debian image that embeds the Alpine initramfs builds from an empty
  build directory with units of both distros running side by side, and so does
  the Alpine image, whose kernel sysroot is what R9's second correction changes.
- Two images with different distros build in one command, each for its own
  distro.
- A chain from Debian to Alpine to Debian builds, and a real cycle is reported.
- An unknown distro and an unresolvable dependency each fail with a clear error.
- The catalog change is net-negative in distro-branching lines.

## Outstanding Questions

### Resolved

- **`Environment` representation.** `type Environment string`, libc fused (KD6).
- **Catalog owner.** The `Engine` (KD7).
- **Bootstrap-peek API.** `Project.PeekImageEnvironment` (KD7).
- **What to call the axis.** `environment` (KD9).
- **Migration sequencing.** Type change first, then the graph, then the catalog
  (KD8).
- **What `UnitKey.Environment` means.** The build distro, never `AnyEnvironment`
  (R10).
- **Foreign targets on the command line.** Named with a distro-qualified name; a
  bare name is not searched for in other distros (R4).

### Open

- **How far the name reaches.** The Go symbols take the name with the type
  change. The Starlark kwargs (`distro`, `distro_deps`, `default_distro`, …),
  the `--distro` flag, `$DISTRO`, and the `build/<distro>/` and
  `repo/…/<distro>/` directories are a separate pass. It waits on the
  [axis naming spec](2026-06-29-distro-axis-naming.md)'s questions about the
  kwarg prefix and the directory level, touches every module repo, and moves
  cache paths. Recommendation: do it after this work is verified.
- **Who declares a distro's properties.** A table in Go, or the feed module
  (`alpine_feed` / `apt_feed`). A second release of one distro registered as its
  own distro value needs the module to declare them. Recommendation: the feed
  module, with the table in Go as the first step if that is simpler.
- **The name `cross_distro_deps`.** It also covers output dependencies within
  one distro (R11), so a name such as `output_deps` would fit better.
  Recommendation: rename before the target-state docs are written.
- **`--distro` with several targets.** Whether it overrides every target's
  distro or only the project default. Recommendation: the project default only,
  so a named image and a qualified name keep their own distro.
