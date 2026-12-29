# Debian's Essential + Priority:required userland. mmdebstrap
# --variant=custom installs nothing implicitly, but every Debian
# maintainer script assumes this base is present: libc6's own preinst
# calls sed; countless postinsts call grep, awk (mawk), find
# (findutils), and gzip; deb-systemd-helper enables services
# (init-system-helpers). Seeding it into every Debian image's closure
# means the rootfs always has the toolset apt and dpkg expect, instead
# of failing deep in a maintainer script with "<tool>: not found" (exit
# 127). Closure resolution dedups any names an image also lists.
#
# Terminfo and clear/tput are deliberately NOT seeded (no ncurses-base /
# ncurses-bin): module-core's source-built ncurses already ships those
# files, and pulling Debian's split packages alongside it makes both
# own /usr/bin/clear, which dpkg refuses to unpack.
#
# udev and kmod are seeded because a systemd rootfs is broken on real
# hardware without them, yet neither is pulled implicitly here. The
# `systemd` package only *Recommends* udev (not Depends), and assembly
# runs with Recommends disabled, so udev — and the systemd-udevd it
# ships — never lands. Without udev, no `.device` unit ever activates,
# so systemd-getty-generator's serial-getty@<console> blocks forever on
# `dev-<tty>.device` and the board never shows a serial login prompt
# even though the kernel console works. kmod supplies /sbin/modprobe
# (its absence is the `modprobe@*` "Unable to locate executable" and
# `systemd-modules-load` failures); it rides in as a udev dependency but
# is listed explicitly so module loading never silently degrades.
_DEBIAN_ESSENTIAL = [
    "base-files",
    "base-passwd",
    "bash",
    "bsdutils",
    "coreutils",
    "dash",
    "debianutils",
    "diffutils",
    "dpkg",
    "findutils",
    "grep",
    "gzip",
    "hostname",
    "init-system-helpers",
    "kmod",
    "libc-bin",
    "login",
    "mawk",
    "perl-base",
    "sed",
    "sysvinit-utils",
    "tar",
    "udev",
    "util-linux",
]

# Distros that use the apt/dpkg/glibc backend (mmdebstrap rootfs
# assembly, .deb packaging). Ubuntu rides Debian's machinery, so both
# resolve the same Essential base and assembly path; only the feed,
# suite, and mirror differ. Mirrors yoestar.IsAptFamily on the Go side.
_APT_DISTROS = ["debian", "ubuntu"]

def _is_apt_distro(d):
    return d in _APT_DISTROS

