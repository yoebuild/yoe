project(
    name = "e2e-test",
    version = "0.1.10",
    # defaults.distro selects the effective distro for any image that
    # doesn't set its own `distro` field. The cascade is
    #   image.distro -> local.default_distro_override -> defaults.distro
    # If all three are empty the closure walk errors at evaluation
    # time, so every project must declare at least one. Today all
    # images here are alpine-based, hence "alpine".
    defaults = defaults(
        machine = "qemu-x86_64",
        image = "base-image",
        distro = "alpine",
    ),
    # modules listed in priority order: later entries shadow earlier ones,
    # so module-core wins over module-bsp and the Alpine/Jetson prebuilts.
    modules = [
        module("https://github.com/yoebuild/module-alpine.git",
              ref = "3.25"),
        module("https://github.com/yoebuild/module-debian.git",
              ref = "13"),
        module("https://github.com/yoebuild/module-ubuntu.git",
              ref = "26.10"),
        module("https://github.com/yoebuild/module-jetson.git",
              ref = "main"),
        module("https://github.com/yoebuild/module-qcom.git",
              ref = "main"),
        module("github.com/yoebuild/yoe",
              local = "../..",
              path = "modules/module-bsp"),
        module("github.com/yoebuild/yoe",
              local = "../..",
              path = "modules/module-core"),
    ],
    # Alternate hosts for source archives, applied to every unit whose
    # source URL starts with the prefix. One entry covers every unit
    # fetching from that host, so a GNU outage does not fail the build
    # for each GNU package in turn. Tried after the unit's own
    # `mirrors` list.
    source_mirrors = [
        ("https://ftp.gnu.org/gnu", "https://mirrors.kernel.org/gnu"),
        ("https://ftp.gnu.org/pub/gnu", "https://mirrors.kernel.org/gnu"),
    ],
)
