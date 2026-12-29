package build

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/yoebuild/yoe/internal/arch"
	"github.com/yoebuild/yoe/internal/container"
	"github.com/yoebuild/yoe/internal/resolve"
	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// SandboxConfig defines the build sandbox for a unit build.
type SandboxConfig struct {
	Ctx        context.Context
	Arch       string // target architecture
	Container  string // Docker image tag (e.g., "yoe/toolchain-musl:15")
	Sandbox    bool   // use bwrap sandbox inside container
	Shell      string // shell for build commands: "sh" (default) or "bash"
	SrcDir     string
	DestDir    string
	Sysroot    string
	Env        map[string]string
	ProjectDir string
	NoUser     bool              // run as root (for losetup/mount)
	HostDir    string            // working directory for run(host=True) commands
	CacheDirs  map[string]string // host:container cache mount mappings
	Stdout     io.Writer         // build output (nil = os.Stdout)
	Stderr     io.Writer         // build errors (nil = os.Stderr)
}

// resolveShell returns the shell to use for build commands.
// Defaults to "sh" if not specified.
func resolveShell(cfg *SandboxConfig) string {
	if cfg.Shell != "" {
		return cfg.Shell
	}
	return "sh"
}

// RunInSandbox executes a command inside the build container.
// When cfg.Sandbox is true and we're building for the host arch,
// the command runs inside a bwrap sandbox for sysroot isolation.
// Otherwise, the command runs directly in the container.
func RunInSandbox(cfg *SandboxConfig, command string) error {
	// Cross-arch builds can't use bwrap (no user namespaces under QEMU),
	// and non-sandbox units skip bwrap entirely.
	if !cfg.Sandbox || (cfg.Arch != "" && cfg.Arch != arch.Host()) {
		return RunSimple(cfg, command)
	}

	bwrapCmd := bwrapCommand(cfg, command)
	mounts := containerMountsForBuild(cfg)

	return container.RunInContainer(container.ContainerRunConfig{
		Ctx:        cfg.Ctx,
		Arch:       cfg.Arch,
		Image:      cfg.Container,
		Command:    bwrapCmd,
		Shell:      resolveShell(cfg),
		ProjectDir: cfg.ProjectDir,
		Mounts:     mounts,
		Stdout:     cfg.Stdout,
		Stderr:     cfg.Stderr,
	})
}

// RunSimple executes a command directly in the container (no bwrap sandbox).
func RunSimple(cfg *SandboxConfig, command string) error {
	var envExports []string
	for k, v := range cfg.Env {
		envExports = append(envExports, fmt.Sprintf("export %s=%q", k, v))
	}
	// Privileged (NoUser) runs are container-native image-assembly steps —
	// mmdebstrap, mkfs, mount, losetup, chroot, mcopy, extlinux — never
	// source compilation. The build env prepends /build/sysroot/usr/bin to
	// PATH so source units find their freshly built toolchain, but under
	// root that shadows the container's own tools with the sysroot's
	// target-arch copies. The sysroot's mount/umount are setuid binaries
	// owned by the host build user, so the setuid bit drops the effective
	// uid below root and `mount` fails with "must be superuser" even inside
	// the privileged container. Force the container's native PATH for these
	// steps (this export comes last, so it wins over cfg.Env's PATH).
	if cfg.NoUser {
		envExports = append(envExports, `export PATH="/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"`)
	}
	fullCmd := strings.Join(envExports, "; ")
	if fullCmd != "" {
		fullCmd += "; "
	}
	fullCmd += "cd /build/src && " + command

	mounts := containerMountsForBuild(cfg)

	return container.RunInContainer(container.ContainerRunConfig{
		Ctx:        cfg.Ctx,
		Arch:       cfg.Arch,
		Image:      cfg.Container,
		Command:    fullCmd,
		Shell:      resolveShell(cfg),
		ProjectDir: cfg.ProjectDir,
		Mounts:     mounts,
		NoUser:     cfg.NoUser,
		Stdout:     cfg.Stdout,
		Stderr:     cfg.Stderr,
	})
}

