package shell

import (
	"strconv"
	"time"

	"github.com/kario-os/kario/ui"
)

// ANR ("application not responding", as on Android): after the user acts in
// the foreground app the shell sends it a ping, which the SDK answers from
// the loop that runs the app's handlers. An app still silent after ANRAfter
// is stuck (an endless loop, a blocking call in a handler), and the system,
// not the app, offers to close it or to wait. An app waiting for one of its
// capability requests (a consent dialog the user is reading) is not stuck.
// Background and frozen apps are not probed: nobody is waiting for them.

const defaultANRAfter = 5 * time.Second

func (c *Core) anrAfter() time.Duration {
	if c.cfg.ANRAfter > 0 {
		return c.cfg.ANRAfter
	}
	return defaultANRAfter
}

// probe pings the app unless a ping is already out.
func (c *Core) probe(a *App) {
	if !a.running || !a.ready || !a.ping.sent.IsZero() {
		return
	}
	a.ping.seq++
	a.ping.sent = c.now()
	a.ping.checked = a.ping.sent
	a.send(ui.Msg{T: ui.MsgPing, Value: strconv.Itoa(a.ping.seq)})
}

func (c *Core) pong(a *App, v string) {
	if v != strconv.Itoa(a.ping.seq) {
		return
	}
	a.ping.sent = time.Time{}
	for _, o := range c.overlays {
		if o, ok := o.(*anrOverlay); ok && o.app == a {
			c.popOverlay(o)
			c.log.Printf("%s answers again", a.M.ID)
		}
	}
	c.inputPong(a)
}

type anrOverlay struct {
	confirmOverlay
	app *App
}

func (o *anrOverlay) key(c *Core, k Key) {
	switch k.Name {
	case KeyEnter:
		c.popOverlay(o)
		o.onYes()
	case KeyEsc:
		c.popOverlay(o)
		o.onNo()
	}
}

// checkANR runs on the clock's tick; waited is how long that tick waited
// for the loop.
func (c *Core) checkANR(waited time.Duration) {
	a := c.fg
	if a == nil || a.ping.sent.IsZero() || a.killed {
		return
	}
	now := c.now()
	// The clock goes on at most a check's interval at a time: while the
	// loop itself did not run (a durable write waiting for a busy disk, a
	// process starved of the CPU) the app's answer may have been waiting
	// behind it.
	if gap, tick := now.Sub(a.ping.checked), time.Duration(c.screen.tick.Load()); !a.ping.checked.IsZero() && gap > tick {
		a.ping.sent = a.ping.sent.Add(gap - tick)
	}
	a.ping.checked = now
	if a.waiting > 0 || a.debugging || time.Now().UnixNano() < a.heldUntil.Load() {
		// Waiting on the system (a dialog the user has not answered),
		// paused in the computer's debugger, or its answer held back while
		// the Shell rests for the loop's time its messages took (guard.go):
		// not stuck.
		a.ping.sent = now
		return
	}
	// The loop runs in order: an answer read before the tick was posted
	// has been handled, one read since waits behind it while the loop
	// catches up on what came in meanwhile (after a stall, the ticks
	// posted during it run one after another, each after the housekeeping
	// of the one before). The app is judged as of the tick's posting.
	silent := now.Sub(a.ping.sent) - waited
	if silent < c.anrAfter() {
		return
	}
	for _, o := range c.overlays {
		if _, ok := o.(*anrOverlay); ok {
			return
		}
	}
	c.log.Printf("%s has not answered for %s (ANR)", a.M.ID, silent.Round(time.Millisecond))
	o := &anrOverlay{app: a}
	o.confirmOverlay = confirmOverlay{
		text: tr.T("“%s” is not responding\nClose it, or wait a little longer?", a.M.Name), yes: tr.T("Close app"), no: tr.T("Wait"),
		onYes: func() {
			c.log.Printf("%s closed by the user after an ANR", a.M.ID)
			c.endApp(a, shortGrace)
		},
		// Waiting starts the clock again; the same ping is still out.
		onNo: func() { a.ping.sent = c.now() },
	}
	c.pushOverlay(o)
}
