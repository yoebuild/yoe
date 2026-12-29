package resolve

import (
	"strings"
	"testing"

	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// crossProject is a two-distro project in which the kernel embeds an
// initramfs that only Alpine builds: on Debian the kernel needs it from
// the Alpine build, on Alpine it is an ordinary dependency.
func crossProject() *yoestar.Project {
	toolchain := &yoestar.Unit{Environment: yoestar.AnyEnvironment, Name: "toolchain", Version: "1", Class: "unit"}
	busybox := &yoestar.Unit{Name: "busybox", Version: "1.37", Class: "unit", Environment: "alpine"}
	initramfs := &yoestar.Unit{
		Name: "yoe-initramfs", Version: "1.0.0", Class: "unit", Environment: "alpine",
		Scope: "machine", Deps: []string{"toolchain", "busybox"},
	}
	linux := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "linux", Version: "7.3", Class: "unit", Scope: "machine",
		Deps:       []string{"toolchain"},
		OutputDeps: map[string][]string{"alpine": {"yoe-initramfs"}},
	}
	zlib := &yoestar.Unit{Environment: yoestar.AnyEnvironment, Name: "zlib", Version: "1.3", Class: "unit", Deps: []string{"toolchain"}}
	return &yoestar.Project{
		Name:               "test",
		DefaultEnvironment: "debian",
		UnitsByModule: map[string]map[string]*yoestar.Unit{"": {
			"toolchain": toolchain, "busybox": busybox, "yoe-initramfs": initramfs,
			"linux": linux, "zlib": zlib,
		}},
		DistroViews: map[yoestar.Environment]map[string]*yoestar.Unit{
			"alpine": {"toolchain": toolchain, "busybox": busybox, "yoe-initramfs": initramfs, "linux": linux, "zlib": zlib},
			"debian": {"toolchain": toolchain, "linux": linux, "zlib": zlib},
		},
	}
}

func TestBuildDAG_OutputDeps(t *testing.T) {
	proj := crossProject()

	deb, err := BuildDAG(proj, "debian")
	if err != nil {
		t.Fatal(err)
	}
	n := deb.Nodes[deb.Key("linux")]
	if len(n.Cross) != 1 || n.Cross[0] != (yoestar.CrossDep{Environment: "alpine", Unit: "yoe-initramfs"}) {
		t.Errorf("debian linux Cross = %v, want [alpine yoe-initramfs]", n.Cross)
	}
	for _, d := range n.Deps {
		if d.Name == "yoe-initramfs" {
			t.Errorf("debian linux must not have yoe-initramfs as an in-graph dep: %v", n.Deps)
		}
	}
	if err := deb.CheckCross(deb.Key("linux")); err != nil {
		t.Errorf("CheckCross: %v", err)
	}

	alp, err := BuildDAG(proj, "alpine")
	if err != nil {
		t.Fatal(err)
	}
	n = alp.Nodes[alp.Key("linux")]
	if len(n.Cross) != 0 {
		t.Errorf("alpine linux Cross = %v, want none", n.Cross)
	}
	found := false
	for _, d := range n.Deps {
		found = found || d.Name == "yoe-initramfs"
	}
	if !found {
		t.Errorf("alpine linux should depend on yoe-initramfs in-graph: %v", n.Deps)
	}
}

