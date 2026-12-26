load("//classes/binary.star", "binary")

# Zellij — terminal workspace / multiplexer (https://zellij.dev/). Upstream
# ships statically-linked musl builds as tar.gz archives containing just the
# `zellij` binary at the top level — direct install, no install_tree needed.
#
# Zellij's release filenames use kernel-style arch tokens (x86_64 / aarch64),
# not Go-style amd64/arm64, so we override arch_map.
binary(
    name = "zellij",
    version = "0.46.2",
    base_url = "https://github.com/zellij-org/zellij/releases/download/v{version}",
    asset = "zellij-{arch}-unknown-linux-musl.tar.gz",
    arch_map = {
        "x86_64": "x86_64",
        "arm64":  "aarch64",
    },
    sha256 = {
        "x86_64": "f2b958c18cbb44dd05b6bc470e49fa96e1e20954de2b7c6436f9e8f2afc0e838",
        "arm64":  "41684daf7323b9912507081ad39b25217a255d2e0113e65da6f04c8b33143d76",
    },
    license = "MIT",
    description = "Terminal workspace and multiplexer written in Rust",
)
