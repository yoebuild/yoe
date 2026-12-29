package repo

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/yoebuild/yoe/internal/arch"
	"github.com/yoebuild/yoe/internal/artifact"
	"github.com/yoebuild/yoe/internal/fsutil"
	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// RepoDir returns the local package repository path for a project.
// Repos are scoped per project: repo/<project-name>/. This is the
// project-wide base that the feed server serves under /<project>/;
// per-distro emitters and consumers should use RepoDistroDir instead.
// This prevents stale packages from one project contaminating another's APKINDEX.
func RepoDir(proj *yoestar.Project, projectDir string) string {
	if proj != nil && proj.Name != "" {
		return filepath.Join(projectDir, "repo", proj.Name)
	}
	return filepath.Join(projectDir, "repo")
}

// RepoDistroDir returns the per-distro subtree under a project's repo:
// repo/<project>/<distro>/. APK emitters publish per-arch APKINDEX
// trees under repo/<project>/alpine/<arch>/; Debian emitters publish
// dists/<suite>/InRelease + pool/... under repo/<project>/debian/.
// Splitting at the distro level lets a single project hold both kinds
// of feed without name collisions and lets device-side apk + apt
// reference unambiguous URLs (e.g. /<proj>/alpine/<arch>,
// /<proj>/debian).
//
// An empty distro is a programmer error and panics — every emitter
// and image-assembly consumer knows which backend it's targeting.
func RepoDistroDir(proj *yoestar.Project, projectDir string, distro yoestar.Environment) string {
	if distro == "" {
		panic("RepoDistroDir: distro must not be empty (R14)")
	}
	return filepath.Join(RepoDir(proj, projectDir), string(distro))
}

// Publish copies an .apk file into the per-arch subdirectory of the local
// repository. The on-disk layout matches Alpine's convention so
// `apk add -X <repoDir>` Just Works once the index has been generated:
//
//	<repoDir>/<archDir>/<pkg>-<ver>-r<N>.apk
//	<repoDir>/<archDir>/APKINDEX.tar.gz
//	<repoDir>/keys/<keyname>.rsa.pub  (when signer is non-nil)
//
// archDir is the package's arch ("x86_64", "aarch64", ...) or the literal
// "noarch" for portable packages. The public key sits in <repoDir>/keys/
// so apk add can verify the repo via `--keys-dir <repoDir>/keys` without
// any further configuration.
//
// Publishing does not write APKINDEX.tar.gz: the caller regenerates the
// index once every package it intends to publish has landed. Doing it here
// would be both O(units²) and unsafe, since every per-arch index folds in
// the shared noarch tree and two workers regenerating at once can drop each
// other's entries.
//
// Parallel unit builds each finish here. The repo's lock keeps the copy
// from racing another publish or an index regeneration of the same repo
// (see repoState).
func Publish(apkPath, repoDir, archDir string, signer *artifact.Signer) error {
	state := stateFor(repoDir)
	state.mu.Lock()
	defer state.mu.Unlock()

	archPath := filepath.Join(repoDir, archDir)
	if err := os.MkdirAll(archPath, 0755); err != nil {
		return err
	}

	name := filepath.Base(apkPath)
	dst := filepath.Join(archPath, name)

	// Atomic: index generation and any concurrent `apk add` walk this
	// same directory, and a half-written .apk there reads as a corrupt
	// package rather than a missing one.
	if err := fsutil.CopyFileAtomic(apkPath, dst, 0644); err != nil {
		return fmt.Errorf("publishing %s: %w", name, err)
	}
	state.published++

	if signer != nil {
		if err := WritePublicKey(repoDir, signer); err != nil {
			return fmt.Errorf("publishing public key: %w", err)
		}
	}
	return nil
}

