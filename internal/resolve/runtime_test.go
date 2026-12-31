package resolve_test

import (
	"sort"
	"testing"

	"github.com/yoebuild/yoe/internal/resolve"
	yoestar "github.com/yoebuild/yoe/internal/starlark"
	"github.com/yoebuild/yoe/internal/starlark/startest"
)

func TestRuntimeClosure_Sqlite(t *testing.T) {
	proj := &yoestar.Project{
		Catalog: startest.Named(map[string]*yoestar.Unit{
			"sqlite":    {Environment: yoestar.AnyEnvironment, Name: "sqlite", RuntimeDeps: []string{"musl", "readline"}},
			"musl":      {Environment: yoestar.AnyEnvironment, Name: "musl"},
			"readline":  {Environment: yoestar.AnyEnvironment, Name: "readline", RuntimeDeps: []string{"ncurses"}},
			"ncurses":   {Environment: yoestar.AnyEnvironment, Name: "ncurses", RuntimeDeps: []string{"musl"}},
			"unrelated": {Environment: yoestar.AnyEnvironment, Name: "unrelated"},
		}),
		Provides: map[string]string{},
	}
	got := resolve.RuntimeClosure(proj, []string{"sqlite"}, "alpine")
	sort.Strings(got)
	want := []string{"musl", "ncurses", "readline", "sqlite"}
	if len(got) != len(want) {
		t.Fatalf("closure = %v, want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("closure[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestRuntimeClosure_RoutesProvides(t *testing.T) {
	proj := &yoestar.Project{
		Catalog: startest.Named(map[string]*yoestar.Unit{
			"app":        {Environment: yoestar.AnyEnvironment, Name: "app", RuntimeDeps: []string{"linux"}},
			"linux-rpi4": {Environment: yoestar.AnyEnvironment, Name: "linux-rpi4", RuntimeDeps: []string{"musl"}},
			"musl":       {Environment: yoestar.AnyEnvironment, Name: "musl"},
		}),
		Provides: map[string]string{"linux": "linux-rpi4"},
	}
	got := resolve.RuntimeClosure(proj, []string{"app"}, "alpine")
	sort.Strings(got)
	want := []string{"app", "linux-rpi4", "musl"}
	if len(got) != len(want) {
		t.Fatalf("closure = %v, want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("closure[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}
