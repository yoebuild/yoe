# A machine whose kernel sets initramfs = "<unit>" gets that unit's cpio
# archive embedded in the kernel image. The archive carries the machine's
# configuration, so the kernel is then built per machine.
#
# The initramfs is an Alpine unit. output_deps makes it an ordinary
# build dependency of an Alpine kernel, and for a Debian or Ubuntu kernel
# has the Alpine build of it staged into the sysroot.
_mc = getattr(ctx, "machine_config", None)
_kernel = getattr(_mc, "kernel", None) if _mc != None else None
_initramfs = getattr(_kernel, "initramfs", "") if _kernel != None else ""
_fragments = ".yoe-container.cfg .yoe-graphics.cfg" + (" .yoe-init.cfg" if _initramfs else "")
_zstd = ["zstd"] if _initramfs else []

unit(
    name = "linux",
    version = "7.3.11",
    source = "https://git.kernel.org/pub/scm/linux/kernel/git/stable/linux.git",
    tag = "v7.3.11",
    # objtool's fixed-size signal stack is too small under musl on x86_64
    # CPUs with a large register state (AMX), which stops the build there.
    patches = ["linux/0001-objtool-size-the-signal-stack-at-runtime.patch"],
    license = "GPL-2.0",
    description = "Linux kernel",
    deps = ["toolchain"],
    # Set only for a machine that embeds an initramfs, so other projects do
    # not load the Alpine feed for it.
    output_deps = {"alpine": [_initramfs]} if _initramfs else {},
    scope = "machine" if _initramfs else "",
    # The arm64 defconfig enables DRM_MSM, whose register headers are
    # generated at build time by drivers/gpu/drm/msm/registers/gen_header.py
    # (standard library only). zstd compresses the embedded initramfs.
    # The apt distros build this unit only for a machine that names it in
    # distro_unit; the kernel's host tools need the OpenSSL and libelf
    # headers there, which the Alpine toolchain container already carries.
    distro_deps = {
        "alpine": ["python3"] + _zstd,
        "debian": ["python3", "libssl-dev", "libelf-dev"] + _zstd,
        "ubuntu": ["python3", "libssl-dev", "libelf-dev"] + _zstd,
    },
    container = "toolchain",
    container_arch = "target",
    tasks = [
        task("build", steps=[
            install_file("container.cfg", "$SRCDIR/.yoe-container.cfg"),
            install_file("graphics.cfg", "$SRCDIR/.yoe-graphics.cfg"),
            install_file("yoe-init.cfg", "$SRCDIR/.yoe-init.cfg"),
            # Use arch-appropriate defconfig and kernel image target.
            # ARCH is set by the build system (x86_64, arm64, armv7, riscv64).
            """
case $ARCH in
    x86_64)  KARCH=x86_64; DEFCONFIG=x86_64_defconfig; TARGET=bzImage; IMAGE=arch/x86/boot/bzImage ;;
    arm64)   KARCH=arm64;   DEFCONFIG=defconfig;         TARGET=Image;   IMAGE=arch/arm64/boot/Image ;;
    armv7)   KARCH=arm;     DEFCONFIG=multi_v7_defconfig; TARGET=zImage; IMAGE=arch/arm/boot/zImage ;;
    riscv64) KARCH=riscv;   DEFCONFIG=defconfig;         TARGET=Image;   IMAGE=arch/riscv/boot/Image ;;
    *)       echo "unsupported ARCH=$ARCH"; exit 1 ;;
esac
make ARCH=$KARCH $DEFCONFIG
# Merge in CONFIG fragments. `container.cfg` enables overlayfs / netfilter
# / namespaces / eBPF so dockerd/podman/runc work; `graphics.cfg` enables
# DRM + framebuffer (virtio-gpu, bochs, vesafb, efifb) so /dev/fb0 exists
# under `yoe run --display` and on real boards with the same GPUs. Both
# add a modest amount to the kernel and benefit every image, so they are
# always merged rather than gated per-image. `yoe-init.cfg` is added only
# for machines that embed an initramfs.
scripts/kconfig/merge_config.sh -m -O . .config %s
make ARCH=$KARCH olddefconfig
""" % _fragments,
            # Debian and Ubuntu boot systemd, which needs these options
            # built in or it does not reach a login. Check the resolved
            # .config before the long compile, so a defconfig or fragment
            # that drops one fails here with the option named. The list is
            # the required set from systemd's README plus tmpfs and
            # autofs, which its early mounts and automount units use.
            """
case "$DISTRO" in debian|ubuntu) ;; *) exit 0 ;; esac
required="CONFIG_DEVTMPFS CONFIG_CGROUPS CONFIG_INOTIFY_USER CONFIG_SIGNALFD \
CONFIG_TIMERFD CONFIG_EPOLL CONFIG_UNIX CONFIG_SYSFS CONFIG_PROC_FS \
CONFIG_FHANDLE CONFIG_TMPFS CONFIG_AUTOFS_FS"
missing=""
for opt in $required; do
    grep -qE "^${opt}=y" .config || missing="$missing $opt"
done
if [ -n "$missing" ]; then
    echo "systemd-config check FAILED — not built in:$missing" >&2
    exit 1
fi
if grep -q "^CONFIG_SYSFS_DEPRECATED=y" .config; then
    echo "systemd-config check FAILED — CONFIG_SYSFS_DEPRECATED must be off" >&2
    exit 1
fi
echo "systemd-config check passed"
""",
            """
case $ARCH in
    x86_64)  KARCH=x86_64; TARGET=bzImage; IMAGE=arch/x86/boot/bzImage ;;
    arm64)   KARCH=arm64;   TARGET=Image;   IMAGE=arch/arm64/boot/Image ;;
    armv7)   KARCH=arm;     TARGET=zImage;  IMAGE=arch/arm/boot/zImage ;;
    riscv64) KARCH=riscv;   TARGET=Image;   IMAGE=arch/riscv/boot/Image ;;
esac
# The kernel's host tools need headers from the sysroot (objtool includes
# <gelf.h>, certs/extract-cert includes <openssl/bio.h>) and do not
# inherit CFLAGS/CPPFLAGS. The sysroot goes in with -idirafter, behind
# the compiler's own directories: it also holds the distro's linux/*.h,
# which with -I would shadow the kernel tree's own tools/include and
# break the host tools.
multiarch=$(gcc -print-multiarch 2>/dev/null || true)
hostinc="-idirafter /build/sysroot/usr/include"
if [ -n "$multiarch" ]; then
    hostinc="$hostinc -idirafter /build/sysroot/usr/include/$multiarch"
fi
make ARCH=$KARCH HOSTCFLAGS="$hostinc" HOSTLDFLAGS="$LDFLAGS" -j$NPROC $TARGET modules
""",
            """
case $ARCH in
    x86_64)  IMAGE=arch/x86/boot/bzImage ;;
    arm64)   IMAGE=arch/arm64/boot/Image ;;
    armv7)   IMAGE=arch/arm/boot/zImage ;;
    riscv64) IMAGE=arch/riscv/boot/Image ;;
esac
install -D $IMAGE $DESTDIR/boot/vmlinuz
""",
            # Install modules into rootfs at /lib/modules/<kver>/.
            # DEPMOD=true skips depmod (not in build container); target runs it.
            """
case $ARCH in
    x86_64)  KARCH=x86_64 ;;
    arm64)   KARCH=arm64  ;;
    armv7)   KARCH=arm    ;;
    riscv64) KARCH=riscv  ;;
esac
make ARCH=$KARCH INSTALL_MOD_PATH=$DESTDIR DEPMOD=true modules_install
rm -f $DESTDIR/lib/modules/*/build $DESTDIR/lib/modules/*/source
""",
        ]),
    ],
)
