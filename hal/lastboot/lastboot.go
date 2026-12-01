// Package lastboot tells how the boot before this one ended and keeps what
// the kernel's pstore (ramoops, a region of RAM a warm reset keeps) saved
// of it in the Shell's crash store, beside crashes.json: phone-lastboot
// runs Collect early at every boot and MarkClean at shutdown, the Shell
// reads the record for Settings › About › Last restart and the bug report.
//
// The reason comes from what outlives the boot: whether the boot was shut
// down (MarkClean, on the data partition), what pstore holds (only after
// a reset that kept the RAM) and a watchdog driver's finding that its
// timer reset the machine (bootstatus, read once at boot):
//
//	a panic's record                       panic (watchdog: a lockup detector's)
//	a watchdog's record of its reset       watchdog
//	shut down                              normal
//	not shut down, pstore holds something  reset (one that kept the RAM: the power
//	                                       key held, a watchdog that left no record;
//	                                       which is not known)
//	not shut down, pstore empty            power loss (or a reset that lost the RAM)
//
// pstore is emptied once its files are kept, so the next boot neither
// keeps them again nor takes an old panic for its own.
package lastboot

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/kario-os/kario/statefile"
)

// The reasons a boot ended.
const (
	Normal    = "normal"
	Panic     = "panic"
	Watchdog  = "watchdog"
	Reset     = "reset"
	PowerLoss = "power-loss"
)

const (
	// Dir is the kernel's part of the crash store, under the Shell's state
	// directory (crashes.json is the apps'); a boot's files are in
	// Dir/<its boot id>/.
	Dir = "crashes"
	// File is the record in Dir.
	File = "boot.json"
	// RestartFile describes a boot's kept files, in its directory; written
	// after them.
	RestartFile = "restart.json"
	// Keep: the boots whose files are kept; older ones are removed.
	Keep = 8
	// fileMax: a pstore file is kept by its end past this (ramoops' zones
	// are a few hundred KiB; pmsg's 2 MiB on the 6T).
	fileMax = 4 << 20
)

// Restart is how one boot ended.
type Restart struct {
	// Boot is the boot id of the boot that ended ("" when no record of it
	// was kept: the first boot, or before phone-lastboot).
	Boot   string `json:"boot,omitempty"`
	Reason string `json:"reason"`
	// Summary is the panic's own line ("Kernel panic - not syncing: ...").
	Summary string `json:"summary,omitempty"`
	// Watchdog names the watchdog whose driver found that it reset the
	// machine (its identity: "i6300ESB timer", "qcom_wdt").
	Watchdog string `json:"watchdog,omitempty"`
	// Found: when the next boot read it.
	Found time.Time `json:"found"`
	// Dir is where its pstore files are kept, relative to Dir; Files their names.
	Dir   string   `json:"dir,omitempty"`
	Files []string `json:"files,omitempty"`
}

// Record is File: this boot, whether it was shut down, how the one before ended.
type Record struct {
	Boot  string  `json:"boot"`
	Clean bool    `json:"clean,omitempty"`
	Last  Restart `json:"last"`
}

// Paths are where Collect reads and writes (tests point them elsewhere).
type Paths struct {
	Pstore string
	State  string
	BootID string
	// Watchdogs is the watchdogs' sysfs class (CONFIG_WATCHDOG_SYSFS):
	// /dev/watchdog would answer only to an opener, which starts it, and
	// PID 1 holds it.
	Watchdogs string
	// Mount: mount pstore's file system on Pstore if nothing is mounted there.
	Mount bool
}

// System is the phone's: pstore's file system, the Shell's state directory.
func System() Paths {
	return Paths{Pstore: "/sys/fs/pstore", State: "/var/lib/phone", BootID: "/proc/sys/kernel/random/boot_id",
		Watchdogs: "/sys/class/watchdog", Mount: true}
}

func (p Paths) bootID() (string, error) {
	raw, err := os.ReadFile(p.BootID)
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(raw))
	if id == "" {
		return "", errors.New("empty boot id")
	}
	return id, nil
}

// Read reads the record in stateDir; false when there is none.
func Read(stateDir string) (Record, bool) {
	var r Record
	raw, err := os.ReadFile(filepath.Join(stateDir, Dir, File))
	if err != nil || json.Unmarshal(raw, &r) != nil || r.Boot == "" {
		return Record{}, false
	}
	return r, true
}

func write(stateDir string, r Record) error {
	raw, _ := json.MarshalIndent(r, "", "  ")
	return statefile.Write(filepath.Join(stateDir, Dir, File), append(raw, '\n'), 0o600)
}

// Collect is the boot's part: how the boot before ended, its pstore files
// kept in Dir/<its boot id>/, then pstore emptied. Run again in the same
// boot it changes nothing.
func Collect(p Paths, now time.Time, logf func(string, ...any)) (Record, error) {
	cur, err := p.bootID()
	if err != nil {
		return Record{}, err
	}
	prev, had := Read(p.State)
	if had && prev.Boot == cur {
		return prev, nil
	}
	if p.Mount {
		mountPstore(p.Pstore, logf)
	}
	names, data := readPstore(p.Pstore, logf)
	last := Restart{Found: now.UTC(), Watchdog: watchdogReset(p.Watchdogs)}
	if had {
		last.Boot = prev.Boot
	}
	last.Reason, last.Summary = classify(!had || prev.Clean, last.Watchdog != "", names, data)
	if len(names) > 0 {
		last.Dir = cmp.Or(last.Boot, "before-"+cur)
		if err := keepFiles(filepath.Join(p.State, Dir, last.Dir), names, data, &last); err != nil {
			return Record{}, err
		}
	}
	r := Record{Boot: cur, Last: last}
	if err := write(p.State, r); err != nil {
		return Record{}, err
	}
	for _, n := range names {
		if err := os.Remove(filepath.Join(p.Pstore, n)); err != nil {
			logf("pstore: %v", err)
		}
	}
	prune(filepath.Join(p.State, Dir), logf)
	return r, nil
}

