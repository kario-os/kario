package shell

import (
	"time"

	"github.com/kario-os/kario/ui"
)

// How the Shell ends an app that broke no rule: it asks first, closing its
// side of the app's connection, and kills it only if it is still running
// once the grace is up. Every runtime takes the end of the connection as
// the signal to go: kario-jsrt and the Node engine once the storage write
// under way is on disk, the Go SDK's Run once the messages it read are
// handled, the mini-program host once its runtimes have saved theirs.
// Killed at once, a runtime loses a save it had already acknowledged (the
// file keeps its last whole version). SIGTERM is not the ask: a Go app
// that does not catch it dies at once, and as the first process of its pid
// namespace on the device kario-jsrt cannot end itself with it. A few ends
// do not ask (kill).
const (
	// endGrace: updated, uninstalled, restarted under a new setting or
	// language, stopped by the user. Nothing waits for its memory: as long
	// as at shutdown.
	endGrace = stopGrace
	// shortGrace: the low-memory killer, which judges again only after
	// lowMemSettled anyway, and an app the user closes for not responding
	// or for its background CPU, whose loop may never read the end. Enough
	// for slow flash to sync a store of 1 MB.
	shortGrace = time.Second
	// endStarvedMax: the app's own wait for a CPU is left out of its grace
	// up to this many times the grace, so that an app kept off the CPU for
	// good (or spinning beside busier threads of its own) is still killed.
	endStarvedMax = 2
)

// endApp asks a running app to end and kills it if it has not ended within
// grace, without holding up the loop. A frozen app is thawed first, as it
// would not see the end. What it still sends is read (the state it hands
// over), nothing more is sent to it (it is no longer ready), and asked
// again its first deadline stands. The grace is the app's own time: what
// its process waits for a CPU meanwhile is left out (endClock).
func (c *Core) endApp(a *App, grace time.Duration) { c.endAppTold(a, grace, nil) }

// stopInBackground ends a background app the way the low-memory killer
// does, keeping its tombstone, and tells it first: ui.EventStopping is the
// last message it gets before the end, so that it stores what it holds in
// memory and hands over its state as it is now (a push or a job may have
// changed it since the app left the screen), within the same shortGrace.
func (c *Core) stopInBackground(a *App) {
	a.ending = true
	c.endAppTold(a, shortGrace, &ui.Msg{T: ui.MsgEvent, Event: ui.EventStopping})
}

// endAppTold is endApp sending last, if any, before the end. An app with
// no room left in its queue does not read: it gets the end at once.
func (c *Core) endAppTold(a *App, grace time.Duration, last *ui.Msg) {
	if arm := c.askEnd(a, last); arm != nil {
		arm(grace)
	}
}

// askEnd is endAppTold but for the grace, which the func it returns starts
// (nil: a was not asked, as it is not running or was asked already).
func (c *Core) askEnd(a *App, last *ui.Msg) func(grace time.Duration) {
	if !a.running || a.proc == nil || a.killed {
		return nil
	}
	a.killed, a.ready = true, false
	c.thaw(a)
	if a.conn != nil && (last == nil || !a.sendLast(*last)) {
		_ = a.conn.CloseWrite()
	}
	if c.ends == nil {
		c.ends = map[string]*endRecord{}
	}
	rec := &endRecord{}
	c.ends[a.M.ID] = rec
	p, asked := a.proc, time.Now()
	return func(grace time.Duration) {
		armed := time.Now()
		e := &endClock{end: armed.Add(grace), most: endStarved(grace)}
		e.moveOn(c, a, armed)
		var check func()
		check = func() {
			if a.proc != p || !a.running {
				return
			}
			now := time.Now()
			if rest := e.moveOn(c, a, now); rest > 0 {
				time.AfterFunc(rest, func() { c.Post(check) })
				return
			}
			c.log.Printf("%s: still running %s after it was asked to end (%s of it waiting for a CPU); killing it",
				a.M.ID, now.Sub(asked).Round(time.Millisecond), e.left.Round(time.Millisecond))
			rec.killed = true
			c.kill(a)
		}
		time.AfterFunc(grace, func() { c.Post(check) })
	}
}

// endStarved is the most of an app's wait for a CPU its grace leaves out.
// A short grace ends no later than lowMemSettled after the ask: memory is
// what the low-memory killer ends the app for, and it judges again then;
// the user closing a stuck or spinning app wants it gone as well.
func endStarved(grace time.Duration) time.Duration {
	if grace <= shortGrace {
		return min(endStarvedMax*grace, lowMemSettled-grace)
	}
	return endStarvedMax * grace
}

// endClock is the grace of an app asked to end, on its own time: its end
// moves on by what the app's process has waited for a CPU since the ask (a
// slow phone's few cores busy with the renderer, a service, another app),
// as the ANR clock's ping does (leaveOutCPUWait): starved, it could not
// finish the save the grace is for either.
type endClock struct {
	end, checked     time.Time
	last, left, most time.Duration
	seen             bool
}

// moveOn leaves out what a's process has waited for a CPU since the last
// check, at most the time since that check (a thread's run delay is added
// when it gets the CPU again, late and at once, and its threads' add up)
// and most in all, and says how long is left until the end.
func (e *endClock) moveOn(c *Core, a *App, now time.Time) time.Duration {
	w, ok := appCPUWait(c, a)
	if ok && e.seen {
		if d := min(w-e.last, now.Sub(e.checked), e.most-e.left); d > 0 {
			e.left += d
			e.end = e.end.Add(d)
		}
	}
	e.last, e.seen, e.checked = w, ok, now
	return e.end.Sub(now)
}

// sendLast queues m and then the end of the connection, behind what is
// queued for the app already; false (nothing or only m queued) when there
// is no room for both.
func (a *App) sendLast(m ui.Msg) bool {
	if a.out == nil || !a.running {
		return false
	}
	traceOut(a, m)
	select {
	case a.out <- outbound{m: m, raw: a.proto.form(m)}:
	default:
		return false
	}
	select {
	case a.out <- outbound{end: true}:
		return true
	default:
		return false
	}
}

// endRecord is how the last end the Shell asked of an app went.
type endRecord struct{ exited, killed bool }

// appEnded is appExited's part for apps asked to end.
func (c *Core) appEnded(a *App) {
	if rec := c.ends[a.M.ID]; rec != nil {
		rec.exited = true
	}
	c.wakeAfterEnd(a)
}

// EndedItself: the app the Shell last asked to end has exited (ended),
// and by itself, not killed once its grace was up (selftest).
func (c *Core) EndedItself(id string) (ended, itself bool) {
	rec := c.ends[id]
	return rec != nil && rec.exited, rec != nil && !rec.killed
}

// wakeAfterEnd starts again in the background an app that was sent a push
// or a job while it was ending (deliverBackground), unless it opens on the
// screen at once (relaunched) or is no longer installed.
func (c *Core) wakeAfterEnd(a *App) {
	budget := a.wakeAfter
	a.wakeAfter = 0
	if budget == 0 || len(a.pushQ) == 0 || (a.relaunch && c.fg == a) || c.appByID(a.M.ID) != a {
		return
	}
	last := a.pushQ[len(a.pushQ)-1]
	a.pushQ = a.pushQ[:len(a.pushQ)-1]
	c.deliverBackground(a, last, budget, true, "held while it ended")
}
