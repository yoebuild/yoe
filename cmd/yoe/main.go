package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	yoe "github.com/yoebuild/yoe/internal"
	"github.com/yoebuild/yoe/internal/artifact"
	"github.com/yoebuild/yoe/internal/build"
	"github.com/yoebuild/yoe/internal/container"
	"github.com/yoebuild/yoe/internal/device"
	"github.com/yoebuild/yoe/internal/feeds/alpine"
	"github.com/yoebuild/yoe/internal/feeds/apt"
	"github.com/yoebuild/yoe/internal/module"
	"github.com/yoebuild/yoe/internal/repo"
	"github.com/yoebuild/yoe/internal/resolve"
	"github.com/yoebuild/yoe/internal/skills"
	"github.com/yoebuild/yoe/internal/source"
	yoestar "github.com/yoebuild/yoe/internal/starlark"
	"github.com/yoebuild/yoe/internal/tui"
)

var version = "dev"

var (
	globalProjectFile string
	globalShowShadows bool
)

// stringSlice implements flag.Value for repeatable string flags.
type stringSlice []string

func (s *stringSlice) String() string { return strings.Join(*s, ", ") }
func (s *stringSlice) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func main() {
	// Parse global flags before command dispatch
	args := os.Args[1:]
	for i := 0; i < len(args); {
		switch {
		case args[i] == "--project" && i+1 < len(args):
			globalProjectFile = args[i+1]
			args = append(args[:i], args[i+2:]...)
		case args[i] == "--show-shadows":
			globalShowShadows = true
			args = append(args[:i], args[i+1:]...)
		default:
			i++
		}
	}

	if len(args) < 1 {
		cmdTUI(nil)
		return
	}

	command := args[0]
	cmdArgs := args[1:]

	switch command {
	case "--help", "-h", "help":
		printUsage()
		return
	case "version":
		fmt.Println(version)
	case "update":
		cmdUpdate()
	case "init":
		cmdInit(cmdArgs)
	case "container":
		cmdContainer(cmdArgs)
	case "module":
		cmdModule(cmdArgs)
	case "update-feeds":
		cmdUpdateFeeds(cmdArgs)
	case "build":
		cmdBuild(cmdArgs)
	case "flash":
		cmdFlash(cmdArgs)
	case "serial":
		cmdSerial(cmdArgs)
	case "run":
		cmdRun(cmdArgs)
	case "serve":
		cmdServe(cmdArgs)
	case "device":
		cmdDevice(cmdArgs)
	case "deploy":
		cmdDeploy(cmdArgs)
	case "config":
		cmdConfig(cmdArgs)
	case "repo":
		cmdRepo(cmdArgs)
	case "source":
		cmdSource(cmdArgs)
	case "dev":
		cmdDev(cmdArgs)
	case "desc":
		cmdDesc(cmdArgs)
	case "refs":
		cmdRefs(cmdArgs)
	case "graph":
		cmdGraph(cmdArgs)
	case "log":
		cmdLog(cmdArgs)
	case "diagnose":
		cmdDiagnose(cmdArgs)
	case "skills":
		cmdSkills(cmdArgs)
	case "clean":
		cmdClean(cmdArgs)
	case "key":
		cmdKey(cmdArgs)
	default:
		if !tryCustomCommand(command, cmdArgs) {
			fmt.Fprintf(os.Stderr, "Unknown command: %s\n\n", command)
			printUsage()
			os.Exit(1)
		}
	}
}

// fail prints a message to stderr and exits non-zero. The CLI's error
// path is uniform — there is nothing to unwind and no partial output to
// clean up — so the 50-odd places that hit an error all did the same two
// lines, and a few of them drifted in wording or forgot the exit.
func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}

func printUsage() {
	fmt.Fprintf(os.Stderr, "Usage: %s [GLOBAL OPTIONS] COMMAND [OPTIONS]\n\n", os.Args[0])
	fmt.Fprintf(os.Stderr, "Yoe embedded Linux distribution builder\n\n")
	fmt.Fprintf(os.Stderr, "Global Options:\n")
	fmt.Fprintf(os.Stderr, "  --project <file>            Use an alternative project file instead of PROJECT.star\n")
	fmt.Fprintf(os.Stderr, "  --show-shadows              Print stderr notices about cross-module unit shadowing\n")
	fmt.Fprintf(os.Stderr, "                              and intra-module provides overrides\n")
	fmt.Fprintf(os.Stderr, "\n")
	fmt.Fprintf(os.Stderr, "Commands:\n")
	fmt.Fprintf(os.Stderr, "  (no args)               Launch the interactive TUI\n")
	fmt.Fprintf(os.Stderr, "  init <project-dir>      Create a new Yoe project\n")
	fmt.Fprintf(os.Stderr, "  container               Manage the build container (build, shell, status)\n")
	fmt.Fprintf(os.Stderr, "  build [units...]      Build units (--force, --clean, --verbose, --dry-run)\n")
	fmt.Fprintf(os.Stderr, "  dev                     Manage source modifications (extract, diff, status)\n")
	fmt.Fprintf(os.Stderr, "  flash <unit> <device>   Write an image to a device/SD card (also: flash list)\n")
	fmt.Fprintf(os.Stderr, "  run                     Run an image in QEMU\n")
	fmt.Fprintf(os.Stderr, "  serial                  Attach to a board's serial console (list / log / send)\n")
	fmt.Fprintf(os.Stderr, "  serve                   Run an HTTP+mDNS feed for the project's repo\n")
	fmt.Fprintf(os.Stderr, "  device repo             Manage apk repos on a target device (add, remove, list)\n")
	fmt.Fprintf(os.Stderr, "  deploy <unit> <host>    Build and install a unit on a running yoe device\n")
	fmt.Fprintf(os.Stderr, "  module                  Manage external modules (fetch, sync, list)\n")
	fmt.Fprintf(os.Stderr, "  update-feeds            Refresh APKINDEX files for the alpine_feed declarations\n")
	fmt.Fprintf(os.Stderr, "                          in the current module (run inside a module repo)\n")
	fmt.Fprintf(os.Stderr, "  repo                    Manage the local apk package repository\n")
	fmt.Fprintf(os.Stderr, "  source                  Download and manage source archives/repos\n")
	fmt.Fprintf(os.Stderr, "  config                  View and edit project configuration\n")
	fmt.Fprintf(os.Stderr, "  desc <unit>           Describe a unit or target\n")
	fmt.Fprintf(os.Stderr, "  refs <unit>           Show reverse dependencies\n")
	fmt.Fprintf(os.Stderr, "  graph                   Visualize the dependency DAG\n")
	fmt.Fprintf(os.Stderr, "  log [unit] [-e]         Show build log (most recent, or specific unit; -e to edit)\n")
	fmt.Fprintf(os.Stderr, "  diagnose [unit]         Launch Claude Code to diagnose a build failure\n")
	fmt.Fprintf(os.Stderr, "  skills                  Install/update yoe's Claude Code skills in this project\n")
	fmt.Fprintf(os.Stderr, "  clean                   Remove build artifacts\n")
	fmt.Fprintf(os.Stderr, "  key <generate|info>     Manage the project's apk signing key\n")
	fmt.Fprintf(os.Stderr, "  update                  Update yoe to the latest release\n")
	fmt.Fprintf(os.Stderr, "  version                 Display version information\n")
	fmt.Fprintf(os.Stderr, "\n")
	fmt.Fprintf(os.Stderr, "Examples:\n")
	fmt.Fprintf(os.Stderr, "  %s init my-project --machine beaglebone-black\n", os.Args[0])
	fmt.Fprintf(os.Stderr, "  %s build openssh\n", os.Args[0])
	fmt.Fprintf(os.Stderr, "  %s build base-image --machine raspberrypi4\n", os.Args[0])
	fmt.Fprintf(os.Stderr, "\n")
	fmt.Fprintf(os.Stderr, "Environment Variables:\n")
	fmt.Fprintf(os.Stderr, "  YOE_PROJECT             Project directory (default: cwd)\n")
	fmt.Fprintf(os.Stderr, "  YOE_CACHE               Cache directory (default: cache/ in project dir)\n")
	fmt.Fprintf(os.Stderr, "  YOE_LOG                 Log level: debug, info, warn, error (default: info)\n")
	fmt.Fprintf(os.Stderr, "\n")
}

