package repo

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	yoestar "github.com/yoebuild/yoe/internal/starlark"
	"github.com/yoebuild/yoe/internal/starlark/startest"
)

func TestRepoDir_IncludesProjectName(t *testing.T) {
	proj := &yoestar.Project{Name: "my-product"}
	got := RepoDir(proj, "/home/user/project")
	want := filepath.Join("/home/user/project", "repo", "my-product")
	if got != want {
		t.Errorf("RepoDir = %q, want %q", got, want)
	}
}

func TestRepoDir_NilProject(t *testing.T) {
	got := RepoDir(nil, "/home/user/project")
	want := filepath.Join("/home/user/project", "repo")
	if got != want {
		t.Errorf("RepoDir = %q, want %q", got, want)
	}
}

func TestCleanDebPool_DropsPackagesNoUnitProduces(t *testing.T) {
	repoDir := t.TempDir()
	files := map[string]bool{
		"pool/main/b/bash/bash_5.3-3ubuntu1_amd64.deb":     true,  // feed passthrough
		"pool/main/s/simpleiot/simpleiot_0.37.0_arm64.deb": true,  // source unit
		"pool/main/b/bash/bash_5.3.20_amd64.deb":           false, // removed source unit
		"pool/main/c/coreutils/coreutils_9.13_amd64.deb":   false, // no unit at all
		"pool/main/l/less/less_710_amd64.deb":              false, // version matches only an Alpine feed package
		"pool/main/b/bash/bash_5.3-3ubuntu1_arm64.deb":     true,  // feed passthrough, other arch
	}
	for rel := range files {
		p := filepath.Join(repoDir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	proj := &yoestar.Project{Catalog: startest.ByModule(map[string]map[string]*yoestar.Unit{
		"ubuntu.main": {"bash": {Environment: yoestar.AnyEnvironment, Name: "bash", Version: "5.3-3ubuntu1", PassthroughDeb: "bash_5.3-3ubuntu1_amd64.deb"}},
		"core":        {"simpleiot": {Environment: yoestar.AnyEnvironment, Name: "simpleiot", Version: "0.37.0"}},
		"alpine.main": {"less": {Environment: yoestar.AnyEnvironment, Name: "less", Version: "710", PassthroughAPK: "less-710-r0.apk"}},
	})}

	keep, err := KeepSet(proj)
	if err != nil {
		t.Fatal(err)
	}
	removed, err := cleanDebPool(keep, repoDir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 3 {
		t.Errorf("removed %d files, want 3", removed)
	}
	for rel, kept := range files {
		_, err := os.Stat(filepath.Join(repoDir, rel))
		if kept && err != nil {
			t.Errorf("%s was removed, want kept", rel)
		}
		if !kept && err == nil {
			t.Errorf("%s was kept, want removed", rel)
		}
	}
}
