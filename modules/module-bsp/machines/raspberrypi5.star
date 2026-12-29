# Raspberry Pi 5. Alpine images boot through yoe-init: the kernel carries an
# embedded initramfs that checks the disk, installs update bundles, and
# switches to the root filesystem through an overlay on the data partition.
# Debian and Ubuntu images use the same boot and rootfs partitions but mount
# the root filesystem directly. See docs/updates.md.
machine(
    name = "raspberrypi5",
    arch = "arm64",
    description = "Raspberry Pi 5",
    kernel = kernel(
        unit = "linux-rpi5",
        provides = "linux",
        defconfig = "bcm2712_defconfig",
        cmdline = "console=ttyAMA0,115200 root=/dev/mmcblk0p2 rootfstype=ext4 rootwait rw",
        initramfs = "yoe-initramfs",
    ),
    serial = serial_config(baud = 115200),
    packages = ["rpi-firmware", "rpi5-config"],
    # yoe-init in the rootfs lets an application verify a bundle before it
    # reboots.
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
    ),
)