// cmdUpdateFeeds is the entry point for the `yoe update-feeds`
// subcommand. Runs inside a module repo, peeks MODULE.star for
// alpine_feed() and apt_feed() calls, then runs the matching
// updater(s) in sequence. A module declaring both runs both.
// Verifies each feed's signature against its declared keys/keyring;
// writes only — the maintainer reviews `git diff` and commits
// manually.
func cmdUpdateFeeds(args []string) {
	fs := flag.NewFlagSet("update-feeds", flag.ExitOnError)
	var (
		archCSV        = fs.String("arch", "", "comma-separated arches to fetch (default: every arch with an existing on-disk feed dir, falling back to all supported)")
		moduleDir      = fs.String("module-dir", "", "module directory holding MODULE.star (default: cwd)")
		allowKeyUpdate = fs.String("allow-key-update", "", "append a fingerprint to keys/allowed-fingerprints before verifying (Debian only)")
	)
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: %s update-feeds [--arch x86_64,arm64] [--module-dir DIR] [--allow-key-update FPR]\n\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "Fetch upstream index files for every alpine_feed()/apt_feed()\n")
		fmt.Fprintf(os.Stderr, "declared in the current module's MODULE.star. Verifies each feed's\n")
		fmt.Fprintf(os.Stderr, "signature against the in-tree trust list. Writes only; review the\n")
		fmt.Fprintf(os.Stderr, "diff and commit manually.\n")
	}
	_ = fs.Parse(args)

	dir := *moduleDir
	if dir == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			fail("update-feeds: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "MODULE.star")); err != nil {
		fail("update-feeds: %s: no MODULE.star here (run inside the module repo)", dir)
	}

	var arches []string
	if *archCSV != "" {
		for _, a := range strings.Split(*archCSV, ",") {
			a = strings.TrimSpace(a)
			if a != "" {
				arches = append(arches, a)
			}
		}
	}

	alpineDecls, alpineErr := alpine.PeekFeedDecls(dir)
	aptDecls, aptErr := apt.PeekFeedDecls(dir)
	if alpineErr != nil && aptErr != nil {
		fail("Error: %v", alpineErr)
	}

	ran := false
	if len(alpineDecls) > 0 {
		ran = true
		opts := alpine.UpdateOptions{ModuleDir: dir, Out: os.Stdout, Arches: arches}
		if err := alpine.UpdateFeeds(opts); err != nil {
			fail("Error: %v", err)
		}
	}
	if len(aptDecls) > 0 {
		ran = true
		opts := apt.UpdateOptions{
			ModuleDir:      dir,
			Out:            os.Stdout,
			Arches:         arches,
			AllowKeyUpdate: *allowKeyUpdate,
		}
		if err := apt.UpdateFeeds(opts); err != nil {
			fail("Error: %v", err)
		}
	}
	if !ran {
		fail("update-feeds: no alpine_feed() or apt_feed() in %s/MODULE.star", dir)
	}
}

func cmdModule(args []string) {
	if len(args) < 1 {
		fail("Usage: %s module <sync|list> [...]", os.Args[0])
	}

	dir := os.Getenv("YOE_PROJECT")
	if dir == "" {
		dir = "."
	}

	switch args[0] {
	case "sync":
		// Read only PROJECT.star, not module contents — so a broken module
		// can still be re-synced to pull in the fix that unblocks it.
		modules, err := yoestar.ProjectModuleRefs(dir, projectLoadOpts()...)
		if err != nil {
			fail("Error: %v", err)
		}
		if _, err := module.Sync(modules, os.Stdout); err != nil {
			fail("Error: %v", err)
		}
	case "list":
		if err := yoe.ListModules(loadProject(), os.Stdout); err != nil {
			fail("Error: %v", err)
		}
	default:
		fail("Unknown module subcommand: %s", args[0])
	}
}

func resolveTargetArch(proj *yoestar.Project, machineName string) (string, error) {
	if machineName != "" {
		m, ok := proj.Machines[machineName]
		if !ok {
			return "", fmt.Errorf("machine %q not found", machineName)
		}
		return m.Arch, nil
	}
	// Use the default machine's arch
	if m, ok := proj.Machines[proj.Defaults.Machine]; ok {
		return m.Arch, nil
	}
	// Fallback to host arch
	return build.Arch(), nil
}

