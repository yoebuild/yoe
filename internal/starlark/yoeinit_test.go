package starlark

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

func yoeInitMachine() *Machine {
	zero := 0
	return &Machine{
		Name: "board",
		Arch: "x86_64",
		Partitions: []Partition{
			{Label: "boot", Type: "vfat", Size: "64M", Role: "boot"},
			{Label: "rootfs", Type: "ext4", Size: "2G", Role: "rootfs"},
			{Label: "data", Type: "ext4", Size: "fill", Role: "data"},
		},
		YoeInit: &YoeInitConfig{Disk: "vda", Table: "mbr", WaitForRemovalS: &zero},
	}
}

func TestValidateYoeInit(t *testing.T) {
	if err := yoeInitMachine().validateYoeInit(); err != nil {
		t.Fatalf("valid machine rejected: %v", err)
	}

	cases := []struct {
		name string
		edit func(*Machine)
		want string
	}{
		{"no disk", func(m *Machine) { m.YoeInit.Disk = "" }, "requires disk"},
		{"bad table", func(m *Machine) { m.YoeInit.Table = "bsd" }, "table"},
		{"bad overlay", func(m *Machine) { m.YoeInit.Overlay = "merge" }, "overlay"},
		{"bad data policy", func(m *Machine) { m.YoeInit.DataOnFailure = "ignore" }, "data_on_failure"},
		{"no data role", func(m *Machine) { m.Partitions = m.Partitions[:2] }, `role = "data"`},
		{"two rootfs roles", func(m *Machine) { m.Partitions[0].Role = "rootfs" }, `role = "boot"`},
		{"missing role", func(m *Machine) {
			m.Partitions = append([]Partition{{Label: "extra", Type: "ext4", Size: "1G"}}, m.Partitions...)
		}, "needs a role"},
		{"fill not last", func(m *Machine) { m.Partitions[1].Size = "fill" }, "only the last partition"},
	}
	for _, c := range cases {
		m := yoeInitMachine()
		c.edit(m)
		err := m.validateYoeInit()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error = %v, want one containing %q", c.name, err, c.want)
		}
	}
}

func TestLayoutHash(t *testing.T) {
	base := yoeInitMachine().LayoutHash()
	if len(base) != 64 {
		t.Fatalf("LayoutHash = %q, want 64 hex characters", base)
	}
	if again := yoeInitMachine().LayoutHash(); again != base {
		t.Errorf("LayoutHash is not stable: %q then %q", base, again)
	}

	// Anything yoe-init compares against the disk changes the hash.
	edits := map[string]func(*Machine){
		"table": func(m *Machine) { m.YoeInit.Table = "gpt" },
		"size":  func(m *Machine) { m.Partitions[1].Size = "4G" },
		"fs":    func(m *Machine) { m.Partitions[0].Type = "ext4" },
		"label": func(m *Machine) { m.Partitions[2].Label = "storage" },
	}
	for name, edit := range edits {
		m := yoeInitMachine()
		edit(m)
		if m.LayoutHash() == base {
			t.Errorf("changing %s left the layout hash unchanged", name)
		}
	}

	// Update policy is not part of the layout.
	m := yoeInitMachine()
	m.YoeInit.Overlay = "keep"
	if m.LayoutHash() != base {
		t.Errorf("changing the overlay policy changed the layout hash")
	}

	if got := (&Machine{}).LayoutHash(); got != "" {
		t.Errorf("LayoutHash without yoe_init = %q, want empty", got)
	}
}

