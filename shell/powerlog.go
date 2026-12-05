package shell

import (
	"errors"
	"maps"
	"path/filepath"
	"time"

	"github.com/kario-os/kario/hal/pm"
	"github.com/kario-os/kario/hal/powerlog"
)

// The power log (hal/powerlog, 28-battery.md §5.1): on a phone that
// sleeps, a line at each suspend and resume, when the screen turns on or
// off, and every powerlog.Every awake; phone-powerlog report makes tables
// of it, phone-dev standby-report the standby report (devstandby.go). A
// line reads a few hundred small files, off the loop.

// powerCounts is what the Shell counts for the power log from its start
// (powerlog's sh. keys) beside the wake audit (wakes.go): the lines
// (heartbeats) and pushes on pushd's gateway connection, and each app's
// network wakes by powerlog.NetKey.
type powerCounts struct {
	beats, pushes int64
	net           map[string]int64
}

// netWake counts a network wake of an app (powerlog.NetPush...).
func (c *Core) netWake(app, kind string) {
	p := &c.sleep.counts
	if p.net == nil {
		p.net = map[string]int64{}
	}
	p.net[powerlog.NetKey(app, kind)]++
}

// setupPowerLog starts the log in the state directory.
func (c *Core) setupPowerLog() {
	if c.cfg.StateDir == "" {
		return
	}
	s := &c.sleep
	s.plog, s.plogAt = powerlog.Open(filepath.Join(c.cfg.StateDir, powerlog.Name)), time.Now()
	s.plog.Add(powerlog.EvStart, "", c.powerGauges())
}

// powerGauges is what the Shell adds to a line: whether the screen is on,
// and its counters.
func (c *Core) powerGauges() map[string]int64 {
	on := int64(1)
	if c.screen.off {
		on = 0
	}
	g := map[string]int64{"screen": on}
	g[powerlog.ShellTimers], g[powerlog.ShellEvents] = c.wakes.totals()
	p := &c.sleep.counts
	g[powerlog.ShellBeats], g[powerlog.ShellPushes] = p.beats, p.pushes
	maps.Copy(g, p.net)
	return g
}

// powerLine adds a line now.
func (c *Core) powerLine(ev, why string) {
	s := &c.sleep
	if s.plog == nil {
		return
	}
	s.plogAt = time.Now()
	s.plog.Add(ev, why, c.powerGauges())
}

// powerTick: a line every powerlog.Every awake (the monotonic clock stops
// while the phone is suspended) with what keeps it awake; with the
// housekeeping, after it decided.
func (c *Core) powerTick() {
	s := &c.sleep
	if s.plog == nil || time.Since(s.plogAt) < powerlog.Every {
		return
	}
	why := s.why
	if !s.allowed {
		why = "sleep off"
	}
	c.powerLine(powerlog.EvTick, why)
}

// resumeLine is the line after a suspend (off the loop, where it ended),
// with the gauges the suspend's line had: the Shell counted nothing while
// the phone slept.
func resumeLine(plog *powerlog.Log, sys pm.Sleeper, err error, gauges map[string]int64) {
	if plog == nil {
		return
	}
	ev, why := powerlog.EvResume, ""
	switch {
	case err == nil:
		why = sys.WokenBy()
	case errors.Is(err, pm.ErrAborted):
		ev, why = powerlog.EvAborted, err.Error()
	default:
		ev, why = powerlog.EvFailed, err.Error()
	}
	plog.Add(ev, why, gauges)
}
