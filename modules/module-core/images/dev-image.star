load("@core//classes/image.star", "image")
load("@core//images/apt-base.star", "APT_SSH", "APT_TIME", "UBUNTU_NET")
load("@core//classes/users.star", "user")
load("@core//units/base/base-files.star", "base_files")

# Dev image, one definition for every distro: the base-image closure plus a
# diagnostic + editor userland so the device is usable for real work over SSH.

# Time + mDNS, the apt parity for Alpine's ntp-client + mdnsd. Both enable
# themselves at boot via their maintainer scripts during assembly
# (systemd-timesyncd by systemd's preset, avahi-daemon by its
# deb-systemd-helper postinst) — the same postinst-driven path that enables
# network-manager, so no services= companion is needed. avahi-daemon advertises
# <hostname>.local; resolving other .local names additionally needs libnss-mdns
# (a Recommends, omitted here).
_APT_BASE = APT_SSH + ["base-files"] + APT_TIME + ["avahi-daemon"]

# apt-specific dev tools — the apt names for roles whose package differs from
# Alpine's, plus apt-only additions.
_APT_DEV = [
    "procps",
    "iputils-ping",
    "vim-tiny",
]

base_files(
    name = "base-files-dev",
    users = [
        user(name = "root", uid = 0, gid = 0, home = "/root"),
        user(name = "user", uid = 1000, gid = 1000, password = "password"),
    ],
)

image(
    name = "dev-image",
    # Distro-neutral entries: the kernel (resolved per distro by the machine),
    # the shell, and the leaf CLI tools whose package name is identical on every
    # distro. Tools whose name differs (openssh vs openssh-server, procps-ng vs
    # procps) stay in the per-distro branches below.
    artifacts = [
        "linux", "bash",
        "ca-certificates", "curl", "less", "file", "htop", "strace", "iproute2",
        # iio_info and friends: the "what sensors does this board have" answer,
        # the same class of diagnostic as strace and file. This is the library
        # and tools only — `iiod-init` is what would start the network daemon,
        # and it is deliberately not here.
        "libiio",
        # Dormant on-device upstream-feed enabler (run
        # yoe-enable-upstream-feeds to opt in). Distro-neutral: each distro
        # module ships its own "upstream-feeds" companion, so the resolver
        # picks the right one per image. See docs/on-device-upstream-feeds.md.
        "upstream-feeds",
    ],
    distro_artifacts = {
        "alpine": [
            "base-files-dev", "busybox", "busybox-binsh", "musl", "kmod",
            "util-linux", "e2fsprogs", "eudev", "openrc",
            # Loads modules for hardware already present at boot. Alpine only:
            # systemd's udev replays those uevents itself, so the apt images
            # need no equivalent. See docs/libc-and-init.md.
            "coldplug",
            "network-config", "dhcpcd", "ntp-client", "mdnsd",
            "openssh", "sshd-enable", "simpleiot", "procps-ng", "apk-tools",
            "yazi", "zellij", "helix",
        ],
        "debian": _APT_BASE + _APT_DEV,
        "ubuntu": _APT_BASE + UBUNTU_NET + _APT_DEV,
    },
)