func cmdBuild(args []string) {
	fs := flag.NewFlagSet("build", flag.ExitOnError)
	force := fs.Bool("force", false, "force rebuild even if cached")
	clean := fs.Bool("clean", false, "clean build directory before building")
	noCache := fs.Bool("no-cache", false, "disable cache lookup")
	dryRun := fs.Bool("dry-run", false, "show what would be built without building")
	verbose := fs.Bool("verbose", false, "verbose output")
	machineName := fs.String("machine", "", "target machine")
	distroName := fs.String("distro", "", "target distro for this build (overrides local.star/defaults; useful when an image name exists in multiple distros)")
	jobs := fs.Int("jobs", 0, "max units to build in parallel (saved to local.star; default 5)")
	fs.BoolVar(verbose, "v", false, "verbose output (shorthand)")
	fs.IntVar(jobs, "j", 0, "max units to build in parallel (shorthand)")
	fs.Parse(args)

	// No positional args means "build everything" — an empty units slice
	// is what BuildUnits reads as the whole project.
	units := fs.Args()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	// --distro is a per-invocation distro override. It sits exactly where
	// local.star's default_distro_override does in the cascade
	// (image.distro -> override -> defaults.distro), so for a same-named
	// image across distros it selects which variant builds — without
	// editing local.star. An image's own explicit distro still wins.
	//
	// Threaded into the loader (not patched onto proj afterward) because
	// image() resolves its distro_artifacts branch and packaging/disk
	// functions eagerly during Starlark evaluation; a post-load override
	// would leave that closure baked against the wrong distro.
	proj := loadProjectWithMachineDistro(*machineName, *distroName)
	targetArch, err := resolveTargetArch(proj, *machineName)
	if err != nil {
		fail("Error: %v", err)
	}
	resolvedMachine := *machineName
	if resolvedMachine == "" {
		resolvedMachine = proj.Defaults.Machine
	}
	pdir := projectDir()
	opts := build.Options{
		Ctx:        ctx,
		Force:      *force,
		Clean:      *clean,
		NoCache:    *noCache,
		DryRun:     *dryRun,
		Verbose:    *verbose,
		ProjectDir: pdir,
		Arch:       targetArch,
		Machine:    resolvedMachine,
	}

	// Decide once which distro each target builds for. No code below
	// this point chooses one.
	keys, err := proj.ResolveTargets(units)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	// Parallelism precedence: -j flag > local.star parallel_builds >
	// build.DefaultParallel. A -j value is also persisted so subsequent
	// builds (and the TUI) reuse it without re-passing the flag.
	opts.Parallel = readOverrides().ParallelBuilds
	if *jobs > 0 {
		opts.Parallel = *jobs
		mutateOverrides(func(ov *yoestar.LocalOverrides) bool {
			if ov.ParallelBuilds == *jobs {
				return false
			}
			ov.ParallelBuilds = *jobs
			return true
		})
	}

	if err := build.BuildUnits(proj, keys, opts, os.Stdout); err != nil {
		fail("Error: %v", err)
	}
}

func projectDir() string {
	dir := os.Getenv("YOE_PROJECT")
	if dir == "" {
		dir = "."
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return dir
	}
	return abs
}

func cmdContainer(args []string) {
	if len(args) < 1 {
		fail("Usage: %s container <build|shell|status|binfmt>", os.Args[0])
	}

	switch args[0] {
	case "build":
		fmt.Println("Containers are now units. Use: yoe build toolchain-musl")
	case "shell":
		cmdContainerShell()
	case "status":
		fmt.Println("Containers are now units. Use: yoe describe toolchain-musl")
	case "binfmt":
		fmt.Println("This will register QEMU user-mode emulation for foreign architectures")
		fmt.Println("by running a privileged Docker container (tonistiigi/binfmt).")
		fmt.Println()
		fmt.Println("This enables building arm64, armv7, and riscv64 images on your " + build.Arch() + " host.")
		fmt.Println("The registration persists until reboot.")
		fmt.Println()
		fmt.Print("Proceed? (y/n) ")
		var answer string
		fmt.Scanln(&answer)
		if answer != "y" && answer != "Y" {
			fmt.Println("Cancelled.")
			return
		}
		if err := container.RegisterBinfmt(os.Stdout); err != nil {
			fail("Error: %v", err)
		}
	default:
		fail("Unknown container subcommand: %s", args[0])
	}
}

func cmdContainerShell() {
	projectDir := projectDir()
	sysroot := filepath.Join(projectDir, "build", build.Arch(), "shell", "sysroot")
	build.EnsureDir(sysroot)

	// Use a temp dir for src/destdir so the sandbox mounts are valid
	srcDir := filepath.Join(projectDir, "build", build.Arch(), "shell", "src")
	destDir := filepath.Join(projectDir, "build", build.Arch(), "shell", "destdir")
	build.EnsureDir(srcDir)
	build.EnsureDir(destDir)

	cfg := &build.SandboxConfig{
		Sandbox:    true,
		Shell:      "bash",
		SrcDir:     srcDir,
		DestDir:    destDir,
		Sysroot:    sysroot,
		ProjectDir: projectDir,
		Env: map[string]string{
			"PREFIX":          "/usr",
			"DESTDIR":         "/build/destdir",
			"NPROC":           build.NProc(),
			"ARCH":            build.Arch(),
			"HOME":            "/tmp",
			"PATH":            "/build/sysroot/usr/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
			"PKG_CONFIG_PATH": "/build/sysroot/usr/lib/pkgconfig:/usr/lib/pkgconfig",
			"CFLAGS":          "-I/build/sysroot/usr/include",
			"CPPFLAGS":        "-I/build/sysroot/usr/include",
			"LDFLAGS":         "-L/build/sysroot/usr/lib",
			"PYTHONPATH":      "/build/sysroot/usr/lib/python3.12/site-packages",
		},
	}

	bwrapCmd := build.BwrapShellCommand(cfg)
	mounts := []container.Mount{
		{Host: srcDir, Container: "/build/src"},
		{Host: destDir, Container: "/build/destdir"},
		{Host: sysroot, Container: "/build/sysroot", ReadOnly: true},
	}

	// Resolve container image from project
	proj := loadProject()

	if err := container.RunInContainer(container.ContainerRunConfig{
		Shell:       "bash",
		Image:       container.DefaultContainerImage(proj),
		Command:     bwrapCmd,
		ProjectDir:  projectDir,
		Mounts:      mounts,
		Interactive: true,
	}); err != nil {
		fail("Error: %v", err)
	}
}

