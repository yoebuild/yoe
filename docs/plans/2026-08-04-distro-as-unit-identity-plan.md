<!--
Plan: Distro as unit identity, and one build graph for several distros
Date: 2026-08-04
Refreshed: 2026-12-29 (cross-distro dependencies, the single graph, containers, firmware)
Revised: 2026-12-29 (review: key meaning, step boundaries, target naming, verification;
         the axis is named environment)
Spec: docs/specs/2026-05-29-distro-as-unit-identity.md
-->

# Distro as unit identity: implementation plan

Implements
[distro-as-unit-identity](https://github.com/yoebuild/yoe/blob/main/docs/specs/2026-05-29-distro-as-unit-identity.md),
which covers both the unit catalog and the build graph, so one build can contain
units from several distros. Requirement numbers (R1–R16) refer to that spec.

The work has three parts:

- **Foundation (steps 1–4):** a typed environment, decided once per target, with
  its packaging properties in one place.
- **Single graph (steps 5–8):** a build is one graph whose nodes are identified
  by distro and name. Replaces the nested build behind `output_deps`, then lets
  one command build targets of several distros.
- **Keyed catalog (steps 9–10):** the original core of this plan. One unit
  catalog identified the same way, with the flat model deleted.

## Terms

The axis a unit is built along is its **environment**: a libc and ABI, a
toolchain, and a package format or none. A **distro** (Alpine, Debian, Ubuntu)
is one kind of environment, and the only kind in the tree today, so this plan
says "distro" where it means one of those three and "environment" for the typed
value and the key.

## What this needs to support

One product often contains software from more than one build world:

| Case                                     | Host image        | Foreign part                    | Status                                                                                                                     |
| ---------------------------------------- | ----------------- | ------------------------------- | -------------------------------------------------------------------------------------------------------------------------- |
| Initramfs embedded in a kernel           | Debian or Ubuntu  | Alpine `yoe-initramfs`          | Works today through a nested build                                                                                         |
| Application container on a device        | Debian            | Alpine container                | Planned: [deployable containers](https://github.com/yoebuild/yoe/blob/main/docs/specs/2026-05-25-deployable-containers.md) |
| Firmware for a companion microcontroller | Any               | Zephyr or bare-metal image      | Not started. The BeaglePlay R5 bootloader is a working example of the bare-metal case                                      |
| Container that itself carries firmware   | Debian            | Alpine container, then firmware | Not possible today: cross-distro dependencies go one level deep                                                            |
| Container on the same distro             | Alpine            | Alpine container                | Needs its packages kept out of the host's root filesystem                                                                  |
| Several images in one build              | Debian and Alpine | None                            | Today every target builds for the first named image's distro                                                               |

The fourth case matters more than it may seem. The Zephyr SDK ships glibc host
tools, so an Alpine container that carries Zephyr firmware leads from Debian to
Alpine and back to Debian. That is a loop between distros but not between units,
so the rule against cycles has to apply to units.

## What has changed since August

- **`output_deps` exists** (named `cross_distro_deps` until step 1). A unit can
  name units built for another distro. It works through a second graph
  (`DAG.CrossDAG`) and a nested build (`buildCrossDeps`) that finishes before
  the main build starts any unit.
- **Ubuntu is a third distro** in the CI matrix and in the e2e project.
- **The build-dependency fixpoint also covers distros named by `output_deps`.**
  Step 10 has to preserve that.
- **Unit counts have grown,** and now depend on the machine. See Verification.

Three catalog findings from
[the internal simplification review](https://github.com/yoebuild/yoe/blob/main/docs/plans/2026-08-03-internal-simplification-plan.md)
landed before this plan and are not repeated here: same-name units in different
distros no longer shadow each other (F-S5), one table maps kwargs to fields
(F-S6), and the closure walk resolves each dependency once in a reproducible
order (F-S2, and the first half of F-S1).

## What the review found

These affect builds that mix distros, and each is assigned to a step.

1. **An image's hash did not include its packages.** `unitHash` wrote the names
   of an image's artifacts, but not their hashes, so an image could stay cached
   after a package was built on its own. Fixed. (Step 2)
2. **An unknown distro is treated as Alpine.** `IsAptFamily` returns false for
   anything it does not list, and false selects the apk path. `image.star` keeps
   a second copy of the list. `device/deploy.go` keeps a third; it reports an
   unknown distro as an error, but it is one more list to keep in step. Firmware
   has no package format at all. (Step 3)
3. **A provider from the wrong distro can be returned.**
   `ResolveProvidesForDistro` documents that its fallback to the global table is
   filtered by distro, but it returns the entry unfiltered. (Step 9)
4. **Missing dependencies are dropped silently.** `BuildDAG` includes every unit
   visible to a distro, so it has to tolerate dependencies that only exist in
   another distro's feed. A real missing dependency is dropped the same way and
   appears later as an incomplete sysroot. (Step 6)
5. **The first named image decides the distro for the whole command.**
   `yoe build` stops at the first image it finds, then builds every target for
   that distro. (Step 4)
6. **The deployable containers spec assumes an Alpine host.** It makes the
   `.apk` the canonical artifact, which a Debian image cannot install. See rule
   3 below.

## Design

### A unit is identified by environment and name

```go
type UnitKey struct {
        Environment Environment

    Name   string
}
```

The graph, hashes, build plans, events, and TUI state use this key.
`Environment` is the one the unit is built for, never `AnyEnvironment`: an
untagged `zlib` built for Debian and Alpine is two nodes from one definition.
`AnyEnvironment` is only a tag on a unit definition. A catalog lookup takes a
build distro and returns the unit tagged for it, or else the untagged unit of
that name.

Treat the key as opaque: code that needs the distro reads it from the key it was
given and never splits or assembles a string.

### Dependencies come in two kinds

| Kind        | What reaches the consumer's sysroot         | Allowed between distros |
| ----------- | ------------------------------------------- | ----------------------- |
| **Sysroot** | The dependency and everything it depends on | No                      |
| **Output**  | Only the files the named unit produced      | Yes                     |

Ordinary `deps` are sysroot dependencies. `output_deps` are output dependencies.
Both order the build, both contribute the dependency's hash, and both cause a
rebuild. They differ only in what is staged.

### Rules

1. **A dependency between distros is always an output dependency.** No library
   or header from one libc reaches the other's sysroot.
2. **A closure stays in one distro.** `runtime_deps` and an image's `artifacts`
   never cross.
3. **Foreign output enters an image inside a native package.** An Alpine
   container goes into a Debian image as a `.deb` whose payload is the container
   archive. Firmware goes in as a package that installs a file under
   `/lib/firmware`. The device's package manager then owns, upgrades, and
   removes it like anything else, and no runtime dependency between distros is
   needed.
4. **Cycles are detected between units, not distros,** and there is no depth
   limit.
5. **Only what the targets need is in the graph.** Feeds hold tens of thousands
   of packages, and one initramfs must not bring in a whole second catalog.
6. **Packaging is looked up, never inferred.** Each distro declares its package
   format: apk, deb, or none. An undeclared distro is an error. Go code selects
   a backend from the declared property and never compares a distro's name.
   Units and build steps may still branch on `$DISTRO` and key `distro_deps` by
   name; that varies along an axis the build key already carries.

### Application containers

A container is two units:

- **The payload,** tagged with the container's distro. It assembles a root
  filesystem as `image()` does and produces an OCI archive.
- **The package,** with no distro tag. It has an output dependency on the
  payload and installs the archive, the service files, and the container runtime
  as a `runtime_deps` entry, with `distro_runtime_deps` where names differ.

`container(...)` can declare both, so a project still writes one definition and
lists one name in `artifacts`. The OCI archive becomes the shared artifact and
each host distro gets its own package around it. The deployable containers spec
needs that correction before it is implemented; its registry and local Docker
destinations read the archive directly and are otherwise unaffected.

Output dependencies must also work within one distro. An Alpine container on an
Alpine host must not place its packages in the host package's sysroot.

### Microcontroller firmware

Firmware does not need a distro of its own to start with. A Zephyr application
can be an ordinary unit that:

- is tagged with the distro whose build environment it uses, most likely Debian,
  because the Zephyr SDK's host tools need glibc;
- names its Zephyr board in its own fields, so two boards are two units;
- produces a firmware file, which consumers reach through an output dependency.

This follows `u-boot-beagleplay-r5`, which builds Cortex-R5 code inside the
board's normal toolchain container. The output is freestanding, so every host
distro can use one build of it.

A separate build world for Zephyr is worth adding only when many units have to
be shared between firmware targets. Rule 6 keeps that possible, since such a
world would declare "none" as its package format.

### What stays outside the key

- **Architecture and machine.** A project is evaluated for one selected machine,
  and units read it while they are being defined. A graph covering two machines
  needs a change to evaluation, not another field in the key. Companion firmware
  does not need this, as described above.
- **Distro release.** `debian` means one release per project, and
  `CodenameForDistro` enforces it. A Debian 12 container on a Debian 13 host is
  a reasonable request, and it could be met later by registering a second distro
  value with the same package format. Rule 6 is what keeps that possible, and it
  would also need the feed module, not a Go table, to declare the properties.

## Decisions

**Settled**

- **The axis is named `environment`,** as the
  [axis naming spec](https://github.com/yoebuild/yoe/blob/main/docs/specs/2026-06-29-distro-axis-naming.md)
  recommends. Step 3 introduces the type under that name, so the tree is touched
  once. "Distro" stays the word for an actual Linux distribution: module names,
  `alpine_feed` / `apt_feed`, and prose about Alpine, Debian, or Ubuntu.
- **`type Environment string`.** The migration is compiler-driven and
  mechanical. Libc stays part of the environment, because nothing in the tree
  wants glibc on Alpine.
- **The `Engine` owns the catalog.** It is what materializes units, and that is
  the only thing that changes the catalog. `Project` keeps a read handle.
- **`Project.PeekImageEnvironment(name string) (Environment, error)`** replaces
  `AnyUnit` for reading an image's distro before one is known. It answers that
  single question, so it cannot become a general escape hatch.
- **The graph comes before the catalog.** `CrossDAG` already shows that a graph
  can be built over today's per-distro views, so the graph does not depend on
  the catalog. It is also what containers, firmware, and the TUI are waiting
  for, and it can be compared against a working nested build. The catalog change
  carries the most risk and has no visible benefit of its own.
- **Targets are resolved without a graph.** A named image uses its own distro.
  Any other bare name uses the project's effective distro. `alpine:busybox`
  names a unit of a specific distro. A bare name is not searched for in other
  distros: the graph is built from the target keys, so there is nothing to
  search yet. This changes two things. `yoe build debian-image busybox` builds
  `busybox` for the project's distro, where today it follows the first image.
  `yoe build yoe-initramfs` in a Debian project needs `alpine:yoe-initramfs`,
  and the "not found" error suggests the qualified name when another loaded
  distro has a unit of that name.

- **`output_deps` is the kwarg name,** renamed from `cross_distro_deps` in step
  1, since after step 6 it also covers output dependencies within one distro.
- **A Go table declares each distro's properties** for now. The declaration
  moves to the feed module when a second release of one distro is wanted.
- **`--distro` replaces the project default only.** A named image keeps its own
  distro and a qualified name keeps the one it states.

**Open**

- **How far the name reaches in this plan.** The Go symbols are renamed in
  step 3. The Starlark kwargs (`distro`, `distro_deps`, `default_distro`, …),
  the `--distro` flag, `$DISTRO`, and the `build/<distro>/` and
  `repo/…/<distro>/` directories keep their names here. _Recommendation:_ rename
  them in one pass after step 12, once the
  [axis naming spec](https://github.com/yoebuild/yoe/blob/main/docs/specs/2026-06-29-distro-axis-naming.md)'s
  questions on the kwarg prefix and the directory level are answered. That pass
  touches every module repo and moves cache paths, so it should not ride along
  with a change that is checked by comparing hashes.

## Steps

Each step builds, vets, and passes the full suite on its own, and is verified as
described under Verification.

### Foundation

#### Step 1: Target-state docs (done)

Per the project convention, describe the finished behavior first:

- `docs/distro.md`: unit identity, the two kinds of dependency, the rules above,
  and mixing distros in one build.
- `docs/naming-and-resolution.md`: the keyed catalog.
- `docs/metadata-format.md`: `output_deps` without the depth limit.
- `CLAUDE.md`: code may use a distro it was given anywhere, and may decide one
  only at the enumerated boundaries (the spec's R8).

Containers and Zephyr stay marked `(planned)`. This plan makes them possible and
does not implement them.

#### Step 2: Images rebuild when their packages change (done)

An image's hash covers the hashes of the packages it installs. This landed ahead
of the rest on 2026-12-29 and changed the hash of every image once. The payload
of a container needs the same treatment when that class is added.

#### Step 3: Typed `Environment` with declared properties (done)

Name the type and everything derived from it for the axis: `Environment`,
`AnyEnvironment`, `EffectiveEnvironment`, `DefaultEnvironment`, and the
`Environment` fields on `Unit`, `Options`, and `BuildEvent`. Hash input lines
keep their current text (`effective_distro:`, `task_distros:`), so no hash
changes.

Introduce `type Environment string`, `AnyEnvironment`, and an invalid zero
value. Convert fields and parameters, letting the compiler find the call sites.
`AnyEnvironment` must not reach a hash input, `build.json`, a path, or a value
Starlark can read; confirm that with the hash comparison. Two places need
judgment:

- `Unit.Distro`, where `""` means "every distro" today, becomes
  `Unit.Environment` with the value `AnyEnvironment`.
- Parameters where `""` means "not decided" become the invalid zero, and each of
  those sites must receive a distro or fail with a clear error.

Then replace `IsAptFamily` and its copies with one table of declared properties,
starting with the package format. Expose it to Starlark so `image.star` reads
the same table. An undeclared distro is an error everywhere.

#### Step 4: Decide the distro once per target (done)

Reduce `EffectiveDistro`, `EffectiveDistroForImage`, and the inline copies of
that logic to one owner of precedence, and add `PeekImageEnvironment`. The
result is a list of target keys, one for each name on the command line, each
with its own distro, following the rule under Decisions. Accept distro-qualified
names here, since resolving targets needs them. No code below that point chooses
a distro.

An image the selected machine cannot boot keeps today's behavior (`NotBuildable`
and `skipUnbuildable`): an error when named, a notice when swept into an unnamed
build. Check it against the target's own distro.

Until step 7, a command whose targets have different distros reports an error
instead of building some of them for the wrong one. A foreign unit named on its
own, such as `alpine:yoe-initramfs`, is one distro and builds.

### Single graph

#### Step 5: Key the graph by environment and name (done)

Change `DAG.Nodes`, the hash map, build plans, `rebuilt`, and `BuildEvent` to
use `UnitKey`. Pass each unit's distro to `buildOne` from its key instead of
from `Options`. The TUI consumes `BuildEvent`, so its per-unit state moves to
the key in this step; what it displays changes in step 8.

Move the state a build keeps for its one distro to a map by distro, set up for
every distro in the graph:

- publishing the project's public key;
- whether a package was published and whether an image refreshed the index,
  which decide the index refresh at the end of a build.

`CrossDAG` and the nested build stay in place, so the graph still holds one
distro and behavior does not change.

#### Step 6: Cross-distro dependencies become edges (done)

- Build the graph outward from the target keys. A unit reached through
  `output_deps` becomes an ordinary node with its own distro, joined by an
  output edge. The scheduler runs it like any other node, under the one
  parallelism limit.
- Delete `buildCrossDeps`, `CrossDAG`, `crossHashes`, and `splitCrossTargets` in
  the same change, so nothing is built twice.
- A dependency that cannot be resolved is an error when a target needs it. The
  message names the unit, the distro, and the module to add. Expect this to
  reveal dependencies that are dropped silently today, and list them before
  changing the behavior.
- A build with no targets starts from every unit visible to the project's
  distro, as today. Some of those only work on another distro, so skip them with
  a message that says what is missing. Use one skip path for these and for
  images the machine cannot boot.
- Detect cycles between keys and remove the depth limit.
- Keep today's hash input lines for both kinds of dependency, so existing hashes
  do not change.
- Treat a `output_deps` entry that names the distro being built as an output
  dependency too, instead of an ordinary one. This changes what the Alpine
  kernel's sysroot holds, so write it to the hash as a cross-distro dependency.
  Those kernels rebuild once.

#### Step 7: Targets of several distros in one command (done)

Remove step 4's error. `yoe build edge-image gateway-image`, where each image
sets its own distro, builds one graph with both closures, each target for its
own distro.

An image that sets no `distro` is evaluated for the project's effective distro
only, so `alpine:dev-image` names no unit in a Debian project. Building such an
image for two distros still takes two commands; the reference docs say so.

Units such as `yoe-initramfs` install from their own distro's repo while other
units are publishing, so index reads and writes have to stay consistent when two
distros build at once. Publishing a package and regenerating the index take one
lock per repo directory, which replaces the process-wide lock per package
format: an index scan never sees the tree change, two regenerations never write
the same files at once, and builds for two distros do not wait on each other.
Index files are replaced atomically, and the end of a build regenerates the
index of any repo that received a package after its last regeneration.

#### Step 8: Show every distro in the tools (done)

- **TUI:** key rows and per-unit state by `UnitKey`, list foreign units that the
  selected image needs, and show a DISTRO column when more than one is present.
  Logs, details, source mode, clean, and build use the row's distro.
- **TUI, all-distros view:** a toggle switches the unit list between the
  selected image's closure and every unit of every distro the project's images
  use. The same name appears once per distro it is built for, with its own
  status, and the DISTRO column is always shown. The usual filter narrows the
  list by distro as well as by name. Building from this view builds the selected
  row's key, so it relies on step 7 when rows of two distros are chosen. The
  view is for display and does not change the project's default distro. It
  hashes one graph per distro, so compute the rows in the background and keep
  the list responsive while they arrive.
- **CLI:** `desc`, `refs`, `graph`, `log`, `dev`, `clean`, and `build --dry-run`
  accept and print distro-qualified names, using step 4's resolution. Print the
  qualified form only when the output holds more than one distro, so
  single-distro output is unchanged.

Test with a name that exists in both distros, such as `busybox`: opening a log
or cleaning a build must act on the row that was selected. Run the same test in
the all-distros view, where both rows are on screen at once.

### Keyed catalog

#### Step 9: One keyed catalog (done)

Collapse `Engine.units`, `Engine.unitsByModule`, `Project.UnitsByModule`, and
`Project.DistroViews` into one structure keyed by `UnitKey` and owned by the
engine. A missing entry is materialized for that specific key. Delete
`lookupOrMaterialize`'s priority walk, pin probe, and visibility reconciliation,
along with `visibleToDistro`, `AnyUnit`, and the unfiltered fallback in
`ResolveProvidesForDistro`. Tests that build a catalog with `SetFlatUnits` move
to keyed construction in this step, since the flat model they use is gone.

Materializing on demand is required: a Debian feed's index has more than 50,000
entries. `SyntheticModule.Names` must still not allocate a `*Unit`, and
`closure_test.go` guards that.

Some `AnyUnit` callers have no distro to pass, such as
`container.DefaultContainerImage`, which names `toolchain-musl` directly. Each
one needs a decided distro or a narrower function.

#### Step 10: Simplify the build-dependency fixpoint (done)

Read [the fixpoint warning](#the-fixpoint-warning) first. With `UnitKey`, the
fixpoint no longer has to work out which variant a name means. Derive it again
from what it now needs to do, including distros reached only through output
dependencies.

### Finish

#### Step 11: Tests (done)

Tests land with the step they cover. This step confirms that each case below is
covered and adds any that are missing:

- an image that sets its own distro, and variant selection between distros;
- two images with different distros in one command;
- a chain from Debian to Alpine to Debian, and a real cycle that is reported;
- the same unit name built for two distros in one graph;
- an output dependency within one distro that stages only the named unit;
- a foreign unit's change rebuilding its consumer and the image above it;
- a dependency that cannot be resolved, and a distro with no declared
  properties.

#### Step 12: Compare docs and code (done)

Read what step 1 wrote against what shipped, fix whichever is wrong, and record
the measured numbers.

## Results

Measured on 2026-12-30 with the e2e project, after step 12.

Unit counts from `yoe build --dry-run`, against the baseline taken before step
1:

| Machine                | Alpine    | Debian                          | Ubuntu                          |
| ---------------------- | --------- | ------------------------------- | ------------------------------- |
| `qemu-x86_64`          | 413 (413) | 702 (710), 8 skipped            | 759 (768), 9 skipped            |
| `qemu-x86_64-yoe-init` | 415 (415) | 718 (726), 8 skipped; 24 Alpine | 754 (763), 9 skipped; 24 Alpine |

- **Hashes.** Every hash matches the baseline except 13 on Alpine
  `qemu-x86_64-yoe-init`: `linux`, `linux-rpi5`, and the 11 images above them,
  from step 6's change to what the kernel's sysroot holds.
- **Skipped units.** A build with no targets now skips units whose dependencies
  the distro does not provide, with a notice each. These had their missing
  dependency dropped silently before. On Debian and Ubuntu: `docker-enable`,
  `navidrome-enable`, `sshd-enable`, `python-hello`, `jetson-extlinux`,
  `linux-tegra`, `nvidia-kernel-oot-dtb`, `tegra-bsp`; on Ubuntu also
  `u-boot-beagleplay-r5`. None is in any image's closure.
- **Load time.** A Debian `qemu-x86_64-yoe-init` dry run takes about 2.0 s,
  against 2.1 s before the catalog change.
- **Still to run.** The real builds and the boot and update runs under
  Verification have not been run against the finished code. The Debian index
  concurrency test needs `dpkg-deb` and did not run on the development host.

Left for later work:

- An image that sets no `distro` is evaluated for the project's effective distro
  only, so `alpine:dev-image` does not exist in a Debian-default project.
- A lower-priority definition that registers after a higher-priority one of the
  same name is still not stored in the catalog.
- The Debian index is several files, so an apt reader can see a new `Packages`
  with an old `Release` while another unit of that distro refreshes the index.
- The Starlark kwargs, `--distro`, `$DISTRO`, and directory names keep the word
  "distro" (see Decisions).

## The fixpoint warning

An earlier attempt replaced the build-dependency fixpoint (`loader.go`, the
nested loop over `distroSet` and `eng.Units()`) with a worklist per distro, and
was reverted. It lost 411 of 699 units from the Debian view and 342 of 710 from
Ubuntu, for two reasons:

- **Materializing can register a unit under a name other than the one looked
  up.** Queueing the requested name leaves the unit that appeared with its own
  dependencies never visited.
- **The fixpoint converges across all distros, not one at a time.** A unit
  materialized for Debian is visible when the next round processes Ubuntu. A
  worklist that finishes one distro before starting the next does not reproduce
  that.

Do not rewrite it as a standalone optimization. Leave it unchanged until step
10, when the keyed catalog is in place. Step 6 builds the graph from the loaded
catalog and leaves it alone.

This is not a performance project. When measured in August, loading the e2e
project took about 1.9 seconds, almost all of it parsing feed indexes, and
neither the closure rewrite nor the provides index changed that.

## Verification

Run for every step.

**Hashes and unit counts.** For each distro and machine:

```sh
cd testdata/e2e-project
yoe build --distro <d> --machine <m> --dry-run | sed 's/ \[cached, skip\]//' | sort
```

Compare with the same output from the previous commit's binary, on the same
project and module versions. Hashes and the number of lines must both match,
except where a step says otherwise (step 6). The line count is what reveals a
unit missing from the catalog. A comparison of hashes alone would not, because
the unit is absent rather than different.

The output format changes in step 6, where the nested build's separate list
joins the main one. Reduce both sides to sorted `distro name hash` lines before
comparing, so a format change is not mistaken for a difference.

Counts on 2026-12-29 at `cd4d1b5`:

| Machine                | Alpine | Debian          | Ubuntu          |
| ---------------------- | ------ | --------------- | --------------- |
| `qemu-x86_64`          | 413    | 710             | 768             |
| `qemu-x86_64-yoe-init` | 415    | 702 + 24 Alpine | 739 + 24 Alpine |

These are a reference. Feed updates change them, so always capture a new
baseline from the previous commit. From step 6, the Alpine units appear in the
same list as the rest. Step 6 reports the units it skips, so account for each
one in the comparison.

**Reproducibility.** Run each command five times and confirm identical output.

**A real build of both distros.** After steps 6 and 7, build the Debian
`dev-image` for `qemu-x86_64-yoe-init` from an empty build directory. Confirm
that Debian units run alongside the Alpine ones, and that the kernel embeds the
initramfs. After step 6, also build and boot the Alpine `dev-image` for that
machine: its kernel's sysroot is the one thing step 6 changes on purpose, and it
should now hold the initramfs without the initramfs's own dependencies.

**Boot.** The nightly `e2e-build.yaml` run is the gate after steps 6, 7, 9,
and 12. It builds `dev-image` for each distro on `qemu-x86_64`, `qemu-arm64`,
and `qemu-x86_64-yoe-init`, boots each one in QEMU, and confirms SSH. Start it
by hand for these steps instead of waiting for the schedule, and expect every
cell to pass.

**Update.** `update-test.yaml` runs with the same steps. It boots the Alpine
`dev-image` on `qemu-x86_64-yoe-init`, installs the next version's bundle, and
confirms the new version is running. After steps 6 and 7, also run
`scripts/update-test.sh` for Debian by hand: that image's kernel embeds the
Alpine initramfs through an output dependency, which is the path those steps
change.

## Risks

| Risk                                                              | Response                                                                                     |
| ----------------------------------------------------------------- | -------------------------------------------------------------------------------------------- |
| Units silently disappear from the catalog                         | Compare counts at every step, and leave the fixpoint until step 10                           |
| Step 6 turns silently dropped dependencies into build failures    | List them first, and fix the units in the same step                                          |
| Two distros publishing at once corrupt or outdate a package index | Per-distro index state in step 5, tested with parallel builds in step 7                      |
| A bare name that used to find a foreign unit no longer does       | The "not found" error suggests the qualified name                                            |
| A tool acts on the wrong distro's build directory                 | Pass keys, not names; test with a name that exists in both                                   |
| The change is large                                               | Each step is usable alone. The work can stop after step 4 or step 8 with a consistent result |

## Out of scope

- The `container(...)` class, OCI output, and Zephyr units. Each needs its own
  plan, and this one provides what they build on.
- Several machines or architectures in one build, and two releases of one distro
  in one project.
- A configuration language such as Bazel's `select()`.
- Changes to package formats, repo layout, or toolchain selection.
- Load time. The cost is in parsing feed indexes, which is separate work.
