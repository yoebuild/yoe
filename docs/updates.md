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

This works for Alpine, Debian, and Ubuntu images. The `qemu-x86_64-yoe-init`
machine is the reference, and [`raspberrypi5`](machine-rpi.md) uses it on
hardware. Signed bundles, blank-disk provisioning, GPT disks, hooks, the splash
screen, and the watchdog have run under QEMU only so far.

The machine's kernel must be one `yoe` builds from source, because the initramfs
is built into it. A stock distro kernel (`linux-image-*`) cannot carry it.

## One initramfs for every distro

The initramfs is the same on all three distros: an Alpine build that holds
yoe-init, busybox, and the filesystem tools. yoe-init removes it from memory
before it starts the installed system, so it never shares a process with the
root filesystem's libc, and every distro gets the same boot and update behavior.

A Debian or Ubuntu project therefore also loads `module-alpine`. When it builds
the kernel, `yoe` first builds the initramfs as an Alpine build, then embeds
that archive in the Debian or Ubuntu kernel. The kernel unit states this with
[`cross_distro_deps`](distro.md#cross-distro-build-dependencies). Without
`module-alpine` the build stops with a message that names it.

Alpine images carry the `yoe-init` program in the root filesystem too, so an
application can run `yoe-init verify <bundle>` before it reboots into an update.
Debian and Ubuntu images do not; the initramfs still verifies every bundle
before it installs it.

## What a machine declares

```python
machine(
    name = "qemu-x86_64-yoe-init",
    arch = "x86_64",
    kernel = kernel(
        distro_unit = {"alpine": "linux", "debian": "linux", "ubuntu": "linux"},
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

| Setting                 | Meaning                                                        | Default                 |
| ----------------------- | -------------------------------------------------------------- | ----------------------- |
| `disk`                  | Target disk: a device name or part of its sysfs path           | required                |
| `table`                 | Partition table, `"mbr"` or `"gpt"`                            | required                |
| `disk_wait_s`           | How long to wait for the disk to appear                        | 10                      |
| `data_on_failure`       | `"format"` or `"rescue"` when the data partition won't mount   | `"format"`              |
| `search`                | Where to look for bundles                                      | `["removable", "data"]` |
| `media_wait_s`          | How long to wait for removable media that is still starting    | 5                       |
| `overlay`               | `"reset"` or `"keep"` the overlay when the rootfs is updated   | `"reset"`               |
| `wait_for_removal_s`    | How long to wait for update media to be removed; 0 disables    | 60                      |
| `console`               | Device for yoe-init's messages, such as `"ttyS2"`              | the kernel console      |
| `watchdog`              | Watchdog device to arm and service, such as `"/dev/watchdog0"` | none                    |
| `watchdog_timeout_s`    | Watchdog timeout                                               | 60                      |
| `splash`                | Show the splash screen when the unit has a display             | `True`                  |
| `splash_background`     | Background color, `"#rrggbb"`                                  | `"#000000"`             |
| `splash_rotation`       | Rotate the splash: 0, 90, 180, or 270                          | 0                       |
| `splash_display_wait_s` | How long to keep looking for a display                         | 2                       |
| `splash_min_s`          | Shortest time the splash stays up on a boot, in seconds        | 0                       |
| `logo`                  | Splash logo, a PNG file                                        | none                    |
| `hooks`                 | Scripts to run at boot stages; see [Hooks](#hooks)             | none                    |

`table = "gpt"` works on machines whose bootloader reads GPT. x86_64 machines
boot with syslinux from an MBR disk, so they use `"mbr"`.

Files named by `logo` and `hooks` sit beside the machine file, in a directory
named after it: for `machines/myboard.star`, that is `machines/myboard/`.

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

## Signed bundles

Bundles are unsigned unless the project names a signing key. Unsigned bundles
suit development and products where anyone with access to the unit is trusted:
whoever can attach media or write to `/data/update/` can install software.

To sign, create an Ed25519 key and name it in `PROJECT.star`:

```sh
openssl genpkey -algorithm ed25519 -out update-signing.pem
```

```python
project(
    name = "myproduct",
    update_signing_key = "~/.config/yoe/keys/myproduct-update.pem",
    ...
)
```

A relative path is taken from the project directory. Keep the key out of the
project repository.

Every bundle is then signed, and the public key goes into the initramfs and into
the rootfs at `/etc/yoe-init/keys/`. A unit that holds a key installs only
bundles signed with it; nothing on the unit can turn that off. The key is part
of the kernel image, so a unit in the field starts requiring signatures after it
installs its first bundle built with the key. That first bundle may be installed
by a unit that still accepts unsigned bundles.

Every machine that builds signed images needs the private key. Losing it means
units in the field can no longer be updated through yoe-init, so keep a copy
somewhere safe.

## Provisioning a blank unit

A unit whose disk is blank, or holds some other layout, can install itself. Boot
the yoe kernel from removable media that also carries a bundle: yoe-init checks
the bundle, partitions the disk, formats the partitions, and installs. It
partitions only after the bundle has passed its checks, so a disk is never
erased without the means to make the unit boot again.

The bundle holds the files on the boot partition. A bootloader that lives
outside the filesystem, such as syslinux's boot sector on x86, is not part of
it, so x86 disks are provisioned by writing the disk image.

## Rescue

When a unit can neither boot nor update, yoe-init explains why on the console
and the splash screen, and starts a shell on the console. A file named
`yoe-init-rescue` in the root of removable media asks for the same shell on a
unit that would otherwise boot.

## Hooks

A machine can run scripts at four points of the boot:

```python
yoe_init = yoe_init_config(
    disk = "mmcblk0",
    table = "gpt",
    logo = "logo.png",
    hooks = {
        "early": ["hooks/10-backlight.sh"],
        "pre-update": ["hooks/20-battery.sh"],
    },
)
```

| Stage             | Runs                                     |
| ----------------- | ---------------------------------------- |
| `early`           | First, before the disk is looked for     |
| `pre-update`      | Before an update is written              |
| `post-update`     | After an update is recorded as installed |
| `pre-switch-root` | Before the installed system starts       |

Scripts run with busybox `sh`, in name order within a stage, and each has 30
seconds. They receive `YOE_INIT_STAGE`, `YOE_INIT_DISK`, and, at
`pre-switch-root`, `YOE_INIT_NEWROOT`. A `pre-update` script that exits with an
error declines the update, which a product can use to refuse an update on low
battery. A failure at any other stage is logged and the boot continues.

## Splash screen

On a unit with a display, yoe-init shows the logo on the configured background,
with a progress bar and a short message during an update, a prompt to remove the
update media, and the reason when it enters rescue. It releases the display
before the installed system starts. Units without a display use the console
only. To see it in QEMU, run an image for `qemu-x86_64-yoe-init` with
`yoe run --display`; that machine keeps the splash up for two seconds.

A normal boot can finish before a monitor shows a picture. `splash_min_s` keeps
the splash up for at least that long; units without a display do not wait.

yoe-init loads no kernel modules, so it needs a display driver built into the
kernel, or a framebuffer (`/dev/fb0`) set up by the board's firmware. The
`raspberrypi5` kernel builds in the HDMI driver.

## Watchdog

With `watchdog` set, yoe-init arms the device at the start of boot and services
it until the installed system starts, including during an update. The installed
system then has `watchdog_timeout_s` to take over. yoe-init stops the watchdog
while the rescue shell is open.

The kernel needs the driver for the board's watchdog built in.

On Debian and Ubuntu images systemd takes over: the image sets systemd's
`WatchdogDevice` and `RuntimeWatchdogSec` to the same device and timeout, with
no further configuration. On Alpine images the application or a watchdog daemon
services the device.

## What an update keeps

An update replaces the root filesystem and resets the overlay, so only the data
partition carries over. Keep anything that must persist under `/data`.

Two things that identify a unit live in the overlay today and so change with
each update:

- **Machine ID** on Debian and Ubuntu. systemd creates `/etc/machine-id` on
  first boot, and anything derived from it, such as a DHCP client identifier,
  changes when it does.
- **SSH host keys.** Alpine images generate new keys on the first boot after an
  update. Debian and Ubuntu images return to the keys built into the new image,
  which every unit running that image shares.

For SSH, an image can keep the same keys across updates by pointing sshd's
`HostKey` settings at files under `/data`.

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

For a Debian or Ubuntu image, add `--distro debian` or `--distro ubuntu` to the
build commands, and use `build/debian/` or `build/ubuntu/` in the bundle path.

`--keep-disk` keeps the disk from the earlier run; without it, `yoe run` starts
from the newly built image. `--usb` attaches a disk image as a USB drive and may
be given more than once.

## How the pieces are built

- **`yoe-init`** builds the program from source with Zig.
- **`yoe-initramfs`** assembles the archive from `yoe-init`, `busybox`,
  `e2fsprogs`, and `dosfstools`, plus the machine's files: `/etc/yoe-init.json`
  generated from the machine definition, its hook scripts and logo, and the
  project's public key. It sets `needs_repo = True`, which tells the build to
  refresh the project's package index first, because the unit installs packages
  from it.
- The kernel unit (**`linux`** or **`linux-rpi5`**) embeds the archive when the
  machine's kernel sets `initramfs`.
- The **image class** installs the bootloader to the boot partition, leaves the
  data partition out of the image, and calls `package_update()` to write and
  sign the bundle.