func cmdInit(args []string) {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	machine := fs.String("machine", "", "default machine for the project")
	fs.Parse(args)

	if fs.NArg() < 1 {
		fail("Usage: %s init <project-dir> [--machine <name>]", os.Args[0])
	}

	if err := yoe.RunInit(fs.Arg(0), *machine); err != nil {
		fail("Error: %v", err)
	}
}

func cmdConfig(args []string) {
	if len(args) < 1 {
		fail("Usage: %s config <show|set> [...]", os.Args[0])
	}

	dir := projectDir()

	switch args[0] {
	case "show":
		proj, err := loadMachineSettings("")
		if err != nil {
			fail("Error: %v", err)
		}
		if err := yoe.ShowConfig(proj, dir, os.Stdout); err != nil {
			fail("Error: %v", err)
		}
	case "set":
		// local.star is yoe-generated and safe to rewrite, so the
		// per-developer settings that live there are settable from the
		// CLI. PROJECT.star is hand-authored Starlark and is not.
		if len(args) == 3 && args[1] == "parallel-builds" {
			n, err := strconv.Atoi(args[2])
			if err != nil || n < 1 {
				fail("config set parallel-builds: value must be an integer >= 1")
			}
			mutateOverrides(func(ov *yoestar.LocalOverrides) bool {
				ov.ParallelBuilds = n
				return true
			})
			fmt.Printf("parallel-builds = %d (saved to local.star)\n", n)
			return
		}
		if len(args) == 3 && args[1] == "qemu-memory" {
			mem := strings.TrimSpace(args[2])
			mutateOverrides(func(ov *yoestar.LocalOverrides) bool {
				ov.QEMUMemory = mem // empty clears it — the machine default reapplies
				return true
			})
			if mem == "" {
				fmt.Printf("qemu-memory cleared from local.star; the machine default applies\n")
			} else {
				fmt.Printf("qemu-memory = %s (saved to local.star)\n", mem)
			}
			return
		}
		if len(args) == 3 && args[1] == "serial-port" {
			// The mapping is per machine, so it needs the effective
			// machine (local.star override applied by the loader).
			machine := mustLoadMachineSettings().Defaults.Machine
			if machine == "" {
				fail("config set serial-port: no machine selected; set one in local.star or PROJECT.star defaults")
			}
			path := strings.TrimSpace(args[2])
			mutateOverrides(func(ov *yoestar.LocalOverrides) bool {
				if path == "" {
					delete(ov.SerialPorts, machine)
					return true
				}
				if ov.SerialPorts == nil {
					ov.SerialPorts = map[string]string{}
				}
				ov.SerialPorts[machine] = path
				return true
			})
			if path == "" {
				fmt.Printf("serial-port for %s cleared from local.star\n", machine)
			} else {
				fmt.Printf("serial-port for %s = %s (saved to local.star)\n", machine, path)
			}
			return
		}
		fail("config set: supported keys are 'parallel-builds <n>', 'qemu-memory <size>', and 'serial-port <path>'; edit PROJECT.star directly for project config")
	default:
		fail("Unknown config subcommand: %s", args[0])
	}
}

func cmdClean(args []string) {
	fs := flag.NewFlagSet("clean", flag.ExitOnError)
	all := fs.Bool("all", false, "remove all build artifacts")
	force := fs.Bool("force", false, "skip confirmation prompt")
	fs.BoolVar(force, "f", false, "skip confirmation prompt (shorthand)")
	fs.Parse(args)

	dir := os.Getenv("YOE_PROJECT")
	if dir == "" {
		dir = "."
	}

	// Named units are resolved against the project, so a qualified name
	// (alpine:busybox) cleans that distro's build and a bare name cleans
	// the one `yoe build` would write. Cleaning everything needs no
	// project, and so still works when the project does not load.
	var keys []yoestar.UnitKey
	if fs.NArg() > 0 {
		proj, _, _, err := loadProjectForTargets(dir)
		if err != nil {
			fail("Error: %v", err)
		}
		if keys, err = proj.ResolveTargets(fs.Args()); err != nil {
			fail("Error: %v", err)
		}
	}
	if err := yoe.RunClean(dir, *all, *force, keys); err != nil {
		fail("Error: %v", err)
	}
}

func loadProject() *yoestar.Project {
	return loadProjectWithMachine("")
}

// projectLoadOpts returns the LoadOptions every project load uses: the
// module-sync callback, the feed builtins, and whatever the global CLI flags
// say. The TUI needs these too, so reloads (after editing .star files or
// switching machines) behave the same as the initial load.
func projectLoadOpts() []yoestar.LoadOption {
	opts := []yoestar.LoadOption{
		yoestar.WithModuleSync(module.SyncIfNeeded),
		yoestar.WithShowShadows(globalShowShadows),
		// Relaxed while units-alpine's linux-firmware-* fan-out (~100
		// packages all providing `linux-firmware-any`) keeps tripping
		// the strict intra-module collision check. Tighten once that's
		// fixed upstream.
		yoestar.WithAllowDuplicateProvides(true),
		yoestar.WithBuiltin("alpine_feed", alpine.Builtin),
		yoestar.WithBuiltin("apt_feed", apt.Builtin),
	}
	if globalProjectFile != "" {
		opts = append(opts, yoestar.WithProjectFile(globalProjectFile))
	}
	return opts
}

// globalFlagArgs returns the global flags as argv tokens, suitable for
// prepending to a re-exec of the yoe binary so the child inherits the same
// load behavior as the parent (TUI re-execs `yoe run` for image launches).
func globalFlagArgs() []string {
	var args []string
	if globalProjectFile != "" {
		args = append(args, "--project", globalProjectFile)
	}
	if globalShowShadows {
		args = append(args, "--show-shadows")
	}
	return args
}

// loadMachineSettings loads only PROJECT.star and the machine definitions,
// with the same --machine > local.star > PROJECT.star precedence as a full
// load. The Project has no units or images; it is for commands that only
// need the board's settings and should not pay for evaluating images.
func loadMachineSettings(machineName string) (*yoestar.Project, error) {
	dir := os.Getenv("YOE_PROJECT")
	if dir == "" {
		dir = "."
	}
	if machineName == "" {
		machineName = readOverrides().Machine
	}
	opts := append(projectLoadOpts(), yoestar.WithMachinesOnly())
	if machineName != "" {
		opts = append(opts, yoestar.WithMachine(machineName))
	}
	return yoestar.LoadProject(dir, opts...)
}

