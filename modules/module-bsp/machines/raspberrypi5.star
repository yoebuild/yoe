# Raspberry Pi 5. Images boot through yoe-init on every distro: the kernel
# carries an embedded initramfs that checks the disk, installs update
# bundles, and switches to the root filesystem through an overlay on the
# data partition. See docs/updates.md.
machine(
    name = "raspberrypi5",
    arch = "arm64",
    description = "Raspberry Pi 5",
    kernel = kernel(
        unit = "linux-rpi5",
        provides = "linux",
        defconfig = "bcm2712_defconfig",
        cmdline = "console=tty1 console=ttyAMA0,115200 root=/dev/mmcblk0p2 rootfstype=ext4 rootwait rw",
        initramfs = "yoe-initramfs",
    ),
    serial = serial_config(baud = 115200),
    packages = ["rpi-firmware", "rpi5-config"],
    # yoe-init in the rootfs lets an application verify a bundle before it
    # reboots. Debian and Ubuntu images do not carry it yet.
    distro_packages = {"alpine": ["yoe-init"]},
    # The image holds boot and rootfs. yoe-init creates the data partition
    # in the remaining space on first boot. An update writes the new kernel
    # next to the old one before replacing it, so boot needs room for two
    # kernels, and the size cannot change on units already in the field.
    partitions = [
        partition(label = "boot", type = "vfat", size = "256M", contents = ["kernel", "dtbs", "firmware"], role = "boot"),
        partition(label = "rootfs", type = "ext4", size = "2G", root = True, role = "rootfs"),
        partition(label = "data", type = "ext4", size = "fill", role = "data"),
    ],
    yoe_init = yoe_init_config(
        # The microSD slot.
        disk = "mmcblk0",
        table = "mbr",
        logo = "logo.png",
        # Monitors need a second or more to show a picture after the
        # kernel's mode change, longer than yoe-init takes to boot.
        splash_min_s = 3,
    ),
)
