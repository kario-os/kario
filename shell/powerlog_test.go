package shell

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/kario-os/kario/hal/powerlog"
)

// powerLines waits for the log to hold n lines and returns them.
func powerLines(t *testing.T, c *Core, n int) []powerlog.Record {
	t.Helper()
	path := filepath.Join(c.cfg.StateDir, powerlog.Name)
	var recs []powerlog.Record
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if recs, _, _ = powerlog.ReadFile(path); len(recs) >= n {
			return recs
		}
	}
	t.Fatalf("%d power log lines, want %d: %+v", len(recs), n, recs)
	return nil
}

// On a phone that sleeps the Shell logs where the power goes: a line at
// its start, at the screen turning off and on, before each suspend (taken
// before the kernel suspends) and after it with what woke the phone, and
// one every powerlog.Every awake saying what keeps it awake.
func TestPowerLogLines(t *testing.T) {
	c := snapCore(t)
	s := &wokenSleeper{slept: make(chan struct{}, 1)}
	c.sleep.sys, c.sleep.allowed = s, true
	c.setupPowerLog()
	c.screenOff("timeout")
	c.screen.offAt = c.now().Add(-time.Minute)
	c.checkSleep()
	pumpUntil(t, c, func() bool { return len(s.slept) == 1 })
	pumpUntil(t, c, func() bool { return !c.sleep.going })
	c.sleep.plogAt = time.Now().Add(-powerlog.Every)
	c.checkSleep()
	c.Wake("key")
	recs := powerLines(t, c, 6)
	want := []struct {
		ev, why string
		screen  int64
	}{
		{powerlog.EvStart, "", 1}, {powerlog.EvScreenOff, "timeout", 0}, {powerlog.EvSuspend, "", 0},
		{powerlog.EvResume, "irq 90", 0}, {powerlog.EvTick, "just woke", 0}, {powerlog.EvScreenOn, "key", 1},
	}
	state := map[string]int64{}
	for i, w := range want {
		r := recs[i]
		for k, v := range r.V {
			state[k] = v
		}
		if r.Ev != w.ev || (w.why != "" && r.Why != w.why) || state["screen"] != w.screen {
			t.Errorf("line %d: %s %q screen %d, want %s %q screen %d", i, r.Ev, r.Why, state["screen"], w.ev, w.why, w.screen)
		}
	}
	if !recs[0].Full || recs[1].Full {
		t.Error("only the first line holds everything")
	}
	if r := recs[2]; len(r.Why) < len("until ") || r.Why[:6] != "until " {
		t.Errorf("the suspend's line says %q, not the wake asked for", r.Why)
	}
	if recs[3].Boot < recs[2].Boot {
		t.Error("the resume's line before the suspend's")
	}
	// Not every housekeeping tick: the next comes powerlog.Every later.
	c.screenOff("timeout")
	c.checkSleep()
	time.Sleep(50 * time.Millisecond)
	if recs := powerLines(t, c, 7); len(recs) != 7 {
		t.Errorf("%d lines after the screen went off again, want 7", len(recs))
	}
}