// mustLoadMachineSettings is loadMachineSettings for commands that cannot
// run without a project.
func mustLoadMachineSettings() *yoestar.Project {
	proj, err := loadMachineSettings("")
	if err != nil {
		fail("Error: %v", err)
	}
	return proj
}

func loadProjectWithMachine(machineName string) *yoestar.Project {
	return loadProjectWithMachineDistro(machineName, "")
}

// loadProjectWithMachineDistro loads the project with an optional --machine
// and --distro override threaded into the loader so both take effect before
// Starlark evaluates units and images. The distro override in particular must
// be set pre-eval: image() resolves its distro_artifacts branch and
// rootfs/disk functions eagerly during evaluation, so patching the override
// onto the returned Project would leave the closure baked against the wrong
// distro.
func loadProjectWithMachineDistro(machineName, distroOverride string) *yoestar.Project {
	dir := os.Getenv("YOE_PROJECT")
	if dir == "" {
		dir = "."
	}
	// Precedence: --machine flag > local.star > PROJECT.star defaults.
	ov := readOverrides()
	if machineName == "" {
		machineName = ov.Machine
	}
	opts := projectLoadOpts()
	if machineName != "" {
		opts = append(opts, yoestar.WithMachine(machineName))
	}
	if distroOverride != "" {
		opts = append(opts, yoestar.WithDistroOverride(yoestar.Environment(distroOverride)))
	}
	proj, err := yoestar.LoadProject(dir, opts...)
	if err != nil {
		fail("Error: %v", err)
	}
	// LoadProject applies the local.star image override itself; the
	// check here is only to say so when the name has gone stale, which
	// the loader stays quiet about so a TUI reload never writes over
	// the screen.
	if ov.Image != "" && len(proj.Definitions(ov.Image)) == 0 {
		fmt.Fprintf(os.Stderr, "Warning: local.star image %q not found in project; ignoring\n", ov.Image)
	}
	return proj
}

// mutateOverrides loads local.star from the project root, hands it to
// edit, and writes it back if edit reports a change.
//
// The load-modify-write sequence was spelled out at every place the CLI
// persists a per-developer setting, and each spelled its own error
// handling: some warned, some exited, and the walk to the project root
// was repeated in all of them. Persisting a setting from a subdirectory
// has to reach the same local.star a build would.
//
// Failures are warnings on stderr, never fatal: the user is mid-command
// and the setting is a convenience, so the command carries on with the
// value it was given.
func mutateOverrides(edit func(*yoestar.LocalOverrides) bool) {
	root, err := yoestar.FindProjectRoot(projectDir())
	if err != nil {
		return
	}
	ov, _ := yoestar.LoadLocalOverrides(root)
	if !edit(&ov) {
		return
	}
	if err := yoestar.WriteLocalOverrides(root, ov); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: could not save to local.star: %v\n", err)
	}
}

// readOverrides returns the project's local.star settings, or the zero
// value when there is no project or no local.star. Callers treat unset
// fields as "no preference".
func readOverrides() yoestar.LocalOverrides {
	root, err := yoestar.FindProjectRoot(projectDir())
	if err != nil {
		return yoestar.LocalOverrides{}
	}
	ov, _ := yoestar.LoadLocalOverrides(root)
	return ov
}

// unitBuildDirForCWD resolves the build directory for a named unit in the
// current project, for CLI subcommands that navigate the build tree (e.g.
// `yoe log`, `yoe diagnose`). It mirrors how the TUI locates a unit's build
// dir so the CLI and TUI agree, resolving two things the build path also
// resolves:
//
//   - the effective distro (build/<distro>/), honoring the cascade
//     image.distro -> local.star default_distro_override -> defaults.distro;
//   - the unit's build scope (<name>.<scopeDir>), where arch-scoped units use
//     the arch and machine-scoped units — images, kernels — use the machine.
//
// Hardcoding the arch (the old behavior) never found a machine-scoped unit's
// log, and loading the project without projectLoadOpts() crashed with
// "undefined: alpine_feed" on any project whose modules declare a feed.
func unitBuildDirForCWD(dir, unitName string) (string, error) {
	t, err := resolveUnitForCWD(dir, unitName)
	if err != nil {
		return "", err
	}
	return t.buildDir, nil
}

// unitTarget is a unit named on the command line, resolved against the
// project: its key, the scope directory it builds in, and its build
// directory.
type unitTarget struct {
	proj     *yoestar.Project
	key      yoestar.UnitKey
	scopeDir string
	buildDir string
}

// resolveUnitForCWD loads the project in dir and resolves a command-line
// target against it. The target may be qualified ("alpine:busybox"); a
// bare name follows an image's own distro, or the project's effective
// distro for anything else. Every subcommand that acts on one unit's
// build directory resolves it here, so they all agree with `yoe build`
// about which directory a name means.
func resolveUnitForCWD(dir, target string) (unitTarget, error) {
	proj, arch, machine, err := loadProjectForTargets(dir)
	if err != nil {
		return unitTarget{}, err
	}
	key, buildDir, err := build.TargetBuildDir(proj, dir, arch, machine, target)
	if err != nil {
		return unitTarget{}, err
	}
	return unitTarget{
		proj:     proj,
		key:      key,
		scopeDir: build.KeyScopeDir(proj, key, arch, machine),
		buildDir: buildDir,
	}, nil
}

// loadProjectForTargets loads the project in dir the way `yoe build`
// does — honoring the developer's local.star machine and distro
// overrides — and returns it with the target arch and machine, which is
// what resolving a unit's build directory needs.
func loadProjectForTargets(dir string) (*yoestar.Project, string, string, error) {
	opts := projectLoadOpts()
	ov := readOverrides()
	machine := ov.Machine
	if machine != "" {
		opts = append(opts, yoestar.WithMachine(machine))
	}
	proj, err := yoestar.LoadProject(dir, opts...)
	if err != nil {
		return nil, "", "", fmt.Errorf("loading project to resolve distro: %w", err)
	}
	if ov.DefaultEnvironmentOverride != "" {
		proj.DefaultEnvironmentOverride = ov.DefaultEnvironmentOverride
	}
	if machine == "" {
		machine = proj.Defaults.Machine
	}
	arch, err := resolveTargetArch(proj, machine)
	if err != nil {
		return nil, "", "", err
	}
	return proj, arch, machine, nil
}

