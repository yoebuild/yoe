package starlark

import (
	"encoding/json"
	"strings"
	"testing"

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
