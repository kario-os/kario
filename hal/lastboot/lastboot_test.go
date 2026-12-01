package lastboot

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// What ramoops leaves in pstore: the boot's console, and a panic's dump
// (sysrq c on QEMU, 6.18).
const (
	consoleLog = "[    0.000000] Booting Linux on physical CPU 0x0000000000 [0x000f0510]\n[   41.120007] systemd-shutdown[1]: Rebooting.\n"
	panicDump  = "Panic#1 Part1\n<6>[   57.401187] sysrq: Trigger a crash\n<0>[   57.401512] Kernel panic - not syncing: sysrq triggered crash\n<2>[   57.402003] CPU: 0 UID: 0 PID: 412 Comm: sh Not tainted 6.18.54-yocto-standard #1\n"
	oopsDump   = "Oops#1 Part1\n<1>[   12.000000] Unable to handle kernel NULL pointer dereference at virtual address 0000000000000000\n"
	lockupDump = "Panic#1 Part1\n<0>[  130.000000] Kernel panic - not syncing: softlockup: hung tasks\n"
)

type phone struct {
	t     testing.TB
	p     Paths
	boots int
}

func newPhone(t *testing.T) *phone {
	d := t.TempDir()
	p := Paths{Pstore: filepath.Join(d, "pstore"), State: filepath.Join(d, "state"), BootID: filepath.Join(d, "boot_id"), Watchdogs: filepath.Join(d, "watchdog")}
	if err := os.MkdirAll(p.Pstore, 0o755); err != nil {
		t.Fatal(err)
	}
	return &phone{t: t, p: p}
}

// watchdog is a watchdog's sysfs directory as its driver leaves it at
// boot: bootstatus 32 (WDIOF_CARDRESET) when its timer reset the machine.
func (ph *phone) watchdog(name, identity string, bootstatus int) {
	ph.t.Helper()
	d := filepath.Join(ph.p.Watchdogs, name)
	if err := os.MkdirAll(d, 0o755); err != nil {
		ph.t.Fatal(err)
	}
	for f, v := range map[string]string{"identity": identity, "bootstatus": strconv.Itoa(bootstatus)} {
		if err := os.WriteFile(filepath.Join(d, f), []byte(v+"\n"), 0o644); err != nil {
			ph.t.Fatal(err)
		}
	}
}

// boot starts boot id with pstore holding files, and runs Collect.
func (ph *phone) boot(id string, files map[string]string) Record {
	ph.t.Helper()
	if err := os.WriteFile(ph.p.BootID, []byte(id+"\n"), 0o644); err != nil {
		ph.t.Fatal(err)
	}
	for n, body := range files {
		if err := os.WriteFile(filepath.Join(ph.p.Pstore, n), []byte(body), 0o444); err != nil {
			ph.t.Fatal(err)
		}
	}
	ph.boots++
	r, err := Collect(ph.p, time.Date(2026, 11, 30, 8, ph.boots, 0, 0, time.UTC), ph.t.Logf)
	if err != nil {
		ph.t.Fatalf("Collect in boot %s: %v", id, err)
	}
	return r
}

func (ph *phone) shutdown() {
	ph.t.Helper()
	if err := MarkClean(ph.p); err != nil {
		ph.t.Fatal(err)
	}
}

