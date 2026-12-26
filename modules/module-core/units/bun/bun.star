load("//classes/binary.star", "binary")

# Bun — fast all-in-one JavaScript runtime, package manager, and bundler
# (https://bun.sh/). Upstream ships static-ish musl builds as zip archives
# with a single `bun` binary at `bun-linux-<arch>-musl/bun`; the source
# workspace strips the leading directory automatically, so the install
# just copies that one binary into $PREFIX/bin and symlinks `bunx` to it
# (bunx is bun's `npx`-equivalent runner, an alias the bun CLI dispatches
# on argv[0]).
#
# Bun's release filenames use kernel-style arch tokens — x64 / aarch64 —
# not Go-style amd64/arm64, so we override arch_map.
binary(
    name = "bun",
    version = "1.5.0",
    base_url = "https://github.com/oven-sh/bun/releases/download/bun-v{version}",
    asset = "bun-linux-{arch}-musl.zip",
    arch_map = {
        "x86_64": "x64",
        "arm64":  "aarch64",
    },
    sha256 = {
        "x86_64": "f8fbc2b0bdb495733e70306a627e4ea86d82ae6d4193b7f0a1c941a7c33f7d71",
        "arm64":  "b5f0ded586b0df8b01e6ed6747c7e34fe3deed2f3e2a5600c5c43172b2af2d43",
    },
    binaries = {"bun": "bun"},
    symlinks = {
        "$PREFIX/bin/bunx": "bun",
    },
    license = "MIT",
    description = "Fast all-in-one JavaScript runtime, package manager, and bundler",
)