def image(name, artifacts=[], distro_artifacts={}, hostname=None, timezone="", locale="",
          partitions=[], scope="machine",
          container="toolchain", container_arch="target", deps=[],
          version=None, distro=None, **kwargs):
    """Create a bootable disk image from packages.

    `version` defaults to ctx.project_version (from PROJECT.star) so the TUI's
    VERSION column shows what build the image represents and `/etc/os-release`
    on the device matches.

    `hostname` defaults to ctx.machine so a fleet of identically-imaged devices
    is distinguishable on the LAN by board (raspberrypi4.local,
    qemu-x86_64.local, etc.). Pass an explicit string to override (e.g. a kiosk
    image that wants its own brand).

    `distro` selects the distro this image targets. When unset, the project's
    `defaults.distro` (overridable per-developer via `local.star`'s
    `default_distro_override`) supplies the fallback. With nothing set in
    either, image evaluation errors — every image must resolve to a distro.

    `distro_artifacts` is a `{distro: [names]}` map letting one image definition
    target multiple distros whose package names differ (musl/openrc/apk vs
    systemd/glibc/dpkg). Only the branch matching the effective distro is
    consulted; the others are inert lists — never resolved, never forcing their
    feed module to load — so a shared image carrying a `"debian"` branch builds
    fine in an Alpine-only project. There is no closed-distro key check: the
    distro set is open, and a typo'd key for a distro you never build is simply
    never reached.
    """
    if version == None:
        version = ctx.project_version
    if hostname == None:
        hostname = ctx.machine

    # Effective-distro cascade: image's own distro -> local override ->
    # project default -> error. Matches Project.EffectiveDistroForImage
    # on the Go side. resolve_closure() requires the effective distro so
    # the R21a per-unit visibility filter can drop tagged units that
    # don't match this image's distro.
    effective_distro = distro
    if not effective_distro:
        effective_distro = ctx.default_distro_override
    if not effective_distro:
        effective_distro = ctx.default_distro
    if not effective_distro:
        fail("image %s: no distro set and project has no defaults.distro" % name)

    # Machine/distro compatibility, checked before any work. A machine's
    # kernel distro_unit keys are its declaration of which distros the
    # board can boot — the Arduino UNO Q's kernel ships only from a
    # Debian-format vendor feed, so its map has a "debian" key and
    # nothing else. Every image in every loaded module is evaluated
    # against the one selected machine, so an Alpine image nobody asked
    # to build for that board still lands here; failing on it would break
    # project evaluation before any build starts.
    #
    # Instead, register the image inert and let the build refuse it by
    # name. This is a declarative pre-check rather than a swallowed
    # error: the kernel resolution, the machine-package merge, and the
    # closure walk are never attempted, so there is nothing to swallow.
    #
    # A machine using the flat kernel(unit = ...) form claims its kernel
    # works on every distro and is left alone — if that claim is false
    # the closure walk fails loudly, which is correct.
    #
    # The kernel is read once, here, for both the compatibility check and
    # the per-distro kernel pick below. ctx.provides is built once from
    # the project default machine and is distro-blind, so a per-distro
    # kernel can only be resolved at image-evaluation time, where the
    # effective distro is known. Single-unit machines register
    # provides["linux"] globally and need no override; per-distro machines
    # carry no global entry, so image() substitutes the unit itself.
    kernel_provides = None
    kernel_unit = None
    machine_kernel_distros = None
    mc = getattr(ctx, "machine_config", None)
    if mc != None:
        k = getattr(mc, "kernel", None)
        if k != None:
            kernel_provides = getattr(k, "provides", None)
            du = getattr(k, "distro_unit", None)
            if du:
                machine_kernel_distros = sorted(du.keys())
                if effective_distro in du:
                    kernel_unit = du[effective_distro]

    # The registered unit must be genuinely inert: no container (the DAG
    # turns unit.Container into a build edge), no deps, no tasks, no
    # artifacts. Anything else hands the graph an edge from an image that
    # can never build.
    if machine_kernel_distros != None and effective_distro not in machine_kernel_distros:
        unit(
            name = name,
            version = version,
            scope = scope,
            unit_class = "image",
            distro = effective_distro,
            artifacts = [],
            artifacts_explicit = [],
            partitions = [],
            deps = [],
            tasks = [],
            unbuildable_machine = ctx.machine,
            machine_kernel_distros = machine_kernel_distros,
            **kwargs
        )
        return

    # Merge machine packages. The machine config's `packages` list is the
    # board's distro-neutral boot requirements — GPU firmware and config.txt
    # on the Pi (rpi-firmware, rpi5-config), the U-Boot/TIFS stages on
    # BeaglePlay — and they must land on every distro's image or the board
    # won't boot. `distro_packages` adds the per-distro exceptions: a board
    # whose bootloader genuinely varies by distro lists it there. qemu-x86_64's
    # from-source `syslinux` is Alpine-only (it installs mbr.bin into the
    # rootfs; apt images instead pull extlinux from the glibc toolchain
    # container at disk-creation time), so it lives under
    # distro_packages["alpine"] and never force-resolves into an apt closure —
    # resolve_closure errors on a root the distro filter would drop.
    #
    # distro_artifacts: merge only the branch for this image's effective distro.
    # Non-selected branches are never read, so they cost nothing and don't force
    # their distro's feed module to be present.
    all_artifacts = list(artifacts) + list(distro_artifacts.get(effective_distro, []))
    all_artifacts = all_artifacts + list(ctx.machine_config.packages)
    distro_packages = getattr(ctx.machine_config, "distro_packages", None)
    if distro_packages != None:
        all_artifacts = all_artifacts + list(distro_packages.get(effective_distro, []))
    if _is_apt_distro(effective_distro):
        all_artifacts = all_artifacts + _DEBIAN_ESSENTIAL

    # Resolve provides (e.g., "linux" → "linux-rpi4"). kernel_unit was
    # settled above from distro_unit[effective_distro] when the machine
    # declares a per-distro kernel.
    explicit = []
    for a in all_artifacts:
        if kernel_unit != None and a == kernel_provides:
            explicit.append(kernel_unit)
        else:
            r = ctx.provides.get(a, None)
            explicit.append(r if r != None else a)

    # Resolve transitive runtime dependencies for the rootfs / build path.
    # `explicit` (above) is preserved separately for UX surfaces like the
    # TUI tree, where seeing the user's pre-closure list rather than the
    # flattened set is much less misleading.
    #
    # resolve_closure() is a Go-side builtin that walks the runtime-dep
    # graph and materializes synthetic units (alpine_feed entries) on
    # demand, so the working set stays bounded by closure size rather
    # than catalog size.
    resolved = resolve_closure(explicit, distro = effective_distro)

    # Use machine partitions if image doesn't specify its own
    all_partitions = partitions if partitions else list(ctx.machine_config.partitions)

    # Merge class deps with user deps
    all_deps = list(deps)
    if container and container not in all_deps:
        all_deps.append(container)

    # Distro-specific rootfs assembly. Alpine images run apk add to
    # populate the rootfs; Debian images extract each .deb's data.tar
    # then run dpkg --configure -a in the glibc toolchain container.
    if _is_apt_distro(effective_distro):
        rootfs_fn = lambda: _assemble_debian_rootfs(resolved, hostname, timezone, locale)
        disk_fn = lambda: _create_disk_image_debian(name, all_partitions)
    else:
        rootfs_fn = lambda: _assemble_rootfs(resolved, hostname, timezone, locale)
        disk_fn = lambda: _create_disk_image(name, all_partitions)

    image_tasks = [
        task("rootfs", fn=rootfs_fn),
        task("disk", fn=disk_fn),
    ]

    # A machine that boots through yoe-init also gets an update bundle for
    # the image, built from the same rootfs and boot files as the disk.
    # yoe-init supports Alpine images only for now. On a machine whose kernel
    # also builds for Debian and Ubuntu, those images mount their root
    # filesystem directly and get no bundle.
    yoe_init = getattr(ctx.machine_config, "yoe_init", None)
    if yoe_init != None and all_partitions and not _is_apt_distro(effective_distro):
        image_tasks.append(task("update", fn=lambda: _package_update(name, version, all_partitions, yoe_init.layout)))

    unit(
        name = name,
        version = version,
        scope = scope,
        unit_class = "image",
        distro = effective_distro,
        artifacts = resolved,
        artifacts_explicit = explicit,
        partitions = all_partitions,
        container = container,
        container_arch = container_arch,
        sandbox = True,
        shell = "bash",
        deps = all_deps,
        tasks = image_tasks,
        **kwargs,
    )

