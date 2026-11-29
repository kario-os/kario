package shell

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kario-os/kario/ui"
)

// slowLog stands in for slow work on the Shell's loop for an app's message
// (a dictionary built on first use): a log line naming slowMark keeps the
// loop on the CPU for slowFor, one naming briefMark for briefFor. One
// naming stallMark holds the loop for slowFor without work (a write
// waiting for a busy disk).
type slowLog struct{}

const (
	slowMark  = "slow-on-the-loop"
	stallMark = "stall-on-the-loop"
	slowFor   = 400 * time.Millisecond
	briefMark = "brief-on-the-loop"
	briefFor  = 25 * time.Millisecond
)

func (slowLog) Write(p []byte) (int, error) {
	switch {
	case strings.Contains(string(p), slowMark):
		busyFor(slowFor)
	case strings.Contains(string(p), stallMark):
		time.Sleep(slowFor)
	case strings.Contains(string(p), briefMark):
		busyFor(briefFor)
	}
	return len(p), nil
}

// busyFor keeps the calling thread on the CPU until it has used d of it.
func busyFor(d time.Duration) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	start, ok := threadCPU()
	for now := start; ok && now-start < d; now, ok = threadCPU() {
	}
}

// anrRig is a Shell whose foreground app the test plays over the app's
// connection (adopted from a "previous Shell"), its loop on a goroutine.
func anrRig(t *testing.T) (*Core, *App, *bufio.Reader, *os.File) {
	t.Helper()
	root := t.TempDir()
	apps := filepath.Join(root, "apps")
	dir := filepath.Join(apps, "test.slow")
	_ = os.MkdirAll(dir, 0o755)
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"id":"test.slow","name":"Slow","exec":"none"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	run, err := os.MkdirTemp("", "anr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(run) })
	c, err := New(Config{W: 40, H: 24, AppsDir: apps, AppBinDir: filepath.Join(root, "bin"), RunDir: run, StateDir: filepath.Join(root, "state"),
		Log: slowLog{}, FreezeAfter: -1, ANRAfter: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	stop, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		for {
			select {
			case f := <-c.Events():
				f()
			case <-stop:
				return
			}
		}
	}()
	t.Cleanup(func() {
		_ = c.onLoop(func() error { c.Shutdown(); return nil })
		// The loop may still take a tick after Shutdown (screen time
		// saved): it must be over before the directories go.
		close(stop)
		<-ended
	})
	sleep := exec.Command("sleep", "60")
	if err := sleep.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sleep.Process.Kill(); _ = sleep.Wait() })
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	app, shell := os.NewFile(uintptr(fds[0]), "app"), os.NewFile(uintptr(fds[1]), "shell")
	t.Cleanup(func() { app.Close() })
	var a *App
	_ = c.onLoop(func() error {
		c.Adopt([]Inherited{{ID: "test.slow", Pid: sleep.Process.Pid, File: shell, Major: ui.ProtoMajor}})
		a = c.appByID("test.slow")
		c.setForeground(a)
		return nil
	})
	return c, a, bufio.NewReader(app), app
}

// nextPing reads what the Shell sends the app up to its next ping.
func nextPing(t *testing.T, rd *bufio.Reader, app *os.File) string {
	t.Helper()
	_ = app.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		line, err := rd.ReadBytes('\n')
		if err != nil {
			t.Fatalf("no ping: %v", err)
		}
		var m ui.Msg
		if json.Unmarshal(line, &m) == nil && m.T == ui.MsgPing {
			return m.Value
		}
	}
}

func anrShown(c *Core) bool {
	for _, o := range c.overlays {
		if _, ok := o.(*anrOverlay); ok {
			return true
		}
	}
	return false
}

// A message whose handling holds the Shell's loop (Contacts' first save,
// which spells the name with a dictionary built on first use) makes the
// Shell rest before it reads the app on (guard.go): the app answered the
// ping at once, so that rest is not the app failing to answer. An app that
// does not answer is still reported.
func TestANRNotForTheShellsOwnRest(t *testing.T) {
	if !alone(t) {
		return
	}
	c, a, rd, app := anrRig(t)
	send := func(m any) {
		b, _ := json.Marshal(m)
		if _, err := app.Write(append(b, '\n')); err != nil {
			t.Fatal(err)
		}
	}
	_ = c.onLoop(func() error { c.probe(a); return nil })
	seq := nextPing(t, rd, app)
	send(map[string]any{"t": slowMark})
	// It answers once the Shell is done with the message, as Contacts
	// answers once its save is answered.
	time.Sleep(slowFor + 100*time.Millisecond)
	send(ui.Msg{T: ui.MsgPong, Value: seq})
	answered := time.Now().Add(slowFor*(1+appLoopShare) + 2*time.Second)
	for {
		var out, shown bool
		_ = c.onLoop(func() error { out, shown = !a.ping.sent.IsZero(), anrShown(c); return nil })
		if shown {
			t.Fatal("reported as not responding while the Shell held its answer back")
		}
		if !out {
			break
		}
		if time.Now().After(answered) {
			t.Fatal("the answer to the ping never reached the loop")
		}
		time.Sleep(20 * time.Millisecond)
	}

	_ = c.onLoop(func() error { c.probe(a); return nil })
	nextPing(t, rd, app)
	send(map[string]any{"t": slowMark + "-again"})
	until(t, c, "the ANR dialog for an app that does not answer", func() bool { return anrShown(c) })
}

