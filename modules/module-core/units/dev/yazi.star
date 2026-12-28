load("//classes/binary.star", "binary")

# Yazi — terminal file manager (https://yazi-rs.github.io/). Upstream
# ships statically-linked musl builds as zip archives containing the
# `yazi` and `ya` binaries plus shell completions.
#
# Yazi's release filenames use the kernel-style arch tokens
# (x86_64 / aarch64), not Go-style amd64/arm64, so we override arch_map.
# After zip extraction (with top-level dir stripped), the binaries sit at
# $SRCDIR/yazi and $SRCDIR/ya — direct install, no install_tree needed.
binary(
    name = "yazi",
    version = "26.9.1",
    base_url = "https://github.com/sxyazi/yazi/releases/download/v{version}",
    asset = "yazi-{arch}-unknown-linux-musl.zip",
    arch_map = {
        "x86_64": "x86_64",
        "arm64":  "aarch64",
    },
    sha256 = {
        "x86_64": "9b9c39decccf8cb0ff53a7d637d38f8a79d93bbd0099f4ea9c619ef6bb392f5d",
        "arm64":  "dd569daecaae914185f295634109295ccd25c1b42b02eb89a74f651970024f2e",
    },
    binaries = ["yazi", "ya"],
    extras = [
        ("LICENSE", "$PREFIX/share/licenses/yazi/LICENSE"),
    ],
    license = "MIT",
    description = "Blazing fast terminal file manager written in Rust",
)