def _assemble_rootfs(packages, hostname, timezone, locale):
    """Install packages into the rootfs using apk-tools.

    apk handles dependency resolution from APKINDEX, enforces file-conflict
    detection, and populates /lib/apk/db/installed automatically. The
    `packages` list still includes transitive runtime deps from
    `resolve_closure()` so the build-time DAG schedules everything,
    but apk will re-resolve install order itself.

    Flags:
      --root            — destination rootfs
      --initdb          — create /lib/apk/db on a fresh rootfs
      --no-network      — never reach the public Alpine mirrors
      --no-cache        — keep /etc/apk/cache out of the rootfs
      -X $REPO          — yoe's local Alpine-layout repo

    Install scripts run at assembly time. apk's chroot-then-exec model
    needs /bin/sh to exist inside the rootfs by the time a script wants
    it; busybox's .post-install (`#!/bin/busybox sh`) creates the applet
    symlinks (/bin/sh, /sbin/init, …) before any later package's
    `#!/bin/sh` script runs, so dependency ordering bootstraps the
    chicken-and-egg the same way `apk add --initdb` does on a fresh
    Alpine install. Image assembly already runs in a `--platform linux/<arch>`
    container matching the target, so chrooted execs are native.

    The project's signing public key is pre-staged into the rootfs at
    /etc/apk/keys/<keyname>.rsa.pub before `apk add` runs — apk reads
    `<root>/etc/apk/keys/` to validate signatures, and `--keys-dir`
    interacts oddly with `--root` in apk 2.x. base-files installs the
    same file via its data tar, so the in-rootfs key after install is
    identical to the pre-staged one.

    Intentional file shadows (busybox stubs vs the real util-linux/iproute2/
    procps-ng/etc.) are declared per-unit via `replaces = [...]`, which apk
    honors at install time. Without those annotations, a file conflict here
    is a real bug — let apk fail the build instead of papering over it with
    --force-overwrite.
    """
    run("mkdir -p $DESTDIR/rootfs/etc/apk/keys")
    run("cp $YOE_KEYS_DIR/$YOE_KEY_NAME $DESTDIR/rootfs/etc/apk/keys/")

    # privileged = True runs directly in the container (no bwrap) as root,
    # so apk can `chroot $DESTDIR/rootfs` to execute install scripts.
    # Under bwrap, chroot fails with "Operation not permitted" because the
    # default bwrap profile drops CAP_SYS_CHROOT.
    pkg_args = " ".join(packages)
    run("apk add " +
        "--root $DESTDIR/rootfs " +
        "--initdb " +
        "--no-network " +
        "--no-cache " +
        "-X $REPO " +
        pkg_args,
        privileged = True)

    # The kernel's `make modules_install DEPMOD=true` skipped depmod (the
    # toolchain container has no depmod), so the rootfs ships .ko files
    # without a `modules.dep` index for modprobe to read. kmod inside the
    # rootfs supplies depmod; chroot in to generate the index for every
    # installed kernel version.
    run("""
for kvdir in $DESTDIR/rootfs/lib/modules/*/; do
    [ -d "$kvdir" ] || continue
    chroot $DESTDIR/rootfs depmod -a $(basename $kvdir)
done
""", privileged = True)

    # apk add applied per-file ownership directly from each apk's tar
    # headers — e.g. /var/lib/navidrome:navidrome:navidrome, /etc/shadow
    # root:root with mode 600, setuid bits intact — and we deliberately do
    # not touch it again. `dir_size_mb` and any other host-side walks must
    # tolerate dirs they cannot enter (see fnDirSizeMB, which fail-softs
    # on EACCES); mkfs.ext4 -d runs root in the container and remains the
    # authoritative reader of the assembled tree. See docs/security.md
    # and docs/comparisons.md for the design discussion.

    # apk sets ownership on every directory it installs, so /etc is
    # root-owned after `apk add` and only a privileged step can write here.
    if hostname:
        run("echo %s > $DESTDIR/rootfs/etc/hostname" % hostname, privileged = True)

    if timezone:
        run("echo %s > $DESTDIR/rootfs/etc/timezone" % timezone, privileged = True)
    # Note: init.d service symlinks are baked into each apk's data tar at
    # package-time (see internal/artifact/apk.go's materializeServiceSymlinks),
    # so apk add — image-time or on-target — produces the same rootfs. yoe
    # does not patch the rootfs after install.