// GenerateAllIndexes regenerates the APKINDEX for every arch subdirectory of
// repoDir. Callers run it once after a batch of Publish calls and again
// before anything consumes the repo (image assembly, a feed server), so the
// on-disk index always matches what is actually in the tree.
//
// Every per-arch index includes the shared noarch packages, so a single
// noarch publish invalidates all of them — regenerating the whole set is the
// only correct response, and at one pass per build it costs far less than
// the per-publish regeneration it replaces.
//
// The repo's lock is held throughout, so the scan sees a tree no publish
// is changing and two regenerations never write the same index at once.
func GenerateAllIndexes(repoDir string, signer *artifact.Signer) error {
	state := stateFor(repoDir)
	state.mu.Lock()
	defer state.mu.Unlock()

	archDirs, err := ArchDirs(repoDir)
	if err != nil {
		return err
	}
	for _, ad := range archDirs {
		if ad == "keys" {
			continue
		}
		if err := GenerateIndex(filepath.Join(repoDir, ad), signer); err != nil {
			return fmt.Errorf("regenerating %s APKINDEX: %w", ad, err)
		}
	}
	state.indexed = state.published
	return nil
}

// WritePublicKey drops the project's public key into <repoDir>/keys/ so
// image-time apk add can find it via --keys-dir, and so anyone consuming
// the repo can install signature verification with a single file copy.
func WritePublicKey(repoDir string, signer *artifact.Signer) error {
	keysDir := filepath.Join(repoDir, "keys")
	if err := os.MkdirAll(keysDir, 0755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(keysDir, signer.KeyName), signer.PubPEM, 0644)
}

// KeysDir returns the directory under repoDir that holds published public
// keys. apk's --keys-dir flag points at this path during image assembly.
func KeysDir(repoDir string) string {
	return filepath.Join(repoDir, "keys")
}

// ArchDirs returns the per-arch subdirectories that hold .apk files in repoDir.
// Useful for callers that need to walk every arch's contents (list, info,
// remove, and the image-rootfs assembler that searches multiple arch dirs).
func ArchDirs(repoDir string) ([]string, error) {
	entries, err := os.ReadDir(repoDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

// List prints all packages in the local repository, grouped by arch.
func List(repoDir string, w io.Writer) error {
	archDirs, err := ArchDirs(repoDir)
	if err != nil {
		return err
	}
	if len(archDirs) == 0 {
		fmt.Fprintln(w, "No packages in repository")
		return nil
	}

	fmt.Fprintf(w, "Repository: %s\n", repoDir)
	total := 0
	for _, ad := range archDirs {
		archPath := filepath.Join(repoDir, ad)
		entries, err := os.ReadDir(archPath)
		if err != nil {
			return err
		}
		var apks []string
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".apk") {
				apks = append(apks, e.Name())
			}
		}
		if len(apks) == 0 {
			continue
		}
		sort.Strings(apks)
		fmt.Fprintf(w, "\n[%s]\n", ad)
		for _, name := range apks {
			info, _ := os.Stat(filepath.Join(archPath, name))
			size := ""
			if info != nil {
				size = formatSize(info.Size())
			}
			fmt.Fprintf(w, "  %-40s %s\n", name, size)
		}
		total += len(apks)
	}
	if total == 0 {
		fmt.Fprintln(w, "No packages in repository")
		return nil
	}
	fmt.Fprintf(w, "\n%d package(s)\n", total)
	return nil
}

// Info shows details about the first matching package across every arch
// subdirectory in the repository.
func Info(repoDir, pkgName string, w io.Writer) error {
	archDirs, err := ArchDirs(repoDir)
	if err != nil {
		return err
	}

	for _, ad := range archDirs {
		archPath := filepath.Join(repoDir, ad)
		entries, err := os.ReadDir(archPath)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), pkgName) && strings.HasSuffix(e.Name(), ".apk") {
				apkPath := filepath.Join(archPath, e.Name())
				hash, err := artifact.APKHash(apkPath)
				if err != nil {
					return err
				}
				info, _ := os.Stat(apkPath)
				fmt.Fprintf(w, "Package:  %s\n", e.Name())
				fmt.Fprintf(w, "Arch:     %s\n", ad)
				fmt.Fprintf(w, "SHA256:   %s\n", hash)
				if info != nil {
					fmt.Fprintf(w, "Size:     %s\n", formatSize(info.Size()))
				}
				return nil
			}
		}
	}
	return fmt.Errorf("package %q not found in repository", pkgName)
}

