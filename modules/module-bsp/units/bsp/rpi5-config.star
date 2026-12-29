# On a yoe-init machine, Alpine images get no root=: yoe-init, embedded in the
# kernel, finds the root filesystem from its own configuration. Debian and
# Ubuntu images mount it directly.
_mc = getattr(ctx, "machine_config", None)
_yoe_init = getattr(_mc, "yoe_init", None) if _mc != None else None

unit(
    name = "rpi5-config",
    version = "1.1.0",
    scope = "machine",
    license = "MIT",
    description = "Raspberry Pi 5 boot configuration (config.txt, cmdline.txt)",
    deps = ["toolchain"],
    container = "toolchain",
    container_arch = "target",
    tasks = [
        task("build", steps=[
            """
mkdir -p $DESTDIR/boot
cat > $DESTDIR/boot/config.txt << 'EOF'
# Raspberry Pi 5 boot configuration
arm_64bit=1
enable_uart=1
kernel=kernel_2712.img
dtoverlay=vc4-kms-v3d-pi5
# Disable RPi logo on boot
disable_splash=1
# Enable the PCIe controller so an NVMe HAT shows up as /dev/nvme0n1.
# No-op on SD-only setups. Booting from NVMe needs one more setting:
# see "Booting from NVMe" in the yoe Raspberry Pi documentation.
dtparam=nvme
EOF
""",
            """
cmdline="console=ttyAMA0,115200"
if [ "%s" != yes ] || [ "$DISTRO" != alpine ]; then
    cmdline="$cmdline root=/dev/mmcblk0p2 rootfstype=ext4 rootwait rw"
fi
echo "$cmdline" > $DESTDIR/boot/cmdline.txt
""" % ("yes" if _yoe_init != None else "no"),
        ]),
    ],
)