// While the Shell's loop itself stands still (work for another app, a
// process starved of the CPU), the app's answer waits behind it and behind
// the ticks posted meanwhile: the ANR clock does not run on, so the checks
// after the stall, before the answer is handled, do not report the app.
func TestANRNotForTheLoopsOwnStall(t *testing.T) {
	if !alone(t) {
		return
	}
	c, a, rd, app := anrRig(t)
	shown, answered := make(chan bool, 1), make(chan error, 1)
	c.Post(func() {
		// The ping goes out as the stall begins, so no check comes
		// between them; the app answers before the loop turns again,
		// behind the ticks posted meanwhile and a look at the screen.
		c.probe(a)
		time.Sleep(3 * time.Second / 2)
		c.Post(func() { shown <- anrShown(c) })
		b, _ := json.Marshal(ui.Msg{T: ui.MsgPong, Value: strconv.Itoa(a.ping.seq)})
		_, err := app.Write(append(b, '\n'))
		answered <- err
	})
	nextPing(t, rd, app)
	if err := <-answered; err != nil {
		t.Fatal(err)
	}
	if <-shown {
		t.Fatal("reported as not responding for the time the Shell's loop stood still")
	}
	until(t, c, "the answer to the ping", func() bool { return a.ping.sent.IsZero() })
}

// Once the loop turns again after a stall, the ticks posted during it run
// one after another, each after the housekeeping of the one before (the
// first after a start saves screen time and data usage, durable writes
// that take long on a busy disk), and the app's answer that came meanwhile
// runs after them: that catching up is the loop's time, not the app's. An
// app that does not answer is still reported once a tick posted after the
// stall finds it silent. The Shell's clock and the ticks are driven here,
// on the loop, in the order the loop would run them.
func TestANRNotForTheLoopsCatchingUp(t *testing.T) {
	if !alone(t) {
		return
	}
	c, a, _, _ := anrRig(t)
	const ms = time.Millisecond
	// From the ping, by the Shell's clock (ANRAfter 1 s, a tick 500 ms):
	// the loop stands still until 1.5 s; the ticks posted at 0.5, 1.0 and
	// 1.5 s run at 1.5, 1.9 and 2.3 s, each one's housekeeping taking
	// 400 ms. The tick posted at 2.5 s runs on time.
	type tick struct{ at, waited time.Duration }
	stall := []tick{{1500 * ms, 1000 * ms}, {1900 * ms, 900 * ms}, {2300 * ms, 800 * ms}}
	onTime := tick{2500 * ms, 0}
	_ = c.onLoop(func() error {
		if d := time.Duration(c.screen.tick.Load()); d != onTick || c.anrAfter() != time.Second {
			t.Errorf("a tick of %s, ANRAfter %s", d, c.anrAfter())
			return nil
		}
		run := func(sent time.Time, ticks ...tick) bool {
			for _, k := range ticks {
				moveTo(c, sent.Add(k.at))
				c.checkANR(k.waited)
				if anrShown(c) {
					t.Errorf("reported as not responding at the tick posted %s after the ping, run at %s", k.at-k.waited, k.at)
					return false
				}
			}
			return true
		}
		c.probe(a)
		if !run(a.ping.sent, stall...) {
			return nil
		}
		c.pong(a, strconv.Itoa(a.ping.seq))
		if !a.ping.sent.IsZero() || anrShown(c) {
			t.Error("the answer behind the ticks did not end the ping")
			return nil
		}

		c.probe(a)
		sent := a.ping.sent
		if !run(sent, stall...) {
			return nil
		}
		moveTo(c, sent.Add(onTime.at))
		c.checkANR(onTime.waited)
		if !anrShown(c) {
			t.Error("no ANR dialog for an app still silent at a tick posted a second after the stall")
		}
		return nil
	})
}
