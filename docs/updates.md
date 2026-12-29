# Image Updates with yoe-init

[yoe-init](https://github.com/yoebuild/yoe-init) is a small init program that
runs from an initramfs built into the kernel. On every boot it checks the disk,
installs an update bundle when it finds a newer one, and then starts the
installed system. A machine opts in, and `yoe` then builds the initramfs, the
kernel that carries it, and an update bundle next to every image.

Updates replace the whole root filesystem, so a unit in the field always runs
exactly an image that was built and tested. This complements
[on-device package management](on-device-apk.md), which changes single packages
on a running system.

Today this works for Alpine images on MBR disks. The `qemu-x86_64-yoe-init`
machine is the reference, and [`raspberrypi5`](machine-rpi.md) uses it on
hardware. When a machine's kernel also builds for Debian and Ubuntu, those
images mount their root filesystem directly and get no update bundle. GPT disks,
signed bundles, and provisioning a blank disk are planned.

## What a machine declares

```python
machine(
    name = "qemu-x86_64-yoe-init",
    arch = "x86_64",
    kernel = kernel(
        distro_unit = {"alpine": "linux"},
        provides = "linux",
        defconfig = "x86_64_defconfig",
        cmdline = "console=ttyS0",
        initramfs = "yoe-initramfs",
    ),
    distro_packages = {"alpine": ["syslinux", "yoe-init"]},
    partitions = [
        partition(label = "boot", type = "vfat", size = "64M", role = "boot"),
        partition(label = "rootfs", type = "ext4", size = "2G", root = True, role = "rootfs"),
        partition(label = "data", type = "ext4", size = "fill", role = "data"),
    ],
    yoe_init = yoe_init_config(disk = "vda", table = "mbr"),
)
```

- **`kernel(initramfs = "yoe-initramfs")`** embeds that unit's archive in the
  kernel image. The kernel is then built per machine, because the archive holds
  the machine's configuration. The command line needs no `root=`.
- **`partition(role = ...)`** names the three partitions yoe-init works with.
  Each of `boot`, `rootfs`, and `data` appears exactly once, and only the last
  partition may use `size = "fill"`.
- **`yoe_init_config(...)`** holds the settings below.

| Setting              | Meaning                                                      | Default                 |
| -------------------- | ------------------------------------------------------------ | ----------------------- |
| `disk`               | Target disk: a device name or part of its sysfs path         | required                |
| `table`              | Partition table, `"mbr"` or `"gpt"` (`gpt` is planned)       | required                |
| `disk_wait_s`        | How long to wait for the disk to appear                      | 10                      |
| `data_on_failure`    | `"format"` or `"rescue"` when the data partition won't mount | `"format"`              |
| `search`             | Where to look for bundles                                    | `["removable", "data"]` |
| `media_wait_s`       | How long to wait for removable media that is still starting  | 5                       |
| `overlay`            | `"reset"` or `"keep"` the overlay when the rootfs is updated | `"reset"`               |
| `wait_for_removal_s` | How long to wait for update media to be removed; 0 disables  | 60                      |

## How the system boots

- **boot** holds the bootloader and the kernel. It is mounted read-only at
  `/boot`.
- **rootfs** is mounted read-only. An overlay on the data partition sits on top
  of it, so the system is writable and an update never has to merge changes.
- **data** is mounted at `/data` and survives updates. The image does not
  contain it: yoe-init creates and formats it in the remaining disk space on
  first boot, so one image fits any disk size.

An update resets the overlay by default, which returns the system to the state
of the new image. Anything that must survive an update belongs under `/data`.
Set `overlay = "keep"` to carry the overlay across updates instead.

## What the build produces

Building an image for a yoe-init machine adds two files to its output directory
(`build/<distro>/<image>.<machine>/destdir/`):

- **`<image>-<version>.yupd`** is the update bundle: the compressed root
  filesystem, the boot partition files, and a manifest with the SHA-256 of each.
  The version is the project's `version`.
- **`<image>.update.img`** is a FAT disk image holding that bundle, ready to
  write to a USB drive or attach to QEMU.

yoe-init installs a bundle when its machine name and partition layout match the
unit and its version is newer than the installed one. It looks on removable
media and in `/data/update/`, so an application can also download a bundle to
`/data/update/` and reboot. `yoe-init verify <bundle>` checks a bundle from the
running system first.

Every image is checked against its hash before it is written. An install that
loses power starts again on the next boot.

Bundles are not signed yet, so anyone who can attach media or write to
`/data/update/` can install software. Signed bundles are planned.

## Trying an update in QEMU

```sh
# Build and boot the first version. The first boot creates the data partition.
yoe build base-image --machine qemu-x86_64-yoe-init
yoe run base-image --machine qemu-x86_64-yoe-init

# Raise `version` in PROJECT.star, then build the next version.
yoe build base-image --machine qemu-x86_64-yoe-init

# Boot the disk from the first run with the new bundle on a USB drive.
yoe run base-image --machine qemu-x86_64-yoe-init --keep-disk \
    --usb build/alpine/base-image.qemu-x86_64-yoe-init/destdir/base-image.update.img
```

The console shows yoe-init verify and install the bundle, then start the new
system. Running the last command again shows the bundle skipped, because that
version is already installed.

`--keep-disk` keeps the disk from the earlier run; without it, `yoe run` starts
from the newly built image. `--usb` attaches a disk image as a USB drive and may
be given more than once.

## How the pieces are built

- **`yoe-init`** builds the program from source with Zig.
- **`yoe-initramfs`** assembles the archive from `yoe-init`, `busybox`, and
  `e2fsprogs`, plus `/etc/yoe-init.json` generated from the machine definition.
  It sets `needs_repo = True`, which tells the build to refresh the project's
  package index first, because the unit installs packages from it.
- The kernel unit (**`linux`** or **`linux-rpi5`**) embeds the archive when the
  machine's kernel sets `initramfs`.
- The **image class** installs the bootloader to the boot partition, leaves the
  data partition out of the image, and calls `package_update()` to write the
  bundle.