func defaultArch(proj *yoestar.Project) string {
	if m, ok := proj.Machines[proj.Defaults.Machine]; ok {
		return m.Arch
	}
	// Fallback: pick the first machine's arch
	for _, m := range proj.Machines {
		return m.Arch
	}
	return "unknown"
}

func cmdDesc(args []string) {
	if len(args) < 1 {
		fail("Usage: %s desc <unit>", os.Args[0])
	}
	proj := loadProject()
	arch := defaultArch(proj)
	key, err := proj.ResolveTarget(args[0])
	if err != nil {
		fail("Error: %v", err)
	}
	dir := projectDir()
	machine := proj.Defaults.Machine
	if err := resolve.Describe(os.Stdout, proj, key, resolve.DescribeOptions{
		Arch:      arch,
		Machine:   machine,
		SrcInputs: build.SrcInputsFn(dir, arch, machine),
	}); err != nil {
		fail("Error: %v", err)
	}
}

func cmdRefs(args []string) {
	fs := flag.NewFlagSet("refs", flag.ExitOnError)
	direct := fs.Bool("direct", false, "show only direct dependents")
	fs.Parse(args)

	if fs.NArg() < 1 {
		fail("Usage: %s refs <unit> [--direct]", os.Args[0])
	}

	proj := loadProject()
	key, err := proj.ResolveTarget(fs.Arg(0))
	if err != nil {
		fail("Error: %v", err)
	}
	if err := resolve.Refs(os.Stdout, proj, key, *direct); err != nil {
		fail("Error: %v", err)
	}
}

func cmdGraph(args []string) {
	fs := flag.NewFlagSet("graph", flag.ExitOnError)
	format := fs.String("format", "text", "output format (text, dot)")
	fs.Parse(args)

	proj := loadProject()
	env, err := proj.EffectiveEnvironment()
	if err != nil {
		fail("Error: resolving effective distro: %v", err)
	}
	var filter *yoestar.UnitKey
	if fs.NArg() > 0 {
		key, err := proj.ResolveTarget(fs.Arg(0))
		if err != nil {
			fail("Error: %v", err)
		}
		filter = &key
	}
	if err := resolve.Graph(os.Stdout, proj, env, *format, filter); err != nil {
		fail("Error: %v", err)
	}
}

func cmdDev(args []string) {
	if len(args) < 1 {
		fail("Usage: %s dev <extract|diff|status> [unit]", os.Args[0])
	}

	dir := os.Getenv("YOE_PROJECT")
	if dir == "" {
		dir = "."
	}

	switch args[0] {
	case "extract":
		if len(args) < 2 {
			fail("Usage: %s dev extract <unit>", os.Args[0])
		}
		t, err := resolveUnitForCWD(dir, args[1])
		if err != nil {
			fail("Error: %v", err)
		}
		if err := yoe.DevExtract(t.proj, dir, t.scopeDir, t.key, os.Stdout); err != nil {
			fail("Error: %v", err)
		}
	case "diff":
		if len(args) < 2 {
			fail("Usage: %s dev diff <unit>", os.Args[0])
		}
		t, err := resolveUnitForCWD(dir, args[1])
		if err != nil {
			fail("Error: %v", err)
		}
		if err := yoe.DevDiff(dir, t.scopeDir, t.key, os.Stdout); err != nil {
			fail("Error: %v", err)
		}
	case "status":
		if err := yoe.DevStatus(dir, os.Stdout); err != nil {
			fail("Error: %v", err)
		}
	default:
		fail("Unknown dev subcommand: %s", args[0])
	}
}

func cmdLog(args []string) {
	fs := flag.NewFlagSet("log", flag.ExitOnError)
	edit := fs.Bool("e", false, "open log in editor")
	fs.Parse(args)

	dir := projectDir()
	unitName := fs.Arg(0)
	var logPath string

	if unitName != "" {
		buildDir, derr := unitBuildDirForCWD(dir, unitName)
		if derr != nil {
			fail("Error: %v", derr)
		}
		logPath = filepath.Join(buildDir, "build.log")
	} else {
		logPath = findLatestBuildLog(dir)
	}

	if logPath == "" {
		fail("No build logs found")
	}

	if *edit {
		editor := os.Getenv("EDITOR")
		if editor == "" {
			editor = "vi"
		}
		cmd := exec.Command(editor, logPath)
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			fail("Error: %v", err)
		}
		return
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		fail("Error: %v", err)
	}
	os.Stdout.Write(data)
}

func cmdDiagnose(args []string) {
	dir := projectDir()
	unitName := ""
	if len(args) > 0 {
		unitName = args[0]
	}

	var logPath string
	if unitName != "" {
		buildDir, derr := unitBuildDirForCWD(dir, unitName)
		if derr != nil {
			fail("Error: %v", derr)
		}
		logPath = filepath.Join(buildDir, "build.log")
	} else {
		logPath = findLatestBuildLog(dir)
	}

	if logPath == "" {
		fail("No build logs found")
	}

	if _, err := os.Stat(logPath); err != nil {
		fail("Build log not found: %s", logPath)
	}

	claudePath, err := exec.LookPath("claude")
	if err != nil {
		fail("Error: claude not found in PATH")
	}

	prompt := fmt.Sprintf("diagnose %s", logPath)
	cmd := exec.Command(claudePath, prompt)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		os.Exit(1)
	}
}

// cmdSkills materializes yoe's embedded Claude Code skills into a project's
// own .claude/skills directory. yoe ships skills baked into the binary rather
// than via the Claude plugin marketplace so users get editable copies they
// own; `install` adds them without clobbering local edits, `update` refreshes
// the yoe-managed ones to this binary's versions.
func cmdSkills(args []string) {
	if len(args) < 1 {
		printSkillsUsage()
		os.Exit(1)
	}

	// Install at the project root when we're inside a project (where the
	// developer opens Claude); fall back to the working directory otherwise.
	root := projectDir()
	if r, err := yoestar.FindProjectRoot(root); err == nil {
		root = r
	}

	switch args[0] {
	case "install":
		fs := flag.NewFlagSet("skills install", flag.ExitOnError)
		force := fs.Bool("force", false, "overwrite skill directories that already exist")
		fs.Parse(args[1:])
		if err := skills.Install(root, *force, os.Stdout); err != nil {
			fail("Error: %v", err)
		}
	case "update":
		if err := skills.Install(root, true, os.Stdout); err != nil {
			fail("Error: %v", err)
		}
	case "list":
		names, err := skills.Names()
		if err != nil {
			fail("Error: %v", err)
		}
		for _, n := range names {
			fmt.Println(n)
		}
	default:
		fmt.Fprintf(os.Stderr, "Unknown skills subcommand: %s\n", args[0])
		printSkillsUsage()
		os.Exit(1)
	}
}

