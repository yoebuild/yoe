<!--
Plan: yoe-init on Debian and Ubuntu images
Date: 2026-12-29
-->

# yoe-init on Debian and Ubuntu: implementation plan

Debian and Ubuntu images boot and update through yoe-init, using the same
Alpine-built initramfs that Alpine images use. The root filesystem's distro and
the initramfs's distro become independent.

## Scope

**In scope:** Debian and Ubuntu images with a kernel yoe builds from source, on
`qemu-x86_64-yoe-init` and `raspberrypi5`.

**Out of scope:**

- Stock distro kernels (`linux-image-*`). Their initramfs cannot be embedded and
  many of the drivers yoe-init needs are modules. The
  [yoe-init specification](https://github.com/yoebuild/yoe-init/blob/main/docs/spec.md)
  describes a future mode for them.
- A machine ID and SSH host keys that persist across updates
  ([#313](https://github.com/yoebuild/yoe/issues/313),
  [#312](https://github.com/yoebuild/yoe/issues/312)). An update resets the
  overlay, so both change. Each can be added later in an update, without a
  reflash.
- `yoe-init` in the Debian and Ubuntu rootfs
  ([#314](https://github.com/yoebuild/yoe/issues/314)). The initramfs verifies
  every bundle at install time; only `yoe-init verify` before a reboot is
  unavailable on these images.
- An automated boot and update test
  ([#315](https://github.com/yoebuild/yoe/issues/315)). This plan verifies boot
  and update by hand.

## Why the initramfs stays Alpine

- yoe-init removes the initramfs before it starts the installed system, so musl
  and glibc never mix at runtime.
- Zig 0.17, which yoe-init needs, is in the Alpine feed. The Debian 13 feed has
  no Zig, and Ubuntu 26.10 has 0.16.
- Every distro gets the same boot and update environment, so it is built and
  tested once.

## What exists today

| Area                   | State                                                                                                                     |
| ---------------------- | ------------------------------------------------------------------------------------------------------------------------- |
| yoe-init               | Static, no libc, writes the rootfs as an opaque ext4 image. Its `/sbin/init` check works with merged-usr systemd rootfses |
| `linux-rpi5`           | Builds for all three distros; embeds the initramfs only on Alpine                                                         |
| `linux`                | Has build dependencies for Alpine only                                                                                    |
| `base-files`           | Already installs the boot-partition `extlinux.conf` on machines with a `boot` role                                        |
| `image.star`, apt path | Omits the data partition; has no bundle, public key, GPT, or boot-partition syslinux support                              |
| Build engine           | One distro per build: graph, hashes, build directories, and repo                                                          |

## Design: cross-distro build dependencies

A new unit field names units whose output comes from a specific distro's build:

```python
unit(
    name = "linux",
    cross_distro_deps = {"alpine": ["yoe-initramfs"]},
    ...
)
```

- **Another distro's build:** when the consumer builds for Debian, the engine
  first builds `yoe-initramfs` as an Alpine build, then places its output in the
  consumer's sysroot.
- **The same distro:** when the consumer builds for Alpine, the entry is an
  ordinary build dependency.
- **Only the named unit's output is staged,** never its dependencies, so no musl
  library or header reaches a glibc sysroot.
- **One level deep.** A unit reached through a cross-distro dependency may not
  need another distro in turn. The engine reports an error. Nothing needs more
  today, and the limit rules out cycles between distros.
- **Build-time only.** There is no runtime equivalent, because packages from two
  distros do not share a rootfs.

## Steps

Each step builds and passes the full test suite on its own.

### Step 1: Target-state documentation

Per the project convention, describe the finished behavior first:

- `docs/updates.md`: all three distros, the shared initramfs, the watchdog
  handoff, and what an update does not keep (machine ID, SSH host keys). Remove
  the Alpine-only statements. State that Debian and Ubuntu projects load
  `module-alpine`.
- `docs/distro.md` and `docs/metadata-format.md`: `cross_distro_deps`.
- `docs/machine-rpi.md` and `docs/machine-qemu.md`: the new combinations.

### Step 2: Engine support

**Field and loading** (`internal/starlark/types.go`, `builtins.go`, `loader.go`)

- Add `CrossDistroDeps map[string][]string` and its entry in the kwarg table.
- Add the named distros to `distroSet` before the build-dependency fixpoint.
  Feed packages are loaded only for the default distro, the override, and
  distros an image is tagged with, so without this `busybox` or `zig` could be
  missing from the Alpine view. Leave the fixpoint itself unchanged; the
  distro-as-unit-identity plan explains why.
- Units set the field only when it applies. `linux` and `linux-rpi5` set it only
  on a machine whose kernel names an initramfs, so other projects do not load
  another distro's feed.

**Graph and hashes** (`internal/resolve/dag.go`, `hash.go`)

- Give a graph node its cross-distro dependencies, and build the other distro's
  graph once, on first need.
- Add `cross_dep:<distro>:<unit>:<hash>` to the consumer's hash, only when the
  field applies, so every other unit keeps its cached build.
- `SrcInputsFn` is bound to one distro. Pass the distro through, so a unit in
  dev mode is detected in the right build directory.
- Report a missing target when the consumer is part of the build, not during
  evaluation:
  `linux needs yoe-initramfs from alpine; add module-alpine to the project`.
  Check the target's own dependencies too, because the per-distro graph drops
  unknown names silently.

**Execution** (`internal/build/executor.go`, `sandbox.go`)

- After filtering the build order, collect the cross-distro dependencies and run
  a nested build for each distro before scheduling the main build. Pass the same
  signer, machine, arch, context, and parallelism.
- The nested build publishes to its own distro's repo. Write the public key
  there and refresh its index before any task runs, as the main build does,
  because `yoe-initramfs` installs its packages from that repo.
- Target names resolve against the main graph and the nested graphs it reaches,
  so `yoe build yoe-initramfs` works in a Debian project.
- `--force` and `--clean` apply to named targets. In the nested build they apply
  to the named units that are part of it: `yoe build --force linux` rebuilds the
  kernel only, and `yoe build --force linux yoe-initramfs` rebuilds both. Keep
  `--no-cache` and `--dry-run`.
- Return the set of rebuilt units from the nested build, so a rebuilt initramfs
  rebuilds the kernel even when its hash is unchanged.
- In `AssembleSysroot`, stage each direct cross-distro dependency from
  `build/<distro>/`.

**Reporting**

- Add the distro to `BuildEvent`, since the same unit name (`toolchain`, for
  one) can now appear twice in one build. Update the TUI to match on it.
- Show cross-distro dependencies in `yoe desc` and in dry-run output.

**Tests**

- Loading: Alpine packages load in a project whose only images are Debian. A
  Debian project without `module-alpine` and without a yoe-init machine loads as
  before.
- Hashes: units without the field are unchanged; a change to the initramfs
  changes the kernel's hash on Debian.
- Sysroot: only the named unit's output is staged.
- Targets: a nested unit can be named, and `--force` reaches it only when named.
- Errors: missing module, missing target, and a second level.

### Step 3: Units

- **`yoe-initramfs`**: tag it `distro = "alpine"`. Contents unchanged.
- **`linux`**: move the initramfs to `cross_distro_deps`. Add Debian and Ubuntu
  build dependencies: `zstd`, `python3`, `libssl-dev`, and `libelf-dev`.
- **`linux`, systemd check**: add a build step that fails when the resolved
  configuration lacks an option systemd requires, like the container check in
  `linux-rpi5`.
- **`base-files`**: on Debian and Ubuntu, when `yoe_init_config(watchdog = ...)`
  is set, install a systemd drop-in that sets `WatchdogDevice` and
  `RuntimeWatchdogSec` from it, so systemd takes over the same device from
  yoe-init.

`yoe-init`, `linux-rpi5`, and `rpi5-config` do not change in this step. The
Raspberry Pi 5 keeps its current behavior until step 6.

### Step 4: Image class

Merge `_create_disk_image_debian` into `_create_disk_image`, so partitioning,
GPT, the public key, the saved rootfs, and the boot partition have one
implementation. The remaining differences become small, explicit choices:

- **`mbr.bin` location:** the rootfs on Alpine, the toolchain container on
  Debian and Ubuntu.
- **`extlinux.conf`:** generated for apt images with versioned stock kernels.
  yoe-init machines use the file from `base-files`.
- **ext4 features:** Alpine's syslinux needs some disabled when it reads the
  kernel from ext4; Debian's does not.

Then run the `update` task for every distro whose kernel embeds the initramfs.
Raspberry Pi 5 Debian and Ubuntu images join in step 6.

This is the step most likely to affect existing images. Compare partition
tables, filesystem features, and `/boot` contents before and after, for
`qemu-x86_64` images on all three distros and for the Alpine image on
`qemu-x86_64-yoe-init`.

### Step 5: QEMU, Debian then Ubuntu

- Add `debian` and `ubuntu` to `distro_unit` in `qemu-x86_64-yoe-init`.
- Add the machine to the build workflow for all three distros.
- Run the verification list below by hand.

QEMU comes before hardware because no real board has booted through yoe-init
yet. A failure on the Pi would be hard to attribute.

### Step 6: Raspberry Pi 5

- Boot Alpine through yoe-init on hardware first.
- **`linux-rpi5`**: move the initramfs to `cross_distro_deps`, add `zstd` for
  the apt distros, and apply `yoe-init.cfg` on every distro.
- **`rpi5-config`**: leave out `root=` on every distro when the machine uses
  yoe-init.
- Boot Debian, then Ubuntu.
- Note in the changelog, in the same change, that existing Debian and Ubuntu
  units need to be reflashed once. They mount the root filesystem directly today
  and cannot install a bundle.

### Step 7: Close out

- Confirm the documentation from step 1 matches the code.
- Update the supported-kernels table and status in the yoe-init specification
  and README.
- Add changelog entries and set this plan's status in the index.

## Verification

For Debian and Ubuntu, on QEMU and then on the Pi:

1. First boot creates the data partition and reaches a login prompt and SSH.
2. An update from USB and one from `/data/update/` both install and boot.
3. Power removed during an install recovers on the next boot.
4. `systemctl --failed` is empty, and `systemctl reboot` leaves `/data` clean.
   The overlay keeps `/data` busy at shutdown, so check the filesystem state on
   the next boot.
5. A signed project rejects an unsigned bundle.
6. With a watchdog configured, systemd services it after yoe-init hands over.

For Alpine on `qemu-x86_64-yoe-init`: the image still boots and installs an
update after step 3. The kernel's hash changes there, because the initramfs
moves to the new field.

For the engine: `yoe build --dry-run` on the end-to-end project lists the same
units as before for all three distros, apart from those that use the new field.
Compare the number of units as well as their hashes.

## Risks

| Risk                                                                   | Response                                                                                       |
| ---------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------- |
| Merging the disk functions changes existing images                     | Before-and-after comparison in step 4                                                          |
| systemd does not unmount `/data` cleanly                               | Test early in step 5. If needed, evaluate a systemd shutdown hook                              |
| Debian and Ubuntu projects must load `module-alpine`                   | Clear error message, and documented in `docs/updates.md`                                       |
| Debian and Ubuntu builds also build the Alpine toolchain and initramfs | Check build time and cache keys in the build workflow in step 5                                |
| Larger root filesystems (Ubuntu's `dev-image` is about 1.2 GB)         | Fits the 2 GB partition today. The size cannot change in the field, so review it before step 6 |
| Machine ID and host keys change on each update                         | Documented in step 1. #313 and #312 add persistence without a reflash                          |
| The distro-as-unit-identity refactor changes the same code             | Keep the new field's logic in few places. Whichever lands second adapts                        |

## Order and dependencies

Steps 2 to 4 are the core and land in order. Debian and Ubuntu images on the
Raspberry Pi 5 change only in step 6, together with the changelog note.