func TestYoeInitJSON(t *testing.T) {
	m := yoeInitMachine()
	var doc struct {
		Machine string `json:"machine"`
		Disk    struct {
			Match      string `json:"match"`
			Table      string `json:"table"`
			Layout     string `json:"layout"`
			Partitions []struct {
				Label, Size, FS, Role string
			} `json:"partitions"`
		} `json:"disk"`
		Update map[string]any `json:"update"`
	}
	if err := json.Unmarshal([]byte(m.YoeInitJSON()), &doc); err != nil {
		t.Fatalf("YoeInitJSON is not valid JSON: %v", err)
	}
	if doc.Machine != "board" || doc.Disk.Match != "vda" || doc.Disk.Table != "mbr" {
		t.Errorf("unexpected header: %+v", doc)
	}
	if doc.Disk.Layout != m.LayoutHash() {
		t.Errorf("layout = %q, want the machine's layout hash", doc.Disk.Layout)
	}
	if len(doc.Disk.Partitions) != 3 || doc.Disk.Partitions[2].Role != "data" || doc.Disk.Partitions[0].FS != "vfat" {
		t.Errorf("unexpected partitions: %+v", doc.Disk.Partitions)
	}
	// An explicit 0 is written; unset options are left to yoe-init's defaults.
	if v, ok := doc.Update["wait_for_removal_s"]; !ok || v != float64(0) {
		t.Errorf("wait_for_removal_s = %v (present %v), want 0", v, ok)
	}
	if _, ok := doc.Update["overlay"]; ok {
		t.Errorf("unset overlay policy was written: %v", doc.Update)
	}
}

func TestMachineConfigYoeInit(t *testing.T) {
	m := yoeInitMachine()
	m.Kernel = KernelConfig{Unit: "linux", Initramfs: "yoe-initramfs"}
	mc := buildMachineConfigStruct(m)

	yv, err := mc.Attr("yoe_init")
	if err != nil {
		t.Fatalf("machine_config has no yoe_init attr: %v", err)
	}
	ys := yv.(*starlarkstruct.Struct)
	if got := structString(ys, "layout"); got != m.LayoutHash() {
		t.Errorf("yoe_init.layout = %q, want %q", got, m.LayoutHash())
	}
	if got := structString(ys, "config_json"); got != m.YoeInitJSON() {
		t.Errorf("yoe_init.config_json does not match YoeInitJSON")
	}

	kv, _ := mc.Attr("kernel")
	if got := structString(kv.(*starlarkstruct.Struct), "initramfs"); got != "yoe-initramfs" {
		t.Errorf("kernel.initramfs = %q, want yoe-initramfs", got)
	}

	// A machine without yoe-init exposes neither attribute.
	plain := buildMachineConfigStruct(&Machine{Name: "plain", Arch: "x86_64"})
	if _, err := plain.Attr("yoe_init"); err == nil {
		t.Errorf("machine without yoe_init exposes a yoe_init attr")
	}
}

func yoeInitStruct(fields starlark.StringDict) *starlarkstruct.Struct {
	return starlarkstruct.FromStringDict(starlark.String("yoe_init_config"), fields)
}

