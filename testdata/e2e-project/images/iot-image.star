load("@core//classes/image.star", "image")
load("@core//images/apt-base.star", "APT_SSH", "APT_TIME")

# IoT image — boot test for the monitoring stack.
#
# This lives in the project rather than in module-core because it exists to
# exercise the monitoring units -- simpleiot-bin, victoria-metrics, grafana,
# and the two provisioning units that wire them together -- on a running
# system, not to ship. It is the dev-image closure with SSH, plus the three units and
# the room grafana needs: the machine's default 2 GB rootfs does not hold a
# 930 MB Grafana alongside a dev userland.
image(
    name = "iot-image",
    artifacts = [
        "linux", "base-files", "bash", "ca-certificates", "curl", "less", "iproute2",
        "simpleiot-bin", "victoria-metrics", "grafana",
        "simpleiot-config", "grafana-config",
    ],
    distro_artifacts = {
        "alpine": [
            "busybox", "busybox-binsh", "musl", "kmod",
            "util-linux", "e2fsprogs", "eudev", "openrc",
            "network-config", "dhcpcd", "openssh", "sshd-enable", "procps-ng",
        ],
        "debian": APT_SSH + APT_TIME + ["procps"],
    },
    # Keep the machine's layout (the Pi and BeaglePlay boot from a FAT
    # partition ahead of the rootfs) and only grow the root partition.
    # Listing a bare rootfs here replaces the machine layout outright and
    # leaves those boards with no boot partition.
    partitions = [
        partition(
            label = p.label,
            type = p.type,
            size = "6G" if p.root else p.size,
            root = p.root,
            contents = getattr(p, "contents", []),
            role = getattr(p, "role", ""),
        )
        for p in ctx.machine_config.partitions
    ],
)
