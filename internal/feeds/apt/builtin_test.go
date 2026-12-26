package apt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	yoestar "github.com/yoebuild/yoe/internal/starlark"
)

func kwargs(pairs map[string]string) []starlark.Tuple {
	var out []starlark.Tuple
	for k, v := range pairs {
		out = append(out, starlark.Tuple{starlark.String(k), starlark.String(v)})
	}
	out = append(out, starlark.Tuple{
		starlark.String("arches"),
		starlark.NewList([]starlark.Value{starlark.String("amd64")}),
	})
	return out
}

func baseKwargs() map[string]string {
	return map[string]string{
		"name":      "main",
		"distro":    "debian",
		"url":       "https://deb.debian.org/debian",
		"suite":     "trixie",
		"codename":  "trixie",
		"component": "main",
		"index":     "feeds/main",
		"keyring":   "keys/k.gpg",
	}
}

func TestParseKwargs_SuiteAndCodenameAreDistinct(t *testing.T) {
	// A vendor overlay repo: fetched from dists/stable, but its packages
	// are built for trixie. Both values must survive parsing separately.
	k := baseKwargs()
	k["suite"] = "stable"
	a, err := parseKwargs(kwargs(k))
	if err != nil {
		t.Fatalf("parseKwargs: %v", err)
	}
	if a.suite != "stable" {
		t.Errorf("suite = %q, want %q", a.suite, "stable")
	}
	if a.codename != "trixie" {
		t.Errorf("codename = %q, want %q", a.codename, "trixie")
	}
}

func TestParseKwargs_CodenameRequired(t *testing.T) {
	k := baseKwargs()
	delete(k, "codename")
	_, err := parseKwargs(kwargs(k))
	if err == nil {
		t.Fatal("want error when codename is omitted, got nil")
	}
	// The message should tell a module author what to write, since the
	// common case is a base feed where codename equals suite.
	if !strings.Contains(err.Error(), "codename") || !strings.Contains(err.Error(), "trixie") {
		t.Errorf("unhelpful error: %v", err)
	}
}

func TestParseKwargs_SuiteRequired(t *testing.T) {
	k := baseKwargs()
	delete(k, "suite")
	if _, err := parseKwargs(kwargs(k)); err == nil {
		t.Fatal("want error when suite is omitted, got nil")
	}
}

