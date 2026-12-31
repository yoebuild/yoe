package repo

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/yoebuild/yoe/internal/artifact"
	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// testAPK builds a small .apk outside any repo and returns its path.
func testAPK(t *testing.T, name string) string {
	t.Helper()
	destDir := filepath.Join(t.TempDir(), "destdir")
	if err := os.MkdirAll(filepath.Join(destDir, "usr", "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destDir, "usr", "bin", name), []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	unit := &yoestar.Unit{Environment: yoestar.AnyEnvironment, Name: name, Version: "1.0.0"}
	path, err := artifact.CreateAPK(unit, destDir, "", filepath.Join(t.TempDir(), "out"), "x86_64", "", nil)
	if err != nil {
		t.Fatalf("CreateAPK: %v", err)
	}
	return path
}

// indexedPackages returns the package names an APKINDEX.tar.gz lists. It
// fails when the file is not a complete index.
func indexedPackages(data []byte) ([]string, error) {
	gr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("not valid gzip: %w", err)
	}
	tr := tar.NewReader(gr)
	for {
		hdr, err := tr.Next()
		if err != nil {
			return nil, fmt.Errorf("no APKINDEX entry: %w", err)
		}
		if hdr.Name != "APKINDEX" {
			continue
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			return nil, err
		}
		var names []string
		for _, line := range strings.Split(string(body), "\n") {
			if rest, ok := strings.CutPrefix(line, "P:"); ok {
				names = append(names, rest)
			}
		}
		return names, nil
	}
}

// Packages are published from many workers while other workers regenerate
// the index and read it, as a build with several images and units that
// install from the repo does. Every index a reader sees must be complete,
// the repo must know when its index is behind, and the final regeneration
// must list every package. Run with -race.
func TestPublishAndIndexConcurrently(t *testing.T) {
	const packages = 12
	repoDir := filepath.Join(t.TempDir(), "repo", "alpine")
	apks := make([]string, packages)
	for i := range apks {
		apks[i] = testAPK(t, fmt.Sprintf("pkg%02d", i))
	}
	// Seed the repo so there is an index to read from the start.
	if err := Publish(testAPK(t, "seed"), repoDir, "x86_64", nil); err != nil {
		t.Fatal(err)
	}
	if !IndexBehind(repoDir) {
		t.Error("a repo with a package and no index is behind")
	}
	if err := GenerateAllIndexes(repoDir, nil); err != nil {
		t.Fatal(err)
	}
	if IndexBehind(repoDir) {
		t.Error("a repo indexed after its last publish is not behind")
	}

	indexPath := filepath.Join(repoDir, "x86_64", "APKINDEX.tar.gz")
	done := make(chan struct{})
	errs := make(chan error, packages*4)
	var publishers, others sync.WaitGroup

	for _, apk := range apks {
		publishers.Add(1)
		go func() {
			defer publishers.Done()
			if err := Publish(apk, repoDir, "x86_64", nil); err != nil {
				errs <- err
			}
		}()
	}
	for range 3 {
		others.Add(2)
		go func() { // a unit that regenerates the index before reading the repo
			defer others.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				if err := GenerateAllIndexes(repoDir, nil); err != nil {
					errs <- err
					return
				}
			}
		}()
		go func() { // another unit's package manager reading the index
			defer others.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				data, err := os.ReadFile(indexPath)
				if err != nil {
					errs <- err
					return
				}
				if _, err := indexedPackages(data); err != nil {
					errs <- fmt.Errorf("reader saw an incomplete index: %w", err)
					return
				}
			}
		}()
	}

	publishers.Wait()
	close(done)
	others.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	if IndexBehind(repoDir) {
		if err := GenerateAllIndexes(repoDir, nil); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	names, err := indexedPackages(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != packages+1 {
		t.Errorf("index lists %d packages, want %d: %v", len(names), packages+1, names)
	}

	// Another distro's repo has its own state.
	if IndexBehind(filepath.Join(filepath.Dir(repoDir), "debian")) {
		t.Error("a repo nothing was published into is not behind")
	}
}

// The Debian index is regenerated under the same per-repo lock as a
// publish into its pool.
func TestPublishDebAndIndexConcurrently(t *testing.T) {
	repoDir := filepath.Join(t.TempDir(), "repo", "debian")
	scratch := t.TempDir()
	opts := DebRepoOptions{RepoDir: repoDir, Codename: "trixie", Components: []string{"main"}, Arches: []string{"amd64"}}
	var debs []string
	for i := range 6 {
		debs = append(debs, stagedHelloDeb(t, scratch, fmt.Sprintf("pkg%02d", i), "1.0", "amd64"))
	}

	var wg sync.WaitGroup
	errs := make(chan error, len(debs)*2)
	for _, d := range debs {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if err := PublishDeb(d, opts, "main"); err != nil {
				errs <- err
			}
		}()
		go func() {
			defer wg.Done()
			if err := GenerateDebianIndex(opts); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	if IndexBehind(repoDir) {
		if err := GenerateDebianIndex(opts); err != nil {
			t.Fatal(err)
		}
	}
	packagesFile, err := os.ReadFile(filepath.Join(repoDir, "dists", "trixie", "main", "binary-amd64", "Packages"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(packagesFile), "Package: "); got != len(debs) {
		t.Errorf("Packages lists %d packages, want %d", got, len(debs))
	}
}