func printSkillsUsage() {
	fmt.Fprintf(os.Stderr, "Usage: %s skills <install|update|list>\n\n", os.Args[0])
	fmt.Fprintf(os.Stderr, "  install [--force]  Copy yoe's skills into .claude/skills (skips existing\n")
	fmt.Fprintf(os.Stderr, "                     skills unless --force; preserves your local edits)\n")
	fmt.Fprintf(os.Stderr, "  update             Refresh yoe-managed skills to this binary's versions\n")
	fmt.Fprintf(os.Stderr, "  list               List the skills embedded in this binary\n")
}

func findLatestBuildLog(projectDir string) string {
	archDir := filepath.Join(projectDir, "build", build.Arch())
	entries, err := os.ReadDir(archDir)
	if err != nil {
		return ""
	}

	type logEntry struct {
		path    string
		modTime int64
	}
	var logs []logEntry

	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(archDir, e.Name(), "build.log")
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		logs = append(logs, logEntry{p, info.ModTime().UnixNano()})
	}

	if len(logs) == 0 {
		return ""
	}

	sort.Slice(logs, func(i, j int) bool {
		return logs[i].modTime > logs[j].modTime
	})
	return logs[0].path
}

func cmdUpdate() {
	if err := yoe.Update(version); err != nil {
		fail("Update failed: %v", err)
	}
}

func cmdTUI(_ []string) {
	proj := loadProject()
	cfg := tui.Config{
		LoadOpts:       projectLoadOpts(),
		GlobalFlagArgs: globalFlagArgs(),
	}
	if err := tui.Run(proj, projectDir(), cfg); err != nil {
		fail("Error: %v", err)
	}
}

func cmdFlash(args []string) {
	if len(args) > 0 && args[0] == "list" {
		cmdFlashList(args[1:])
		return
	}

	fs := flag.NewFlagSet("flash", flag.ExitOnError)
	machineName := fs.String("machine", "", "target machine")
	dryRun := fs.Bool("dry-run", false, "show what would be flashed without writing")
	assumeYes := fs.Bool("yes", false, "skip confirmation prompt")
	fs.Parse(args)

	if fs.NArg() < 1 {
		fmt.Fprintf(os.Stderr, "Usage: %s flash <image-unit> <device> [--machine <name>] [--yes] [--dry-run]\n", os.Args[0])
		fail("       %s flash list", os.Args[0])
	}

	unitName := fs.Arg(0)
	devicePath := fs.Arg(1)

	if devicePath == "" && !*dryRun {
		fail("Usage: %s flash <image-unit> <device>", os.Args[0])
	}

	proj := loadProjectWithMachine(*machineName)
	if err := device.Flash(proj, unitName, devicePath, projectDir(), *dryRun, *assumeYes, os.Stdout); err != nil {
		fail("Error: %v", err)
	}
}

func cmdFlashList(_ []string) {
	cands, err := device.ListCandidates()
	if err != nil {
		fail("Error: %v", err)
	}
	if len(cands) == 0 {
		fmt.Println("No removable devices detected.")
		return
	}
	fmt.Printf("%-14s %8s  %-4s %-10s %s\n", "DEVICE", "SIZE", "BUS", "VENDOR", "MODEL")
	for _, c := range cands {
		fmt.Printf("%-14s %8s  %-4s %-10s %s\n",
			c.Path, device.FormatSize(c.Size), c.Bus, c.Vendor, c.Model)
	}
}

func cmdRun(args []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	machineName := fs.String("machine", "", "target machine")
	distroName := fs.String("distro", "", "target distro for this run (overrides local.star/defaults; useful when an image name exists in multiple distros)")
	memory := fs.String("memory", "", "RAM size, e.g. 8G (overrides the machine's qemu memory; saved to local.star)")
	display := fs.Bool("display", false, "enable graphical display")
	daemon := fs.Bool("daemon", false, "run in background")
	bootTest := fs.Bool("boot-test", false, "boot headless, wait for the login prompt, SSH in and run a health check, then power off; exits non-zero on any failure")
	bootTimeout := fs.Duration("timeout", 0, "boot-test timeout (e.g. 90s, 5m); 0 uses the default")
	// 8G default gives grow-rootfs ~6 GiB of slack past the 2 GiB
	// partition to expand into — enough to exercise the grow path and
	// hold the Docker image cache during on-target work. Pass an empty
	// string to disable and run against disk.img directly.
	diskSize := fs.String("disk-size", "8G", "grow QEMU disk image to this size for the run (empty to disable)")
	keepDisk := fs.Bool("keep-disk", false, "reuse the existing run disk even if the image was rebuilt, so a newer build can be installed on it as an update")
	var usbDrives stringSlice
	fs.Var(&usbDrives, "usb", "attach a raw disk image as a USB drive (repeatable); yoe-init installs an update bundle it finds there")
	var ports stringSlice
	fs.Var(&ports, "port", "host:guest port forwarding (repeatable); a matching guest port replaces the machine's default forward")
	// Go's flag package stops parsing at the first non-flag argument, so
	// `yoe run base-image --port ...` would silently drop every flag after
	// the image name. Re-parse the tail after each positional so flags and
	// the image name may appear in any order.
	fs.Parse(args)
	var positional []string
	for rest := fs.Args(); len(rest) > 0; rest = fs.Args() {
		positional = append(positional, rest[0])
		fs.Parse(rest[1:])
	}

	// Whether --display was set on the command line (vs. left at its default
	// false). Distinguishes "user asked for no display" from "user didn't
	// say" so the local.star tri-state can take over in the latter case.
	displaySet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "display" {
			displaySet = true
		}
	})

	opts := device.QEMUOptions{
		Ports:           ports,
		Display:         *display,
		Daemon:          *daemon,
		DiskSize:        *diskSize,
		BootTest:        *bootTest,
		BootTestTimeout: *bootTimeout,
		USBDrives:       usbDrives,
		KeepDisk:        *keepDisk,
	}

	// QEMU memory precedence: --memory flag > local.star qemu_memory >
	// the machine's own qemu memory (resolved in device.RunQEMU when
	// opts.Memory is empty). A --memory value is persisted so subsequent
	// runs (and the TUI) reuse it without re-passing the flag.
	//
	// QEMU display precedence: --display flag > local.star qemu_display
	// > false. Only --display on the command line writes to local.star;
	// the TUI is the editor for the persisted preference.
	//
	// QEMU ports: local.star qemu_ports are appended to the CLI --port
	// list before the run-side merge with the machine's declared forwards.
	// The CLI list comes last so a one-off --port still beats a saved
	// override for the same guest port.
	ov := readOverrides()
	opts.Memory = ov.QEMUMemory
	if !displaySet {
		opts.Display = ov.QEMUDisplay == "on"
	}
	if len(ov.QEMUPorts) > 0 {
		opts.Ports = append(append([]string(nil), ov.QEMUPorts...), opts.Ports...)
	}
	if *memory != "" {
		opts.Memory = *memory
		mutateOverrides(func(ov *yoestar.LocalOverrides) bool {
			if ov.QEMUMemory == *memory {
				return false
			}
			ov.QEMUMemory = *memory
			return true
		})
	}

	// Apply the distro override the same way `yoe build --distro` does, so a
	// run targets the matching distro's built image when an image name (e.g.
	// dev-image) exists in more than one distro. Sits at the local.star
	// override level in the cascade. Threaded into the loader so image()
	// resolves its distro_artifacts branch against the requested distro
	// during evaluation rather than against a stale local.star override.
	proj := loadProjectWithMachineDistro(*machineName, *distroName)
	unitName := ""
	if len(positional) > 0 {
		unitName = positional[0]
	}
	if unitName == "" {
		unitName = proj.Defaults.Image
	}
	if unitName == "" {
		fail("Usage: %s run <image-unit> [--machine <name>]", os.Args[0])
	}

	if err := device.RunQEMU(proj, unitName, *machineName, projectDir(), opts, os.Stdout); err != nil {
		fail("Error: %v", err)
	}
}

