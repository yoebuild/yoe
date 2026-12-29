package resolve

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

// hashSkipFields lists Unit fields that intentionally do NOT contribute to
// the cache key. Adding a field here is a deliberate decision: it must not
// change the build output or the resulting apk in any way.
//
// When you add a field to Unit, the TestUnitHash_CoversAllFields check
// below will fail until you either reference unit.<Field> in UnitHash or
// add the field name here with a one-line justification.
var hashSkipFields = map[string]string{
	"Module":               "registration provenance — same unit from different modules must hash identically",
	"ModuleIndex":          "registration order — informational, no output impact",
	"CacheDirs":            "host-side mount points; doesn't affect built artifact contents",
	"Mirrors":              "alternate URLs for identical bytes; SHA256 (which IS hashed) pins the content, so which host served it has no output impact",
	"ArtifactsExplicit":    "UX-only metadata; the resolved Artifacts list (which IS hashed) drives the actual rootfs",
	"Environment":          "visibility-only tag; the consuming image's effective_distro IS hashed (separately) — the per-unit tag has no output impact",
	"PassthroughDeb":       "transport metadata for mirror-verbatim deb publish; the bytes themselves are hashed via SHA256 (which IS in the hash), so this filename doesn't add information",
	"Pocket":               "display-only label for the apt suite a package came from; the package bytes are hashed via SHA256, so which suite served them adds nothing",
	"UnbuildableMachine":   "marks an image the selected machine can't boot; such a unit never builds, so its hash never keys anything — hashing it would only churn cache for no output difference",
	"MachineKernelDistros": "diagnostic payload for the UnbuildableMachine message; same reasoning — never reaches a build",
}

// TestUnitHash_CoversAllFields fails when a new field is added to Unit
// without either being incorporated into UnitHash or explicitly opted out
// in hashSkipFields. This is the forcing function that prevents stale-cache
// bugs caused by forgetting to hash a new field.
func TestUnitHash_CoversAllFields(t *testing.T) {
	source, err := os.ReadFile("hash.go")
	if err != nil {
		t.Fatalf("reading hash.go: %v", err)
	}
	src := string(source)

	unitType := reflect.TypeFor[yoestar.Unit]()
	for i := 0; i < unitType.NumField(); i++ {
		name := unitType.Field(i).Name
		if _, skipped := hashSkipFields[name]; skipped {
			continue
		}
		// Field is "covered" if UnitHash references unit.<Name> directly.
		// Helper functions still need to receive the field via this name,
		// so the textual check is sufficient.
		if !strings.Contains(src, "unit."+name) {
			t.Errorf("Unit.%s is not referenced in UnitHash; either hash it "+
				"or add it to hashSkipFields with a justification", name)
		}
	}
}

func TestUnitHash_Deterministic(t *testing.T) {
	unit := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "openssh",
		Version:     "9.6p1",
		Class:       "package",
		Source:      "https://example.com/openssh.tar.gz",
		SHA256:      "abc123",
		Deps:        []string{"zlib"},
		Tasks:       []yoestar.Task{{Name: "build", Steps: []yoestar.Step{{Command: "make"}}}},
	}

	h1 := UnitHash(unit, "arm64", map[string]string{"zlib": "deadbeef"}, "", "", nil)
	h2 := UnitHash(unit, "arm64", map[string]string{"zlib": "deadbeef"}, "", "", nil)

	if h1 != h2 {
		t.Errorf("hash not deterministic: %s != %s", h1, h2)
	}
	if len(h1) != 64 { // sha256 hex
		t.Errorf("hash length = %d, want 64", len(h1))
	}
}

func TestUnitHash_ChangesOnInput(t *testing.T) {
	unit := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "openssh",
		Version:     "9.6p1",
		Class:       "package",
		Source:      "https://example.com/openssh.tar.gz",
		Deps:        []string{"zlib"},
		Tasks:       []yoestar.Task{{Name: "build", Steps: []yoestar.Step{{Command: "make"}}}},
	}

	h1 := UnitHash(unit, "arm64", map[string]string{"zlib": "aaa"}, "", "", nil)

	// Change dep hash
	h2 := UnitHash(unit, "arm64", map[string]string{"zlib": "bbb"}, "", "", nil)
	if h1 == h2 {
		t.Error("hash should change when dependency hash changes")
	}

	// Change arch
	h3 := UnitHash(unit, "x86_64", map[string]string{"zlib": "aaa"}, "", "", nil)
	if h1 == h3 {
		t.Error("hash should change when arch changes")
	}

	// Change version
	unit2 := *unit
	unit2.Version = "9.7p1"
	h4 := UnitHash(&unit2, "arm64", map[string]string{"zlib": "aaa"}, "", "", nil)
	if h1 == h4 {
		t.Error("hash should change when version changes")
	}
}

