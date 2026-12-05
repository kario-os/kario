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
)

// endApp asks a running app to end and kills it if it has not ended within
// grace, without holding up the loop. A frozen app is thawed first, as it
// would not see the end. What it still sends is read (the state it hands
// over), nothing more is sent to it (it is no longer ready), and asked
// again its first deadline stands.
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
	if !a.running || a.proc == nil || a.killed {
		return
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
	p := a.proc
	time.AfterFunc(grace, func() {
		c.Post(func() {
			if a.proc == p && a.running {
				c.log.Printf("%s: still running %s after it was asked to end; killing it", a.M.ID, grace)
				rec.killed = true
				c.kill(a)
			}
		})
	})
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
