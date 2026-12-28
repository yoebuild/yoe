machine(
    name = "ts7553v2",
    arch = "armv7",
    description = "embeddedTS TS-7553-V2 (NXP i.MX6UL, Cortex-A7)",
    # Only Alpine carries armv7 in yoe, so the kernel names only the Alpine
    # entry and the machine builds Alpine images.
    kernel = kernel(
        distro_unit = {
            "alpine": "linux-ts7553v2",
        },
        provides = "linux",
        defconfig = "tsimx6ul_defconfig",
        # The factory U-Boot builds the kernel command line itself:
        # root=/dev/mmcblk0p1 when booting from microSD (SD Boot jumper set)
        # or /dev/mmcblk1p1 from eMMC, followed by its cmdline_append
        # variable. This records the microSD case; change it on the board
        # with `env set cmdline_append ...` at the U-Boot prompt.
        cmdline = "root=/dev/mmcblk0p1 rw rootwait console=ttymxc0,115200 loglevel=3",
    ),
    # The console is the front USB B port, a CP210x USB-serial bridge.
    serial = serial_config(baud = 115200),
    partitions = [
        # The factory U-Boot (2016.03) reads /boot/zImage and the device tree
        # from the first partition and refuses ext4 filesystems with the
        # 64bit feature, which mkfs.ext4 enables by default.
        partition(label = "rootfs", type = "ext4", size = "1G", root = True,
                  features = ["^64bit", "^metadata_csum"]),
    ],
)