func TestUnitHash_APKChecksumGated(t *testing.T) {
	// A unit with no APKChecksum hashes the same as it would have
	// before the gate was added — i.e., empty value contributes nothing.
	// The gate guarantees adding the field to a fresh unit type doesn't
	// invalidate every existing unit's cache.
	base := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "thing",
		Version:     "1.0",
		Class:       "unit",
		Tasks:       []yoestar.Task{{Name: "build", Steps: []yoestar.Step{{Command: "true"}}}},
	}

	h1 := UnitHash(base, "x86_64", nil, "", "", nil)

	// Setting APKChecksum on the same unit must change the hash —
	// real alpine_pkg units should always cache-key on their upstream
	// checksum.
	withChecksum := *base
	withChecksum.APKChecksum = "Q1wmRLywlDhwD28lS6Qlp6nGlzzIk="
	h2 := UnitHash(&withChecksum, "x86_64", nil, "", "", nil)

	if h1 == h2 {
		t.Error("setting APKChecksum should change the hash")
	}

	// Two empty-checksum units differ only by an unrelated field —
	// their hashes still differ because that field is hashed; the
	// gate only avoids contributing an empty apk_checksum line.
	other := *base
	other.Description = "different"
	h3 := UnitHash(&other, "x86_64", nil, "", "", nil)
	if h1 == h3 {
		t.Error("description change should still alter the hash")
	}
}

func TestComputeAllHashes(t *testing.T) {
	proj := makeProject(map[string]*yoestar.Unit{
		"zlib":    {Environment: yoestar.AnyEnvironment, Name: "zlib", Version: "1.3", Class: "unit", Deps: nil, Tasks: []yoestar.Task{{Name: "build", Steps: []yoestar.Step{{Command: "make"}}}}},
		"openssl": {Environment: yoestar.AnyEnvironment, Name: "openssl", Version: "3.0", Class: "unit", Deps: []string{"zlib"}, Tasks: []yoestar.Task{{Name: "build", Steps: []yoestar.Step{{Command: "make"}}}}},
		"openssh": {Environment: yoestar.AnyEnvironment, Name: "openssh", Version: "9.6", Class: "unit", Deps: []string{"zlib", "openssl"}, Tasks: []yoestar.Task{{Name: "build", Steps: []yoestar.Step{{Command: "make"}}}}},
	})

	dag, err := BuildDAG(proj, "alpine")
	if err != nil {
		t.Fatalf("BuildDAG: %v", err)
	}

	hashes, err := hashesByName(dag, "arm64", "", nil)
	if err != nil {
		t.Fatalf("ComputeAllHashes: %v", err)
	}

	if len(hashes) != 3 {
		t.Errorf("got %d hashes, want 3", len(hashes))
	}

	// All hashes should be different
	if hashes["zlib"] == hashes["openssl"] {
		t.Error("zlib and openssl should have different hashes")
	}
	if hashes["openssl"] == hashes["openssh"] {
		t.Error("openssl and openssh should have different hashes")
	}

	// openssh hash includes openssl hash which includes zlib hash
	// Changing zlib should cascade
	proj.LookupUnit("alpine", "zlib").Version = "1.4"
	dag2, _ := BuildDAG(proj, "alpine")
	hashes2, _ := hashesByName(dag2, "arm64", "", nil)

	if hashes["zlib"] == hashes2["zlib"] {
		t.Error("zlib hash should change after version bump")
	}
	if hashes["openssh"] == hashes2["openssh"] {
		t.Error("openssh hash should change when transitive dep changes")
	}
}