func (ph *phone) pstoreLeft() []string {
	ents, _ := os.ReadDir(ph.p.Pstore)
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

func (ph *phone) kept(dir, name string) string {
	ph.t.Helper()
	raw, err := os.ReadFile(filepath.Join(ph.p.State, Dir, dir, name))
	if err != nil {
		ph.t.Fatal(err)
	}
	return string(raw)
}

func TestFirstBootIsNormal(t *testing.T) {
	ph := newPhone(t)
	r := ph.boot("b1", nil)
	if r.Boot != "b1" || r.Clean || r.Last.Reason != Normal || r.Last.Boot != "" || r.Last.Dir != "" {
		t.Fatalf("first boot: %+v", r)
	}
	if got, ok := Read(ph.p.State); !ok || got.Boot != "b1" {
		t.Fatalf("record read back: %+v %v", got, ok)
	}
}

// The QEMU test's three boots: a panic, the boot that finds it, a clean
// reboot after which the panic is neither kept again nor taken for the
// reason.
func TestPanicKeptOnce(t *testing.T) {
	ph := newPhone(t)
	ph.boot("b1", nil)
	r := ph.boot("b2", map[string]string{"console-ramoops-0": consoleLog, "dmesg-ramoops-0": panicDump})
	if r.Last.Reason != Panic || r.Last.Boot != "b1" || r.Last.Summary != "Kernel panic - not syncing: sysrq triggered crash" {
		t.Fatalf("after the panic: %+v", r.Last)
	}
	if r.Last.Dir != "b1" || !slices.Equal(r.Last.Files, []string{"console-ramoops-0", "dmesg-ramoops-0"}) {
		t.Fatalf("kept: %q %q", r.Last.Dir, r.Last.Files)
	}
	if got := ph.kept("b1", "dmesg-ramoops-0"); got != panicDump {
		t.Fatalf("dmesg kept as %q", got)
	}
	var rs Restart
	if err := json.Unmarshal([]byte(ph.kept("b1", RestartFile)), &rs); err != nil || rs.Reason != Panic || rs.Boot != "b1" {
		t.Fatalf("restart.json: %+v %v", rs, err)
	}
	if left := ph.pstoreLeft(); len(left) != 0 {
		t.Fatalf("pstore not emptied: %q", left)
	}
	ph.shutdown()
	r = ph.boot("b3", map[string]string{"console-ramoops-0": consoleLog})
	if r.Last.Reason != Normal || r.Last.Boot != "b2" || r.Last.Summary != "" {
		t.Fatalf("after the clean reboot: %+v", r.Last)
	}
	if got := Kept(ph.p.State); !slices.Equal(got, []string{"b2", "b1"}) {
		t.Fatalf("kept boots: %q", got)
	}
	if strings.Contains(ph.kept("b2", "console-ramoops-0"), "Panic") {
		t.Fatal("the panic kept again")
	}
}

// A reset that kept the RAM is a watchdog's only with a watchdog's own
// word for it: the power key held long and sysrq b leave the same pstore.
func TestReasons(t *testing.T) {
	for _, c := range []struct {
		name     string
		clean    bool
		files    map[string]string
		watchdog int
		reason   string
		summary  string
	}{
		{"shut down", true, map[string]string{"console-ramoops-0": consoleLog}, 0, Normal, ""},
		{"shut down, an oops on the way", true, map[string]string{"dmesg-ramoops-0": oopsDump}, 0, Normal, ""},
		{"not shut down, the RAM kept", false, map[string]string{"console-ramoops-0": consoleLog}, 0, Reset, ""},
		{"not shut down, an oops then a reset", false, map[string]string{"console-ramoops-0": consoleLog, "dmesg-ramoops-0": oopsDump}, 0, Reset, ""},
		{"not shut down, nothing kept", false, nil, 0, PowerLoss, ""},
		{"a panic", false, map[string]string{"dmesg-ramoops-1": panicDump}, 0, Panic, "Kernel panic - not syncing: sysrq triggered crash"},
		{"a panic while shutting down", true, map[string]string{"dmesg-ramoops-0": panicDump}, 0, Panic, "Kernel panic - not syncing: sysrq triggered crash"},
		{"a lockup detector's panic", false, map[string]string{"dmesg-ramoops-0": lockupDump}, 0, Watchdog, "Kernel panic - not syncing: softlockup: hung tasks"},
		{"the watchdog's reset, the RAM kept", false, map[string]string{"console-ramoops-0": consoleLog}, unix.WDIOF_CARDRESET, Watchdog, ""},
		{"the watchdog's reset, nothing kept", false, nil, unix.WDIOF_CARDRESET, Watchdog, ""},
		{"the watchdog's reset while shutting down", true, map[string]string{"console-ramoops-0": consoleLog}, unix.WDIOF_CARDRESET, Watchdog, ""},
		{"a watchdog with other bits", false, map[string]string{"console-ramoops-0": consoleLog}, unix.WDIOF_OVERHEAT | unix.WDIOF_POWERUNDER, Reset, ""},
		{"a panic, then the watchdog", false, map[string]string{"dmesg-ramoops-0": panicDump}, unix.WDIOF_CARDRESET, Panic, "Kernel panic - not syncing: sysrq triggered crash"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ph := newPhone(t)
			ph.boot("b1", nil)
			if c.clean {
				ph.shutdown()
			}
			ph.watchdog("watchdog0", "i6300ESB timer", c.watchdog)
			r := ph.boot("b2", c.files)
			if r.Last.Reason != c.reason || r.Last.Summary != c.summary {
				t.Fatalf("got %q %q, want %q %q", r.Last.Reason, r.Last.Summary, c.reason, c.summary)
			}
			want := ""
			if c.watchdog&unix.WDIOF_CARDRESET != 0 {
				want = "i6300ESB timer"
			}
			if r.Last.Watchdog != want {
				t.Fatalf("watchdog %q, want %q", r.Last.Watchdog, want)
			}
			if (len(c.files) > 0) != (r.Last.Dir == "b1") {
				t.Fatalf("kept in %q with %d files", r.Last.Dir, len(c.files))
			}
		})
	}
}