def _assemble_debian_rootfs(packages, hostname, timezone, locale):
    """Install packages into the rootfs with a single mmdebstrap run.

    mmdebstrap drives apt + dpkg in one pass: it resolves the package
    list against the project's local Debian repo ($REPO, with the
    Packages/Release index the repo emitter writes), unpacks every .deb,
    and runs maintainer scripts so the rootfs boots into a fully
    configured dpkg state — populated /var/lib/dpkg/status, postinst-
    created users and groups, update-alternatives, and systemd/OpenRC
    service-preset enablement. This mirrors how the Alpine path hands its
    resolved closure to a single `apk add`, and replaces the previous
    per-package extract loop that started a fresh container for every
    .deb (the slow part) and never populated the dpkg database, so
    maintainer scripts never actually ran.

    --variant=custom installs exactly the resolved closure plus the hard
    dependencies apt pulls from the same index — no implicit Essential /
    Priority base — keeping the image to the explicit closure, and
    Recommends are disabled for the same reason. mmdebstrap installs its
    own policy-rc.d (and diverts start-stop-daemon) for the duration, so
    no daemon starts while configuring. The local repo is consumed with
    [trusted=yes]: it is a build-time file: mirror, so signature
    verification is skipped the same way image assembly trusts the local
    Alpine repo. The repo is referenced with the copy: method (not file:)
    so apt can reach the .debs from inside mmdebstrap's mount namespace —
    file: paths aren't visible there, and copy: stages each .deb into the
    target's apt cache.

    Runs privileged (root in a --privileged container) so mmdebstrap's
    root mode can chroot and mount /proc, /sys, /dev/pts in the target
    while configuring. The release comes from $CODENAME, which the build
    sets from the codename the project's apt feeds agree on — the same
    source the repo emitter stamps into the index, so the mmdebstrap
    target and the index it reads can never drift.
    """
    pkg_list = ",".join(packages)

    # Set hostname/timezone in the same container so the whole assembly
    # is one container start, not N.
    extra = ""
    if hostname:
        extra += "\necho %s > $DESTDIR/rootfs/etc/hostname" % hostname
    if timezone:
        extra += "\necho %s > $DESTDIR/rootfs/etc/timezone" % timezone

    run("""
set -eu
case "$ARCH" in
    x86_64) debarch=amd64 ;;
    arm64)  debarch=arm64 ;;
    *) echo "debian rootfs: unsupported arch $ARCH" >&2; exit 1 ;;
esac

mkdir -p $DESTDIR/rootfs

# Establish merged-usr before any package is extracted. mmdebstrap
# --variant=custom skips the usr-merge that the normal variants set up,
# leaving /bin, /sbin, /lib as real directories. The usrmerge package
# (pulled by init-system-helpers' "usrmerge | usr-is-merged" dep) then
# tries a fragile post-hoc conversion that ldd-walks every binary and
# dies in the chroot. The --setup-hook runs against the empty target
# ($1) before extraction, so turning the alias dirs into symlinks here
# means packages unpack straight into /usr and usrmerge's postinst sees
# an already-merged system and no-ops. lib64 is created on every arch:
# amd64 needs it for the ELF loader, and an unused symlink is inert on
# arm64.
#
# The --extract-hook pre-stages the awk alternative. mmdebstrap's single
# `dpkg --install --force-depends` batch does not configure mawk before
# the packages whose maintainer scripts call awk (ucf, run from
# openssh-server's postinst), so awk is missing on the first pass and
# the postinst exits 127. The hook runs after extraction (mawk's binary
# present) but before configure, pointing /usr/bin/awk at mawk through
# the standard /etc/alternatives link; mawk's own update-alternatives
# call then adopts the identical link idempotently.
mmdebstrap --mode=root --variant=custom --setup-hook='for d in bin sbin lib lib64; do mkdir -p "$1/usr/$d"; ln -sf "usr/$d" "$1/$d"; done' --extract-hook='mkdir -p "$1/etc/alternatives"; ln -sf /usr/bin/mawk "$1/etc/alternatives/awk"; ln -sf /etc/alternatives/awk "$1/usr/bin/awk"' --architectures="$debarch" --include="%s" --aptopt='APT::Get::Install-Recommends "false"' --aptopt='Acquire::Check-Valid-Until "false"' "$CODENAME" "$DESTDIR/rootfs" "deb [trusted=yes] copy:$REPO $CODENAME main"

# Fail loudly on a half-configured rootfs. mmdebstrap runs dpkg with
# --force-depends during the essential bootstrap, so a broken dependency
# graph (e.g. a Packages index missing Pre-Depends edges) degrades to
# warnings and a subtly broken image rather than a hard error. Gate on
# it: every package must reach "ii" (installed/installed). chroot is
# native here — foreign-arch builds run in an arch-matched container.
broken=$(chroot $DESTDIR/rootfs dpkg-query -W -f='${db:Status-Abbrev} ${binary:Package}\n' | grep -v '^ii ' || true)
if [ -n "$broken" ]; then
    echo "debian rootfs: packages not fully installed/configured:" >&2
    echo "$broken" >&2
    exit 1
fi

# Replace mmdebstrap's leftover sources.list. mmdebstrap bakes the
# build-time `deb [trusted=yes] copy:$REPO $CODENAME main` line into the
# target's /etc/apt/sources.list, but $REPO is a build-host path that does
# not exist on the booted device, so every on-device `apt update` errors on
# it (copy-stat: No such file or directory). The local repo is an input to
# assembly, not a device feed — the apk path never persists it either
# (`apk add -X $REPO`). Overwrite with a commented template, the apt analog
# of base-files' /etc/apk/repositories.
cat > $DESTDIR/rootfs/etc/apt/sources.list <<'YOE_SOURCES_EOF'
# /etc/apt/sources.list — apt sources, one per line.
#
# Intentionally empty. yoe assembles the rootfs from a local build-time
# mirror that does not exist on the booted device, so no source is baked in.
#
# Add your project's signed feed on-device with:
#   yoe device repo add <host>   # writes /etc/apt/sources.list.d/yoe-dev.list
#
# To pull packages straight from the upstream distro mirror for
# experimentation (dev images only), run:
#   yoe-enable-upstream-feeds
YOE_SOURCES_EOF

# Generate the modules.dep index for every installed kernel. yoe's BSP
# kernels run `make modules_install DEPMOD=true`, which ships the .ko tree
# without a modules.dep index (the toolchain container has no depmod), so
# modprobe fails on the target until depmod runs. dpkg never fixes this:
# these are yoe-built kernel packages, not Debian linux-image packages with
# a postinst that calls depmod. Run it here, before update-initramfs, so the
# initramfs generator resolves modules against a valid index. kmod inside
# the rootfs supplies depmod; chroot is native here.
for kvdir in $DESTDIR/rootfs/lib/modules/*/; do
    [ -d "$kvdir" ] || continue
    chroot $DESTDIR/rootfs depmod -a $(basename "$kvdir")
done

# Regenerate the initramfs after the whole userland is configured.
# mmdebstrap runs dpkg as a single --configure pass, so linux-image's
# postinst fires update-initramfs while coreutils/libattr are still mid-
# configure. dracut-install copies kernel modules with `cp --preserve=
# xattr`, which needs libattr in place; run too early it copies nothing
# and the image ships an initramfs with no virtio/ext4 drivers, so the
# kernel can't find its root device and hangs in the local-block loop.
# drivers actually land in it. Only rebuild a kernel that already has a
# real initramfs (Debian's linux-image postinst leaves /boot/initrd.img-$kv
# behind). Ubuntu only *Recommends* an initramfs generator, so an Ubuntu
# image carries no update-initramfs and no real initrd — it boots through
# the kernel's built-in virtio/ext4 drivers instead (the launcher omits
# -initrd when no real file is present), so there is nothing to regenerate.
for kvdir in $DESTDIR/rootfs/lib/modules/*/; do
    [ -d "$kvdir" ] || continue
    kv=$(basename "$kvdir")
    [ -f "$DESTDIR/rootfs/boot/initrd.img-$kv" ] || continue
    chroot $DESTDIR/rootfs update-initramfs -u -k "$kv"
done

# Make the kernel and initramfs world-readable. Ubuntu ships /boot/vmlinuz-*
# and /boot/initrd.img-* mode 0600 (root-only) as a hardening measure; Debian
# and Alpine ship them 0644. On qemu-arm64 (and any firmware-less direct-kernel
# machine) the boot test runs host QEMU as the invoking user and hands the
# kernel/initrd straight to -kernel/-initrd off the host rootfs, so a 0600
# kernel makes QEMU fail with "could not load kernel". The bootloader on real
# hardware and x86 disk boot read /boot as root and don't care, so relaxing to
# 0644 (matching Debian/Alpine) only enables the direct-kernel path.
for f in $DESTDIR/rootfs/boot/vmlinuz-* $DESTDIR/rootfs/boot/initrd.img-*; do
    [ -e "$f" ] && chmod a+r "$f"
done

mkdir -p $DESTDIR/rootfs/etc%s
""" % (pkg_list, extra), privileged = True)

