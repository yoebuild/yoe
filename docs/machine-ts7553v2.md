# TS-7553-V2

The TS-7553-V2 from embeddedTS is a low-power industrial IoT board built on the
NXP i.MX6UL: one 32-bit Cortex-A7 core at up to 696 MHz, 512 MB of DDR3, eMMC,
and a microSD slot. It adds Ethernet, CAN, RS-232/RS-485, an XBee socket, FRAM,
optional Wi-Fi and Bluetooth, and the TS-SILO supercapacitor reserve for a clean
shutdown on power loss.

The machine descriptor is `modules/module-bsp/machines/ts7553v2.star`, and its
kernel is the `linux-ts7553v2` unit. The machine builds Alpine images.

Hardware reference: <https://docs.embeddedts.com/TS-7553-V2>.

## Boot chain

The board boots the U-Boot installed in the eMMC's boot partition at the
factory; `[yoe]` does not build or replace it. U-Boot reads the kernel from the
first partition of the boot media:

1. The **SD Boot** jumper selects the media: microSD (`mmc 0`) when set, eMMC
   (`mmc 1`) otherwise.
2. U-Boot runs `/boot/boot.ub` if the partition has one. `[yoe]` images do not.
3. Otherwise it loads `/boot/imx6ul-ts7553v2.dtb` and `/boot/zImage` and boots
   them with `root=/dev/mmcblk0p1` (microSD) or `root=/dev/mmcblk1p1` (eMMC),
   followed by its `cmdline_append` variable.

The image is a single ext4 partition holding the root filesystem and `/boot`.
The factory U-Boot cannot read ext4 with the `64bit` feature, so the machine's
partition turns off `64bit` and `metadata_csum`.

## Kernel

`linux-ts7553v2` builds embeddedTS's
[LTS kernel tree](https://github.com/embeddedTS/linux-lts) with
`tsimx6ul_defconfig`. Mainline Linux has no TS-7553-V2 device tree. The unit
installs `zImage`, the device tree, and the modules.

The kernel builds natively in an armv7 container under QEMU user-mode emulation,
which takes much longer than an arm64 or x86_64 kernel build.

## Building and flashing

```sh
yoe build --machine ts7553v2 base-image
yoe flash --machine ts7553v2 base-image /dev/sdN
```

To boot the card, set the SD Boot jumper. To write the eMMC instead, boot to the
U-Boot prompt (set the U-Boot jumper, or hold the push switch at power-on), run
`run emmc-ums` to expose the eMMC over the front USB port, and flash the device
that appears on the host.

## Console

The console is `ttymxc0` at 115200 baud, reached through the front USB B port,
which carries a CP210x USB-serial bridge. The machine declares the baud rate, so
the TUI Serial tab and `yoe serial` capture it once the adapter is mapped. See
[Hardware in the Loop](hardware-in-loop.md).

The kernel command line comes from U-Boot. To change it, set `cmdline_append` at
the U-Boot prompt:

```
env set cmdline_append rw rootwait console=ttymxc0,115200 loglevel=3
env save
```

## Limitations

- **Wi-Fi and Bluetooth are not supported yet.** The WILC3000 module needs
  embeddedTS's out-of-tree `wilc` driver and Microchip firmware that
  linux-firmware does not ship.
- **No TS-SILO shutdown monitor.** embeddedTS's `tssilomon`, `tsmicroctl`, and
  `tshwctl` tools are not packaged, so the board does not shut down on its own
  when main power is lost.
- **Not yet tested on hardware.**
