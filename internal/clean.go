package internal

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/yoebuild/yoe/internal/container"
	"github.com/yoebuild/yoe/internal/resolve"
	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// RunClean removes build output. With units it removes each named
// unit's build directories; otherwise it removes the whole build tree,
// and the package repository too when all is set.
//
// A unit is named by key, so `yoe clean alpine:busybox` removes the
// Alpine build of busybox and leaves a Debian build of the same name in
// place. Within the named distro every scope goes: a unit can have been
// built for more than one arch or machine.
func RunClean(projectDir string, all bool, force bool, units []yoestar.UnitKey) error {
	buildDir := filepath.Join(projectDir, "build")

	if len(units) > 0 {
		qualified := spansEnvironments(units)
		for _, key := range units {
			matches, err := UnitBuildDirs(projectDir, key)
			if err != nil {
				return err
			}
			for _, dir := range matches {
				if err := container.RemoveDir(context.Background(), dir, projectDir, ""); err != nil {
					return fmt.Errorf("removing %s: %w", dir, err)
				}
			}
			label := resolve.LabelFor(key, qualified)
			if len(matches) == 0 {
				fmt.Printf("Cleaned %s (no on-disk build dirs)\n", label)
			} else {
				fmt.Printf("Cleaned %s (%d build dirs)\n", label, len(matches))
			}
		}
		return nil
	}

	if all {
		if !force {
			fmt.Print("Remove all build artifacts and packages? [y/N] ")
			if !confirmYes() {
				fmt.Println("Aborted")
				return nil
			}
		}
		dirs := []string{buildDir, filepath.Join(projectDir, "repo")}
		for _, dir := range dirs {
			if err := container.RemoveDir(context.Background(), dir, projectDir, ""); err != nil {
				return fmt.Errorf("removing %s: %w", dir, err)
			}
		}
		fmt.Println("Cleaned all build artifacts, packages, and sources")
	} else {
		if !force {
			fmt.Print("Remove all build intermediates? [y/N] ")
			if !confirmYes() {
				fmt.Println("Aborted")
				return nil
			}
		}
		if err := container.RemoveDir(context.Background(), buildDir, projectDir, ""); err != nil {
			return fmt.Errorf("removing %s: %w", buildDir, err)
		}
		fmt.Println("Cleaned build intermediates (packages preserved)")
	}

	return nil
}

func confirmYes() bool {
	scanner := bufio.NewScanner(os.Stdin)
	if !scanner.Scan() {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(scanner.Text()), "y")
}

// UnitBuildDirs returns the build directories on disk for key: one per
// scope the unit has been built in, all under the key's distro.
func UnitBuildDirs(projectDir string, key yoestar.UnitKey) ([]string, error) {
	if !key.Environment.Decided() {
		return nil, fmt.Errorf("unit %q has no distro to look for build directories in", key.Name)
	}
	matches, err := filepath.Glob(filepath.Join(projectDir, "build", string(key.Environment), key.Name+".*"))
	if err != nil {
		return nil, fmt.Errorf("globbing %s: %w", key, err)
	}
	return matches, nil
}

// spansEnvironments reports whether keys cover more than one distro, in
// which case output names each unit with its distro.
func spansEnvironments(keys []yoestar.UnitKey) bool {
	for _, k := range keys {
		if k.Environment != keys[0].Environment {
			return true
		}
	}
	return false
}
