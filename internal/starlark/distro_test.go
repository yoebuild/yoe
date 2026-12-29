package starlark

import (
	"strings"
	"testing"
)

func TestEffectiveDistroForImage_Cascade(t *testing.T) {
	cases := []struct {
		name            string
		imageDistro     string
		overrideDistro  string
		projectDistro   string
		wantDistro      string
		wantErr         bool
		wantErrContains string
	}{
		{
			name:        "image.distro wins",
			imageDistro: "debian", overrideDistro: "alpine", projectDistro: "alpine",
			wantDistro: "debian",
		},
		{
			name:           "override wins over project default",
			overrideDistro: "debian", projectDistro: "alpine",
			wantDistro: "debian",
		},
		{
			name:          "project default applies when image+override empty",
			projectDistro: "alpine",
			wantDistro:    "alpine",
		},
		{
			name:            "no distro anywhere is an error",
			wantErr:         true,
			wantErrContains: "no defaults.distro",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := &Project{
				DefaultEnvironment:         Environment(tc.projectDistro),
				DefaultEnvironmentOverride: Environment(tc.overrideDistro),
				UnitsByModule: map[string]map[string]*Unit{"": {
					"img": {Name: "img", Class: "image", Environment: TagEnvironment(tc.imageDistro)},
				}},
			}
			got, err := targetEnvironment(p, "img")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error; got distro %q", got)
				}
				if tc.wantErrContains != "" && !strings.Contains(err.Error(), tc.wantErrContains) {
					t.Errorf("error %q missing %q", err, tc.wantErrContains)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if string(got) != tc.wantDistro {
				t.Errorf("got %q, want %q", got, tc.wantDistro)
			}
		})
	}
}

func TestEffectiveDistroForImage_NotAnImage(t *testing.T) {
	p := &Project{
		UnitsByModule: map[string]map[string]*Unit{"": {
			"foo": {Environment: AnyEnvironment, Name: "foo", Class: "unit"},
		}},
	}
	if _, err := targetEnvironment(p, "foo"); err == nil {
		t.Fatal("expected error for non-image unit")
	}
}

func TestEffectiveDistroForImage_Missing(t *testing.T) {
	p := &Project{UnitsByModule: map[string]map[string]*Unit{"": {}}}
	if _, err := targetEnvironment(p, "absent"); err == nil {
		t.Fatal("expected error for missing image")
	}
}

// TestEffectiveDistroForImage_PrefersProjectDistroVariant: when two
// modules ship same-named images, the variant matching the project's
// effective distro wins over module priority. Without this, an alpine
// project with module-debian also loaded would resolve `dev-image` to
// debian.dev-image (higher module index) and `yoe build dev-image`
// would silently build the wrong backend.
func TestEffectiveDistroForImage_PrefersProjectDistroVariant(t *testing.T) {
	p := &Project{
		DefaultEnvironment: "alpine",
		UnitsByModule: map[string]map[string]*Unit{
			"alpine.main": {
				"dev-image": {Name: "dev-image", Class: "image", Environment: "alpine", Module: "alpine.main", ModuleIndex: 1},
			},
			"debian.main": {
				"dev-image": {Name: "dev-image", Class: "image", Environment: "debian", Module: "debian.main", ModuleIndex: 2},
			},
		},
	}
	p.DistroViews = buildDistroViews(p)
	got, err := targetEnvironment(p, "dev-image")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "alpine" {
		t.Errorf("alpine project should resolve dev-image to alpine variant; got %q", got)
	}

	// Override flips it: debian project with same modules now picks
	// debian.dev-image even though module-alpine still ships its own.
	p.DefaultEnvironmentOverride = "debian"
	got, err = targetEnvironment(p, "dev-image")
	if err != nil {
		t.Fatalf("unexpected error after override: %v", err)
	}
	if got != "debian" {
		t.Errorf("debian-overridden project should resolve dev-image to debian variant; got %q", got)
	}
}

