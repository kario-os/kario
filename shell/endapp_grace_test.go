package shell

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kario-os/kario/wire"
	"golang.org/x/sys/unix"
)

// memTempDir is a temporary directory in memory where /dev/shm is a tmpfs,
// else t.TempDir(). A stand-in for cgroupfs belongs there: on XFS the
// O_TRUNC rewrite of cgWrite flushes the file to the disk at close, which
// cgroupfs never does. So do the hostile rig's state and log.
func memTempDir(t *testing.T) string {
	t.Helper()
	var st unix.Statfs_t
	if unix.Statfs("/dev/shm", &st) != nil || st.Type != unix.TMPFS_MAGIC {
		return t.TempDir()
	}
	dir, err := os.MkdirTemp("/dev/shm", "kario-shell-test-")
	if err != nil {
		return t.TempDir()
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// endApp returns at once. A frozen app is thawed through its cgroup before
// it is asked (its connection ends); one that stays is killed once the
// grace is up, by what the timer posts to the loop.
func TestEndKillsWhatStaysAfterTheGrace(t *testing.T) {
	const id, grace = "test.deaf", 300 * time.Millisecond
	base := memTempDir(t)
	freeze := filepath.Join(base, "app."+id, "cgroup.freeze")
	if err := os.MkdirAll(filepath.Dir(freeze), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(freeze, []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	shellEnd, appEnd := wire.New(os.NewFile(uintptr(fds[0]), "shell")), wire.New(os.NewFile(uintptr(fds[1]), "app"))
	defer shellEnd.Close()
	defer appEnd.Close()

	c := &Core{log: log.New(io.Discard, "", 0), ev: make(chan func(), 4),
		cg: &cgroups{base: base, feat: cgFeatures{Freezer: true}}}
	a := &App{M: &Manifest{ID: id}, running: true, ready: true, frozen: true, proc: cmd.Process, conn: shellEnd}
	// At once: what this thread waited for a CPU meanwhile (other jobs on
	// a busy host) left out.
	runtime.LockOSThread()
	tid := syscall.Gettid()
	t0, w0 := time.Now(), threadCPUWait(tid)
	c.endApp(a, grace)
	took := time.Since(t0)
	cpuWait := max(0, threadCPUWait(tid)-w0)
	runtime.UnlockOSThread()
	if own := took - min(took, cpuWait); own > 50*time.Millisecond {
		t.Fatalf("endApp took %v (%v on the clock)", own, took)
	}
	if raw, _ := os.ReadFile(freeze); string(raw) != "0" || a.frozen {
		t.Fatalf("cgroup.freeze %q, frozen %v: not thawed", raw, a.frozen)
	}
	if !a.killed || a.ready {
		t.Fatalf("killed %v, ready %v", a.killed, a.ready)
	}
	var m map[string]any
	if err := appEnd.Recv(&m); !errors.Is(err, io.EOF) {
		t.Fatalf("the app reads %v, not the end of its connection", err)
	}
	c.endApp(a, time.Millisecond)
	select {
	case f := <-c.ev:
		if waited := time.Since(t0); waited < grace {
			t.Fatalf("killed %v after it was asked, before the grace (%v) was up", waited, grace)
		}
		f()
	case <-time.After(5 * time.Second):
		t.Fatal("nothing came to kill it")
	}
	select {
	case err := <-exited:
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("it ended with %v, not killed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still running after the grace")
	}
	c.appEnded(a)
	if ended, itself := c.EndedItself(id); !ended || itself {
		t.Fatalf("EndedItself = %v, %v after a kill once the grace was up", ended, itself)
	}
}

// The grace is the app's own time: what its process waits for a CPU
// meanwhile (appCPUWait, driven here as a share of the time since the ask)
// is left out, up to endStarvedMax times the grace. An app kept off the CPU
// is not killed when the grace is up on the clock, and is once that much
// has been left out; one kept off two thirds of the time that ends half a
// grace after the grace was up on the clock ends by itself; the low-memory
// killer's short grace ends lowMemSettled after the ask. The Shell's loop
// is this goroutine.
func TestEndGraceLeavesOutTheAppsWaitForACPU(t *testing.T) {
	if !alone(t) {
		return
	}
	const id, grace = "test.starved", 600 * time.Millisecond
	var asked time.Time
	var share float64
	saved := appCPUWait
	appCPUWait = func(*Core, *App) (time.Duration, bool) {
		return time.Duration(share * float64(time.Since(asked))), true
	}
	t.Cleanup(func() { appCPUWait = saved })
	for _, tc := range []struct {
		name   string
		share  float64
		endsAt time.Duration // after the ask, by itself; 0: never
		killAt time.Duration // after the ask; 0: not killed
		left   time.Duration // of it, its wait for a CPU
		end    func(c *Core, a *App)
	}{
		{"kept off the CPU", 1, 0, (1 + endStarvedMax) * grace, endStarvedMax * grace, func(c *Core, a *App) { c.endApp(a, grace) }},
		{"kept off two thirds of the time", 2.0 / 3, grace * 3 / 2, 0, 0, func(c *Core, a *App) { c.endApp(a, grace) }},
		{"low memory", 1, 0, lowMemSettled, lowMemSettled - shortGrace, (*Core).stopInBackground},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// cat ends by itself when the test closes its input.
			cmd := exec.Command("cat")
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			exited := make(chan error, 1)
			go func() { exited <- cmd.Wait() }()
			t.Cleanup(func() { _ = cmd.Process.Kill(); _ = in.Close() })
			fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
			if err != nil {
				t.Fatal(err)
			}
			shellEnd, appEnd := wire.New(os.NewFile(uintptr(fds[0]), "shell")), wire.New(os.NewFile(uintptr(fds[1]), "app"))
			defer shellEnd.Close()
			defer appEnd.Close()
			var logged strings.Builder
			c := &Core{log: log.New(&logged, "", 0), ev: make(chan func(), 4)}
			a := &App{M: &Manifest{ID: id}, running: true, ready: true, proc: cmd.Process, conn: shellEnd}

			share, asked = tc.share, time.Now()
			tc.end(c, a)
			var ends <-chan time.Time
			if tc.endsAt > 0 {
				ends = time.After(tc.endsAt)
			}
			limit := time.After(max(tc.killAt, tc.endsAt) + 2*time.Second*raceScale)
			var killed time.Duration
			for a.running {
				select {
				case f := <-c.ev:
					f()
					if _, itself := c.EndedItself(id); !itself && killed == 0 {
						killed = time.Since(asked)
					}
				case <-ends:
					_ = in.Close()
				case err = <-exited:
					a.running = false
					c.appEnded(a)
				case <-limit:
					t.Fatalf("not ended %v after the ask; killed %v after it; log:\n%s", time.Since(asked), killed, logged.String())
				}
			}
			ended, itself := c.EndedItself(id)
			if tc.killAt == 0 {
				if err != nil || !ended || !itself {
					t.Fatalf("ended with %v, EndedItself = %v, %v (killed %v after the ask, the grace %v); log:\n%s",
						err, ended, itself, killed, grace, logged.String())
				}
				return
			}
			var ee *exec.ExitError
			if !errors.As(err, &ee) || ee.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL || !ended || itself {
				t.Fatalf("ended with %v, EndedItself = %v, %v: not killed", err, ended, itself)
			}
			if killed < tc.killAt {
				t.Fatalf("killed %v after the ask, before %v: its wait for a CPU counted; log:\n%s", killed, tc.killAt, logged.String())
			}
			if want := fmt.Sprintf("(%v of it waiting for a CPU); killing it", tc.left); !strings.Contains(logged.String(), want) {
				t.Errorf("the log does not say %q:\n%s", want, logged.String())
			}
		})
	}
}
