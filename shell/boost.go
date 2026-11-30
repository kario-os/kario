package shell

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// CPU boosts (37-motion.md §5 item 13, 28-battery.md §3): a key, a touch
// or an animation of the renderer raises the floor schedutil runs the
// Shell's group (the renderer is in it) and the app in front at, their
// cpu.uclamp.min, for boostHold after the last key or touch and while the
// renderer says it animates; idle, or with the screen off, the floor is 0
// again. A background app that runs (music, a push woken app) is capped at
// the little cores' capacity (cpu.uclamp.max), so the scheduler keeps it on
// them; nothing else is touched and goes where the scheduler puts it.
// Without the groups' clamps (off) the windows are still kept and counted
// with the CPU time in them, which is what a measurement compares.

const (
	boostHold = 200 * time.Millisecond
	// boostMin is in percent of the biggest core's capacity: above the
	// 6T's little cores (37.6%), so a boosted task runs on a big core at
	// about 1.4 GHz from its first instruction instead of starting low on a
	// little one while schedutil catches up.
	boostMin = 40.0
)

type boostShell struct {
	off  string // why no group is written
	root string // where cgroup2 is mounted
	// shell: the Shell's own group, "" when off; min is cpu.uclamp.min
	// while boosted, little the background apps' cpu.uclamp.max ("" on one
	// kind of core).
	shell, min, little string
	hold               time.Duration // 0 before setupBoost: no boost
	until              time.Time     // the last key's or touch's window ends
	motion             bool          // the renderer animates
	due                bool          // a check is queued for until
	on                 map[string]bool
	err                string // the last failure logged
	// since: when the boost began, zero without one; count and total are
	// the boosts so far and their time. cpu is the Shell's group's CPU time
	// when last read, cpuAll and cpuIn what it used since the start and
	// within boosts.
	since         time.Time
	count         int
	total         time.Duration
	cpu           time.Duration
	cpuAll, cpuIn time.Duration
}

// setupBoost runs after the groups are set up (setupKernel).
func (c *Core) setupBoost() {
	b := &c.boost
	b.min, b.hold, b.on = strconv.FormatFloat(boostMin, 'f', -1, 64), boostHold, map[string]bool{}
	min, hold, err := boostTuning(os.Getenv("PHONE_BOOST_MIN"), os.Getenv("PHONE_BOOST_HOLD_MS"))
	switch {
	case err != nil:
		b.off = err.Error()
	case min == 0:
		b.off, b.hold = "PHONE_BOOST_MIN=0", hold
	case c.cg == nil:
		b.off, b.hold = "no cgroups: "+c.cgOff, hold
	default:
		rel, _ := strings.CutPrefix(cgRead("/proc/self/cgroup"), "0::")
		b.setup("/sys/fs/cgroup", rel, "/sys/devices/system/cpu", min, hold)
	}
	b.cpu = c.uiCPU()
	if b.off != "" {
		c.log.Printf("boost: off (%s); the windows are counted (the dump's boost)", b.off)
		return
	}
	caps := "every core alike"
	if b.little != "" {
		caps = "background apps at most " + b.little + "% (the little cores)"
	}
	c.log.Printf("boost: cpu.uclamp.min %s%% for %s after a key or touch and while the renderer animates (the Shell's group %s and the app in front); %s",
		b.min, b.hold, strings.TrimPrefix(b.shell, b.root+"/"), caps)
}

// boostTuning reads the floor and the window the environment may set for
// a measurement (39-oneplus-6t.md §14.47).
func boostTuning(min, holdMS string) (float64, time.Duration, error) {
	m, hold := boostMin, boostHold
	if min != "" {
		v, err := strconv.ParseFloat(min, 64)
		if err != nil || v < 0 || v > 100 {
			return 0, 0, fmt.Errorf("PHONE_BOOST_MIN=%s: not a percent", min)
		}
		m = v
	}
	if holdMS != "" {
		v, err := strconv.Atoi(holdMS)
		if err != nil || v <= 0 {
			return 0, 0, fmt.Errorf("PHONE_BOOST_HOLD_MS=%s: not a number of milliseconds", holdMS)
		}
		hold = time.Duration(v) * time.Millisecond
	}
	return m, hold, nil
}

