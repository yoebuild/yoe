package source

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// FetchAll downloads sources for all units (or specific ones).
func FetchAll(proj *yoestar.Project, unitNames []string, w io.Writer) error {
	units, err := filterUnits(proj, unitNames)
	if err != nil {
		return err
	}
	for _, unit := range units {
		if unit.Source == "" {
			continue
		}
		if _, err := Fetch(unit, proj.SourceMirrors, w); err != nil {
			return fmt.Errorf("fetching %s: %w", unit.Name, err)
		}
	}

	return nil
}

// ListSources shows cached sources and their status.
func ListSources(proj *yoestar.Project, w io.Writer) error {
	cacheDir, err := CacheDir()
	if err != nil {
		return err
	}

	// Dedup by name across modules: a unit registered for multiple
	// distros shares its source URL, so reporting it once is right.
	seen := map[string]bool{}
	fmt.Fprintf(w, "%-20s %-10s %s\n", "Unit", "Status", "Source")
	for name, unit := range proj.AllUnits() {
		if unit.Source == "" || seen[name] {
			continue
		}
		seen[name] = true

		status := "missing"
		if isCached(cacheDir, unit) {
			status = "cached"
		}

		src := unit.Source
		if len(src) > 60 {
			src = src[:57] + "..."
		}
		fmt.Fprintf(w, "%-20s %-10s %s\n", unit.Name, status, src)
	}

	return nil
}

// VerifyAll checks SHA256 of cached sources.
func VerifyAll(proj *yoestar.Project, w io.Writer) error {
	allOk := true
	seen := map[string]bool{}
	for name, unit := range proj.AllUnits() {
		if unit.Source == "" || unit.SHA256 == "" || seen[name] {
			continue
		}
		seen[name] = true
		if err := Verify(unit); err != nil {
			fmt.Fprintf(w, "FAIL  %s: %v\n", unit.Name, err)
			allOk = false
		} else {
			fmt.Fprintf(w, "OK    %s\n", unit.Name)
		}
	}

	if !allOk {
		return fmt.Errorf("some sources failed verification")
	}
	return nil
}

// CleanSources removes cached sources.
func CleanSources(w io.Writer) error {
	cacheDir, err := CacheDir()
	if err != nil {
		return err
	}

	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Fprintln(w, "No cached sources")
			return nil
		}
		return err
	}

	count := 0
	for _, e := range entries {
		path := filepath.Join(cacheDir, e.Name())
		os.RemoveAll(path)
		// Lockfiles sit alongside the entries they guard; removing them
		// is right, counting them as sources is not.
		if !strings.HasSuffix(e.Name(), ".lock") {
			count++
		}
	}

	fmt.Fprintf(w, "Removed %d cached source(s)\n", count)
	return nil
}

// filterUnits returns the units a source command applies to: every unit
// when no names are given, and otherwise the units the names resolve to.
// A name is resolved like a build target, so "alpine:busybox" selects
// the Alpine definition, and a name with no unit is an error.
func filterUnits(proj *yoestar.Project, names []string) ([]*yoestar.Unit, error) {
	// With no filter, dedup by name so the result mirrors the project's
	// catalog of distinct unit names.
	if len(names) == 0 {
		seen := map[string]bool{}
		var result []*yoestar.Unit
		for name, r := range proj.AllUnits() {
			if seen[name] {
				continue
			}
			seen[name] = true
			result = append(result, r)
		}
		return result, nil
	}

	keys, err := proj.ResolveTargets(names)
	if err != nil {
		return nil, err
	}
	result := make([]*yoestar.Unit, 0, len(keys))
	for _, key := range keys {
		result = append(result, proj.LookupUnit(key.Environment, key.Name))
	}
	return result, nil
}

func isCached(cacheDir string, unit *yoestar.Unit) bool {
	urlHash := fmt.Sprintf("%x", sha256.Sum256([]byte(unit.Source)))
	if IsGitURL(unit.Source) {
		_, err := os.Stat(filepath.Join(cacheDir, urlHash+".git"))
		return err == nil
	}
	ext := guessExt(unit.Source)
	_, err := os.Stat(filepath.Join(cacheDir, urlHash+ext))
	return err == nil
}
