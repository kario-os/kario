package shell

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// shorten sets *v to d for the test.
func shorten(t *testing.T, v *time.Duration, d time.Duration) {
	old := *v
	*v = d
	t.Cleanup(func() { *v = old })
}

// fakeCleanup plays the low-memory cleanup on a mem-press: once memory.high
// is on, the group goes over it (memory.events high, unless calm) and the
// cleanup ends the apps of order, one every 20 ms; kernel: the kernel's OOM
// killer ends a process as well.
type fakeCleanup struct {
	c            *Core
	base         string
	order        []*App
	calm, kernel bool
}

func (f *fakeCleanup) start() { f.c.Post(f.watch) }

func (f *fakeCleanup) watch() {
	if cgRead(filepath.Join(f.base, "memory.high")) == "max" {
		postSoon(f.c, f.watch)
		return
	}
	if !f.calm {
		setKey(filepath.Join(f.base, "memory.events"), "high", 5)
	}
	if f.kernel {
		setKey(filepath.Join(f.base, "memory.events"), "oom_kill", 1)
	}
	var end func()
	end = func() {
		if len(f.order) == 0 {
			return
		}
		a := f.order[0]
		f.order = f.order[1:]
		f.c.lowMem.count++
		a.running = false
		time.AfterFunc(20*time.Millisecond, func() { f.c.Post(end) })
	}
	postSoon(f.c, end)
}

// Under real pressure the Shell's low-memory cleanup must end the apps
// named, in their order, before the kernel's OOM killer ends anything.
func TestMemPressCleanupBeforeTheKernel(t *testing.T) {
	shorten(t, &memPressFor, 300*time.Millisecond)
	for _, tc := range []struct {
		name         string
		order        []string
		calm, kernel bool
		want         string // in the error; "" none
	}{
		{"in order", []string{"com.test.frozen", "com.test.bg"}, false, false, ""},
		{"out of order", []string{"com.test.bg", "com.test.frozen"}, false, false, "com.test.bg ended before com.test.frozen"},
		{"the foreground", []string{"com.test.frozen", "com.test.fg"}, false, false, "com.test.fg ended before com.test.bg"},
		{"the kernel too", []string{"com.test.frozen", "com.test.bg"}, false, true, "the kernel's OOM killer ended processes before the low-memory cleanup"},
		{"too slow", []string{"com.test.frozen"}, false, false, "com.test.bg still runs"},
		{"no pressure", []string{"com.test.frozen", "com.test.bg"}, true, false, "memory.events high did not move"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, base := memFillCore(t)
			f := &fakeCleanup{c: c, base: base, calm: tc.calm, kernel: tc.kernel}
			for _, id := range tc.order {
				f.order = append(f.order, c.appByID(id))
			}
			f.start()
			var out strings.Builder
			err := (&Runner{C: c, Out: &out}).memPress("com.test.frozen com.test.bg 8")
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("%v\n%s", err, out.String())
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("error %v, want %q\n%s", err, tc.want, out.String())
			}
			if tc.want == "" {
				for _, s := range []string{"memory.high +32 MB", "com.test.frozen after ", "com.test.bg after ", "memory.events high +5 max +0 oom +0 oom_kill +0", "the low-memory cleanup ended 2"} {
					if !strings.Contains(out.String(), s) {
						t.Errorf("no %q in\n%s", s, out.String())
					}
				}
			}
			if got := cgRead(filepath.Join(base, "memory.high")); got != "max" {
				t.Errorf("memory.high afterwards %q, want max", got)
			}
		})
	}
}

// Afterwards both wait, the cleanup held back, until the pressure it reads
// is under tightMemPSI: it would end background apps for pressure that is
// over. Then the cleanup is as it was.
func TestMemFillWaitsForThePressureToFall(t *testing.T) {
	shorten(t, &memSettleFor, 400*time.Millisecond)
	for _, falls := range []bool{true, false} {
		c, base := memFillCore(t)
		pressure := filepath.Join(base, "memory.pressure")
		if err := os.WriteFile(pressure, []byte("some avg10=35.00 avg60=9.00 avg300=2.00 total=2000000\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		k := &fakeOOMKiller{c: c, base: base, victims: []*App{c.appByID("com.test.frozen")}}
		k.start()
		// held: whether the cleanup was held back when the pressure fell.
		held := make(chan bool, 1)
		if falls {
			time.AfterFunc(150*time.Millisecond, func() {
				c.Post(func() {
					_ = os.WriteFile(pressure, []byte("some avg10=9.50 avg60=9.00 avg300=2.00 total=4500000\n"), 0o644)
					held <- time.Since(c.lowMem.killed) < lowMemSettled
				})
			})
		}
		before := time.Unix(1, 0)
		c.lowMem.killed, c.lowMem.pressed = before, true
		var out strings.Builder
		err := (&Runner{C: c, Out: &out}).memFill("com.test.frozen 64")
		if falls {
			if err != nil {
				t.Fatalf("%v\n%s", err, out.String())
			}
			select {
			case h := <-held:
				if !h {
					t.Error("the cleanup was not held back while the pressure fell")
				}
			default:
				t.Error("mem-fill returned before the pressure fell")
			}
			if !strings.Contains(out.String(), "memory stall (some) 2.5 s") {
				t.Errorf("no stall in\n%s", out.String())
			}
		} else if err == nil || !strings.Contains(err.Error(), "memory pressure is still 35.0%") {
			t.Errorf("pressure stays: error %v\n%s", err, out.String())
		}
		if !c.lowMem.killed.Equal(before) || c.lowMem.pressed {
			t.Errorf("pressure falls %v: the cleanup's last kill %v (want %v), pressed %v", falls, c.lowMem.killed, before, c.lowMem.pressed)
		}
	}
}

// An app the kernel ended for its own limit, or that went some other way,
// fails mem-fill; the limit goes all the same.
func TestMemFillNotForTheSystemsMemory(t *testing.T) {
	shorten(t, &memTakenInFor, 200*time.Millisecond)
	c, base := memFillCore(t)
	k := &fakeOOMKiller{c: c, base: base, victims: []*App{c.appByID("com.test.frozen")}, notSystem: true}
	k.start()
	var out strings.Builder
	err := (&Runner{C: c, Out: &out}).memFill("com.test.frozen 64")
	if err == nil || !strings.Contains(err.Error(), "com.test.frozen ended, but not as the kernel's OOM kill for the system's memory") {
		t.Fatalf("error %v\n%s", err, out.String())
	}
	if got := cgRead(filepath.Join(base, "memory.max")); got != "max" {
		t.Errorf("memory.max afterwards %q, want max", got)
	}
}
