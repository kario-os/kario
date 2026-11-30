package shell

import (
	"errors"
	"path/filepath"
	"time"

	"github.com/kario-os/kario/hal/pm"
	"github.com/kario-os/kario/hal/powerlog"
)

// The power log (hal/powerlog, 28-battery.md §5.1): on a phone that
// sleeps, a line at each suspend and resume, when the screen turns on or
// off, and every powerlog.Every awake; phone-powerlog report makes tables
// of it. A line reads a few hundred small files, off the loop.

// setupPowerLog starts the log in the state directory.
func (c *Core) setupPowerLog() {
	if c.cfg.StateDir == "" {
		return
	}
	s := &c.sleep
	s.plog, s.plogAt = powerlog.Open(filepath.Join(c.cfg.StateDir, powerlog.Name)), time.Now()
	s.plog.Add(powerlog.EvStart, "", c.powerGauges())
}

// powerGauges is what the Shell adds to a line: whether the screen is on.
func (c *Core) powerGauges() map[string]int64 {
	on := int64(1)
	if c.screen.off {
		on = 0
	}
	return map[string]int64{"screen": on}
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

// resumeLine is the line after a suspend (off the loop, where it ended).
func resumeLine(plog *powerlog.Log, sys pm.Sleeper, err error) {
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
	plog.Add(ev, why, map[string]int64{"screen": 0})
}