// setup finds the Shell's group rel under root and the little cores'
// share under cpus (sysfs's cpu directory).
func (b *boostShell) setup(root, rel, cpus string, min float64, hold time.Duration) {
	b.root, b.hold = root, hold
	b.min = strconv.FormatFloat(min, 'f', -1, 64)
	b.on = map[string]bool{}
	if !cgHas(filepath.Join(root, rel), "cpu.uclamp.min") {
		b.off = "no cpu.uclamp.min in " + rel + ": a kernel without CONFIG_UCLAMP_TASK_GROUP, or no cpu controller for the group"
		return
	}
	b.shell, b.little = filepath.Join(root, rel), littleShare(cpus)
}

// littleShare is the smallest core's capacity in percent of the biggest's
// (sharePercent); "" when every core is alike (or the kernel does not say).
func littleShare(cpus string) string {
	caps, _ := filepath.Glob(filepath.Join(cpus, "cpu[0-9]*", "cpu_capacity"))
	lo, hi := 0, 0
	for _, f := range caps {
		n, err := strconv.Atoi(cgRead(f))
		if err != nil || n <= 0 {
			continue
		}
		if lo == 0 || n < lo {
			lo = n
		}
		hi = max(hi, n)
	}
	if lo == hi {
		return ""
	}
	return sharePercent(lo, hi)
}

// sharePercent is lo in percent of hi, rounded down to the hundredth the
// kernel reads, so that its rounding never puts the cap above lo.
func sharePercent(lo, hi int) string {
	return strconv.FormatFloat(math.Floor(float64(lo)*10000/float64(hi))/100, 'f', 2, 64)
}

// boostInput: a key or a touch went down.
func (c *Core) boostInput() {
	b := &c.boost
	if b.hold == 0 {
		return
	}
	b.until = time.Now().Add(b.hold)
	if b.since.IsZero() {
		c.boostSync()
	}
	c.boostLater()
}

// boostMotion: the renderer began or ended an animation.
func (c *Core) boostMotion(on bool) {
	b := &c.boost
	if on != b.motion {
		b.motion = on
		c.boostSync()
	}
}

func (c *Core) boostLater() {
	b := &c.boost
	if b.due {
		return
	}
	b.due = true
	time.AfterFunc(time.Until(b.until), func() {
		c.Post(func() {
			b.due = false
			if time.Now().Before(b.until) {
				c.boostLater()
				return
			}
			c.boostSync()
		})
	})
}

// boostFront: the app in front changed from was; was goes to the little
// cores, the new one may use any, and the boost follows it.
func (c *Core) boostFront(was *App) {
	b := &c.boost
	if b.shell != "" && b.little != "" && c.cg != nil {
		if was != nil {
			c.boostWrite(c.cg.dir(was.M.ID), "cpu.uclamp.max", b.little)
		}
		if c.fg != nil {
			c.boostWrite(c.cg.dir(c.fg.M.ID), "cpu.uclamp.max", "max")
		}
	}
	c.boostSync()
}

// boostSync gives the groups that should have the floor now, and only
// them, the floor.
func (c *Core) boostSync() {
	b := &c.boost
	if b.hold == 0 {
		return
	}
	now := time.Now()
	want := !c.screen.off && (b.motion || now.Before(b.until))
	switch {
	case want && b.since.IsZero():
		c.boostCount(false)
		b.since = now
		b.count++
	case !want && !b.since.IsZero():
		c.boostCount(true)
		b.total += now.Sub(b.since)
		b.since = time.Time{}
	}
	if b.shell == "" {
		return
	}
	front := ""
	if want && c.fg != nil && c.cg != nil {
		front = c.cg.dir(c.fg.M.ID)
	}
	for dir := range b.on {
		if !want || (dir != b.shell && dir != front) {
			c.boostWrite(dir, "cpu.uclamp.min", "0")
			delete(b.on, dir)
		}
	}
	if want {
		for _, dir := range []string{b.shell, front} {
			if dir != "" && !b.on[dir] {
				c.boostAllow(dir)
				c.boostWrite(dir, "cpu.uclamp.min", b.min)
				b.on[dir] = true
			}
		}
	}
}

