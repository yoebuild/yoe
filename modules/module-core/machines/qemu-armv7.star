machine(
    name = "qemu-armv7",
    arch = "armv7",
    description = "QEMU 32-bit ARMv7 virtual machine (Alpine only)",
    # Only Alpine carries armv7 in yoe, so the kernel names only the Alpine
    # entry and the machine builds Alpine images.
    kernel = kernel(
        distro_unit = {
            "alpine": "linux",
        },
        provides = "linux",
        defconfig = "multi_v7_defconfig",
        cmdline = "console=ttyAMA0 root=/dev/vda1 rw",
    ),
    partitions = [
        partition(label = "rootfs", type = "ext4", size = "2G", root = True),
    ],
    qemu = qemu_config(
        machine = "virt",
        cpu = "host",
        # 32-bit Arm without LPAE addresses well under 4 GB; multi_v7_defconfig
        # builds a non-LPAE kernel.
        memory = "1G",
        display = "none",
        ports = ["2222:22", "8080:80", "4223:4223"],
    ),
)
