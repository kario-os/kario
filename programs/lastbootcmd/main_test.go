package lastbootcmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kario-os/kario/hal/lastboot"
)

func TestBootShutdownShow(t *testing.T) {
	d := t.TempDir()
	p := lastboot.Paths{Pstore: filepath.Join(d, "pstore"), State: filepath.Join(d, "state"), BootID: filepath.Join(d, "boot_id")}
	if err := os.MkdirAll(p.Pstore, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := func(want int, args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if got := run(args, &out, p); got != want {
			t.Fatalf("phone-lastboot %v: exit %d, want %d\n%s", args, got, want, out.String())
		}
		return out.String()
	}
	setBoot := func(id string) {
		if err := os.WriteFile(p.BootID, []byte(id+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	setBoot("b1")
	cmd(1, "show")
	cmd(2, "reboot")
	if out := cmd(0, "boot"); !strings.Contains(out, "the boot before (no record) ended: normal") {
		t.Fatalf("first boot: %s", out)
	}
	cmd(0, "shutdown")
	setBoot("b2")
	cmd(0, "boot")
	if err := os.WriteFile(filepath.Join(p.Pstore, "dmesg-ramoops-0"), []byte("Panic#1 Part1\n<0>[ 5.0] Kernel panic - not syncing: sysrq triggered crash\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	// Not shut down: the panic, read in the next boot.
	setBoot("b3")
	out := cmd(0, "boot")
	if !strings.Contains(out, "the boot before (b2) ended: panic (Kernel panic - not syncing: sysrq triggered crash)") ||
		!strings.Contains(out, "pstore's dmesg-ramoops-0 kept in "+filepath.Join(p.State, "crashes", "b2")) {
		t.Fatalf("after the panic: %s", out)
	}
	out = cmd(0, "show")
	if !strings.Contains(out, "this boot: b3, shut down: false") || !strings.Contains(out, "last restart: panic (Kernel panic") ||
		!strings.Contains(out, "kept: "+filepath.Join(p.State, "crashes", "b2")+": dmesg-ramoops-0 restart.json") {
		t.Fatalf("show: %s", out)
	}
	// Not shut down again, the console kept, no panic: a reset, cause unknown.
	if err := os.WriteFile(filepath.Join(p.Pstore, "console-ramoops-0"), []byte("[ 9.0] sysrq: Resetting\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	setBoot("b4")
	if out := cmd(0, "boot"); !strings.Contains(out, "the boot before (b3) ended: reset\n") {
		t.Fatalf("after the reset: %s", out)
	}
	// The watchdog's driver found its timer had reset the machine.
	p.Watchdogs = filepath.Join(d, "watchdog")
	if err := os.MkdirAll(filepath.Join(p.Watchdogs, "watchdog0"), 0o755); err != nil {
		t.Fatal(err)
	}
	for f, v := range map[string]string{"identity": "i6300ESB timer\n", "bootstatus": "32\n"} {
		if err := os.WriteFile(filepath.Join(p.Watchdogs, "watchdog0", f), []byte(v), 0o444); err != nil {
			t.Fatal(err)
		}
	}
	setBoot("b5")
	if out := cmd(0, "boot"); !strings.Contains(out, "the boot before (b4) ended: watchdog (reset by i6300ESB timer)") {
		t.Fatalf("after the watchdog: %s", out)
	}
	if out := cmd(0, "show"); !strings.Contains(out, "last restart: watchdog (reset by i6300ESB timer) (boot b4,") {
		t.Fatalf("show: %s", out)
	}
}