def _create_disk_image_debian(name, partitions):
    """Disk image creator for Debian rootfs.

    Mirrors _create_disk_image's structure (sparse image, sfdisk MBR,
    per-partition mkfs, dd into the disk image) but uses the syslinux
    files shipped in the glibc toolchain container at
    /usr/lib/SYSLINUX/mbr.bin instead of the Alpine-style
    /usr/share/syslinux/mbr.bin path. The Debian extlinux binary
    (also in the glibc toolchain container) writes /boot/extlinux/ldlinux.sys
    onto the root partition.

    Requires a kernel and /boot/extlinux/extlinux.conf in the rootfs.
    The kernel needs to be in the artifact list (e.g. linux-image-amd64
    on x86_64 bookworm); _write_debian_extlinux_conf generates the
    .conf below.
    """
    if not partitions:
        return

    # The data partition belongs to yoe-init, which apt images do not boot
    # through yet, so leave it out as _create_disk_image does.
    partitions = [p for p in partitions if _role(p) != "data"]

    rootfs_mb = dir_size_mb("rootfs")
    total_mb = 1
    for p in partitions:
        total_mb += _parse_size_mb(p.size)

    img = "$DESTDIR/%s.img" % name
    run("dd if=/dev/zero of=%s bs=1M count=0 seek=%d" % (img, total_mb))

    sfdisk_lines = "label: dos\\n"
    for i, p in enumerate(partitions):
        size_mb = _parse_size_mb(p.size)
        ptype = "c" if p.type == "vfat" else "83"
        size_spec = "size=%dMiB, " % size_mb if i < len(partitions) - 1 else ""
        bootable = ", bootable" if i == 0 else ""
        sfdisk_lines += "%stype=%s%s\\n" % (size_spec, ptype, bootable)
    run("printf '%s' | sfdisk %s" % (sfdisk_lines, img))

    # Generate extlinux.conf in the rootfs before mkfs.ext4 -d snapshots it.
    _write_debian_extlinux_conf()

    offset = 1
    for p in partitions:
        size_mb = _parse_size_mb(p.size)
        part_img = img + "." + p.label + ".part"
        run("dd if=/dev/zero of=%s bs=1M count=0 seek=%d" % (part_img, size_mb))

        if p.type == "vfat":
            run("mkfs.vfat -n %s %s" % (p.label.upper(), part_img))
            # Copy /boot into the FAT partition. The `ls` guard skips the
            # copy cleanly when /boot is empty (a rootfs-only image with no
            # kernel) — the only case the old `|| true` legitimately
            # covered. When files *are* present, mcopy runs with no error
            # suppression, so a real failure — above all /boot overflowing
            # the partition — fails the build loudly instead of silently
            # producing an image whose boot partition is missing config.txt
            # or the kernel.
            run("if ls $DESTDIR/rootfs/boot/* >/dev/null 2>&1; then" +
                " mcopy -sQi %s $DESTDIR/rootfs/boot/* ::/; fi" % part_img,
                privileged = True)
        elif p.type == "ext4":
            headroom_mb = 25
            if rootfs_mb + headroom_mb > size_mb:
                fail("\nrootfs (%d MB) won't fit in partition '%s' (%d MB) with %d MB headroom;\nincrease the partition size in your image definition" % (rootfs_mb, p.label, size_mb, headroom_mb))
            # syslinux 6.04 (Debian bookworm) reads ext4 with extents
            # enabled — no ^64bit/^extent stripping required.
            run("mkfs.ext4 %s-d $DESTDIR/rootfs -L %s %s %dM" % (_ext4_features_opt(p), p.label, part_img, size_mb), privileged = True)

        run("dd if=%s of=%s bs=1M seek=%d conv=notrunc" % (part_img, img, offset))
        run("rm -f %s" % part_img)
        offset += size_mb

    if ctx.arch == "x86_64":
        _install_syslinux_debian(img, partitions)