// Of several watchdogs the one that says it reset the machine is named;
// one without an identity by its directory.
func TestWatchdogNamed(t *testing.T) {
	ph := newPhone(t)
	ph.boot("b1", nil)
	ph.watchdog("watchdog0", "softdog", 0)
	ph.watchdog("watchdog1", "qcom_wdt", unix.WDIOF_CARDRESET|unix.WDIOF_KEEPALIVEPING)
	if err := os.Remove(filepath.Join(ph.p.Watchdogs, "watchdog1", "identity")); err != nil {
		t.Fatal(err)
	}
	r := ph.boot("b2", nil)
	if r.Last.Reason != Watchdog || r.Last.Watchdog != "watchdog1" {
		t.Fatalf("%+v", r.Last)
	}
	if err := os.WriteFile(filepath.Join(ph.p.Watchdogs, "watchdog1", "bootstatus"), []byte("garbage\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := ph.boot("b3", nil); r.Last.Reason != PowerLoss || r.Last.Watchdog != "" {
		t.Fatalf("an unreadable bootstatus: %+v", r.Last)
	}
}

func TestSameBootAgainChangesNothing(t *testing.T) {
	ph := newPhone(t)
	ph.boot("b1", nil)
	first := ph.boot("b2", map[string]string{"dmesg-ramoops-0": panicDump})
	again := ph.boot("b2", map[string]string{"console-ramoops-0": consoleLog})
	if again.Last.Reason != Panic || again.Last.Found != first.Last.Found {
		t.Fatalf("a second run in the boot changed the record: %+v", again.Last)
	}
	if left := ph.pstoreLeft(); !slices.Equal(left, []string{"console-ramoops-0"}) {
		t.Fatalf("pstore: %q", left)
	}
}

// Before phone-lastboot there is no record: the files are kept under the
// boot that found them, a panic is still a panic.
func TestNoRecordOfTheBootBefore(t *testing.T) {
	ph := newPhone(t)
	r := ph.boot("b7", map[string]string{"dmesg-ramoops-0": panicDump})
	if r.Last.Reason != Panic || r.Last.Boot != "" || r.Last.Dir != "before-b7" {
		t.Fatalf("%+v", r.Last)
	}
}

func TestMarkCleanNeedsThisBoot(t *testing.T) {
	ph := newPhone(t)
	ph.boot("b1", nil)
	if err := os.WriteFile(ph.p.BootID, []byte("b2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := MarkClean(ph.p); err == nil {
		t.Fatal("marked a boot never collected")
	}
	if r, _ := Read(ph.p.State); r.Clean {
		t.Fatal("the boot before marked clean")
	}
}

// The files stay in pstore until the record that names them is written.
func TestPstoreKeptWhenTheStoreFails(t *testing.T) {
	ph := newPhone(t)
	if err := os.MkdirAll(ph.p.State, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ph.p.State, Dir), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ph.p.BootID, []byte("b1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ph.p.Pstore, "dmesg-ramoops-0"), []byte(panicDump), 0o444); err != nil {
		t.Fatal(err)
	}
	if _, err := Collect(ph.p, time.Now(), t.Logf); err == nil {
		t.Fatal("Collect wrote into a file")
	}
	if left := ph.pstoreLeft(); !slices.Equal(left, []string{"dmesg-ramoops-0"}) {
		t.Fatalf("pstore: %q", left)
	}
}

func TestOldBootsPruned(t *testing.T) {
	ph := newPhone(t)
	ph.boot("b0", nil)
	for i := 1; i <= Keep+3; i++ {
		ph.shutdown()
		if err := os.WriteFile(filepath.Join(ph.p.Pstore, "console-ramoops-0"), []byte(consoleLog), 0o444); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(ph.p.BootID, []byte("b"+string(rune('a'+i))+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Collect(ph.p, time.Date(2026, 11, 30, 8, i, 0, 0, time.UTC), t.Logf); err != nil {
			t.Fatal(err)
		}
	}
	kept := Kept(ph.p.State)
	if len(kept) != Keep || kept[0] != "b"+string(rune('a'+Keep+2)) {
		t.Fatalf("kept %q", kept)
	}
	if _, err := os.Stat(filepath.Join(ph.p.State, Dir, "b0")); err == nil {
		t.Fatal("the oldest boot's files still there")
	}
}