// MarkClean is the shutdown's part: this boot ended as it should.
func MarkClean(p Paths) error {
	cur, err := p.bootID()
	if err != nil {
		return err
	}
	r, ok := Read(p.State)
	if !ok || r.Boot != cur {
		return fmt.Errorf("no record of this boot (%s) in %s", cur, filepath.Join(p.State, Dir, File))
	}
	if r.Clean {
		return nil
	}
	r.Clean = true
	return write(p.State, r)
}

// mountPstore mounts pstore's file system where systemd did not.
func mountPstore(dir string, logf func(string, ...any)) {
	mounts, err := os.ReadFile("/proc/self/mounts")
	if err != nil || bytes.Contains(mounts, []byte(" "+dir+" pstore ")) {
		return
	}
	if _, err := os.Stat(dir); err != nil {
		return
	}
	if err := syscall.Mount("pstore", dir, "pstore", syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, ""); err != nil {
		logf("pstore: mount %s: %v", dir, err)
	}
}

func readPstore(dir string, logf func(string, ...any)) ([]string, map[string][]byte) {
	ents, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		logf("pstore: %v", err)
	}
	var names []string
	data := map[string][]byte{}
	for _, e := range ents {
		if !e.Type().IsRegular() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			logf("pstore: %v", err)
			continue
		}
		if len(raw) > fileMax {
			raw = append([]byte("(the beginning left out)\n"), raw[len(raw)-fileMax:]...)
		}
		names = append(names, e.Name())
		data[e.Name()] = raw
	}
	sort.Strings(names)
	return names, data
}

var (
	panicLine = regexp.MustCompile(`Kernel panic - not syncing: [^\n]*`)
	lockup    = regexp.MustCompile(`(?i)lockup|hung[_ ]task|watchdog`)
)

// watchdogReset is the identity of the watchdog whose driver found at
// boot that its timer had reset the machine (i6300esb's timeout flag,
// qcom_wdt's WDT_STS), "" when none did.
func watchdogReset(dir string) string {
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		raw, err := os.ReadFile(filepath.Join(dir, e.Name(), "bootstatus"))
		if err != nil {
			continue
		}
		st, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 32)
		if err != nil || st&unix.WDIOF_CARDRESET == 0 {
			continue
		}
		id, _ := os.ReadFile(filepath.Join(dir, e.Name(), "identity"))
		return cmp.Or(strings.TrimSpace(string(id)), e.Name())
	}
	return ""
}

// classify tells the reason from whether the boot was shut down, whether
// a watchdog reset it and its pstore files. A dmesg record starts with
// the kernel's reason for the dump ("Panic#1 Part1", "Oops#1 Part1").
func classify(clean, watchdog bool, names []string, data map[string][]byte) (reason, summary string) {
	for _, n := range names {
		if !strings.HasPrefix(n, "dmesg-") || !bytes.HasPrefix(data[n], []byte("Panic#")) {
			continue
		}
		reason = Panic
		if m := panicLine.Find(data[n]); m != nil && summary == "" {
			summary = strings.TrimSpace(string(m))
			if r := []rune(summary); len(r) > 200 {
				summary = string(r[:200]) + "…"
			}
		}
	}
	switch {
	case reason == Panic && lockup.MatchString(summary):
		return Watchdog, summary
	case reason == Panic:
		return Panic, summary
	case watchdog:
		return Watchdog, ""
	case clean:
		return Normal, ""
	case len(names) > 0:
		return Reset, ""
	}
	return PowerLoss, ""
}

// keepFiles writes the files into dir, each whole, then RestartFile: a
// directory without it was cut short and is written again.
func keepFiles(dir string, names []string, data map[string][]byte, last *Restart) error {
	for _, n := range names {
		if err := statefile.Write(filepath.Join(dir, n), data[n], 0o600); err != nil {
			return err
		}
	}
	last.Files = slices.Clone(names)
	raw, _ := json.MarshalIndent(last, "", "  ")
	return statefile.Write(filepath.Join(dir, RestartFile), append(raw, '\n'), 0o600)
}

// Kept lists the boots' directories in Dir under stateDir, newest first.
func Kept(stateDir string) []string {
	ents, _ := os.ReadDir(filepath.Join(stateDir, Dir))
	type kept struct {
		name string
		t    time.Time
	}
	var ks []kept
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		var r Restart
		raw, err := os.ReadFile(filepath.Join(stateDir, Dir, e.Name(), RestartFile))
		if err == nil {
			_ = json.Unmarshal(raw, &r)
		}
		ks = append(ks, kept{e.Name(), r.Found})
	}
	sort.SliceStable(ks, func(i, j int) bool { return ks[i].t.After(ks[j].t) })
	out := make([]string, len(ks))
	for i, k := range ks {
		out[i] = k.name
	}
	return out
}

func prune(dir string, logf func(string, ...any)) {
	kept := Kept(filepath.Dir(dir))
	for _, name := range kept[min(len(kept), Keep):] {
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			logf("pstore: %v", err)
		}
	}
}
