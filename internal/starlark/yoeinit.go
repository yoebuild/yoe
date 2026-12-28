package starlark

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"

	"go.starlark.net/starlarkstruct"
)

// YoeInitConfig is the machine's `yoe_init = yoe_init_config(...)` block. It
// holds what yoe-init cannot derive from the partition list: which disk it
// manages, the partition table type, and update policy. Optional fields left
// unset are omitted from the generated configuration, so yoe-init's own
// defaults apply.
type YoeInitConfig struct {
	// Disk selects the target disk: a kernel device name or a substring of
	// its sysfs path. Required.
	Disk string
	// Table is the partition table type, "mbr" or "gpt". Required.
	Table string
	// DiskWaitS bounds the wait for the target disk to appear.
	DiskWaitS int
	// DataOnFailure is "format" or "rescue": what to do with a data
	// partition that cannot be mounted.
	DataOnFailure string
	// Search lists where to look for bundles: "removable", "data".
	Search []string
	// MediaWaitS bounds the wait for removable media still enumerating.
	MediaWaitS int
	// Overlay is "reset" or "keep": what happens to the overlay when the
	// rootfs is rewritten.
	Overlay string
	// WaitForRemovalS bounds the wait for update media to be removed after
	// an update; 0 disables the wait. nil leaves yoe-init's default.
	WaitForRemovalS *int
}

func parseYoeInitConfig(s *starlarkstruct.Struct) *YoeInitConfig {
	c := &YoeInitConfig{
		Disk:          structString(s, "disk"),
		Table:         structString(s, "table"),
		DataOnFailure: structString(s, "data_on_failure"),
		Search:        structStringList(s, "search"),
		Overlay:       structString(s, "overlay"),
	}
	if n, ok := structInt(s, "disk_wait_s"); ok {
		c.DiskWaitS = n
	}
	if n, ok := structInt(s, "media_wait_s"); ok {
		c.MediaWaitS = n
	}
	if n, ok := structInt(s, "wait_for_removal_s"); ok {
		c.WaitForRemovalS = &n
	}
	return c
}

// validateYoeInit checks the machine's yoe-init settings and partition roles
// at evaluation time, so a layout yoe-init would reject fails the build
// instead of the first boot.
func (m *Machine) validateYoeInit() error {
	c := m.YoeInit
	if c.Disk == "" {
		return fmt.Errorf("machine %q: yoe_init requires disk (the target disk, e.g. \"vda\" or \"mmcblk0\")", m.Name)
	}
	if c.Table != "mbr" && c.Table != "gpt" {
		return fmt.Errorf("machine %q: yoe_init requires table = \"mbr\" or \"gpt\"", m.Name)
	}
	if c.DataOnFailure != "" && c.DataOnFailure != "format" && c.DataOnFailure != "rescue" {
		return fmt.Errorf("machine %q: yoe_init data_on_failure must be \"format\" or \"rescue\"", m.Name)
	}
	if c.Overlay != "" && c.Overlay != "reset" && c.Overlay != "keep" {
		return fmt.Errorf("machine %q: yoe_init overlay must be \"reset\" or \"keep\"", m.Name)
	}
	for _, role := range []string{"boot", "rootfs", "data"} {
		n := 0
		for _, p := range m.Partitions {
			if p.Role == role {
				n++
			}
		}
		if n != 1 {
			return fmt.Errorf("machine %q: yoe_init needs exactly one partition with role = %q, found %d", m.Name, role, n)
		}
	}
	for i, p := range m.Partitions {
		if p.Role == "" {
			return fmt.Errorf("machine %q: partition %q needs a role (boot, rootfs, or data) when yoe_init is set", m.Name, p.Label)
		}
		if p.Size == "fill" && i != len(m.Partitions)-1 {
			return fmt.Errorf("machine %q: only the last partition may have size \"fill\"", m.Name)
		}
	}
	return nil
}

// LayoutHash identifies the machine's partition layout: the table type and
// each partition's label, filesystem, size, and role. The same value goes
// into /etc/yoe-init.json and every update bundle's manifest, and yoe-init
// rejects a bundle whose layout differs from its own.
func (m *Machine) LayoutHash() string {
	if m.YoeInit == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "table:%s\n", m.YoeInit.Table)
	for _, p := range m.Partitions {
		fmt.Fprintf(&b, "%s:%s:%s:%s\n", p.Label, p.Type, p.Size, p.Role)
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(b.String())))
}

type yoeInitPartitionJSON struct {
	Label string `json:"label"`
	Size  string `json:"size"`
	FS    string `json:"fs"`
	Role  string `json:"role"`
}

type yoeInitDiskJSON struct {
	Match         string                 `json:"match"`
	WaitS         int                    `json:"wait_s,omitempty"`
	Table         string                 `json:"table"`
	Layout        string                 `json:"layout"`
	DataOnFailure string                 `json:"data_on_failure,omitempty"`
	Partitions    []yoeInitPartitionJSON `json:"partitions"`
}

type yoeInitUpdateJSON struct {
	Search          []string `json:"search,omitempty"`
	MediaWaitS      int      `json:"media_wait_s,omitempty"`
	Overlay         string   `json:"overlay,omitempty"`
	WaitForRemovalS *int     `json:"wait_for_removal_s,omitempty"`
}

type yoeInitJSON struct {
	Machine string            `json:"machine"`
	Disk    yoeInitDiskJSON   `json:"disk"`
	Update  yoeInitUpdateJSON `json:"update"`
}

// YoeInitJSON renders /etc/yoe-init.json for the machine. The output is
// deterministic, since it feeds the initramfs unit's hash.
func (m *Machine) YoeInitJSON() string {
	if m.YoeInit == nil {
		return ""
	}
	c := m.YoeInit
	doc := yoeInitJSON{
		Machine: m.Name,
		Disk: yoeInitDiskJSON{
			Match:         c.Disk,
			WaitS:         c.DiskWaitS,
			Table:         c.Table,
			Layout:        m.LayoutHash(),
			DataOnFailure: c.DataOnFailure,
		},
		Update: yoeInitUpdateJSON{
			Search:          c.Search,
			MediaWaitS:      c.MediaWaitS,
			Overlay:         c.Overlay,
			WaitForRemovalS: c.WaitForRemovalS,
		},
	}
	for _, p := range m.Partitions {
		doc.Disk.Partitions = append(doc.Disk.Partitions, yoeInitPartitionJSON{
			Label: p.Label, Size: p.Size, FS: p.Type, Role: p.Role,
		})
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		// Only strings, ints, and slices of them: cannot fail.
		panic(err)
	}
	return string(out) + "\n"
}