func bwrapCommand(cfg *SandboxConfig, command string) string {
	var parts []string
	parts = append(parts, "bwrap", "--die-with-parent")

	parts = append(parts, "--bind", "/", "/")

	if cfg.Sysroot != "" {
		parts = append(parts, "--ro-bind", "/build/sysroot", "/build/sysroot")
	}

	parts = append(parts,
		"--bind", "/build/src", "/build/src",
		"--bind", "/build/destdir", "/build/destdir",
		"--dev-bind", "/dev", "/dev",
		"--ro-bind", "/proc", "/proc",
		"--tmpfs", "/tmp",
		"--chdir", "/build/src",
	)

	var envExports []string
	for k, v := range cfg.Env {
		envExports = append(envExports, fmt.Sprintf("export %s=%q", k, v))
	}
	envStr := strings.Join(envExports, "; ")
	fullCmd := envStr
	if fullCmd != "" {
		fullCmd += "; "
	}
	fullCmd += command

	shell := resolveShell(cfg)
	parts = append(parts, "--", shell, "-c", shellQuote(fullCmd))
	return strings.Join(parts, " ")
}

// BwrapShellCommand returns a bwrap command string that launches an
// interactive shell with the given sandbox config's mounts and env.
func BwrapShellCommand(cfg *SandboxConfig) string {
	var parts []string
	parts = append(parts, "bwrap", "--die-with-parent")

	parts = append(parts, "--bind", "/", "/")

	if cfg.Sysroot != "" {
		parts = append(parts, "--ro-bind", "/build/sysroot", "/build/sysroot")
	}

	parts = append(parts,
		"--bind", "/build/src", "/build/src",
		"--bind", "/build/destdir", "/build/destdir",
		"--dev-bind", "/dev", "/dev",
		"--ro-bind", "/proc", "/proc",
		"--tmpfs", "/tmp",
		"--chdir", "/build/src",
	)

	// Export env vars then exec interactive shell
	shell := resolveShell(cfg)
	var envExports []string
	for k, v := range cfg.Env {
		envExports = append(envExports, fmt.Sprintf("export %s=%q", k, v))
	}
	envStr := strings.Join(envExports, "; ")
	if envStr != "" {
		envStr += "; "
	}
	envStr += "exec " + shell

	parts = append(parts, "--", shell, "-c", shellQuote(envStr))
	return strings.Join(parts, " ")
}

// shellQuote wraps a string in single quotes for safe embedding in a
// shell command. Single quotes inside the string are escaped.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func containerMountsForBuild(cfg *SandboxConfig) []container.Mount {
	var mounts []container.Mount

	if cfg.SrcDir != "" {
		mounts = append(mounts, container.Mount{
			Host: cfg.SrcDir, Container: "/build/src",
		})
	}
	if cfg.DestDir != "" {
		mounts = append(mounts, container.Mount{
			Host: cfg.DestDir, Container: "/build/destdir",
		})
	}
	if cfg.Sysroot != "" {
		mounts = append(mounts, container.Mount{
			Host: cfg.Sysroot, Container: "/build/sysroot", ReadOnly: true,
		})
	}
	for host, guestPath := range cfg.CacheDirs {
		mounts = append(mounts, container.Mount{
			Host: host, Container: guestPath,
		})
	}

	return mounts
}

// StageSysroot hardlinks a unit's destdir into its sysroot staging area
// so downstream units can include it in their per-unit sysroots.
func StageSysroot(destDir, buildDir string) error {
	stageDir := filepath.Join(buildDir, "sysroot-stage")
	os.RemoveAll(stageDir)
	if err := os.MkdirAll(stageDir, 0755); err != nil {
		return err
	}
	cmd := exec.Command("cp", "-al", destDir+"/.", stageDir+"/")
	if err := cmd.Run(); err != nil {
		// Fall back to regular copy if hardlinks fail (e.g., cross-device)
		cmd = exec.Command("cp", "-a", destDir+"/.", stageDir+"/")
		return cmd.Run()
	}
	return nil
}