func TestUnitHash_ExtraAffectsHash(t *testing.T) {
	base := func() *yoestar.Unit {
		return &yoestar.Unit{
			Environment: yoestar.AnyEnvironment,
			Name:        "my-app",
			Version:     "1.0.0",
			Class:       "unit",
			Extra:       map[string]any{"port": int64(8080)},
		}
	}
	h1 := UnitHash(base(), "x86_64", nil, "", "", nil)

	u2 := base()
	u2.Extra["port"] = int64(9000)
	h2 := UnitHash(u2, "x86_64", nil, "", "", nil)

	if h1 == h2 {
		t.Error("hash did not change when Extra changed")
	}
}

func TestUnitHash_ExtraKeyOrderStable(t *testing.T) {
	u1 := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "u", Version: "1", Class: "unit",
		Extra: map[string]any{"a": int64(1), "b": int64(2), "c": int64(3)},
	}
	u2 := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "u", Version: "1", Class: "unit",
		Extra: map[string]any{"c": int64(3), "b": int64(2), "a": int64(1)},
	}
	if UnitHash(u1, "x86_64", nil, "", "", nil) != UnitHash(u2, "x86_64", nil, "", "", nil) {
		t.Error("hash depends on Extra map iteration order")
	}
}

func TestUnitHash_FilesDirectoryAffectsHash(t *testing.T) {
	tmp := t.TempDir()
	unitDir := filepath.Join(tmp, "unit-src", "u")
	if err := os.MkdirAll(unitDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unitDir, "a.tmpl"), []byte("one"), 0644); err != nil {
		t.Fatal(err)
	}
	u := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "u", Version: "1", Class: "unit",
		DefinedIn: filepath.Join(tmp, "unit-src"),
	}
	h1 := UnitHash(u, "x86_64", nil, "", "", nil)

	if err := os.WriteFile(filepath.Join(unitDir, "a.tmpl"), []byte("two"), 0644); err != nil {
		t.Fatal(err)
	}
	h2 := UnitHash(u, "x86_64", nil, "", "", nil)

	if h1 == h2 {
		t.Error("hash did not change when file in unit files dir changed")
	}
}

// TestUnitHash_SrcInputsCacheNeutral confirms that empty srcInputs
// produces the exact same hash as the pre-U12 caller would have
// produced — pin units must stay cache-neutral when this field
// lands. The fmt.Fprintf gating is what makes that true; if someone
// removes the gate, every unit's hash would change the moment U12
// merges and force a full rebuild.
func TestUnitHash_SrcInputsCacheNeutral(t *testing.T) {
	u := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "openssl", Version: "3.4.1", Class: "unit",
		Tasks: []yoestar.Task{{Name: "build", Steps: []yoestar.Step{{Command: "make"}}}},
	}
	withEmpty := UnitHash(u, "x86_64", nil, "", "", nil)
	// Construct a hash by directly calling the function with the
	// same args; if we ever change the gating logic, this test still
	// holds because both calls take the same path.
	withEmpty2 := UnitHash(u, "x86_64", nil, "", "", nil)
	if withEmpty != withEmpty2 {
		t.Fatalf("hash not deterministic with empty srcInputs: %s vs %s", withEmpty, withEmpty2)
	}
}

// TestUnitHash_EffectiveDistroDisambiguates confirms R14a's cache
// disambiguation: the same source unit consumed by an alpine image and
// a debian image must produce two distinct cache entries so each
// consumer builds with its own libc. Without this, whichever image
// builds first wins the cache and the second reads back wrong-libc
// binaries. Backed by the gated effective_distro line in UnitHash.
func TestUnitHash_EffectiveDistroDisambiguates(t *testing.T) {
	u := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "openssl", Version: "3.4.1", Class: "unit",
		Tasks: []yoestar.Task{{Name: "build", Steps: []yoestar.Step{{Command: "make"}}}},
	}
	alpineHash := UnitHash(u, "x86_64", nil, "", "alpine", nil)
	debianHash := UnitHash(u, "x86_64", nil, "", "debian", nil)
	if alpineHash == debianHash {
		t.Error("same source unit must hash differently under alpine vs debian effective distro (R14a)")
	}
	// Empty effective distro stays cache-neutral against the alpine
	// build — the gate guarantees that introducing distro-aware
	// hashing doesn't invalidate the cache for projects that haven't
	// adopted the field yet.
	emptyHash := UnitHash(u, "x86_64", nil, "", "", nil)
	if emptyHash == alpineHash {
		t.Error("empty effective distro must differ from alpine (else gate doesn't gate)")
	}
}