// TestEffectiveDistroForImage_CrossDistroFallback: a project default
// of "alpine" with no alpine variant of the named image (only debian
// ships it) falls back to AnyUnit's pick. The user named a
// debian-only image deliberately; the cascade should land on its
// distro instead of erroring.
func TestEffectiveDistroForImage_CrossDistroFallback(t *testing.T) {
	p := &Project{
		DefaultEnvironment: "alpine",
		UnitsByModule: map[string]map[string]*Unit{
			"debian.main": {
				"debian-only-image": {Name: "debian-only-image", Class: "image", Environment: "debian", Module: "debian.main", ModuleIndex: 2},
			},
		},
	}
	p.DistroViews = buildDistroViews(p)
	got, err := targetEnvironment(p, "debian-only-image")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "debian" {
		t.Errorf("cross-distro image should resolve via AnyUnit fallback; got %q", got)
	}
}

// targetEnvironment is the distro ResolveTarget decides for a bare name.
func targetEnvironment(p *Project, name string) (Environment, error) {
	k, err := p.ResolveTarget(name)
	return k.Environment, err
}

func targetTestProject() *Project {
	p := &Project{
		DefaultEnvironment: "debian",
		UnitsByModule: map[string]map[string]*Unit{
			"core": {
				"busybox":       {Name: "busybox", Class: "unit", Environment: AnyEnvironment, Module: "core", ModuleIndex: 3},
				"yoe-initramfs": {Name: "yoe-initramfs", Class: "unit", Environment: "alpine", Module: "core", ModuleIndex: 3},
				"edge-image":    {Name: "edge-image", Class: "image", Environment: "alpine", Module: "core", ModuleIndex: 3},
				"dev-image":     {Name: "dev-image", Class: "image", Environment: AnyEnvironment, Module: "core", ModuleIndex: 3},
			},
		},
	}
	p.DistroViews = buildDistroViews(p)
	if p.DistroViews["alpine"] == nil {
		p.DistroViews["alpine"] = map[string]*Unit{}
	}
	return p
}

func TestResolveTarget(t *testing.T) {
	p := targetTestProject()
	cases := []struct {
		arg  string
		want UnitKey
	}{
		{"busybox", UnitKey{"debian", "busybox"}},
		{"alpine:busybox", UnitKey{"alpine", "busybox"}},
		{"alpine:yoe-initramfs", UnitKey{"alpine", "yoe-initramfs"}},
		{"edge-image", UnitKey{"alpine", "edge-image"}},
		{"dev-image", UnitKey{"debian", "dev-image"}},
		{"alpine:dev-image", UnitKey{"alpine", "dev-image"}},
	}
	for _, tc := range cases {
		got, err := p.ResolveTarget(tc.arg)
		if err != nil {
			t.Errorf("ResolveTarget(%q): %v", tc.arg, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ResolveTarget(%q) = %v, want %v", tc.arg, got, tc.want)
		}
	}
}

// A bare name is looked up only in the distro it resolves to; the error
// names the qualified form when another distro has the unit.
func TestResolveTarget_NotFoundNamesQualifiedForm(t *testing.T) {
	p := targetTestProject()
	_, err := p.ResolveTarget("yoe-initramfs")
	if err == nil {
		t.Fatal("expected an error: yoe-initramfs is an Alpine unit and the project builds for Debian")
	}
	if !strings.Contains(err.Error(), "alpine:yoe-initramfs") {
		t.Errorf("error should name alpine:yoe-initramfs; got %q", err)
	}
	if _, err := p.ResolveTarget("absent"); err == nil || strings.Contains(err.Error(), ":absent") {
		t.Errorf("a name no distro has should fail without a suggestion; got %v", err)
	}
	if _, err := p.ResolveTarget("any:busybox"); err == nil {
		t.Error("\"any\" is not a distro a target can name")
	}
}

func TestSingleEnvironment(t *testing.T) {
	p := targetTestProject()
	keys, err := p.ResolveTargets([]string{"busybox", "dev-image"})
	if err != nil {
		t.Fatal(err)
	}
	if env, err := SingleEnvironment(keys); err != nil || env != "debian" {
		t.Errorf("got %q, %v; want debian", env, err)
	}
	keys, err = p.ResolveTargets([]string{"edge-image", "dev-image"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SingleEnvironment(keys); err == nil {
		t.Error("targets of two distros should be reported until one build can hold both")
	}
}