// AssembleSysroot merges the sysroot-stage dirs of all transitive deps
// into a unit's private sysroot. distro is the consuming image's
// effective distro — it locates each dep's UnitBuildDir under
// build/<distro>/. The DAG already expands a build-time dep's runtime
// closure into additional build edges (per BuildDAG's
// appendRuntimeClosureOfDeps), so split feed packages like Debian's
// python3.11 → python3.11-minimal → libpython3.11-stdlib all appear
// in TransitiveDeps without an extra runtime walk here.
//
// Each dep is looked up in its own scope directory: a machine-scoped dep
// (an initramfs, say) lives under the machine name, not the arch.
func AssembleSysroot(sysrootDir string, dag *resolve.DAG, key yoestar.UnitKey, projectDir string, arch, machine string) error {
	unit := key.Name
	os.RemoveAll(sysrootDir)
	if err := os.MkdirAll(sysrootDir, 0755); err != nil {
		return err
	}
	for _, dep := range dag.TransitiveDeps(key) {
		scopeDir := arch
		if node, ok := dag.Nodes[dep]; ok && node.Unit != nil {
			scopeDir = ScopeDir(node.Unit, arch, machine)
		}
		stageDir := filepath.Join(UnitBuildDir(projectDir, scopeDir, dep.Name, dep.Environment), "sysroot-stage")
		if _, err := os.Stat(stageDir); err != nil {
			continue // dep has no staged output (e.g., image)
		}
		cmd := exec.Command("cp", "-al", stageDir+"/.", sysrootDir+"/")
		if err := cmd.Run(); err != nil {
			// Fall back to regular copy
			cmd = exec.Command("cp", "-a", stageDir+"/.", sysrootDir+"/")
			if err := cmd.Run(); err != nil {
				return fmt.Errorf("merging sysroot from %s: %w", dep.Name, err)
			}
		}
	}
	// Cross-distro dependencies: stage the named unit's own output from
	// the other distro's build tree, and nothing it depends on, so no
	// library or header from that distro's libc reaches this sysroot.
	// The nested build ran before this unit was scheduled, so a missing
	// stage directory means the target staged nothing — an error, since
	// the consumer asked for its output.
	if node, ok := dag.Nodes[key]; ok {
		for _, c := range node.Cross {
			cdag, err := dag.CrossDAG(c.Environment)
			if err != nil {
				return fmt.Errorf("resolving %s from %s: %w", c.Unit, c.Environment, err)
			}
			cnode, ok := cdag.Nodes[c.Key()]
			if !ok {
				return fmt.Errorf("%s needs %s from %s, which has no unit of that name", unit, c.Unit, c.Environment)
			}
			stageDir := filepath.Join(UnitBuildDir(projectDir, ScopeDir(cnode.Unit, arch, machine), c.Unit, c.Environment), "sysroot-stage")
			if _, err := os.Stat(stageDir); err != nil {
				return fmt.Errorf("%s needs %s from %s, but that build staged no output: %w", unit, c.Unit, c.Environment, err)
			}
			if err := exec.Command("cp", "-al", stageDir+"/.", sysrootDir+"/").Run(); err != nil {
				if err := exec.Command("cp", "-a", stageDir+"/.", sysrootDir+"/").Run(); err != nil {
					return fmt.Errorf("merging sysroot from %s (%s): %w", c.Unit, c.Environment, err)
				}
			}
		}
	}
	return nil
}

// EnsureDir creates a directory if it doesn't exist.
func EnsureDir(path string) error {
	return os.MkdirAll(path, 0755)
}

// NProc returns the number of available CPU cores.
func NProc() string {
	out, err := exec.Command("nproc").Output()
	if err != nil {
		return "1"
	}
	return strings.TrimSpace(string(out))
}

// Arch returns the host machine's architecture as a yoe token.
//
// Deprecated in favor of arch.Host, which this forwards to; kept so the
// many build-path callers that already say build.Arch() keep reading
// naturally next to the rest of the build API.
func Arch() string { return arch.Host() }

// UnitBuildDir returns the build directory for a unit.
// The scopeDir is "noarch", an architecture name, or a machine name,
// determined by the unit's scope field. distro is the consuming
// image's effective distro — it disambiguates source units that
// participate in both Alpine and Debian closures so each variant
// keeps its own destdir.
// Layout: build/<distro>/<name>.<scopeDir>/
// (e.g., build/alpine/busybox.arm64/).
//
// An empty distro is a programmer error and panics. Every caller in
// the build path knows the consuming distro — either from
// opts.Environment, proj.EffectiveEnvironment(), or
// a key from proj.ResolveTarget(name) — and must thread it through
// rather than silently writing to a legacy distro-less directory.
func UnitBuildDir(projectDir, scopeDir, unitName string, distro yoestar.Environment) string {
	if distro == "" {
		panic("UnitBuildDir: distro must not be empty (R14a)")
	}
	return filepath.Join(projectDir, "build", string(distro), unitName+"."+scopeDir)
}
