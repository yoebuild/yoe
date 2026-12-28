# iproute2 has a hand-written configure script and Makefile-driven install
# paths, so it doesn't fit the autotools class. Build directly.
unit(
    name = "iproute2",
    version = "6.13.0",
    source = "https://github.com/iproute2/iproute2.git",
    tag = "v6.13.0",
    license = "GPL-2.0-or-later",
    description = "Full ip(8)/tc(8) suite for advanced network configuration",
    deps = ["util-linux", "toolchain"],
    runtime_deps = ["util-linux"],
    replaces = ["busybox"],
    container = "toolchain",
    container_arch = "target",
    sandbox = True,
    shell = "bash",
    tasks = [
        task("build", steps = [
            # configure auto-detects libelf via pkg-config and unconditionally
            # appends -DHAVE_ELF and -lelf to CFLAGS/LDLIBS in config.mk, so
            # `make HAVE_ELF=n` cannot undo it. Strip those lines after
            # configure so ip(8) does not link against libelf.so.1 — we don't
            # ship elfutils in images.
            "./configure",
            "sed -i '/^HAVE_ELF:=/d; /-DHAVE_ELF/d; /-lelf/d' config.mk",
            "make CC=cc HAVE_CAP=n HAVE_SELINUX=n -j$NPROC " +
                "CONFDIR=/etc/iproute2",
            # Alpine keeps the upstream /sbin layout, where its PATH looks for
            # every user. The apt distros are merged-usr, so tools go under
            # /usr/sbin, and ip(8) and ss(8) move to /usr/bin as Debian's own
            # package does: a non-root login's PATH there has no sbin
            # directory, so `ip addr` would otherwise be "command not found"
            # for the normal user.
            "sbindir=/sbin; " +
                "if [ x$DISTRO = xdebian ] || [ x$DISTRO = xubuntu ]; then sbindir=/usr/sbin; fi; " +
                "make DESTDIR=$DESTDIR PREFIX=/usr SBINDIR=$sbindir " +
                "CONFDIR=/etc/iproute2 install",
            "if [ x$DISTRO = xdebian ] || [ x$DISTRO = xubuntu ]; then" +
                " install -d $DESTDIR/usr/bin &&" +
                " mv $DESTDIR/usr/sbin/ip $DESTDIR/usr/sbin/ss $DESTDIR/usr/bin/; fi",
        ]),
    ],
)
