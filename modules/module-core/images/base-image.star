load("@core//classes/image.star", "image")
load("@core//images/apt-base.star", "APT_SSH", "UBUNTU_NET")

# Minimal bootable image, one definition for every distro. The smallest closure
# that boots in QEMU and accepts an SSH login. `distro_artifacts` carries each
# distro's package set; only the branch matching the build's effective distro is
# consulted. The kernel is referenced as the virtual name `"linux"` and resolved
# per (machine, distro) by the machine's kernel config.
#
# The apt branches use the shared boot + SSH list from apt-base.star. See
# docs/specs/2026-06-03-debian-device-networking.md for how networking comes up.
image(
    name = "base-image",
    # base-files is yoe's own distro-agnostic unit (one definition for every
    # distro), so it lives in the shared artifacts list, not each branch.
    artifacts = ["linux", "base-files"],
    distro_artifacts = {
        "alpine": [
            "musl", "busybox", "busybox-binsh",
            "apk-tools", "openrc", "network-config",
        ],
        "debian": APT_SSH + ["bash"],
        "ubuntu": APT_SSH + ["bash"] + UBUNTU_NET,
    },
)