func cmdRepo(args []string) {
	if len(args) < 1 {
		fail("Usage: %s repo <list|info|remove|clean> [args...]", os.Args[0])
	}

	proj := loadProject()
	// `yoe repo list/info/remove/clean` operates on the per-distro
	// subtree at repo/<project>/<distro>/. Use the project's
	// effective distro; cross-distro queries would walk each distro
	// subtree separately.
	distro, err := proj.EffectiveEnvironment()
	if err != nil {
		fail("Error: %v", err)
	}
	repoDir := repo.RepoDistroDir(proj, projectDir(), distro)

	switch args[0] {
	case "list":
		if err := repo.List(repoDir, os.Stdout); err != nil {
			fail("Error: %v", err)
		}
	case "info":
		if len(args) < 2 {
			fail("Usage: %s repo info <package>", os.Args[0])
		}
		if err := repo.Info(repoDir, args[1], os.Stdout); err != nil {
			fail("Error: %v", err)
		}
	case "remove":
		if len(args) < 2 {
			fail("Usage: %s repo remove <package>", os.Args[0])
		}
		// Load the project's signing key so the regenerated APKINDEX stays
		// signed. Failure here is fatal — an unsigned index would silently
		// break apk add against this repo.
		signer, err := artifact.LoadOrGenerateSigner(proj.Name, proj.SigningKey)
		if err != nil {
			fail("Error: loading signing key: %v", err)
		}
		if err := repo.Remove(repoDir, args[1], signer, os.Stdout); err != nil {
			fail("Error: %v", err)
		}
	case "clean":
		// Drops .apk files no current unit produces, then re-signs the
		// regenerated APKINDEX. Same signer concern as `remove`.
		signer, err := artifact.LoadOrGenerateSigner(proj.Name, proj.SigningKey)
		if err != nil {
			fail("Error: loading signing key: %v", err)
		}
		// Clean every distro's subtree, not only the effective distro's:
		// the keep set spans all of the project's units, and a unit
		// removed from the project leaves stale packages in each distro
		// it was built for.
		keep, err := repo.KeepSet(proj)
		if err != nil {
			fail("Error: %v", err)
		}
		distroDirs, err := repo.ArchDirs(repo.RepoDir(proj, projectDir()))
		if err != nil {
			fail("Error: %v", err)
		}
		for _, d := range distroDirs {
			fmt.Printf("== %s\n", d)
			if err := repo.Clean(keep, repo.RepoDistroDir(proj, projectDir(), yoestar.Environment(d)), signer, os.Stdout); err != nil {
				fail("Error: %v", err)
			}
		}
	default:
		fail("Unknown repo subcommand: %s", args[0])
	}
}

func cmdSource(args []string) {
	if len(args) < 1 {
		fail("Usage: %s source <fetch|list|verify|clean> [units...]", os.Args[0])
	}

	switch args[0] {
	case "fetch":
		if err := source.FetchAll(loadProject(), args[1:], os.Stdout); err != nil {
			fail("Error: %v", err)
		}
	case "list":
		if err := source.ListSources(loadProject(), os.Stdout); err != nil {
			fail("Error: %v", err)
		}
	case "verify":
		if err := source.VerifyAll(loadProject(), os.Stdout); err != nil {
			fail("Error: %v", err)
		}
	case "clean":
		if err := source.CleanSources(os.Stdout); err != nil {
			fail("Error: %v", err)
		}
	default:
		fail("Unknown source subcommand: %s", args[0])
	}
}

// tryCustomCommand checks for a custom command in commands/*.star and runs it.
// Returns true if the command was found and executed.
func tryCustomCommand(command string, args []string) bool {
	dir := os.Getenv("YOE_PROJECT")
	if dir == "" {
		dir = "."
	}

	cmds, engines, err := yoestar.LoadCommands(dir)
	if err != nil {
		// No commands directory or eval error — not a custom command
		return false
	}

	cmd, ok := cmds[command]
	if !ok {
		return false
	}

	eng := engines[command]
	if err := yoestar.RunCommand(eng, cmd, args, dir); err != nil {
		fail("Error: %v", err)
	}
	return true
}
