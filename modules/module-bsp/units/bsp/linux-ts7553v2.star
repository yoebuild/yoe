unit(
    name = "linux-ts7553v2",
    version = "6.18.71",
    scope = "machine",
    # embeddedTS's LTS kernel tree. Mainline has no TS-7553-V2 device tree;
    # this fork carries it (including Rev E's IMU parts) along with the
    # board drivers. linux-6.18.y is the tree's newest line and its default
    # branch; the tag pins one release of it.
    source = "https://github.com/embeddedTS/linux-lts.git",
    tag = "v6.18.71-ts",
    license = "GPL-2.0",
    description = "TS-7553-V2 kernel (NXP i.MX6UL, embeddedTS LTS tree)",
    deps = ["toolchain"],
    distro_deps = {
        # lzop compresses the zImage (CONFIG_KERNEL_LZO). The kernel's
        # certs/extract-cert host tool needs the OpenSSL headers.
        "alpine": ["lzop", "openssl-dev"],
    },
    container = "toolchain",
    container_arch = "target",
    tasks = [
        task("build", steps=[
            # tsimx6ul_defconfig is embeddedTS's full configuration for
            # their i.MX6UL boards: it covers the board's eMMC, microSD,
            # Ethernet, CAN, RTC, FRAM, and supervisory microcontroller.
            "make ARCH=arm tsimx6ul_defconfig",
            # HOSTCFLAGS/HOSTLDFLAGS point the kernel's host tools at the
            # sysroot's OpenSSL.
            'make ARCH=arm HOSTCFLAGS="$CPPFLAGS" HOSTLDFLAGS="$LDFLAGS" -j$NPROC zImage modules nxp/imx/imx6ul-ts7553v2.dtb',
            # The factory U-Boot loads /boot/zImage and
            # /boot/imx6ul-ts7553v2.dtb from the first partition.
            "install -D arch/arm/boot/zImage $DESTDIR/boot/zImage",
            "install -D arch/arm/boot/dts/nxp/imx/imx6ul-ts7553v2.dtb $DESTDIR/boot/imx6ul-ts7553v2.dtb",
            # DEPMOD=true skips depmod (not in the build container); the
            # target runs it.
            "make ARCH=arm INSTALL_MOD_PATH=$DESTDIR DEPMOD=true modules_install",
            "rm -f $DESTDIR/lib/modules/*/build $DESTDIR/lib/modules/*/source",
        ]),
    ],
)
