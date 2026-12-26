unit(
    name = "rpi-firmware",
    version = "2026.09.15",
    source = "https://github.com/raspberrypi/firmware.git",
    # Firmware release built against the rpi-6.18.y kernel (6.18.50), the
    # same line linux-rpi4 and linux-rpi5 track.
    tag = "1.20260915",
    license = "Broadcom-RPi",
    description = "Raspberry Pi GPU firmware blobs (boot partition)",
    deps = ["toolchain"],
    container = "toolchain",
    container_arch = "target",
    tasks = [
        task("build", steps=[
            # No compilation — install prebuilt firmware blobs
            "install -D boot/start4.elf $DESTDIR/boot/start4.elf",
            "install -D boot/start4x.elf $DESTDIR/boot/start4x.elf",
            "install -D boot/start4cd.elf $DESTDIR/boot/start4cd.elf",
            "install -D boot/start4db.elf $DESTDIR/boot/start4db.elf",
            "install -D boot/fixup4.dat $DESTDIR/boot/fixup4.dat",
            "install -D boot/fixup4x.dat $DESTDIR/boot/fixup4x.dat",
            "install -D boot/fixup4cd.dat $DESTDIR/boot/fixup4cd.dat",
            "install -D boot/fixup4db.dat $DESTDIR/boot/fixup4db.dat",
            # bootcode.bin needed for RPi4 (RPi5 has firmware in EEPROM)
            "install -D boot/bootcode.bin $DESTDIR/boot/bootcode.bin",
        ]),
    ],
)
