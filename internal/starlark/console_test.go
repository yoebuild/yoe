package starlark

import "testing"

func TestMachineConsole(t *testing.T) {
	for cmdline, want := range map[string]string{
		"":                                       "",
		"root=/dev/vda1 rw":                      "",
		"console=ttyS0 root=/dev/vda1":           "ttyS0",
		"console=ttyAMA0,115200 rw":              "ttyAMA0",
		"console=tty1 console=ttyAMA0,115200 rw": "ttyAMA0",
	} {
		m := &Machine{Kernel: KernelConfig{Cmdline: cmdline}}
		if got := m.Console(); got != want {
			t.Errorf("Console() for %q = %q, want %q", cmdline, got, want)
		}
	}
}