func TestParseYoeInitOptions(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "hooks"), 0o755)
	os.WriteFile(filepath.Join(dir, "hooks", "20-leds.sh"), []byte("#!/bin/sh\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "hooks", "10-gpio.sh"), []byte("#!/bin/sh\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "logo.png"), []byte("png"), 0o644)

	hooks := starlark.NewDict(1)
	hooks.SetKey(starlark.String("early"), starlark.NewList([]starlark.Value{
		starlark.String("hooks/20-leds.sh"), starlark.String("hooks/10-gpio.sh"),
	}))
	fields := starlark.StringDict{
		"disk":               starlark.String("mmcblk0"),
		"table":              starlark.String("gpt"),
		"console":            starlark.String("ttyS2"),
		"watchdog":           starlark.String("/dev/watchdog0"),
		"watchdog_timeout_s": starlark.MakeInt(30),
		"splash":             starlark.False,
		"splash_background":  starlark.String("#1c1e2e"),
		"splash_rotation":    starlark.MakeInt(90),
		"splash_min_s":       starlark.MakeInt(3),
		"hooks":              hooks,
		"logo":               starlark.String("logo.png"),
	}
	c, err := parseYoeInitConfig(yoeInitStruct(fields), dir)
	if err != nil {
		t.Fatalf("parseYoeInitConfig: %v", err)
	}
	// A stage's scripts are kept in the order yoe-init runs them.
	want := []string{filepath.Join(dir, "hooks", "10-gpio.sh"), filepath.Join(dir, "hooks", "20-leds.sh")}
	if got := c.Hooks["early"]; len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("early hooks = %v, want %v", got, want)
	}
	if c.Logo != filepath.Join(dir, "logo.png") || c.AssetsHash == "" {
		t.Errorf("logo = %q, assets hash = %q", c.Logo, c.AssetsHash)
	}

	m := yoeInitMachine()
	m.YoeInit = c
	if err := m.validateYoeInit(); err != nil {
		t.Fatalf("validateYoeInit: %v", err)
	}
	var doc struct {
		Console  string
		Watchdog struct {
			Device    string
			Timeout_s int
		}
		Splash struct {
			Enabled    *bool
			Background string
			Rotation   int
		}
	}
	if err := json.Unmarshal([]byte(m.YoeInitJSON()), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Console != "ttyS2" || doc.Watchdog.Device != "/dev/watchdog0" || doc.Watchdog.Timeout_s != 30 {
		t.Errorf("console/watchdog = %+v", doc)
	}
	if doc.Splash.Enabled == nil || *doc.Splash.Enabled || doc.Splash.Background != "#1c1e2e" || doc.Splash.Rotation != 90 {
		t.Errorf("splash = %+v", doc.Splash)
	}
	if !strings.Contains(m.YoeInitJSON(), `"min_s":3`) && !strings.Contains(m.YoeInitJSON(), `"min_s": 3`) {
		t.Errorf("splash min_s missing from %s", m.YoeInitJSON())
	}

	// The hash follows file contents, so an edited script rebuilds the initramfs.
	os.WriteFile(filepath.Join(dir, "hooks", "10-gpio.sh"), []byte("#!/bin/sh\necho changed\n"), 0o644)
	c2, err := parseYoeInitConfig(yoeInitStruct(fields), dir)
	if err != nil || c2.AssetsHash == c.AssetsHash {
		t.Errorf("assets hash did not follow a script change (err %v)", err)
	}

	// Machines that set none of these write none of them.
	plain := yoeInitMachine().YoeInitJSON()
	for _, key := range []string{"console", "watchdog", "splash"} {
		if strings.Contains(plain, `"`+key+`"`) {
			t.Errorf("unset %s was written: %s", key, plain)
		}
	}
}

func TestParseYoeInitRejects(t *testing.T) {
	dir := t.TempDir()
	hooks := func(stage, file string) *starlark.Dict {
		d := starlark.NewDict(1)
		d.SetKey(starlark.String(stage), starlark.NewList([]starlark.Value{starlark.String(file)}))
		return d
	}
	for name, fields := range map[string]starlark.StringDict{
		"unknown stage":  {"hooks": hooks("late", "a.sh")},
		"missing script": {"hooks": hooks("early", "a.sh")},
		"path escape":    {"hooks": hooks("early", "../a.sh")},
		"missing logo":   {"logo": starlark.String("logo.png")},
		"splash type":    {"splash": starlark.String("yes")},
	} {
		if _, err := parseYoeInitConfig(yoeInitStruct(fields), dir); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for name, edit := range map[string]func(*YoeInitConfig){
		"background": func(c *YoeInitConfig) { c.SplashBackground = "blue" },
		"rotation":   func(c *YoeInitConfig) { c.SplashRotation = 45 },
		"timeout":    func(c *YoeInitConfig) { c.WatchdogTimeoutS = 30 },
		"splash min": func(c *YoeInitConfig) { c.SplashMinS = -1 },
	} {
		m := yoeInitMachine()
		edit(m.YoeInit)
		if err := m.validateYoeInit(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestUpdateKeyID(t *testing.T) {
	dir := t.TempDir()
	_, priv, _ := ed25519.GenerateKey(nil)
	der, _ := x509.MarshalPKCS8PrivateKey(priv)
	os.WriteFile(filepath.Join(dir, "update.pem"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600)

	id := updateKeyID(dir, "update.pem")
	if len(id) != 16 || id != updateKeyID(dir, filepath.Join(dir, "update.pem")) {
		t.Errorf("key id = %q", id)
	}
	if updateKeyID(dir, "absent.pem") != "" {
		t.Error("a missing key produced an id")
	}
	os.WriteFile(filepath.Join(dir, "rsa.pem"), []byte("not a key"), 0o600)
	if _, err := LoadUpdateSigningKey(filepath.Join(dir, "rsa.pem")); err == nil {
		t.Error("a non-PEM file was accepted")
	}
}