// KeepSet returns the file names of every package the project can
// currently produce: each feed package's upstream file name, and for a
// source unit `<name>-<version>-r<release>.apk` (Alpine) or
// `<name>_<version>_<debarch>.deb` (apt pool). Clean removes anything not in it.
//
// Feed units are materialized lazily during builds, so AllUnits alone
// holds only the ones some build has resolved. Every feed module's full
// catalog is walked here as well; otherwise a current feed package that
// this process has not looked up would be treated as stale. AllUnits
// iterates UnitsByModule directly, so cross-module same-name variants
// (alpine.main and debian.main both defining libssl3) each contribute
// their own file name.
func KeepSet(proj *yoestar.Project) (map[string]struct{}, error) {
	if proj == nil {
		return nil, fmt.Errorf("KeepSet requires a loaded project")
	}
	debArches := []string{"all", "noarch"}
	for _, a := range arch.Supported() {
		debArches = append(debArches, arch.Deb(a))
	}
	keep := map[string]struct{}{}
	add := func(u *yoestar.Unit) {
		// A feed package is published under its upstream file name and
		// nothing else. Synthesizing source-unit names for it would let a
		// removed source unit's leftover survive whenever its version
		// matches another distro's feed (Alpine's less 710 keeping a
		// yoe-built less_710_amd64.deb in the Debian pool).
		if u.PassthroughAPK != "" || u.PassthroughDeb != "" {
			if u.PassthroughAPK != "" {
				keep[filepath.Base(u.PassthroughAPK)] = struct{}{}
			}
			if u.PassthroughDeb != "" {
				// The unit carries one architecture's upstream file
				// name; the pool holds the same package for each
				// architecture the project builds.
				base := filepath.Base(u.PassthroughDeb)
				keep[base] = struct{}{}
				for _, from := range debArches {
					stem, ok := strings.CutSuffix(base, "_"+from+".deb")
					if !ok {
						continue
					}
					for _, to := range debArches {
						keep[stem+"_"+to+".deb"] = struct{}{}
					}
				}
			}
			return
		}
		if u.Version == "" {
			return
		}
		keep[fmt.Sprintf("%s-%s-r%d.apk", u.Name, u.Version, u.Release)] = struct{}{}
		for _, da := range debArches {
			keep[fmt.Sprintf("%s_%s_%s.deb", u.Name, u.Version, da)] = struct{}{}
		}
	}
	for _, u := range proj.AllUnits() {
		add(u)
	}
	for _, sm := range proj.SyntheticModules {
		for _, name := range sm.Names() {
			// A package whose dependencies do not resolve cannot be
			// built, so it cannot be in the repo as a current package;
			// leaving it out of the keep set is correct.
			u, err := sm.Lookup(name)
			if err == nil && u != nil {
				add(u)
			}
		}
	}
	return keep, nil
}

// Clean drops .apk files in repoDir that are not produced by any current
// project unit, then regenerates APKINDEX for every arch we touched. The
// "expected" filename for a unit is `<name>-<version>-r<release>.apk`,
// matching the convention CreateAPK uses on publish — see internal/artifact
// /apk.go. Anything else is treated as stale (unit removed, version bumped,
// build flags changed in a way that altered the release suffix) and
// removed.
//
// Without this, the local repo accumulates old .apk files indefinitely,
// and image-time `apk add` happily picks the highest-versioned candidate
// — which can be a deleted unit's leftover (e.g. a yoe-built apk-tools
// from before switching to the module-alpine prebuilt). The APKINDEX is
// always rebuilt from the surviving files via GenerateIndex, so apk
// resolves only what's actually on disk.
func Clean(keep map[string]struct{}, repoDir string, signer *artifact.Signer, w io.Writer) error {
	archDirs, err := ArchDirs(repoDir)
	if err != nil {
		return err
	}

	removed := 0
	dirtyArches := map[string]struct{}{}
	for _, ad := range archDirs {
		archPath := filepath.Join(repoDir, ad)
		entries, err := os.ReadDir(archPath)
		if err != nil {
			continue
		}
		for _, e := range entries {
			name := e.Name()
			if !strings.HasSuffix(name, ".apk") {
				continue
			}
			if _, ok := keep[name]; ok {
				continue
			}
			if err := os.Remove(filepath.Join(archPath, name)); err != nil {
				return fmt.Errorf("removing %s/%s: %w", ad, name, err)
			}
			fmt.Fprintf(w, "Removed %s/%s\n", ad, name)
			removed++
			dirtyArches[ad] = struct{}{}
		}
	}

	for ad := range dirtyArches {
		if err := GenerateIndex(filepath.Join(repoDir, ad), signer); err != nil {
			return fmt.Errorf("regenerating APKINDEX for %s: %w", ad, err)
		}
	}

	debRemoved, err := cleanDebPool(keep, repoDir, w)
	if err != nil {
		return err
	}
	removed += debRemoved

	if removed == 0 {
		fmt.Fprintln(w, "Repository already clean")
	} else {
		fmt.Fprintf(w, "Removed %d stale package(s)\n", removed)
	}
	return nil
}

