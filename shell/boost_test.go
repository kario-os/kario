package shell

import (
	"bytes"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// boostTest is a Core on a cgroupfs laid out as the phone's: the Shell
// (and the renderer) in phone-display.service, apps in scopes under
// phone-apps.slice, on cores as the 6T's (four little at 385, four big).
type boostTest struct {
	t    *testing.T
	c    *Core
	root string
	logs *bytes.Buffer
}

const boostShellRel = "system.slice/phone-display.service"

func newBoostTest(t *testing.T, apps ...string) *boostTest {
	t.Helper()
	root, cpus := t.TempDir(), t.TempDir()
	files := map[string]string{"system.slice/cpu.uclamp.min": "0.00", boostShellRel + "/cpu.uclamp.min": "0.00",
		boostShellRel + "/cpu.uclamp.max": "max", boostShellRel + "/cpu.stat": "usage_usec 1000\nuser_usec 800\n",
		"phone-apps.slice/cpu.uclamp.min": "0.00"}
	cg := &cgroups{scopes: true, dirs: map[string]string{}}
	for _, id := range apps {
		scope := "phone-apps.slice/app-" + id + "-1.scope"
		files[scope+"/cpu.uclamp.min"], files[scope+"/cpu.uclamp.max"] = "0.00", "max"
		cg.dirs[id] = filepath.Join(root, scope)
	}
	for i := 0; i < 8; i++ {
		files[filepath.Join(cpus, "cpu"+strconv.Itoa(i), "cpu_capacity")] = map[bool]string{true: "385", false: "1024"}[i < 4]
	}
	for name, body := range files {
		p := name
		if !filepath.IsAbs(p) {
			p = filepath.Join(root, name)
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var logs bytes.Buffer
	c := &Core{log: log.New(&logs, "", 0), ev: make(chan func(), 64), cg: cg}
	c.boost.setup(root, boostShellRel, cpus, 40, 50*time.Millisecond)
	if c.boost.off != "" {
		t.Fatal(c.boost.off)
	}
	c.boost.cpu = c.uiCPU()
	return &boostTest{t: t, c: c, root: root, logs: &logs}
}

// used sets the CPU time the Shell's group used so far.
func (bt *boostTest) used(ms int) {
	bt.t.Helper()
	p := filepath.Join(bt.root, boostShellRel, "cpu.stat")
	if err := os.WriteFile(p, []byte("usage_usec "+strconv.Itoa(ms*1000)+"\n"), 0o644); err != nil {
		bt.t.Fatal(err)
	}
}

func (bt *boostTest) app(id string) *App {
	return &App{M: &Manifest{ID: id, Name: id}, running: true}
}

// at is the value of a group's file.
func (bt *boostTest) at(group, file string) string {
	return cgRead(filepath.Join(bt.root, group, file))
}

// floors are the Shell's and the app scopes' cpu.uclamp.min.
func (bt *boostTest) floors(ids ...string) []string {
	out := []string{bt.at(boostShellRel, "cpu.uclamp.min")}
	for _, id := range ids {
		out = append(out, bt.at("phone-apps.slice/app-"+id+"-1.scope", "cpu.uclamp.min"))
	}
	return out
}

func (bt *boostTest) want(what string, got []string, want ...string) {
	bt.t.Helper()
	if strings.Join(got, " ") != strings.Join(want, " ") {
		bt.t.Errorf("%s: floors %v, want %v", what, got, want)
	}
}

// pump runs the loop's closures until cond holds.
func (bt *boostTest) pump(what string, cond func() bool) {
	bt.t.Helper()
	end := time.After(5 * time.Second)
	for !cond() {
		select {
		case f := <-bt.c.ev:
			f()
		case <-time.After(5 * time.Millisecond):
		case <-end:
			bt.t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func (bt *boostTest) off() bool { return bt.c.boost.since.IsZero() }

// A key or a touch boosts the Shell's group and the app in front for the
// window after it, an animation for as long as it lasts; then the floor
// is 0 again. The parents' floors are lifted so that the groups' count.
func TestBoostOnInputAndMotion(t *testing.T) {
	bt := newBoostTest(t, "calc")
	c := bt.c
	c.fg = bt.app("calc")
	c.boostFront(nil)
	bt.want("idle", bt.floors("calc"), "0.00", "0.00")

	c.displayInput()
	bt.want("after a key", bt.floors("calc"), "40", "40")
	for _, p := range []string{"system.slice", "phone-apps.slice"} {
		if got := bt.at(p, "cpu.uclamp.min"); got != "40" {
			t.Errorf("%s: cpu.uclamp.min %q, want the boost's allowed", p, got)
		}
	}
	keyAt := time.Now()
	for i := 0; i < 3; i++ {
		time.Sleep(20 * time.Millisecond)
		c.displayInput()
	}
	bt.pump("the window to end", bt.off)
	if held := time.Since(keyAt); held < 50*time.Millisecond+60*time.Millisecond {
		t.Errorf("dropped %s after the first of keys 20 ms apart, before the last one's window", held)
	}
	bt.want("idle again", bt.floors("calc"), "0", "0")
	if got := bt.at("system.slice", "cpu.uclamp.min"); got != "40" {
		t.Errorf("the parent's allowance went: %q", got)
	}

	c.displayMotion(true)
	bt.want("animating", bt.floors("calc"), "40", "40")
	time.Sleep(120 * time.Millisecond)
	for len(c.ev) > 0 {
		(<-c.ev)()
	}
	bt.want("still animating past the window", bt.floors("calc"), "40", "40")
	c.displayMotion(false)
	bt.want("the animation over", bt.floors("calc"), "0", "0")

	r := c.boostReport()
	if r["boosts"] != 2 || r["on"] != false || r["boosted_ms"].(int64) < 150 || r["little"] != "37.59" {
		t.Errorf("report %v", r)
	}
}

// With the screen off there is no floor: a key that lights the screen
// boosts once it is on, an animation left running does not hold it.
func TestBoostDropsWithTheScreenOff(t *testing.T) {
	bt := newBoostTest(t, "calc")
	c := bt.c
	c.fg = bt.app("calc")
	c.boostMotion(true)
	c.boostInput()
	bt.want("boosted", bt.floors("calc"), "40", "40")
	c.screenOff("power key")
	bt.want("screen off", bt.floors("calc"), "0", "0")
	c.boostInput()
	bt.want("a key with the screen off", bt.floors("calc"), "0", "0")
	c.screen.off = false
	c.boostInput()
	bt.want("lit", bt.floors("calc"), "40", "40")
}

// The boost follows the app in front; the one that left it is capped at
// the little cores and the one in front may use any core.
func TestBoostFollowsTheFront(t *testing.T) {
	bt := newBoostTest(t, "calc", "music")
	c := bt.c
	calc, music := bt.app("calc"), bt.app("music")
	c.fg = calc
	c.boostFront(nil)
	c.boostInput()
	bt.want("calc in front", bt.floors("calc", "music"), "40", "40", "0.00")
	c.fg = music
	c.boostFront(calc)
	bt.want("music in front", bt.floors("calc", "music"), "40", "0", "40")
	if got := bt.at("phone-apps.slice/app-calc-1.scope", "cpu.uclamp.max"); got != "37.59" {
		t.Errorf("calc in the background: cpu.uclamp.max %q, want the little cores'", got)
	}
	c.fg = calc
	c.boostFront(music)
	for id, want := range map[string]string{"calc": "max", "music": "37.59"} {
		if got := bt.at("phone-apps.slice/app-"+id+"-1.scope", "cpu.uclamp.max"); got != want {
			t.Errorf("%s: cpu.uclamp.max %q, want %q", id, got, want)
		}
	}
	c.fg = nil
	c.boostFront(calc)
	bt.want("home", bt.floors("calc", "music"), "40", "0", "0")
	if got := bt.at("phone-apps.slice/app-calc-1.scope", "cpu.uclamp.max"); got != "37.59" {
		t.Errorf("calc behind the idle screen: cpu.uclamp.max %q", got)
	}
}

// A parent's floor is only ever raised: one above the boost's stays, and
// a slice systemd made again (at 0) is lifted at the next boost.
func TestBoostLiftsParentsOnly(t *testing.T) {
	bt := newBoostTest(t, "calc")
	c := bt.c
	if err := os.WriteFile(filepath.Join(bt.root, "system.slice", "cpu.uclamp.min"), []byte("60.00"), 0o644); err != nil {
		t.Fatal(err)
	}
	c.fg = bt.app("calc")
	c.boostInput()
	if got := bt.at("system.slice", "cpu.uclamp.min"); got != "60.00" {
		t.Errorf("a higher parent's floor lowered to %q", got)
	}
	bt.pump("the window to end", bt.off)
	if err := os.WriteFile(filepath.Join(bt.root, "phone-apps.slice", "cpu.uclamp.min"), []byte("0.00"), 0o644); err != nil {
		t.Fatal(err)
	}
	c.boostInput()
	if got := bt.at("phone-apps.slice", "cpu.uclamp.min"); got != "40" {
		t.Errorf("a slice made again: cpu.uclamp.min %q, want lifted", got)
	}
	if _, err := os.Stat(filepath.Join(bt.root, "cpu.uclamp.min")); err == nil {
		t.Error("wrote the root group's floor, which the kernel does not have")
	}
}

// The CPU time the Shell's group uses within the boosts is told from the
// rest: what a measurement weighs against the keys' times.
func TestBoostCountsCPU(t *testing.T) {
	bt := newBoostTest(t)
	c := bt.c
	bt.used(3)
	c.boostInput()
	bt.used(10)
	bt.pump("the window to end", bt.off)
	bt.used(12)
	c.boostMotion(true)
	bt.used(20)
	r := c.boostReport()
	if r["cpu_ms"] != int64(19) || r["cpu_boosted_ms"] != int64(15) || r["on"] != true {
		t.Errorf("report %v, want 19 ms of CPU, 15 of it boosted", r)
	}
	// A group read back lower (a renderer started again, without groups)
	// adds nothing.
	bt.used(5)
	c.boostMotion(false)
	bt.used(6)
	if r := c.boostReport(); r["cpu_ms"] != int64(20) || r["cpu_boosted_ms"] != int64(15) {
		t.Errorf("after a restart: %v", r)
	}
}

// Without uclamp for the groups nothing is written, and it says why; the
// windows are kept and counted all the same. A write that fails is logged
// once.
func TestBoostOffWithoutUclamp(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, boostShellRel), 0o755); err != nil {
		t.Fatal(err)
	}
	var b boostShell
	b.setup(root, boostShellRel, t.TempDir(), 40, 20*time.Millisecond)
	if !strings.Contains(b.off, "CONFIG_UCLAMP_TASK_GROUP") {
		t.Errorf("off %q", b.off)
	}
	c := &Core{log: log.New(io.Discard, "", 0), ev: make(chan func(), 4), boost: b}
	c.boostInput()
	c.boostMotion(true)
	c.boostMotion(false)
	end := time.After(5 * time.Second)
	for !c.boost.since.IsZero() {
		select {
		case f := <-c.ev:
			f()
		case <-end:
			t.Fatal("the window did not end")
		}
	}
	if r := c.boostReport(); r["off"] == nil || r["boosts"] != 1 || r["boosted_ms"].(int64) < 20 {
		t.Errorf("report %v", r)
	}
	if files, _ := filepath.Glob(filepath.Join(root, "*", "*", "cpu.uclamp.*")); len(files) != 0 {
		t.Errorf("wrote %v without uclamp", files)
	}
	bare := &Core{log: log.New(io.Discard, "", 0), ev: make(chan func(), 4)}
	bare.boostInput()
	bare.boostMotion(true)
	if time.Sleep(10 * time.Millisecond); len(bare.ev) != 0 || !bare.boost.since.IsZero() {
		t.Errorf("a Core with no setupBoost boosted: %+v", bare.boost)
	}

	bt := newBoostTest(t, "bad", "gone")
	bad := filepath.Join(bt.root, "phone-apps.slice", "app-bad-1.scope", "cpu.uclamp.min")
	if err := os.Remove(bad); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(bt.root, "phone-apps.slice", "app-gone-1.scope")
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"bad", "gone"} {
		bt.c.fg = bt.app(id)
		for i := 0; i < 3; i++ {
			bt.c.boostInput()
			bt.c.boostSync()
			bt.c.screen.off = i%2 == 0
			bt.c.boostSync()
		}
		bt.c.screen.off = false
	}
	if n := strings.Count(bt.logs.String(), "app-bad-1.scope cpu.uclamp.min"); n != 1 {
		t.Errorf("a failing write logged %d times:\n%s", n, bt.logs.String())
	}
	if strings.Contains(bt.logs.String(), "gone") {
		t.Errorf("a group gone (its app ended) logged:\n%s", bt.logs.String())
	}
	if _, err := os.Stat(gone); err == nil {
		t.Error("made the group of an app that ended")
	}
}

func TestLittleShare(t *testing.T) {
	for _, c := range []struct {
		caps []string
		want string
	}{
		{nil, ""},
		{[]string{"1024", "1024"}, ""},
		{[]string{"385", "385", "1024", "1024"}, "37.59"},
		{[]string{"512", "1024", "x"}, "50.00"},
	} {
		cpus := t.TempDir()
		for i, v := range c.caps {
			p := filepath.Join(cpus, "cpu"+strconv.Itoa(i), "cpu_capacity")
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(v+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if got := littleShare(cpus); got != c.want {
			t.Errorf("%v: %q, want %q", c.caps, got, c.want)
		}
	}
	// The kernel turns a percent into a capacity rounding to the closest
	// (capacity_from_percent); a cap above the little core's would let the
	// scheduler move the task to a big one.
	for lo := 1; lo < 1024; lo++ {
		share := sharePercent(lo, 1024)
		hundredths, err := strconv.Atoi(strings.Replace(share, ".", "", 1))
		if err != nil {
			t.Fatal(err)
		}
		if got := (hundredths*1024 + 5000) / 10000; got != lo {
			t.Fatalf("little core %d: %s%% is %d to the kernel", lo, share, got)
		}
	}
}

func TestThreadsCPU(t *testing.T) {
	proc := t.TempDir()
	for tid, stat := range map[string]string{"42": "1500000 20 3\n", "43": "2500000 1 1\n", "44": ""} {
		p := filepath.Join(proc, "42", "task", tid, "schedstat")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(stat), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := threadsCPU(proc, 42); got != 4*time.Millisecond {
		t.Errorf("fake threads: %s, want 4ms", got)
	}
	if got := threadsCPU(proc, 7); got != 0 {
		t.Errorf("no process: %s", got)
	}
	if _, err := os.Stat("/proc/self/task"); err == nil && threadsCPU("/proc", os.Getpid()) <= 0 {
		t.Error("this process ran no time")
	}
}

func TestBoostTuning(t *testing.T) {
	for _, c := range []struct {
		min, hold string
		wantMin   float64
		wantHold  time.Duration
		bad       bool
	}{
		{"", "", boostMin, boostHold, false},
		{"0", "", 0, boostHold, false},
		{"30", "100", 30, 100 * time.Millisecond, false},
		{"62.5", "", 62.5, boostHold, false},
		{"-1", "", 0, 0, true},
		{"101", "", 0, 0, true},
		{"high", "", 0, 0, true},
		{"", "0", 0, 0, true},
		{"", "1s", 0, 0, true},
	} {
		m, h, err := boostTuning(c.min, c.hold)
		if (err != nil) != c.bad || (!c.bad && (m != c.wantMin || h != c.wantHold)) {
			t.Errorf("%q %q: %v %v %v", c.min, c.hold, m, h, err)
		}
	}
}
