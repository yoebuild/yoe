package serial

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// openPTY returns the two ends of a new pseudo-terminal.
func openPTY(t *testing.T) (ptmx, tty *os.File) {
	t.Helper()
	ptmx, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminals here: %v", err)
	}
	t.Cleanup(func() { ptmx.Close() })
	if err := unix.IoctlSetPointerInt(int(ptmx.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(int(ptmx.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	tty, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tty.Close() })
	return ptmx, tty
}

// On a terminal, Interactive turns enhanced key reporting off before it
// invites input and restores the previous kitty flags on detach.
func TestInteractive_LegacyKeys(t *testing.T) {
	ptmx, tty := openPTY(t)
	screen := &syncBuffer{}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := ptmx.Read(buf)
			screen.Write(buf[:n])
			if err != nil {
				return
			}
		}
	}()

	c := &memConsole{out: make(chan []byte)}
	done := make(chan error, 1)
	go func() {
		done <- Interactive(context.Background(), c, tty, tty, InteractiveOptions{Banner: "BANNER"})
	}()
	waitFor(t, "banner", func() bool { return strings.Contains(screen.String(), "BANNER") })
	before, _, _ := strings.Cut(screen.String(), "BANNER")
	for _, seq := range []string{"\x1b[>u", "\x1b[>4m"} {
		if !strings.Contains(before, seq) {
			t.Errorf("%q not sent before the banner; got %q", seq, before)
		}
	}

	if _, err := ptmx.Write([]byte("\x14q")); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Interactive: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ctrl-t q did not detach")
	}
	waitFor(t, "restored keyboard flags", func() bool {
		_, after, _ := strings.Cut(screen.String(), "detached")
		return strings.Contains(after, "\x1b[<1u")
	})
}
