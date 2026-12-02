package lastboot

import (
	"encoding/json"
	"fmt"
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

// The lockup detectors as the 6T's kernel (7.1, kernel/watchdog.c,
// kernel/hung_task.c, arm64's stack dump) prints them, made to happen by
// test_lockup (39-oneplus-6t.md §14.62).
const (
	softLockupDump = `Panic#1 Part1
<6>[  212.660141] test_lockup: START pid=611 time=30 +0 ns cooldown=0 +0 ns iterations=1 state=R disable_preempt
<6>[  212.660188] test_lockup: Start on CPU4
<0>[  236.081010] watchdog: BUG: soft lockup - CPU#4 stuck for 23s! [modprobe:611]
<4>[  236.081046] Modules linked in: test_lockup(+) q6voice ath10k_snoc ath10k_core
<4>[  236.081210] CPU: 4 UID: 0 PID: 611 Comm: modprobe Not tainted 7.1.0-rc1-sdm845 #1 PREEMPT
<4>[  236.081219] Hardware name: OnePlus 6T (DT)
<4>[  236.081233] pc : __delay+0x48/0x60
<4>[  236.081247] lr : __const_udelay+0x30/0x48
<4>[  236.081258] x29: ffff80008a2fbb30 x28: 0000000000000000 x27: 0000000000000000
<4>[  236.081350] Call trace:
<4>[  236.081353]  __delay+0x48/0x60 (P)
<4>[  236.081362]  __const_udelay+0x30/0x48
<4>[  236.081370]  test_lockup+0x1d0/0x320 [test_lockup]
<4>[  236.081381]  test_lockup_init+0x36c/0x1000 [test_lockup]
<4>[  236.081390]  do_one_initcall+0x60/0x2a0
<4>[  236.081467]  el0t_64_sync_handler+0x104/0x130
<4>[  236.081475]  el0t_64_sync+0x190/0x198
<0>[  236.081487] Kernel panic - not syncing: softlockup: hung tasks
<4>[  236.081493] CPU: 4 UID: 0 PID: 611 Comm: modprobe Tainted: G             L      7.1.0-rc1-sdm845 #1 PREEMPT
<4>[  236.081504] Call trace:
<4>[  236.081507]  show_stack+0x18/0x24 (C)
<4>[  236.081524]  vpanic+0x354/0x3b8
<2>[  236.081600] SMP: stopping secondary CPUs
`
	// The buddy detector: CPU3 finds CPU4's timer stopped. Without an NMI
	// CPU4 does not answer the request for its stack.
	hardLockupDump = `Panic#1 Part1
<6>[   98.200000] test_lockup: Start on CPU4
<0>[  110.400000] watchdog: CPU3: Watchdog detected hard LOCKUP on cpu 4
<4>[  110.400010] Modules linked in: test_lockup(+) q6voice
<6>[  110.400020] Sending NMI from CPU 3 to CPUs 4:
<0>[  120.400100] Kernel panic - not syncing: Hard LOCKUP
<4>[  120.400110] Call trace:
<4>[  120.400120]  show_stack+0x18/0x24 (C)
<4>[  120.400130]  watchdog_hardlockup_check+0x1c8/0x1d0
`
	// A task 20 s in D state (hung_task_timeout_secs lowered for the test):
	// only a warning, then the long press.
	hungTaskConsole = `[    0.000000] Booting Linux on physical CPU 0x0000000000 [0x517f803c]
[  842.123456] INFO: task modprobe:702 blocked for more than 20 seconds.
[  842.123470]       Not tainted 7.1.0-rc1-sdm845 #1
[  842.123475] "echo 0 > /proc/sys/kernel/hung_task_timeout_secs" disables this message.
[  842.123480] task:modprobe        state:D stack:0     pid:702   tgid:702   ppid:690    task_flags:0x400100 flags:0x00000008
[  842.123495] Call trace:
[  842.123498]  __switch_to+0xf0/0x158 (T)
[  842.123510]  __schedule+0x2b4/0x7e0
[  842.123518]  schedule+0x34/0x110
[  842.123525]  schedule_timeout+0x84/0x120
[  842.123533]  test_lockup+0x260/0x320 [test_lockup]
[  843.000000] phone-shell[455]: sleep: suspend aborted by a wake-up event
`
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

// A lockup detector's panic or warning: its own line (which CPU, which
// task) and the call trace under it, not the panic's.
func TestLockupDetail(t *testing.T) {
	softTrace := []string{"__delay+0x48/0x60 (P)", "__const_udelay+0x30/0x48", "test_lockup+0x1d0/0x320 [test_lockup]",
		"test_lockup_init+0x36c/0x1000 [test_lockup]", "do_one_initcall+0x60/0x2a0", "el0t_64_sync_handler+0x104/0x130", "el0t_64_sync+0x190/0x198"}
	hungTrace := []string{"__switch_to+0xf0/0x158 (T)", "__schedule+0x2b4/0x7e0", "schedule+0x34/0x110", "schedule_timeout+0x84/0x120",
		"test_lockup+0x260/0x320 [test_lockup]"}
	// The dump (the log's last few KiB) without the detector's line: the
	// console has it.
	cut := "Panic#1 Part1\n" + softLockupDump[strings.Index(softLockupDump, "<4>[  236.081046]"):]
	cutConsole := strings.NewReplacer("<0>", "", "<4>", "", "<6>", "", "<2>", "").Replace(softLockupDump[len("Panic#1 Part1\n"):])
	for _, c := range []struct {
		name    string
		clean   bool
		files   map[string]string
		reason  string
		summary string
		trace   []string
	}{
		{"soft lockup", false, map[string]string{"console-ramoops-0": consoleLog, "dmesg-ramoops-0": softLockupDump}, Watchdog,
			"BUG: soft lockup - CPU#4 stuck for 23s! [modprobe:611]", softTrace},
		{"soft lockup, the dump cut", false, map[string]string{"console-ramoops-0": cutConsole, "dmesg-ramoops-0": cut}, Watchdog,
			"BUG: soft lockup - CPU#4 stuck for 23s! [modprobe:611]", softTrace},
		{"hard lockup, no stack without an NMI", false, map[string]string{"dmesg-ramoops-0": hardLockupDump}, Watchdog,
			"CPU3: Watchdog detected hard LOCKUP on cpu 4", nil},
		{"hung task, then a reset", false, map[string]string{"console-ramoops-0": hungTaskConsole}, Watchdog,
			"INFO: task modprobe:702 blocked for more than 20 seconds.", hungTrace},
		{"hung task, then shut down", true, map[string]string{"console-ramoops-0": hungTaskConsole}, Normal, "", nil},
		{"a panic: its own stack", false, map[string]string{"console-ramoops-0": hungTaskConsole,
			"dmesg-ramoops-0": panicDump + "<4>[   57.402010] Call trace:\n<4>[   57.402020]  show_stack+0x18/0x24 (C)\n<4>[   57.402030]  sysrq_handle_crash+0x20/0x28\n"},
			Panic, "Kernel panic - not syncing: sysrq triggered crash", []string{"show_stack+0x18/0x24 (C)", "sysrq_handle_crash+0x20/0x28"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ph := newPhone(t)
			ph.boot("b1", nil)
			if c.clean {
				ph.shutdown()
			}
			r := ph.boot("b2", c.files)
			if r.Last.Reason != c.reason || r.Last.Summary != c.summary || !slices.Equal(r.Last.Trace, c.trace) {
				t.Fatalf("got %q %q %q,\nwant %q %q %q", r.Last.Reason, r.Last.Summary, r.Last.Trace, c.reason, c.summary, c.trace)
			}
			var rs Restart
			if err := json.Unmarshal([]byte(ph.kept("b1", RestartFile)), &rs); err != nil || !slices.Equal(rs.Trace, c.trace) {
				t.Fatalf("restart.json: %+v %v", rs, err)
			}
		})
	}
}

// The detectors' panics stay on only where pstore has a backend to keep
// them; a kernel without the detectors (QEMU's) is left alone.
func TestGuardPanics(t *testing.T) {
	for _, c := range []struct {
		name     string
		backend  string
		knobs    map[string]string
		want     map[string]string
		saysSome string
	}{
		{"ramoops", "ramoops\n", map[string]string{"softlockup_panic": "1\n", "hardlockup_panic": "1\n", "hung_task_panic": "0\n"},
			map[string]string{"softlockup_panic": "1\n", "hardlockup_panic": "1\n", "hung_task_panic": "0\n"}, "softlockup_panic, hardlockup_panic on, pstore's ramoops keeps"},
		{"no backend", "(null)\n", map[string]string{"softlockup_panic": "1\n", "hardlockup_panic": "1\n", "hung_task_panic": "2\n"},
			map[string]string{"softlockup_panic": "0\n", "hardlockup_panic": "0\n", "hung_task_panic": "0\n"}, "no pstore backend, softlockup_panic, hardlockup_panic, hung_task_panic set to 0"},
		{"no pstore at all", "", map[string]string{"softlockup_panic": "1\n"}, map[string]string{"softlockup_panic": "0\n"}, "no pstore backend"},
		{"panics off", "(null)\n", map[string]string{"softlockup_panic": "0\n", "hardlockup_panic": "0\n"},
			map[string]string{"softlockup_panic": "0\n", "hardlockup_panic": "0\n"}, ""},
		{"no detectors", "(null)\n", nil, nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := t.TempDir()
			p := Paths{Sysctl: filepath.Join(d, "sys"), Backend: filepath.Join(d, "backend")}
			_ = os.MkdirAll(p.Sysctl, 0o755)
			if c.backend != "" {
				_ = os.WriteFile(p.Backend, []byte(c.backend), 0o444)
			}
			for k, v := range c.knobs {
				_ = os.WriteFile(filepath.Join(p.Sysctl, k), []byte(v), 0o644)
			}
			var said []string
			GuardPanics(p, func(f string, a ...any) { said = append(said, fmt.Sprintf(f, a...)) })
			for k, want := range c.want {
				if got, _ := os.ReadFile(filepath.Join(p.Sysctl, k)); string(got) != want {
					t.Errorf("%s: %q, want %q", k, got, want)
				}
			}
			if all := strings.Join(said, "\n"); (c.saysSome == "") != (all == "") || !strings.Contains(all, c.saysSome) {
				t.Errorf("said %q, want %q", all, c.saysSome)
			}
		})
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

// A bug report's reader sees the kernel's line first, then which kept
// files are the boot's, the panic's record before its console.
func TestText(t *testing.T) {
	ph := newPhone(t)
	ph.boot("b1", nil)
	r := ph.boot("b2", map[string]string{"console-ramoops-0": consoleLog, "dmesg-ramoops-0": panicDump, "pmsg-ramoops-0": "x"})
	want := "Kernel panic - not syncing: sysrq triggered crash\n\n" +
		"how the boot before ended: panic\n" +
		"that boot: b1\n" +
		"read at the start of boot b2, 2026-11-30T08:02:00Z\n" +
		"what pstore kept of it (on the phone in /var/lib/phone/crashes/b1):\n" +
		"  restarts/b1/dmesg-ramoops-0\n" +
		"  restarts/b1/console-ramoops-0\n" +
		"  restarts/b1/pmsg-ramoops-0\n"
	if got := Text(r, "restarts/", "/var/lib/phone"); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	ph.watchdog("watchdog0", "qcom_wdt", unix.WDIOF_CARDRESET)
	r = ph.boot("b3", nil)
	if got := Text(r, "restarts/", "/var/lib/phone"); !strings.HasPrefix(got, "reset by the watchdog qcom_wdt\n\nhow the boot before ended: watchdog (reset by qcom_wdt)\nthat boot: b2\n") ||
		!strings.HasSuffix(got, "pstore kept nothing of it\n") {
		t.Fatalf("after the watchdog:\n%s", got)
	}
}

func TestHeadline(t *testing.T) {
	for _, c := range []struct {
		r    Restart
		want string
	}{
		{Restart{Reason: Watchdog, Summary: "Kernel panic - not syncing: softlockup: hung tasks"}, "Kernel panic - not syncing: softlockup: hung tasks"},
		{Restart{Reason: Panic}, "a kernel panic"},
		{Restart{Reason: Watchdog}, "a watchdog's reset"},
		{Restart{Reason: Reset}, "reset without a shutdown, cause unknown: the power key held, or a watchdog that left no record"},
		{Restart{Reason: PowerLoss}, "a power loss, or a reset that did not keep the memory"},
		{Restart{Reason: Normal}, "shut down as it should"},
	} {
		if got := c.r.Headline(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.r, got, c.want)
		}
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