// cleanDebPool is Clean's counterpart for an apt-family repo: it drops
// .deb files under repoDir/pool/ that no current unit produces. A feed
// unit's pooled file keeps its upstream name (PassthroughDeb); a source
// unit publishes `<name>_<version>_<debarch>.deb`. The Packages index needs
// no rewrite here, because it is regenerated from a pool scan each time an
// image consumes the repo. Without this, apt picks the highest-versioned
// leftover — for example a removed source unit's coreutils linked against
// a library the distro no longer ships.
func cleanDebPool(keep map[string]struct{}, repoDir string, w io.Writer) (int, error) {
	poolDir := filepath.Join(repoDir, "pool")
	if _, err := os.Stat(poolDir); os.IsNotExist(err) {
		return 0, nil
	}

	removed := 0
	err := filepath.WalkDir(poolDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(p, ".deb") {
			return nil
		}
		if _, ok := keep[d.Name()]; ok {
			return nil
		}
		if err := os.Remove(p); err != nil {
			return fmt.Errorf("removing %s: %w", p, err)
		}
		rel, _ := filepath.Rel(repoDir, p)
		fmt.Fprintf(w, "Removed %s\n", rel)
		removed++
		return nil
	})
	return removed, err
}

// Remove deletes every matching package from the local repository, walking
// each arch subdirectory. The APKINDEX is regenerated for every arch we
// touch — using `signer` to keep the regenerated index signed and verifiable
// by apk-tools, or unsigned when nil.
func Remove(repoDir, pkgName string, signer *artifact.Signer, w io.Writer) error {
	archDirs, err := ArchDirs(repoDir)
	if err != nil {
		return err
	}

	removed := 0
	dirtyArches := map[string]struct{}{}
	for _, ad := range archDirs {
		archPath := filepath.Join(repoDir, ad)
		entries, err := os.ReadDir(archPath)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), pkgName) && strings.HasSuffix(e.Name(), ".apk") {
				path := filepath.Join(archPath, e.Name())
				if err := os.Remove(path); err != nil {
					return fmt.Errorf("removing %s: %w", e.Name(), err)
				}
				fmt.Fprintf(w, "Removed %s/%s\n", ad, e.Name())
				removed++
				dirtyArches[ad] = struct{}{}
			}
		}
	}

	if removed == 0 {
		return fmt.Errorf("package %q not found in repository", pkgName)
	}

	// Regenerate APKINDEX for every arch we touched so the index doesn't
	// reference deleted files.
	for ad := range dirtyArches {
		if err := GenerateIndex(filepath.Join(repoDir, ad), signer); err != nil {
			return fmt.Errorf("regenerating APKINDEX for %s: %w", ad, err)
		}
	}
	return nil
}

func formatSize(bytes int64) string {
	if bytes < 1024 {
		return fmt.Sprintf("%dB", bytes)
	}
	if bytes < 1024*1024 {
		return fmt.Sprintf("%.1fK", float64(bytes)/1024)
	}
	return fmt.Sprintf("%.1fM", float64(bytes)/(1024*1024))
}