func TestComputeAllHashes_OutputDeps(t *testing.T) {
	hash := func(proj *yoestar.Project, distro yoestar.Environment) map[string]string {
		t.Helper()
		dag, err := BuildDAG(proj, distro)
		if err != nil {
			t.Fatal(err)
		}
		h, err := hashesByName(dag, "x86_64", "qemu", nil, distro)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}

	base := hash(crossProject(), "debian")

	// A unit without the field hashes exactly as it did before the field
	// existed: its hash is UnitHash over its own inputs.
	proj := crossProject()
	toolchain := UnitHash(proj.DistroViews["debian"]["toolchain"], "x86_64", nil, "", "debian", nil)
	if base["toolchain"] != toolchain {
		t.Errorf("toolchain hash changed by the cross-distro pass")
	}
	zlib := UnitHash(proj.DistroViews["debian"]["zlib"], "x86_64", map[string]string{"toolchain": toolchain}, "", "debian", nil)
	if base["zlib"] != zlib {
		t.Errorf("zlib hash changed by the cross-distro pass")
	}

	// A change deep in the Alpine build of the initramfs reaches the
	// Debian kernel, and nothing else in the Debian build.
	changed := crossProject()
	changed.DistroViews["alpine"]["busybox"].Version = "1.38"
	got := hash(changed, "debian")
	if got["linux"] == base["linux"] {
		t.Errorf("debian linux hash should change when the Alpine initramfs's inputs change")
	}
	if got["zlib"] != base["zlib"] || got["toolchain"] != base["toolchain"] {
		t.Errorf("units without the field must keep their hash")
	}

	// The kernel's hash on Debian uses the hash the initramfs has in the
	// Alpine build, so the two builds agree on what is cached.
	alp := hash(crossProject(), "alpine")
	u := crossProject().DistroViews["debian"]["linux"]
	want := unitHash(u, "x86_64:qemu", map[string]string{"toolchain": toolchain}, "", "debian",
		[]yoestar.CrossDep{{Environment: "alpine", Unit: "yoe-initramfs"}},
		map[string]string{"alpine:yoe-initramfs": alp["yoe-initramfs"]}, nil, nil)
	if base["linux"] != want {
		t.Errorf("debian linux hash does not use the Alpine build's hash of yoe-initramfs")
	}
}

func TestComputeAllHashes_CrossSrcInputsDistro(t *testing.T) {
	dag, err := BuildDAG(crossProject(), "debian")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	src := func(u *yoestar.Unit, distro yoestar.Environment) string {
		seen[u.Name+"@"+string(distro)] = string(distro)
		return ""
	}
	if _, err := hashesByName(dag, "x86_64", "qemu", src, "debian"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"linux@debian", "yoe-initramfs@alpine", "busybox@alpine", "toolchain@alpine", "toolchain@debian"} {
		if _, ok := seen[want]; !ok {
			t.Errorf("source inputs not asked for %s; got %v", want, seen)
		}
	}
	if _, ok := seen["yoe-initramfs@debian"]; ok {
		t.Errorf("yoe-initramfs must be hashed for alpine only")
	}
}

func TestCheckCross_Errors(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(p *yoestar.Project)
		want   []string
	}{
		{
			name:   "missing target",
			mutate: func(p *yoestar.Project) { delete(p.DistroViews["alpine"], "yoe-initramfs") },
			want:   []string{"linux needs yoe-initramfs from alpine", "add module-alpine to the project"},
		},
		{
			name:   "missing dependency of the target",
			mutate: func(p *yoestar.Project) { delete(p.DistroViews["alpine"], "busybox") },
			want:   []string{"linux needs yoe-initramfs from alpine", `"busybox"`, "add module-alpine to the project"},
		},
		{
			name: "second level",
			mutate: func(p *yoestar.Project) {
				p.DistroViews["alpine"]["busybox"].OutputDeps = map[string][]string{"debian": {"zlib"}}
			},
			want: []string{"one level deep", "busybox", "zlib from debian"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			proj := crossProject()
			tc.mutate(proj)
			// Evaluation and hashing must not fail: the error belongs to
			// a build that includes the consumer.
			dag, err := BuildDAG(proj, "debian")
			if err != nil {
				t.Fatalf("BuildDAG: %v", err)
			}
			if _, err := hashesByName(dag, "x86_64", "qemu", nil, "debian"); err != nil {
				t.Fatalf("ComputeAllHashes: %v", err)
			}
			if err := dag.CheckCross(dag.Key("zlib")); err != nil {
				t.Errorf("a unit without the field must pass: %v", err)
			}
			err = dag.CheckCross(dag.Key("linux"))
			if err == nil {
				t.Fatal("CheckCross(linux) = nil, want error")
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q should contain %q", err, w)
				}
			}
		})
	}
}
