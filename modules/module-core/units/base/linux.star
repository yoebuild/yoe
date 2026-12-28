# A machine whose kernel sets initramfs = "<unit>" gets that unit's cpio
# archive embedded in the kernel image. The archive carries the machine's
# configuration, so the kernel is then built per machine.
_mc = getattr(ctx, "machine_config", None)
_kernel = getattr(_mc, "kernel", None) if _mc != None else None
_initramfs = getattr(_kernel, "initramfs", "") if _kernel != None else ""
_fragments = ".yoe-container.cfg .yoe-graphics.cfg" + (" .yoe-init.cfg" if _initramfs else "")

unit(
    name = "linux",
    version = "7.3.11",
    source = "https://git.kernel.org/pub/scm/linux/kernel/git/stable/linux.git",
    tag = "v7.3.11",
    license = "GPL-2.0",
    description = "Linux kernel",
    deps = ["toolchain"] + ([_initramfs] if _initramfs else []),
    scope = "machine" if _initramfs else "",
    # The arm64 defconfig enables DRM_MSM, whose register headers are
    # generated at build time by drivers/gpu/drm/msm/registers/gen_header.py
    # (standard library only). Only Alpine machines build this unit; the apt
    # distros use their stock feed kernels.
    distro_deps = {
        # zstd compresses the embedded initramfs.
        "alpine": ["python3"] + (["zstd"] if _initramfs else []),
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
            """
case $ARCH in
    x86_64)  KARCH=x86_64; TARGET=bzImage; IMAGE=arch/x86/boot/bzImage ;;
    arm64)   KARCH=arm64;   TARGET=Image;   IMAGE=arch/arm64/boot/Image ;;
    armv7)   KARCH=arm;     TARGET=zImage;  IMAGE=arch/arm/boot/zImage ;;
    riscv64) KARCH=riscv;   TARGET=Image;   IMAGE=arch/riscv/boot/Image ;;
esac
make ARCH=$KARCH -j$NPROC $TARGET modules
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
