unit(
    name = "linux-beagleplay",
    version = "6.12",
    scope = "machine",
    source = "https://github.com/beagleboard/linux.git",
    # Newest BeagleBoard 64-bit TI release branch (TI SDK 11.02.20 base).
    # meta-ti/meta-beagle's linux-bb.org_6.12.bb pins the previous one,
    # v6.12.57-ti-arm64-r64. BeagleBoard publishes no newer -ti line yet.
    # The fork carries the AM625 BeaglePlay device tree plus the
    # cape/overlay collection meta-beagle ships.
    branch = "v6.12.57-ti-arm64-r65",
    license = "GPL-2.0",
    description = "BeaglePlay kernel (TI AM625, BeagleBoard.org fork)",
    # cpio: kheaders (CONFIG_IKHEADERS) archives the kernel headers with it.
    deps = ["toolchain", "cpio"],
    # The kernel's certs/extract-cert host tool needs OpenSSL/libcrypto
    # headers. Package name differs by backend: Alpine bundles them in
    # openssl-dev, the apt distros split them into libssl-dev.
    distro_deps = {
        "alpine": ["openssl-dev"],
        "debian": ["libssl-dev"],
        "ubuntu": ["libssl-dev"],
    },
    # BeaglePlay's on-board ADC102S051 (two-channel 10-bit SPI ADC, the only
    # analog input on the board) has no node in this tree: mcu_spi1 ships
    # disabled with no child, so nothing claims industrialio and
    # /sys/bus/iio never appears. The node existed in BeagleBoard's 5.10 TI
    # kernel and was dropped on the way to 6.x, so we carry it ourselves.
    patches = ["linux-beagleplay/0001-arm64-dts-ti-k3-am625-beagleplay-enable-the-on-board-ADC.patch"],
    container = "toolchain",
    container_arch = "target",
    tasks = [
        task("build", steps=[
            install_file("container.cfg", "$SRCDIR/.yoe-container.cfg"),
            # `bb.org_defconfig` is the BeagleBoard fork's curated arm64
            # config — it covers the AM62x SoC, eMMC, USB, networking, and
            # DRM, and (unlike the upstream arm64 `defconfig`) does not
            # enable DRM_MSM/NOUVEAU/TEGRA whose header generators require
            # python3 at build time. Merge in yoe's container-runtime
            # fragment so dockerd/podman/runc work out of the box.
            """
make ARCH=arm64 bb.org_defconfig
scripts/kconfig/merge_config.sh -m -O . .config .yoe-container.cfg
make ARCH=arm64 olddefconfig
""",
            # HOSTCFLAGS/HOSTLDFLAGS point the kernel's host tools
            # (certs/extract-cert links libcrypto) at the yoe sysroot.
            # The apt libcrypto.pc reports prefix=/usr, so pkg-config alone
            # misses the sysroot; yoe's $CPPFLAGS/$LDFLAGS carry the right
            # include and (multiarch) lib search paths for every backend.
            'make ARCH=arm64 HOSTCFLAGS="$CPPFLAGS" HOSTLDFLAGS="$LDFLAGS" -j$NPROC Image modules dtbs',
            # U-Boot's distro_bootcmd loads `Image` by default.
            "install -D arch/arm64/boot/Image $DESTDIR/boot/Image",
            # AM625 device trees live under arch/arm64/boot/dts/ti/.
            # Only ship the BeaglePlay DTB — the sk/cape overlays are
            # optional and add a couple of MB to the boot partition.
            "install -D arch/arm64/boot/dts/ti/k3-am625-beagleplay.dtb $DESTDIR/boot/k3-am625-beagleplay.dtb",
            # Modules into rootfs; same DEPMOD trick as the rpi units.
            "make ARCH=arm64 INSTALL_MOD_PATH=$DESTDIR DEPMOD=true modules_install",
            "rm -f $DESTDIR/lib/modules/*/build $DESTDIR/lib/modules/*/source",
        ]),
    ],
)