func TestPeekFeedDecls_RecordsCodename(t *testing.T) {
	dir := t.TempDir()
	src := `module_info(name = "qcom", description = "test")

apt_feed(
    name = "arduino",
    distro = "debian",
    url = "https://apt-repo.arduino.cc",
    suite = "stable",
    codename = "trixie",
    component = "main",
    arches = ["amd64", "arm64"],
    index = "feeds/arduino",
    keyring = "keys/arduino-release-keyring.gpg",
)
`
	if err := os.WriteFile(filepath.Join(dir, "MODULE.star"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	decls, err := PeekFeedDecls(dir)
	if err != nil {
		t.Fatalf("PeekFeedDecls: %v", err)
	}
	if len(decls) != 1 {
		t.Fatalf("got %d decls, want 1", len(decls))
	}
	// update-feeds fetches from Suite and reports Codename; conflating
	// them would send it to dists/trixie on a repo that has no such path.
	if decls[0].Suite != "stable" {
		t.Errorf("Suite = %q, want %q", decls[0].Suite, "stable")
	}
	if decls[0].Codename != "trixie" {
		t.Errorf("Codename = %q, want %q", decls[0].Codename, "trixie")
	}
}

// writeFeedIndex writes a one-arch Packages file under dir/index.
func writeFeedIndex(t *testing.T, dir, index, body string) {
	t.Helper()
	p := filepath.Join(dir, index, "amd64")
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p, "Packages"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func stanza(pkg, ver, pool string) string {
	return "Package: " + pkg + "\nVersion: " + ver + "\nArchitecture: amd64\n" +
		"Filename: " + pool + "/" + pkg + "_" + ver + "_amd64.deb\nSHA256: 00\nSize: 1\n\n"
}

func TestAptFeed_ExtendsPicksHighestVersion(t *testing.T) {
	dir := t.TempDir()
	writeFeedIndex(t, dir, "feeds/main", stanza("libfoo", "1.0-1", "pool/main/libf/libfoo")+
		stanza("bar", "2.0-1", "pool/main/b/bar")+stanza("baz", "3.0-2", "pool/main/b/baz"))
	writeFeedIndex(t, dir, "feeds/main-security", stanza("libfoo", "1.0-1+deb13u1", "pool/updates/main/libf/libfoo")+
		stanza("baz", "3.0-1+deb13u1", "pool/updates/main/b/baz")+stanza("newpkg", "1.0-1", "pool/updates/main/n/newpkg"))
	src := `
apt_feed(name = "main", distro = "debian", url = "https://deb.example",
    suite = "trixie", codename = "trixie", component = "main",
    arches = ["amd64"], index = "feeds/main", keyring = "k.gpg")
apt_feed(name = "main-security", distro = "debian", url = "https://security.example",
    suite = "trixie-security", codename = "trixie", component = "main",
    arches = ["amd64"], index = "feeds/main-security", keyring = "k.gpg",
    extends = "main")
`
	file := filepath.Join(dir, "MODULE.star")
	if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	eng := yoestar.NewEngine()
	eng.SetCurrentModule("debian", 1)
	eng.SetActiveArch("x86_64")
	thread := &starlark.Thread{Name: "test"}
	if _, err := starlark.ExecFileOptions(&syntax.FileOptions{}, thread, file, nil,
		starlark.StringDict{"apt_feed": Builtin(eng)}); err != nil {
		t.Fatalf("exec: %v", err)
	}
	var base *archState
	for _, st := range feedStatesFor(eng) {
		if st.name == "debian.main" {
			base = st
		}
	}
	if base == nil || len(base.pockets) != 1 {
		t.Fatalf("want base feed debian.main with one pocket, got %+v", base)
	}
	cases := []struct{ name, version, source string }{
		{"libfoo", "1.0-1+deb13u1", "https://security.example/pool/updates/main/libf/libfoo/libfoo_1.0-1+deb13u1_amd64.deb"},
		{"bar", "2.0-1", "https://deb.example/pool/main/b/bar/bar_2.0-1_amd64.deb"},
		{"baz", "3.0-2", "https://deb.example/pool/main/b/baz/baz_3.0-2_amd64.deb"},
		{"newpkg", "1.0-1", "https://security.example/pool/updates/main/n/newpkg/newpkg_1.0-1_amd64.deb"},
	}
	for _, c := range cases {
		u, err := base.lookup("debian.main", c.name)
		if err != nil || u == nil {
			t.Fatalf("lookup %s: unit=%v err=%v", c.name, u, err)
		}
		if u.Source != c.source {
			t.Errorf("%s: Source = %q, want %q", c.name, u.Source, c.source)
		}
		wantPocket := ""
		if strings.HasPrefix(c.source, "https://security.example") {
			wantPocket = "security"
		}
		if u.Pocket != wantPocket {
			t.Errorf("%s: Pocket = %q, want %q", c.name, u.Pocket, wantPocket)
		}
		if !strings.Contains(u.Version, strings.SplitN(c.version, "-", 2)[0]) {
			t.Errorf("%s: Version = %q, want %q", c.name, u.Version, c.version)
		}
	}
	names := strings.Join(base.names(), ",")
	if strings.Count(names, "libfoo") != 1 || !strings.Contains(names, "newpkg") {
		t.Errorf("names = %s, want each package once including pocket-only newpkg", names)
	}
}

func TestAptFeed_ExtendsRequiresEarlierBase(t *testing.T) {
	dir := t.TempDir()
	src := `
apt_feed(name = "main-security", distro = "debian", url = "https://security.example",
    suite = "trixie-security", codename = "trixie", component = "main",
    arches = ["amd64"], index = "feeds/main-security", keyring = "k.gpg",
    extends = "main")
`
	file := filepath.Join(dir, "MODULE.star")
	if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	eng := yoestar.NewEngine()
	eng.SetCurrentModule("debian", 1)
	_, err := starlark.ExecFileOptions(&syntax.FileOptions{}, &starlark.Thread{Name: "test"}, file, nil,
		starlark.StringDict{"apt_feed": Builtin(eng)})
	if err == nil || !strings.Contains(err.Error(), "extends") {
		t.Fatalf("want extends error, got %v", err)
	}
}
