package shell

import (
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestLowMemory(t *testing.T) {
	psi := "some avg10=23.50 avg60=4.00 avg300=1.00 total=123\nfull avg10=1.00 avg60=0.00 avg300=0.00 total=9\n"
	if v := parsePSI(psi); v != 23.5 {
		t.Fatalf("parsePSI = %v", v)
	}
	if v := parsePSI("full avg10=1.00\n"); v != -1 {
		t.Fatalf("parsePSI without a some line = %v", v)
	}
	for _, c := range []struct {
		m   memState
		low bool
	}{
		{memState{totalKB: 1000, availKB: 500, psi: -1}, false},
		{memState{totalKB: 1000, availKB: 99, psi: -1}, true},
		{memState{totalKB: 1000, availKB: 500, psi: 25}, true},
		{memState{psi: -1}, false},
	} {
		if c.m.low() != c.low {
			t.Errorf("%+v: low = %v", c.m, !c.low)
		}
	}
}

func TestLowMemoryVictimOrder(t *testing.T) {
	mem := map[string]int64{"bg-small": 10, "bg-big": 50, "old-small": 5, "old-big": 90, "recent1": 500, "recent2": 400, "fg": 900}
	saved := appMemoryOf
	appMemoryOf = func(_ *Core, a *App) int64 { return mem[a.M.ID] }
	defer func() { appMemoryOf = saved }()
	app := func(id string) *App { return &App{M: &Manifest{ID: id}, running: true, proc: &os.Process{}} }
	apps := map[string]*App{}
	c := &Core{}
	for _, id := range []string{"bg-small", "bg-big", "old-small", "old-big", "recent1", "recent2", "fg"} {
		apps[id] = app(id)
		c.apps = append(c.apps, apps[id])
	}
	c.fg = apps["fg"]
	c.mru = []*App{apps["fg"], apps["recent1"], apps["recent2"], apps["old-big"], apps["old-small"]}
	var order []string
	for {
		v := c.lowMemVictim(false)
		if v == nil {
			break
		}
		order = append(order, v.M.ID)
		v.ending = true
	}
	want := []string{"bg-big", "bg-small", "old-big", "old-small", "recent1", "recent2"}
	if strings.Join(order, " ") != strings.Join(want, " ") {
		t.Fatalf("order %v, want %v", order, want)
	}
}

// Frozen apps go before running ones, whatever their class: they saved
// their state as they left the screen; a running one may be saving it.
func TestLowMemoryEndsFrozenAppsFirst(t *testing.T) {
	saved := appMemoryOf
	appMemoryOf = func(_ *Core, a *App) int64 { return int64(len(a.M.ID)) }
	defer func() { appMemoryOf = saved }()
	app := func(id string, frozen bool) *App {
		return &App{M: &Manifest{ID: id}, running: true, frozen: frozen, proc: &os.Process{}}
	}
	pushed, old, recent, fg := app("pushed", false), app("old", false), app("recent", true), app("fg", false)
	oldFrozen := app("old-frozen", true)
	c := &Core{apps: []*App{pushed, old, recent, oldFrozen, fg}, fg: fg}
	c.mru = []*App{fg, recent, old, oldFrozen}
	var order []string
	for v := c.lowMemVictim(false); v != nil; v = c.lowMemVictim(false) {
		order = append(order, v.M.ID)
		v.ending = true
	}
	if got, want := strings.Join(order, " "), "old-frozen recent pushed old"; got != want {
		t.Fatalf("order %q, want %q", got, want)
	}
}

// Tight memory (before it is low) ends pages and frozen apps only; running
// background apps wait until memory is low. The pressure trigger counts as
// tight whatever the numbers say.
func TestTightMemoryEndsOnlyFrozenApps(t *testing.T) {
	savedMem, savedRead := appMemoryOf, readMemOf
	appMemoryOf = func(*Core, *App) int64 { return 1 }
	defer func() { appMemoryOf, readMemOf = savedMem, savedRead }()
	got := recordOOMScores(t)
	app := func(id string, frozen bool) *App {
		return &App{M: &Manifest{ID: id}, running: true, frozen: frozen, proc: &os.Process{}}
	}
	frozen, frozen2, running, fg := app("frozen", true), app("frozen2", true), app("running", false), app("fg", false)
	c := &Core{log: log.New(io.Discard, "", 0), apps: []*App{frozen, frozen2, running, fg}, fg: fg}
	c.mru = []*App{fg, frozen, running, frozen2}
	ended := func() (out []string) {
		for _, a := range c.apps {
			if a.ending {
				out = append(out, a.M.ID)
			}
		}
		return out
	}
	c.SimulateTightMemory(1)
	c.checkMemory()
	if e := ended(); strings.Join(e, " ") != "frozen2" {
		t.Fatalf("tight: ended %v, want the frozen app used longest ago", e)
	}
	if len(got) == 0 {
		t.Fatal("no oom_score_adj written with the check")
	}
	readMemOf = func(*Core) memState { return memState{totalKB: 1000, availKB: 900, psi: 0} }
	c.lowMem.killed = time.Time{}
	c.memPressed()
	if e := ended(); strings.Join(e, " ") != "frozen frozen2" {
		t.Fatalf("pressure trigger: ended %v", e)
	}
	c.lowMem.killed = time.Time{}
	c.memPressed()
	if e := ended(); len(e) != 2 {
		t.Fatalf("tight with only a running app left: ended %v", e)
	}
	c.lowMem.checked = time.Time{}
	c.checkMemory()
	if e := ended(); len(e) != 2 {
		t.Fatalf("fine again: ended %v", e)
	}
	c.SimulateLowMemory(1)
	c.checkMemory()
	if e := ended(); strings.Join(e, " ") != "frozen frozen2 running" || fg.ending {
		t.Fatalf("low: ended %v", e)
	}
}

func TestMemoryLevels(t *testing.T) {
	for _, c := range []struct {
		m    memState
		want memLevel
	}{
		{memState{totalKB: 1000, availKB: 500, psi: 1}, memFine},
		{memState{totalKB: 1000, availKB: 149, psi: -1}, memTight},
		{memState{totalKB: 1000, availKB: 500, psi: 12}, memTight},
		{memState{totalKB: 1000, availKB: 99, psi: -1}, memLow},
		{memState{totalKB: 1000, availKB: 140, psi: 25}, memLow},
	} {
		if got := c.m.level(); got != c.want {
			t.Errorf("%+v: %v, want %v", c.m, got, c.want)
		}
	}
}

// With app scopes the Shell has no group above the apps: the pressure is
// the system's, not a file named memory.pressure wherever it runs.
func TestPressureWithAppScopes(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "memory.pressure"), []byte("some avg10=42.00 avg60=0.00 avg300=0.00 total=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	c := &Core{cg: &cgroups{scopes: true}}
	want := -1.0
	if raw, err := os.ReadFile("/proc/pressure/memory"); err == nil {
		want = parsePSI(string(raw))
	}
	if m := c.readMem(); m.psi == 42 || want == -1 && m.psi != -1 {
		t.Fatalf("psi %v read with app scopes, want the system's (%v)", m.psi, want)
	}
}

func TestLowMemoryEndsBackgroundPagesFirst(t *testing.T) {
	app := func(id string, system bool) *App {
		return &App{M: &Manifest{ID: id}, running: true, system: system, proc: &os.Process{}}
	}
	browser, news, calc, clock := app("browser", true), app("news", false), app("calc", false), app("clock", false)
	c := &Core{log: log.New(io.Discard, "", 0), webprocs: map[string]*webProc{}, webviews: map[string]*webView{}}
	c.apps = []*App{browser, news, calc, clock}
	c.fg = clock
	c.mru = []*App{clock, browser, calc, news}
	for _, a := range []*App{browser, news, clock} {
		cmd := exec.Command("sleep", "60")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET, 0)
		if err != nil {
			t.Fatal(err)
		}
		syscall.Close(fds[1])
		fc, err := net.FileConn(os.NewFile(uintptr(fds[0]), "ctl"))
		if err != nil {
			t.Fatal(err)
		}
		p := &webProc{app: a, cmd: cmd, ctl: fc.(*net.UnixConn)}
		c.webprocs[a.M.ID] = p
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	}
	saved := appMemoryOf
	appMemoryOf = func(*Core, *App) int64 { return 1 }
	defer func() { appMemoryOf = saved }()
	var ended []string
	for i := 0; i < 6; i++ {
		before := map[string]bool{}
		for id := range c.webprocs {
			before[id] = true
		}
		c.SimulateLowMemory(1)
		c.checkMemory()
		for id := range before {
			if c.webprocs[id] == nil {
				ended = append(ended, "pages:"+id)
			}
		}
		for _, a := range c.apps {
			if a.ending && !slices.Contains(ended, a.M.ID) {
				ended = append(ended, a.M.ID)
			}
		}
	}
	want := "pages:news pages:browser news calc"
	if got := strings.Join(ended, " "); got != want {
		t.Fatalf("ended %q, want %q", got, want)
	}
	if c.webprocs["clock"] == nil || c.LowMemoryPageStops() != 2 {
		t.Fatalf("the foreground app's pages were ended, or %d page stops", c.LowMemoryPageStops())
	}
}