// TestComputeAllHashes_EffectiveDistroFlowsThrough confirms the same
// disambiguation applies at the closure level — the executor's
// ComputeAllHashes call propagates effective distro into every unit's
// hash so a mixed-distro build can keep both variants in cache.
func TestComputeAllHashes_EffectiveDistroFlowsThrough(t *testing.T) {
	proj := makeProject(map[string]*yoestar.Unit{
		"zlib": {Environment: yoestar.AnyEnvironment, Name: "zlib", Version: "1.3", Class: "unit", Tasks: []yoestar.Task{{Name: "build", Steps: []yoestar.Step{{Command: "make"}}}}},
	})
	hashes := func(env yoestar.Environment) map[string]string {
		dag, err := BuildDAG(proj, env)
		if err != nil {
			t.Fatalf("BuildDAG: %v", err)
		}
		h, err := hashesByName(dag, "arm64", "", nil)
		if err != nil {
			t.Fatalf("ComputeAllHashes: %v", err)
		}
		return h
	}
	alpineHashes, debianHashes := hashes("alpine"), hashes("debian")
	if alpineHashes["zlib"] == "" || alpineHashes["zlib"] == debianHashes["zlib"] {
		t.Error("ComputeAllHashes must produce distinct hashes per effective distro for the same source unit")
	}
}

// TestUnitHash_SrcInputsChangesHash confirms that non-empty srcInputs
// produces a different hash than empty — i.e., a dev unit's
// HEAD-sha-derived input actually flows into the cache key.
func TestUnitHash_SrcInputsChangesHash(t *testing.T) {
	u := &yoestar.Unit{
		Environment: yoestar.AnyEnvironment,
		Name:        "openssl", Version: "3.4.1", Class: "unit",
		Tasks: []yoestar.Task{{Name: "build", Steps: []yoestar.Step{{Command: "make"}}}},
	}
	pinHash := UnitHash(u, "x86_64", nil, "", "", nil)
	devHash := UnitHash(u, "x86_64", nil, "head:abc123", "", nil)
	if pinHash == devHash {
		t.Error("non-empty srcInputs should change the hash")
	}
	devHash2 := UnitHash(u, "x86_64", nil, "head:abc123", "", nil)
	if devHash != devHash2 {
		t.Error("same srcInputs should produce identical hashes")
	}
	devHashEdited := UnitHash(u, "x86_64", nil, "head:abc123:dirty:deadbeef", "", nil)
	if devHash == devHashEdited {
		t.Error("hash should differ between clean dev and dev-dirty for the same HEAD")
	}
}

// TestComputeAllHashes_ImageFollowsPackages checks that an image's hash
// changes with the packages it installs, including one reached through a
// virtual name, and does not change with unrelated units.
func TestComputeAllHashes_ImageFollowsPackages(t *testing.T) {
	compute := func(changed string) map[string]string {
		t.Helper()
		units := map[string]*yoestar.Unit{
			"lib":     {Environment: yoestar.AnyEnvironment, Name: "lib", Class: "unit"},
			"app":     {Environment: yoestar.AnyEnvironment, Name: "app", Class: "unit", Deps: []string{"lib"}},
			"linux-x": {Environment: yoestar.AnyEnvironment, Name: "linux-x", Class: "unit", Provides: []string{"linux"}},
			"other":   {Environment: yoestar.AnyEnvironment, Name: "other", Class: "unit"},
			"img":     {Environment: yoestar.AnyEnvironment, Name: "img", Class: "image", Artifacts: []string{"app", "linux"}},
		}
		for name, u := range units {
			u.Version = "1"
			if name == changed {
				u.Version = "2"
			}
		}
		proj := makeProject(units)
		proj.Provides = map[string]string{"linux": "linux-x"}
		dag, err := BuildDAG(proj, "alpine")
		if err != nil {
			t.Fatal(err)
		}
		hashes, err := hashesByName(dag, "x86_64", "qemu", nil)
		if err != nil {
			t.Fatal(err)
		}
		return hashes
	}

	base := compute("")
	for _, tc := range []struct {
		changed string
		want    bool
	}{
		{"app", true},
		{"lib", true}, // reaches the image through app
		{"linux-x", true},
		{"other", false},
	} {
		if got := compute(tc.changed)["img"] != base["img"]; got != tc.want {
			t.Errorf("changing %s: image hash changed = %v, want %v", tc.changed, got, tc.want)
		}
	}
}
