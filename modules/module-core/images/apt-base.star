# Package lists shared by the apt-family (Debian, Ubuntu) image branches.
# Defines no unit; images load the lists from here so each package set has one
# definition.

# Minimal boot + SSH closure. The dpkg-configure essentials (dash, diffutils,
# libc-bin, base-passwd) are listed explicitly because mmdebstrap
# --variant=custom installs no implicit Essential/Priority base.
# NetworkManager self-enables via postinst and auto-DHCPs unmanaged ethernet.
# base-files and bash are left to each image, which may list them in its shared
# artifacts or use its own base-files unit.
APT_SSH = [
    "systemd-sysv",
    "systemd-resolved",
    "init",
    "libc6",
    "libc-bin",
    "base-passwd",
    "dash",
    "diffutils",
    "coreutils",
    "dpkg",
    "apt",
    "openssh-server",
    "network-manager",
]

# Ubuntu's NetworkManager leaves wired ethernet to netplan, which yoe images
# don't carry; this drop-in hands it back to NetworkManager.
UBUNTU_NET = ["nm-manage-ethernet"]

# systemd only Recommends systemd-timesyncd, and yoe builds with Recommends off,
# so an image that wants an NTP client must name it.
APT_TIME = ["systemd-timesyncd"]
