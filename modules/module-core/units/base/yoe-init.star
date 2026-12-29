# yoe-init: the init, updater, and provisioning tool that runs as PID 1 in
# the initramfs (see https://github.com/yoebuild/yoe-init). The same static
# binary is installed in the root filesystem, where an application can run
# `yoe-init verify <bundle>` before it reboots into an update.
#
# The binary uses no libc and makes Linux syscalls directly, so one build
# serves the initramfs and every distro's rootfs. Zig comes from the Alpine
# feed, so the unit builds in Alpine projects; the container runs at the
# target architecture, where Alpine packages Zig for x86_64 and arm64.
unit(
    name = "yoe-init",
    version = "0.2.0",
    source = "https://github.com/yoebuild/yoe-init.git",
    tag = "v0.2.0",
    # Lets --release below take effect; drop it once a yoe-init release has it.
    patches = ["yoe-init/0001-build-let-release-choose-the-optimization-mode.patch"],
    license = "Apache-2.0",
    description = "Init, updater, and provisioning tool for yoe images",
    deps = ["toolchain"],
    distro_deps = {
        "alpine": ["zig"],
    },
    container = "toolchain",
    container_arch = "target",
    tasks = [
        task("build", steps = [
            """
set -e
case $ARCH in
    x86_64)  TARGET=x86_64-linux-musl ;;
    arm64)   TARGET=aarch64-linux-musl ;;
    riscv64) TARGET=riscv64-linux-musl ;;
    *)       echo "unsupported ARCH=$ARCH"; exit 1 ;;
esac
# Zig keeps its caches outside the source tree. `zig build` installs under
# $DESTDIR, as make does.
# The safe mode decompresses update images many times faster than the small
# one and keeps runtime checks, for about 400 KB more.
export ZIG_GLOBAL_CACHE_DIR=/tmp/zig-global-cache
zig build -Dtarget=$TARGET --release=safe -Dversion=0.2.0 \
    --cache-dir /tmp/zig-cache --prefix $PREFIX --prefix-exe-dir sbin
""",
        ]),
    ],
)
