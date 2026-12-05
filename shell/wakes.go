package shell

import (
	"sync"
	"sync/atomic"
	"time"
)

// Waking with the screen off (docs/28-battery.md §3): a phone awake with
// its screen off (the seconds after each wake, an emulator, a board that
// cannot suspend) has each CPU leave its idle state for every timer that
// fires. So with the screen off the Shell's own timers (the housekeeping,
// the loop's watchdog, the renderer's watchdog) wake on one grid, every
// offTick since loopEpoch, and cost one wake-up a turn together; the
// watchdogs beat no faster than the housekeeping, and the frame loop arms
// no frame timer (nothing is drawn). Timers that sleep with onBeat for the
// same interval (or a multiple of it) fire at the same instant.
//
// wakeMeter counts from the screen going off until it comes on: the
// distinct instants a timer of the Shell's was due, the events its loop
// ran, the housekeeping's turns and the frame timers that fired (the
// dump's "screen_off_wakes"; TestScreenOffWakeBudget holds them to a
// budget a turn). Due instants, not the times the timers ran: a timer the
// machine's load holds up still counts once, with the others due then.
// The instants and events also add up over every time the screen was off
// since the Shell started, for the power log (powerlog.ShellTimers).

// onBeat is how long until the next multiple of every since loopEpoch, and
// that instant.
func onBeat(every time.Duration) (time.Duration, time.Duration) {
	now := sinceLoopEpoch()
	due := now - now%every + every
	return due - now, due
}

// wakeRing: how many due instants wakeMeter remembers, enough for the
// timers held up by load to come in late.
const wakeRing = 16

type wakeMeter struct {
	dark atomic.Bool
	mu   sync.Mutex
	// since: when the screen went off; the counts are of the time since.
	since                   time.Time
	instants, events, turns int64
	frames                  int64
	seen                    [wakeRing]time.Duration
	next                    int
	// allInstants, allEvents: the instants and events counted with the
	// screen off since the Shell started (the power log's).
	allInstants, allEvents int64
}

// screenDark starts the counts over as the screen goes off (true) and
// stops them as it comes on.
func (m *wakeMeter) screenDark(dark bool, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if dark && !m.dark.Load() {
		m.since, m.instants, m.events, m.turns, m.frames = now, 0, 0, 0, 0
		m.seen, m.next = [wakeRing]time.Duration{}, 0
	}
	m.dark.Store(dark)
}

// due notes that a timer due at (since loopEpoch) woke the Shell.
func (m *wakeMeter) due(at time.Duration) {
	if !m.dark.Load() {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.seen {
		if s == at {
			return
		}
	}
	m.seen[m.next] = at
	m.next = (m.next + 1) % wakeRing
	m.instants++
	m.allInstants++
}

func (m *wakeMeter) add(ns ...*int64) {
	if !m.dark.Load() {
		return
	}
	m.mu.Lock()
	for _, n := range ns {
		*n++
	}
	m.mu.Unlock()
}

// event: the loop ran an event; turn: the housekeeping turned; frame: a
// frame timer fired.
func (m *wakeMeter) event() { m.add(&m.events, &m.allEvents) }
func (m *wakeMeter) turn()  { m.add(&m.turns) }
func (m *wakeMeter) frame() { m.add(&m.frames) }

// totals: the instants and events counted with the screen off since the
// Shell started.
func (m *wakeMeter) totals() (instants, events int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.allInstants, m.allEvents
}

// WakeCounts is what the meter counted since the screen went off.
type WakeCounts struct {
	Dark     bool    `json:"dark"`
	Seconds  float64 `json:"seconds"`
	Instants int64   `json:"timer_instants"`
	Events   int64   `json:"loop_events"`
	Turns    int64   `json:"housekeeping_turns"`
	Frames   int64   `json:"frame_timers"`
}

func (m *wakeMeter) counts(now time.Time) WakeCounts {
	m.mu.Lock()
	defer m.mu.Unlock()
	w := WakeCounts{Dark: m.dark.Load(), Instants: m.instants, Events: m.events, Turns: m.turns, Frames: m.frames}
	if !m.since.IsZero() && w.Dark {
		w.Seconds = now.Sub(m.since).Round(time.Second).Seconds()
	}
	return w
}

// sleepOnBeat sleeps until the next multiple of every since loopEpoch and
// notes the wake-up.
func (c *Core) sleepOnBeat(every time.Duration) {
	d, due := onBeat(max(every, time.Millisecond))
	time.Sleep(d)
	c.wakes.due(due)
}