def _write_debian_extlinux_conf():
    """Generate /boot/extlinux/extlinux.conf inside the rootfs.

    Walks /boot for vmlinuz-* and initrd.img-* files (named by Debian's
    linux-image-amd64 maintainer scripts) and picks the highest version.
    If no kernel is present, writes a placeholder that boots to a
    rescue-style message; the build still completes so the disk image
    is at least a valid bootable container that the user can populate.
    """
    cmdline = ctx.machine_config.kernel.cmdline if hasattr(ctx.machine_config, "kernel") else "console=ttyS0 root=/dev/sda1 rw"
    run("""
set -e
mkdir -p $DESTDIR/rootfs/boot/extlinux
vmlinuz=$(ls $DESTDIR/rootfs/boot/vmlinuz-* 2>/dev/null | sort -V | tail -1 | xargs -n1 basename || true)
initrd=$(ls $DESTDIR/rootfs/boot/initrd.img-* 2>/dev/null | sort -V | tail -1 | xargs -n1 basename || true)
if [ -z "$vmlinuz" ]; then
    echo "WARN: no kernel in /boot — image won't boot"
    cat > $DESTDIR/rootfs/boot/extlinux/extlinux.conf <<EOF
DEFAULT linux
TIMEOUT 50
PROMPT 1
LABEL linux
    MENU LABEL Debian (no kernel installed)
    KERNEL no-kernel-installed
EOF
else
    cat > $DESTDIR/rootfs/boot/extlinux/extlinux.conf <<EOF
DEFAULT linux
TIMEOUT 50
PROMPT 1
LABEL linux
    MENU LABEL Debian
    KERNEL /boot/$vmlinuz
EOF
    if [ -n "$initrd" ]; then
        echo "    INITRD /boot/$initrd" >> $DESTDIR/rootfs/boot/extlinux/extlinux.conf
    fi
    echo "    APPEND %s" >> $DESTDIR/rootfs/boot/extlinux/extlinux.conf
fi
""" % cmdline, privileged = True)

def _install_syslinux_debian(img, partitions):
    """Install syslinux MBR + extlinux for a Debian disk image.

    Reads mbr.bin from /usr/lib/SYSLINUX/ (Debian path) inside the
    glibc toolchain container, then loop-mounts the root partition
    and runs extlinux --install. Same loop-device pre-creation pattern
    as _install_syslinux.
    """
    run("dd if=/usr/lib/SYSLINUX/mbr.bin of=%s bs=440 count=1 conv=notrunc" % img)

    offset_mb = 1
    root_size_mb = 0
    for p in partitions:
        size = _parse_size_mb(p.size)
        if p.root:
            root_size_mb = size
            break
        offset_mb += size
    if root_size_mb == 0:
        return

    offset_bytes = offset_mb * 1024 * 1024
    size_bytes = root_size_mb * 1024 * 1024
    run("""
set -e
for i in $(seq 0 31); do
    [ -b /dev/loop$i ] || mknod /dev/loop$i b 7 $i
done
LOOP=$(losetup --find --show --offset %d --sizelimit %d %s)
trap 'umount /mnt/extlinux 2>/dev/null; losetup -d $LOOP 2>/dev/null' EXIT
mkdir -p /mnt/extlinux
mount -t ext4 $LOOP /mnt/extlinux
extlinux --install /mnt/extlinux/boot/extlinux
""" % (offset_bytes, size_bytes, img), privileged = True)

def _ext4_features_opt(p):
    """mkfs.ext4 -O option for a partition's `features`, or "".

    A board whose bootloader reads the root filesystem lists the ext4
    features it cannot handle, e.g. features = ["^64bit", "^metadata_csum"].
    """
    features = getattr(p, "features", [])
    return "-O %s " % ",".join(features) if features else ""

def _role(p):
    """A partition's yoe-init role ("boot", "rootfs", "data"), or ""."""
    return getattr(p, "role", "")

# Files on the boot partition that the bootloader installer places and
# records by disk location. An update must leave them alone.
_BOOTLOADER_OWNED = ["extlinux/ldlinux.sys", "extlinux/ldlinux.c32"]

