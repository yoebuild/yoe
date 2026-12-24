# Perfect hash function generator. Used by eudev (and others) at build time
# to generate static lookup tables; runs on the build host.
#
# gperf ships pre-generated autotools files but the macros are old enough
# that re-running autoreconf produces a broken Makefile (unsubstituted
# @INSTALL_PROGRAM@). Skip autoreconf and use the shipped configure.
unit(
    name = "gperf",
    version = "3.3",
    source = "https://ftp.gnu.org/gnu/gperf/gperf-3.3.tar.gz",
    sha256 = "fd87e0aba7e43ae054837afd6cd4db03a3f2693deb3619085e6ed9d8d9604ad8",
    license = "GPL-3.0-or-later",
    description = "Perfect hash function generator (build tool)",
    deps = ["toolchain"],
    container = "toolchain",
    container_arch = "target",
    sandbox = True,
    shell = "bash",
    tasks = [
        task("build", steps = [
            "./configure --prefix=$PREFIX",
            "make -j$NPROC MAKEINFO=true",
            "make DESTDIR=$DESTDIR install MAKEINFO=true",
        ]),
    ],
)