// boostCount adds the Shell's group's CPU time since the last read, to
// the boost's when it ran within one.
func (c *Core) boostCount(within bool) {
	b := &c.boost
	now := c.uiCPU()
	// A renderer started again counts from 0.
	if d := now - b.cpu; d > 0 {
		b.cpuAll += d
		if within {
			b.cpuIn += d
		}
	}
	b.cpu = now
}

// uiCPU is the CPU time the Shell's group used: its cpu.stat (the Shell,
// the renderer and their helpers), or without the group the Shell's and
// the renderer's threads'. It is read on a key's way to the screen: the
// Shell's own dozens of threads are one getrusage, not a file each.
func (c *Core) uiCPU() time.Duration {
	b := &c.boost
	if b.shell != "" {
		if us := cgKey(cgRead(filepath.Join(b.shell, "cpu.stat")), "usage_usec"); us > 0 {
			return time.Duration(us) * time.Microsecond
		}
	}
	var t time.Duration
	var ru syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &ru) == nil {
		t = time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
	}
	if c.gui != nil && c.gui.cmd != nil && c.gui.cmd.Process != nil {
		t += threadsCPU("/proc", c.gui.Pid())
	}
	return t
}

// threadsCPU is the time pid's threads ran, from their schedstat under proc.
func threadsCPU(proc string, pid int) time.Duration {
	files, _ := filepath.Glob(filepath.Join(proc, strconv.Itoa(pid), "task", "*", "schedstat"))
	var t time.Duration
	for _, f := range files {
		if ns, err := strconv.ParseInt(strings.Fields(cgRead(f) + " x")[0], 10, 64); err == nil {
			t += time.Duration(ns)
		}
	}
	return t
}

// boostAllow lifts the floor of dir's parents to the boost's: a group's
// floor is at most its parent's, and a new group's is 0 (the slices
// systemd makes, and makes again once they were empty). It only allows
// it: a group with no floor of its own still has none.
func (c *Core) boostAllow(dir string) {
	b := &c.boost
	for p := filepath.Dir(dir); strings.HasPrefix(p, b.root+"/"); p = filepath.Dir(p) {
		if uclampAt(cgRead(filepath.Join(p, "cpu.uclamp.min"))) < uclampAt(b.min) {
			c.boostWrite(p, "cpu.uclamp.min", b.min)
		}
	}
}

// uclampAt is a uclamp file's value in percent ("max" is 100).
func uclampAt(v string) float64 {
	if v == "max" {
		return 100
	}
	f, _ := strconv.ParseFloat(v, 64)
	return f
}

// boostWrite logs a failure once until another comes. A group that is gone
// (its app ended within a boost) needs no floor.
func (c *Core) boostWrite(dir, file, v string) {
	b := &c.boost
	if err := cgWrite(filepath.Join(dir, file), v); err != nil && !errors.Is(err, fs.ErrNotExist) {
		if msg := fmt.Sprintf("%s %s: %v", strings.TrimPrefix(dir, b.root+"/"), file, err); msg != b.err {
			b.err = msg
			c.log.Printf("boost: %s", msg)
		}
	}
}

// boostReport is the dump's "boost": the boosts so far, their time, and
// the CPU time the Shell's group used since the start and within them.
func (c *Core) boostReport() map[string]any {
	b := &c.boost
	c.boostCount(!b.since.IsZero())
	total := b.total
	if !b.since.IsZero() {
		total += time.Since(b.since)
	}
	r := map[string]any{"min": b.min, "hold_ms": b.hold.Milliseconds(), "little": b.little, "on": !b.since.IsZero(),
		"boosts": b.count, "boosted_ms": total.Milliseconds(), "cpu_ms": b.cpuAll.Milliseconds(), "cpu_boosted_ms": b.cpuIn.Milliseconds()}
	if b.off != "" {
		r["off"] = b.off
	}
	return r
}
