package shell

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

// The renderer's watchdog (a renderer of feature "alive"): a renderer
// whose frame loop is stuck (a GPU wait that never ends, a step that
// loops, the process stopped) does not exit, so RendererWatch never sees
// it go: the panel keeps its last picture and, when the whole process
// stands still, the keys go nowhere. Every paintBeat with no ask out the
// loop writes it an ask, which it answers from its frame loop, never from
// a thread that keeps going while that loop is stuck. A renderer that has
// left an ask unanswered for paintStuck, or kept a write of the Shell's
// waiting that long, is ended (SIGKILL works on a stopped process too)
// and RendererWatch starts a new one, which gets the whole frame.
//
// systemd's watchdog (phone-display.service's WatchdogSec) cannot watch
// it: a service has one timer, and the renderer runs in the Shell's, so
// its pets would hide a stuck Shell. The Shell plays systemd's part for
// its child, as systemd does for the Shell: paintStuck plus a beat stays
// under WatchdogSec, so a stuck renderer never costs the Shell a restart.
// With the screen off a beat is paintBeatOff, on the housekeeping's grid
// (wakes.go); paintStuck plus that beat stays under WatchdogSec too.
//
// An answer the Shell has not read is not the renderer's fault: while the
// reader waits for a loop that does not take messages, the loop's own
// watchdog (loopwatch.go) is the one to act.

var (
	paintBeat    = 5 * time.Second
	paintStuck   = 20 * time.Second
	paintBeatOff = 3 * offTick
)

// aliveWatch is what the renderer's watchdog knows: the last ask written
// and when (since loopEpoch), the last answer read, whether an ask waits
// for the loop, and whether the reader waits to post to the loop; held:
// the ask a finger held for a long press waits for (askHeld; 0: none).
type aliveWatch struct {
	asked, answered atomic.Int64
	askedAt         atomic.Int64
	held            atomic.Int64
	pending         atomic.Bool
	posting         atomic.Bool
}

// watchAlive is the renderer's watchdog, until the renderer has exited.
// Its times come from the starter: nothing waits for a watch to return
// after it ended its renderer.
func (g *GUI) watchAlive(beatOn, beatOff, stuck time.Duration) {
	t := time.NewTimer(0)
	defer t.Stop()
	<-t.C
	for {
		beat := beatOn
		if g.c.wakes.dark.Load() {
			beat = beatOff
		}
		wait, due := onBeat(beat)
		t.Reset(wait)
		select {
		case <-g.done:
			return
		case <-t.C:
		}
		g.c.wakes.due(due)
		if d := g.stuckFor(sinceLoopEpoch()); d >= stuck {
			g.c.screenLog("renderer: has not answered for %s; ending it (threads: %s)", d.Round(time.Second), procThreads(g.Pid()))
			if err := g.Kill(); err != nil {
				g.c.screenLog("renderer: %v", err)
			}
			return
		}
		g.askAlive()
	}
}

// askAlive has the loop write the renderer an ask, when none is out.
func (g *GUI) askAlive() {
	a := &g.alive
	if a.answered.Load() < a.asked.Load() || !a.pending.CompareAndSwap(false, true) {
		return
	}
	select {
	case g.c.ev <- func() {
		a.pending.Store(false)
		n := a.asked.Load() + 1
		a.askedAt.Store(int64(sinceLoopEpoch()))
		a.asked.Store(n)
		if err := g.enc.Encode(map[string]any{"t": "alive", "n": n}); err != nil {
			g.c.log.Printf("renderer: %v", err)
		}
	}:
	default:
		a.pending.Store(false)
	}
}

// askHeld writes the renderer an ask, on the loop, for a finger held for
// a long press: the renderer answers from its frame loop after all it
// took before, so a lift or a move it read by then reaches the Shell
// first, and the answer goes to the loop (Core.touchAnswered). Its
// number; 0: the renderer takes no asks.
func (g *GUI) askHeld() int64 {
	a := &g.alive
	if !g.info.Has("alive") {
		return 0
	}
	n := a.asked.Load() + 1
	a.askedAt.Store(int64(sinceLoopEpoch()))
	a.asked.Store(n)
	a.held.Store(n)
	if err := g.enc.Encode(map[string]any{"t": "alive", "n": n}); err != nil {
		g.c.log.Printf("renderer: %v", err)
		a.held.Store(0)
		return 0
	}
	return n
}

// stuckFor is how long the renderer has kept the Shell waiting at now
// (since loopEpoch): an ask unanswered while the Shell reads what it
// says, or a write of the Shell's it has not taken.
func (g *GUI) stuckFor(now time.Duration) time.Duration {
	a := &g.alive
	var d time.Duration
	if a.answered.Load() < a.asked.Load() && !a.posting.Load() {
		d = now - time.Duration(a.askedAt.Load())
	}
	if w := g.fw.since.Load(); w > 0 {
		d = max(d, now-time.Duration(w))
	}
	return d
}

// post hands f to the loop from the reader; while it waits, the renderer
// is not blamed for answers the Shell has not read.
func (g *GUI) post(f func()) {
	g.alive.posting.Store(true)
	g.c.Post(f)
	g.alive.posting.Store(false)
}

// procThreads is where each thread of process pid is, as /proc has it
// (name, state, the kernel function it waits in), for a line about a
// process that stopped answering.
func procThreads(pid int) string {
	dir := fmt.Sprintf("/proc/%d/task", pid)
	tasks, err := os.ReadDir(dir)
	if err != nil {
		return err.Error()
	}
	var out []string
	for _, t := range tasks {
		read := func(name string) string {
			raw, err := os.ReadFile(filepath.Join(dir, t.Name(), name))
			if err != nil {
				return "?"
			}
			return strings.TrimSpace(string(raw))
		}
		state := "?"
		if stat := read("stat"); strings.Contains(stat, ") ") {
			state, _, _ = strings.Cut(stat[strings.LastIndex(stat, ") ")+2:], " ")
		}
		out = append(out, fmt.Sprintf("%s %s %s", read("comm"), state, read("wchan")))
	}
	return strings.Join(out, ", ")
}
