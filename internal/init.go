package internal

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/yoebuild/yoe/internal/skills"
)

func RunInit(projectDir string, machine string) error {
	if _, err := os.Stat(filepath.Join(projectDir, "PROJECT.star")); err == nil {
		return fmt.Errorf("project already exists at %s (PROJECT.star found)", projectDir)
	}

	dirs := []string{"machines", "units", "classes", "overlays"}
	for _, dir := range dirs {
		if err := os.MkdirAll(filepath.Join(projectDir, dir), 0755); err != nil {
			return fmt.Errorf("creating directory %s: %w", dir, err)
		}
	}

	name := filepath.Base(projectDir)
	defaultMachine := machine
	if defaultMachine == "" {
		defaultMachine = "qemu-x86_64"
	}

	projectContent := fmt.Sprintf(`project(
    name = %q,
    version = "0.1.0",
    # defaults.distro selects the effective distro for any image that
    # doesn't set its own `+"`distro`"+` field. The cascade is
    #   image.distro -> local.default_distro_override -> defaults.distro
    # If all three are empty the closure walk errors at evaluation
    # time, so every project must declare at least one. Today all
    # images here are alpine-based, hence "alpine".
    defaults = defaults(
        machine = %q,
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
        module("https://github.com/yoebuild/yoe.git",
              ref = "main",
              path = "modules/module-bsp"),
        module("https://github.com/yoebuild/yoe.git",
              ref = "main",
              path = "modules/module-core"),
    ],
    # Alternate hosts for source archives, applied to every unit whose
    # source URL starts with the prefix. One entry covers every unit
    # fetching from that host, so a GNU outage does not fail the build
    # for each GNU package in turn. Tried after the unit's own
    # `+"`mirrors`"+` list.
    source_mirrors = [
        ("https://ftp.gnu.org/gnu", "https://mirrors.kernel.org/gnu"),
        ("https://ftp.gnu.org/pub/gnu", "https://mirrors.kernel.org/gnu"),
    ],
)
`, name, defaultMachine)

	if err := os.WriteFile(filepath.Join(projectDir, "PROJECT.star"), []byte(projectContent), 0644); err != nil {
		return fmt.Errorf("writing PROJECT.star: %w", err)
	}

	// Create .gitignore covering everything yoe generates in a project tree:
	// build output, the module/source cache, the local apk repository, and the
	// per-developer local.star overrides. .claude/skills is intentionally not
	// ignored — those are project skills meant to be committed — but Claude
	// Code's per-user settings.local.json is.
	gitignore := `# Build output, caches, and the local apk repository
/build
/cache
/repo

# Per-developer settings written by yoe (machine, image, parallel builds)
local.star

# Claude Code per-user local settings (skills under .claude/ are committed)
.claude/settings.local.json
`
	if err := os.WriteFile(filepath.Join(projectDir, ".gitignore"), []byte(gitignore), 0644); err != nil {
		return fmt.Errorf("writing .gitignore: %w", err)
	}

	if machine != "" {
		if err := createMachineFile(projectDir, machine); err != nil {
			return err
		}
	}

	fmt.Printf("Created Yoe project at %s\n", projectDir)

	// Drop yoe's Claude Code skills into the new project so Claude Code picks
	// them up immediately. A failure here doesn't invalidate the project, so
	// warn rather than abort.
	if err := skills.Install(projectDir, false, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: could not install skills: %v\n", err)
	}

	return nil
}

func createMachineFile(projectDir, name string) error {
	var content string

	switch {
	case name == "qemu-x86_64" || name == "x86_64":
		content = fmt.Sprintf(`machine(
    name = %q,
    arch = "x86_64",
    kernel = kernel(unit = "linux-qemu", cmdline = "console=ttyS0 root=/dev/vda1 rw"),
    qemu = qemu_config(machine = "q35", cpu = "host", memory = "4G", display = "none"),
)
`, name)
	case name == "qemu-arm64" || name == "aarch64":
		content = fmt.Sprintf(`machine(
    name = %q,
    arch = "arm64",
    kernel = kernel(unit = "linux-qemu", cmdline = "console=ttyAMA0 root=/dev/vda1 rw"),
    qemu = qemu_config(machine = "virt", cpu = "host", memory = "4G", display = "none"),
)
`, name)
	case name == "qemu-armv7" || name == "armv7":
		content = fmt.Sprintf(`machine(
    name = %q,
    arch = "armv7",
    kernel = kernel(unit = "linux-qemu", cmdline = "console=ttyAMA0 root=/dev/vda1 rw"),
    qemu = qemu_config(machine = "virt", cpu = "host", memory = "1G", display = "none"),
)
`, name)
	case name == "qemu-riscv64" || name == "riscv64":
		content = fmt.Sprintf(`machine(
    name = %q,
    arch = "riscv64",
    kernel = kernel(unit = "linux-qemu", cmdline = "console=ttyS0 root=/dev/vda1 rw"),
    qemu = qemu_config(machine = "virt", cpu = "host", memory = "4G", display = "none"),
)
`, name)
	default:
		content = fmt.Sprintf(`machine(
    name = %q,
    arch = "arm64",
    description = "",
)
`, name)
	}

	path := filepath.Join(projectDir, "machines", name+".star")
	return os.WriteFile(path, []byte(content), 0644)
}