def _create_disk_image(name, partitions):
    if not partitions:
        return

    # On a yoe-init machine the image holds every partition except data:
    # yoe-init creates that one on first boot in the space left on the disk,
    # so the image stays small and data fills whatever disk it lands on.
    has_roles = len([p for p in partitions if _role(p)]) > 0
    has_boot = len([p for p in partitions if _role(p) == "boot"]) > 0
    partitions = [p for p in partitions if _role(p) != "data"]

    # Walk the rootfs as the host build user to estimate partition fit
    # for the preflight below. dir_size_mb fail-softs on EACCES — dirs the
    # build user can't enter (mode-700 /root, service-user data dirs) are
    # skipped, so this is a slight underestimate. The 25 MB headroom in
    # the preflight absorbs that; mkfs.ext4 -d, which runs as root inside
    # the container, is the authoritative fit check.
    rootfs_mb = dir_size_mb("rootfs")

    # A yoe-init machine names its partition table type. GPT keeps a backup
    # table in the last sectors of the disk, which needs room after the
    # last partition.
    gpt = getattr(getattr(ctx.machine_config, "yoe_init", None), "table", "mbr") == "gpt"
    if gpt and ctx.arch == "x86_64":
        fail("image %s: syslinux on a GPT disk is not supported; use table = \"mbr\" on x86_64" % name)

    total_mb = 2 if gpt else 1
    for p in partitions:
        total_mb += _parse_size_mb(p.size)

    img = "$DESTDIR/%s.img" % name
    run("dd if=/dev/zero of=%s bs=1M count=0 seek=%d" % (img, total_mb))

    sfdisk_lines = "label: gpt\\n" if gpt else "label: dos\\n"
    start_mb = 1
    for i, p in enumerate(partitions):
        size_mb = _parse_size_mb(p.size)
        if gpt:
            # yoe-init matches GPT partitions by name, so every partition
            # carries its label and an explicit position.
            ptype = "uefi" if p.type == "vfat" else "linux"
            sfdisk_lines += "start=%dMiB, size=%dMiB, type=%s, name=%s\\n" % (start_mb, size_mb, ptype, p.label)
            start_mb += size_mb
            continue
        ptype = "c" if p.type == "vfat" else "83"
        # Only specify size for non-last partitions; last gets remaining space
        size_spec = "size=%dMiB, " % size_mb if i < len(partitions) - 1 else ""
        # MBR bootable flag goes on the partition the firmware reads at
        # boot — that's partition 1 across every machine yoe currently
        # supports (the FAT boot partition on K3/RPi, the only partition
        # on QEMU). Flagging the rootfs instead made the AM62x ROM
        # silently reject SD cards as non-bootable.
        bootable = ", bootable" if i == 0 else ""
        sfdisk_lines += "%stype=%s%s\\n" % (size_spec, ptype, bootable)

    run("printf '%s' | sfdisk %s" % (sfdisk_lines, img))

    # No pre-mkfs chown: per-file ownership has been preserved end-to-end
    # from each apk's tar headers (apk add ran with privileged = True, and
    # nothing has touched the tree since). mkfs.ext4 -d reads stat()
    # ownership verbatim into the ext4 inodes, which is what we want.

    # A project that signs its update bundles puts the public key in the
    # rootfs too, so `yoe-init verify` on the running system applies the
    # same check the initramfs does.
    signing_key = getattr(ctx, "update_signing_key", "")
    if has_roles and signing_key:
        update_public_key(signing_key = signing_key, dest = "update.pub")
        run("install -D -m 0644 $DESTDIR/update.pub $DESTDIR/rootfs/etc/yoe-init/keys/update.pub" +
            " && rm $DESTDIR/update.pub", privileged = True)

    offset = 1
    for p in partitions:
        size_mb = _parse_size_mb(p.size)
        part_img = img + "." + p.label + ".part"
        run("dd if=/dev/zero of=%s bs=1M count=0 seek=%d" % (part_img, size_mb))

        if p.type == "vfat":
            run("mkfs.vfat -n %s %s" % (p.label.upper(), part_img))
            # Copy boot files from rootfs (root-owned; mcopy needs read
            # access). The `ls` guard skips the copy cleanly when /boot is
            # empty (rootfs-only image, no kernel) — the only case the old
            # `|| true` legitimately covered. With files present, mcopy
            # runs without error suppression so a real failure — above all
            # /boot overflowing the partition — fails the build loudly
            # instead of silently producing an unbootable image.
            run("if ls $DESTDIR/rootfs/boot/* >/dev/null 2>&1; then" +
                " mcopy -sQi %s $DESTDIR/rootfs/boot/* ::/; fi" % part_img,
                privileged = True)
        elif p.type == "ext4":
            # Preflight: fail with a clear message when the rootfs won't
            # fit in the partition with enough headroom for ext4 metadata.
            # The 25 MB margin covers block bitmaps, inode tables, journal,
            # and reserved blocks; without it, mkfs.ext4 -d fails mid-
            # populate with "Could not allocate block in ext2 filesystem"
            # — accurate but gives no hint that the partition size is the
            # knob to turn.
            headroom_mb = 25
            if rootfs_mb + headroom_mb > size_mb:
                fail("\nrootfs (%d MB) won't fit in partition '%s' (%d MB) with %d MB headroom;\nincrease the partition size in your image definition" % (rootfs_mb, p.label, size_mb, headroom_mb))

            # Disable ext4 features that syslinux 6.03 can't read (x86 only).
            # Not needed when syslinux reads the kernel from a boot
            # partition instead.
            ext4_opts = "-O ^64bit,^metadata_csum,^extent " if ctx.arch == "x86_64" and not has_boot else ""
            ext4_opts += _ext4_features_opt(p)
            run("mkfs.ext4 %s-d $DESTDIR/rootfs -L %s %s %dM" % (ext4_opts, p.label, part_img, size_mb),
                privileged = True)

        run("dd if=%s of=%s bs=1M seek=%d conv=notrunc" % (part_img, img, offset))
        if has_roles and _role(p) == "rootfs":
            # The update task packs this same filesystem into the bundle.
            run("mv %s $DESTDIR/%s.rootfs.ext4" % (part_img, name))
        else:
            run("rm -f %s" % part_img)
        offset += size_mb

    # Install bootloader (x86 syslinux)
    if ctx.arch == "x86_64":
        if has_boot:
            _install_syslinux_boot(img, partitions)
        else:
            _install_syslinux(img, partitions)

    # No post-build chown back to the host user. The point of preserving
    # per-file ownership end-to-end is that on-disk state in
    # $DESTDIR/rootfs reflects what the image actually contains — flipping
    # everything back to the build user here would destroy the debug
    # visibility we just spent the build preserving. Cleanup goes through
    # the container via `yoe build --clean` / `yoe cache clean`, both of
    # which rm as root in the same privileged context. See
    # docs/security.md for the threat-model implications.

