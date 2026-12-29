package starlark

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"go.starlark.net/starlark"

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
	// Console is the device yoe-init writes to, such as "ttyS2". Empty
	// follows the kernel's console= setting.
	Console string
	// Watchdog is the watchdog device yoe-init arms and services, such as
	// "/dev/watchdog0". Empty leaves the watchdog alone.
	Watchdog string
	// WatchdogTimeoutS is the watchdog timeout. Zero leaves yoe-init's
	// default, DefaultWatchdogTimeoutS.
	WatchdogTimeoutS int
	// Splash turns the splash screen on or off. nil leaves yoe-init's
	// default, which is on.
	Splash *bool
	// SplashBackground is the background color, "#rrggbb".
	SplashBackground string
	// SplashRotation rotates the splash: 0, 90, 180, or 270.
	SplashRotation int
	// SplashDisplayWaitS bounds the wait for a display to appear.
	SplashDisplayWaitS *int
	// SplashMinS is the shortest time the splash stays up on a boot.
	SplashMinS int
	// Hooks maps a stage to the absolute paths of its scripts.
	Hooks map[string][]string
	// Logo is the absolute path of the splash logo, a PNG file.
	Logo string
	// AssetsHash covers the contents of the hook scripts and the logo.
	AssetsHash string
}

// YoeInitHookStages lists the stages at which yoe-init runs hook scripts,
// in the order they run.
var YoeInitHookStages = []string{"early", "pre-update", "post-update", "pre-switch-root"}

