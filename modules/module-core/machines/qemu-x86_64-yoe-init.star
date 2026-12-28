# QEMU x86_64 booting through yoe-init: the kernel carries an embedded
# initramfs that checks the disk, installs update bundles, and switches to
# the root filesystem through an overlay on the data partition. See
# docs/updates.md.
machine(
    name = "qemu-x86_64-yoe-init",
    arch = "x86_64",
    description = "QEMU x86_64 virtual machine (KVM) with yoe-init updates",
    kernel = kernel(
        # The embedded initramfs needs a kernel yoe builds from source, so
        # only Alpine images build for this machine today.
        distro_unit = {
            "alpine": "linux",
        },
        provides = "linux",
        defconfig = "x86_64_defconfig",
        # No root=: yoe-init finds the root filesystem from its
        # configuration.
        cmdline = "console=ttyS0",
        initramfs = "yoe-initramfs",
    ),
    # syslinux boots the kernel from the boot partition; yoe-init in the
    # rootfs lets an application verify a bundle before it reboots.
    distro_packages = {"alpine": ["syslinux", "yoe-init"]},
    # The image holds boot and rootfs. yoe-init creates the data partition
    # in the remaining space on first boot.
    partitions = [
        partition(label = "boot", type = "vfat", size = "64M", role = "boot"),
        partition(label = "rootfs", type = "ext4", size = "2G", root = True, role = "rootfs"),
        partition(label = "data", type = "ext4", size = "fill", role = "data"),
    ],
    yoe_init = yoe_init_config(
        disk = "vda",
        table = "mbr",
        # A virtual USB drive cannot be pulled, so do not wait for it.
        wait_for_removal_s = 0,
    ),
    qemu = qemu_config(
        machine = "q35",
        cpu = "host",
        memory = "4G",
        firmware = "seabios",
        display = "none",
        ports = ["2222:22", "8080:80", "4223:4223"],
    ),
)