def _install_syslinux(img, partitions):
    """Install syslinux MBR boot code and extlinux on an x86 disk image."""
    # Write MBR boot code (first 440 bytes of mbr.bin)
    run("dd if=$DESTDIR/rootfs/usr/share/syslinux/mbr.bin of=%s bs=440 count=1 conv=notrunc" % img)

    # Find the root partition offset and size
    offset_mb = 1  # MBR overhead
    root_size_mb = 0
    for p in partitions:
        size = _parse_size_mb(p.size)
        if p.root:
            root_size_mb = size
            break
        offset_mb += size

    if root_size_mb == 0:
        return

    offset_bytes = offset_mb * 1024 * 1024
    size_bytes = root_size_mb * 1024 * 1024

    # Run extlinux --install via losetup with explicit offset (not -P which
    # requires partition device nodes). Needs privileged=True for losetup/mount.
    # Docker's --privileged does not populate /dev/loop*, so losetup --find
    # allocates a loop number via /dev/loop-control but then fails to open the
    # missing device node. Pre-create /dev/loop0..31 via mknod before losetup.
    run("""
set -e
for i in $(seq 0 31); do
    [ -b /dev/loop$i ] || mknod /dev/loop$i b 7 $i
done
LOOP=$(losetup --find --show --offset %d --sizelimit %d %s)
trap 'umount /mnt/extlinux 2>/dev/null; losetup -d $LOOP 2>/dev/null' EXIT
mkdir -p /mnt/extlinux
mount -t ext4 $LOOP /mnt/extlinux
extlinux --install /mnt/extlinux/boot/extlinux
""" % (offset_bytes, size_bytes, img), privileged=True)

def _install_syslinux_boot(img, partitions):
    """Install syslinux on an image whose kernel lives on a FAT boot partition.

    The MBR boot code starts the active partition, which is the boot
    partition. extlinux installs onto it at /extlinux, next to the
    extlinux.conf and ldlinux.c32 that were copied there from /boot.
    """
    run("dd if=$DESTDIR/rootfs/usr/share/syslinux/mbr.bin of=%s bs=440 count=1 conv=notrunc" % img)

    offset_mb = 1  # MBR overhead
    boot_size_mb = 0
    for p in partitions:
        size = _parse_size_mb(p.size)
        if _role(p) == "boot":
            boot_size_mb = size
            break
        offset_mb += size

    # Same loop-device handling as _install_syslinux.
    run("""
set -e
for i in $(seq 0 31); do
    [ -b /dev/loop$i ] || mknod /dev/loop$i b 7 $i
done
LOOP=$(losetup --find --show --offset %d --sizelimit %d %s)
trap 'umount /mnt/extlinux 2>/dev/null; losetup -d $LOOP 2>/dev/null' EXIT
mkdir -p /mnt/extlinux
mount -t vfat $LOOP /mnt/extlinux
extlinux --install /mnt/extlinux/extlinux
""" % (offset_mb * 1024 * 1024, boot_size_mb * 1024 * 1024, img), privileged=True)

def _package_update(name, version, partitions, layout):
    """Write the image's update bundle and a USB media image that holds it.

    The bundle (<name>-<version>.yupd) carries the rootfs filesystem the
    disk task built and every file under /boot, except the ones the
    bootloader installer owns. yoe-init compares boot files by content and
    rewrites only the ones that changed.

    <name>.update.img is a FAT filesystem with the bundle in its root, ready
    to write to a USB drive or to pass to `yoe run --usb`.
    """
    rootfs_label = ""
    for p in partitions:
        if _role(p) == "rootfs":
            rootfs_label = p.label

    listing = run("cd $DESTDIR/rootfs/boot && find . -type f | LC_ALL=C sort")
    boot_files = {}
    for line in listing.stdout.splitlines():
        rel = line.strip()
        if rel.startswith("./"):
            rel = rel[2:]
        if not rel or rel in _BOOTLOADER_OWNED:
            continue
        boot_files[rel] = "rootfs/boot/" + rel

    bundle = "%s-%s.yupd" % (name, version)
    run("rm -f $DESTDIR/%s-*.yupd" % name)
    package_update(
        output = bundle,
        machine = ctx.machine,
        version = version,
        layout = layout,
        rootfs = name + ".rootfs.ext4",
        rootfs_partition = rootfs_label,
        boot_files = boot_files,
        # Empty leaves the bundle unsigned.
        signing_key = getattr(ctx, "update_signing_key", ""),
    )
    run("rm -f $DESTDIR/%s.rootfs.ext4" % name)

    media = "$DESTDIR/%s.update.img" % name
    run("set -e\n" +
        "size=$(( $(stat -c %s $DESTDIR/" + bundle + ") / 1048576 + 16 ))\n" +
        "rm -f " + media + "\n" +
        "dd if=/dev/zero of=" + media + " bs=1M count=0 seek=$size\n" +
        "mkfs.vfat -n UPDATE " + media + "\n" +
        "mcopy -i " + media + " $DESTDIR/" + bundle + " ::/")

def _parse_size_mb(size_str, default=256):
    """Parse a size string like '64M', '1G', or 'fill' into megabytes."""
    s = str(size_str)
    if s == "fill" or s == "":
        return default
    if s.endswith("M"):
        return int(s[:-1])
    if s.endswith("G"):
        return int(s[:-1]) * 1024
    return int(s)