var colorRE = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// parseYoeInitConfig reads a yoe_init_config() struct. Hook scripts and the
// logo are named relative to filesDir, the directory beside the machine file
// that is named after it.
func parseYoeInitConfig(s *starlarkstruct.Struct, filesDir string) (*YoeInitConfig, error) {
	c := &YoeInitConfig{
		Disk:             structString(s, "disk"),
		Table:            structString(s, "table"),
		DataOnFailure:    structString(s, "data_on_failure"),
		Search:           structStringList(s, "search"),
		Overlay:          structString(s, "overlay"),
		Console:          structString(s, "console"),
		Watchdog:         structString(s, "watchdog"),
		SplashBackground: structString(s, "splash_background"),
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
	if n, ok := structInt(s, "watchdog_timeout_s"); ok {
		c.WatchdogTimeoutS = n
	}
	if n, ok := structInt(s, "splash_rotation"); ok {
		c.SplashRotation = n
	}
	if n, ok := structInt(s, "splash_display_wait_s"); ok {
		c.SplashDisplayWaitS = &n
	}
	if n, ok := structInt(s, "splash_min_s"); ok {
		c.SplashMinS = n
	}
	if v, err := s.Attr("splash"); err == nil {
		b, ok := v.(starlark.Bool)
		if !ok {
			return nil, fmt.Errorf("yoe_init splash must be True or False")
		}
		on := bool(b)
		c.Splash = &on
	}

	resolve := func(name string) (string, error) {
		if name == "" || filepath.IsAbs(name) || strings.Contains("/"+name+"/", "/../") {
			return "", fmt.Errorf("yoe_init file %q must be a relative path inside %s", name, filesDir)
		}
		if filesDir == "" {
			return "", fmt.Errorf("yoe_init file %q: the machine's file directory is not known", name)
		}
		return filepath.Join(filesDir, name), nil
	}

	h := sha256.New()
	hashFile := func(label, path string) error {
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("yoe_init %s: %w", label, err)
		}
		fmt.Fprintf(h, "%s:%s:%d\n", label, filepath.Base(path), len(data))
		h.Write(data)
		return nil
	}

	if v, err := s.Attr("hooks"); err == nil {
		dict, ok := v.(*starlark.Dict)
		if !ok {
			return nil, fmt.Errorf("yoe_init hooks must be a dict of stage to a list of script files")
		}
		c.Hooks = map[string][]string{}
		for _, item := range dict.Items() {
			stage, _ := starlark.AsString(item[0])
			known := false
			for _, st := range YoeInitHookStages {
				known = known || st == stage
			}
			if !known {
				return nil, fmt.Errorf("yoe_init hooks: unknown stage %q (valid: %s)", stage, strings.Join(YoeInitHookStages, ", "))
			}
			list, ok := item[1].(*starlark.List)
			if !ok {
				return nil, fmt.Errorf("yoe_init hooks[%q] must be a list of script files", stage)
			}
			for i := 0; i < list.Len(); i++ {
				name, _ := starlark.AsString(list.Index(i))
				path, err := resolve(name)
				if err != nil {
					return nil, err
				}
				c.Hooks[stage] = append(c.Hooks[stage], path)
			}
			// yoe-init runs a stage's scripts in name order.
			sort.Strings(c.Hooks[stage])
		}
		for _, stage := range YoeInitHookStages {
			for _, path := range c.Hooks[stage] {
				if err := hashFile("hook "+stage, path); err != nil {
					return nil, err
				}
			}
		}
	}
	if logo := structString(s, "logo"); logo != "" {
		path, err := resolve(logo)
		if err != nil {
			return nil, err
		}
		if err := hashFile("logo", path); err != nil {
			return nil, err
		}
		c.Logo = path
	}
	if len(c.Hooks) > 0 || c.Logo != "" {
		c.AssetsHash = fmt.Sprintf("%x", h.Sum(nil))
	}
	return c, nil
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
	if c.SplashBackground != "" && !colorRE.MatchString(c.SplashBackground) {
		return fmt.Errorf("machine %q: yoe_init splash_background must be a color like \"#1c1e2e\"", m.Name)
	}
	switch c.SplashRotation {
	case 0, 90, 180, 270:
	default:
		return fmt.Errorf("machine %q: yoe_init splash_rotation must be 0, 90, 180, or 270", m.Name)
	}
	if c.SplashMinS < 0 || c.SplashMinS > 60 {
		return fmt.Errorf("machine %q: yoe_init splash_min_s must be from 0 to 60", m.Name)
	}
	if c.WatchdogTimeoutS != 0 && c.Watchdog == "" {
		return fmt.Errorf("machine %q: yoe_init watchdog_timeout_s needs watchdog (the device, e.g. \"/dev/watchdog0\")", m.Name)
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

type yoeInitWatchdogJSON struct {
	Device   string `json:"device"`
	TimeoutS int    `json:"timeout_s,omitempty"`
}

type yoeInitSplashJSON struct {
	Enabled      *bool  `json:"enabled,omitempty"`
	Background   string `json:"background,omitempty"`
	Rotation     int    `json:"rotation,omitempty"`
	DisplayWaitS *int   `json:"display_wait_s,omitempty"`
	MinS         int    `json:"min_s,omitempty"`
}

type yoeInitJSON struct {
	Machine  string               `json:"machine"`
	Console  string               `json:"console,omitempty"`
	Disk     yoeInitDiskJSON      `json:"disk"`
	Update   yoeInitUpdateJSON    `json:"update"`
	Watchdog *yoeInitWatchdogJSON `json:"watchdog,omitempty"`
	Splash   *yoeInitSplashJSON   `json:"splash,omitempty"`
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
	doc.Console = c.Console
	if c.Watchdog != "" {
		doc.Watchdog = &yoeInitWatchdogJSON{Device: c.Watchdog, TimeoutS: c.WatchdogTimeoutS}
	}
	if c.Splash != nil || c.SplashBackground != "" || c.SplashRotation != 0 || c.SplashDisplayWaitS != nil || c.SplashMinS != 0 {
		doc.Splash = &yoeInitSplashJSON{
			Enabled:      c.Splash,
			Background:   c.SplashBackground,
			Rotation:     c.SplashRotation,
			DisplayWaitS: c.SplashDisplayWaitS,
			MinS:         c.SplashMinS,
		}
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

// ProjectPath resolves a path from a project setting: absolute as given,
// "~/" from the home directory, anything else from the project directory.
func ProjectPath(projectDir, p string) string {
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(projectDir, p)
}

// LoadUpdateSigningKey reads an Ed25519 private key in PEM (PKCS #8) form,
// as written by `openssl genpkey -algorithm ed25519`.
func LoadUpdateSigningKey(path string) (ed25519.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("update signing key: %w", err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("update signing key %s: not a PEM file", path)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("update signing key %s: %w", path, err)
	}
	key, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("update signing key %s: not an Ed25519 key (create one with `openssl genpkey -algorithm ed25519`)", path)
	}
	return key, nil
}

// updateKeyID names the public half of the update signing key, so units
// that embed it rebuild when the key changes. It is empty when the key
// cannot be read; the build then reports the reason when it needs the key.
func updateKeyID(projectDir, signingKey string) string {
	key, err := LoadUpdateSigningKey(ProjectPath(projectDir, signingKey))
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(key.Public().(ed25519.PublicKey))
	return fmt.Sprintf("%x", sum[:8])
}

// DefaultWatchdogTimeoutS is the watchdog timeout yoe-init uses when the
// machine sets a watchdog device without a timeout.
const DefaultWatchdogTimeoutS = 60

// EffectiveWatchdogTimeoutS is the timeout the watchdog runs with: the
// configured value, or yoe-init's default.
func (c *YoeInitConfig) EffectiveWatchdogTimeoutS() int {
	if c.WatchdogTimeoutS != 0 {
		return c.WatchdogTimeoutS
	}
	return DefaultWatchdogTimeoutS
}
