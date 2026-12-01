package shell

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kario-os/kario/svc"
)

// A zone goes up as soon as it reaches a limit, straight to the highest it
// reached, and down a level only thermalCoolBy under the limit it leaves.
func TestZoneLevel(t *testing.T) {
	bat := thermalLimits[thermalBattery]
	if bat != [3]float64{42, 47, 60} {
		t.Fatalf("the battery's limits %v: the steps below assume 42/47/60", bat)
	}
	l := thermalNormal
	for _, s := range []struct {
		c    float64
		want thermalLevel
	}{
		{30, thermalNormal}, {41.9, thermalNormal}, {42, thermalWarm}, {46.9, thermalWarm}, {47, thermalHot},
		{44.5, thermalHot}, {43.9, thermalWarm}, {39.5, thermalWarm}, {38.9, thermalNormal},
		{61, thermalCritical}, {58, thermalCritical}, {56.9, thermalHot}, {20, thermalNormal},
	} {
		if l = zoneLevel(s.c, bat, l); l != s.want {
			t.Fatalf("at %.1f: %s, want %s", s.c, l, s.want)
		}
	}
}

// The zones of the OnePlus 6T's kernel (sdm845.dtsi's node names, the
// bq27411's supply): the cores, the clusters and the GPU have kinds, the
// battery its own; the modem's, the memory's and the PMIC's are the
// kernel's alone.
func TestThermalKind(t *testing.T) {
	for typ, want := range map[string]string{
		"cpu0-thermal": thermalCPU, "cpu7-thermal": thermalCPU, "cluster1-thermal": thermalCPU,
		"gpu-top-thermal": thermalGPU, "gpu-bottom-thermal": thermalGPU,
		"bq27411-0": thermalBattery, "battery": thermalBattery, "skin-therm": thermalSkin,
		"aoss0-thermal": "", "q6-modem-thermal": "", "mem-thermal": "", "wlan-thermal": "", "camera-thermal": "",
		"video-thermal": "", "modem-thermal": "", "pm8998-thermal": "", "pmi8998-charger": "",
	} {
		if got := thermalKind(typ); got != want {
			t.Errorf("%s: kind %q, want %q", typ, got, want)
		}
	}
}

// writeZones lays out zones as sysfs has them under root: type and temp
// (millidegrees, or anything that is not a number).
func writeZones(t *testing.T, root string, zones ...[2]string) {
	t.Helper()
	for i, z := range zones {
		dir := filepath.Join(root, "thermal_zone"+string(rune('0'+i)))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, body := range map[string]string{"type": z[0] + "\n", "temp": z[1] + "\n"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// Zones of a kind are read in degrees; the others, and one that does not
// read, are left out.
func TestReadZones(t *testing.T) {
	root := t.TempDir()
	writeZones(t, root, [2]string{"cpu0-thermal", "45200"}, [2]string{"modem-thermal", "88000"},
		[2]string{"gpu-top-thermal", "-"}, [2]string{"bq27411-0", "31000"})
	got := readZones(root)
	want := []thermalZone{{"thermal_zone0", "cpu0-thermal", thermalCPU, 45.2}, {"thermal_zone3", "bq27411-0", thermalBattery, 31}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("read %+v, want %+v", got, want)
	}
	if readZones(filepath.Join(root, "none")) != nil {
		t.Fatal("zones where there are none")
	}
}

// The zones are read off the loop, at most once each thermalEvery; a read
// begun before the zones changed (a test's, the phone's own again) is not
// taken.
func TestThermalReadsOffTheLoop(t *testing.T) {
	c := snapCore(t)
	if err := c.SetThermal("cpu0-thermal", 50); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.thermal.root, "thermal_zone0", "temp"), []byte("91000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c.thermal.at = time.Time{}
	c.checkThermal()
	pumpUntil(t, c, func() bool { return !c.thermal.busy })
	if c.ThermalLevel() != "hot" {
		t.Fatalf("level %s after the read, want hot", c.ThermalLevel())
	}
	c.checkThermal()
	if c.thermal.busy {
		t.Fatal("read again within thermalEvery")
	}
	c.thermal.at = time.Time{}
	c.checkThermal()
	c.ThermalReal()
	if err := c.SetThermal("cpu0-thermal", 50); err != nil {
		t.Fatal(err)
	}
	pumpUntil(t, c, func() bool { return !c.thermal.busy })
	if c.ThermalLevel() != "normal" {
		t.Fatalf("level %s: the read begun before the zones changed was taken", c.ThermalLevel())
	}
}

func battery(c float64) []thermalZone {
	return []thermalZone{{Name: "thermal_zone0", Type: "bq27411-0", Kind: thermalBattery, C: c}}
}

// Warm, a key or a touch boosts nothing, and the boost in force ends;
// cooled, they boost again. Before, nothing looked at the heat.
func TestThermalWarmStopsTheBoost(t *testing.T) {
	bt := newBoostTest(t, "calc")
	c := bt.c
	c.fg = bt.app("calc")
	c.boostFront(nil)
	c.displayInput()
	bt.want("a key", bt.floors("calc"), "40", "40")
	c.thermalRead(battery(43))
	bt.want("warm", bt.floors("calc"), "0", "0")
	c.displayInput()
	bt.want("a key while warm", bt.floors("calc"), "0", "0")
	c.thermalRead(battery(38))
	c.displayInput()
	bt.want("a key once cooled", bt.floors("calc"), "40", "40")
}

// Warm, an app's job out of the front and the contacts sync wait, as under
// the battery saver; the family check and the app in front's job run.
// Cooled, what waited runs.
func TestThermalWarmHoldsJobs(t *testing.T) {
	c, _ := saverCore(t)
	now := c.now()
	c.jobs = []*job{
		{App: "com.example.mail", ID: "sync", Every: 15, Next: now.Add(-time.Hour)},
		{App: "com.example.news", ID: "fetch", Every: 15, Next: now.Add(-time.Hour)},
		{App: systemJob, ID: accountJob, Every: 60, Next: now.Add(-2 * time.Hour)},
		{App: systemJob, ID: familyJob, Every: 60, Next: now.Add(-2 * time.Hour)},
	}
	c.thermalRead(battery(43))
	c.fg = &App{M: &Manifest{ID: "com.example.news"}}
	c.runJobs()
	c.fg = nil
	for _, j := range []struct {
		app, id string
		runs    int
	}{{"com.example.mail", "sync", 0}, {"com.example.news", "fetch", 1}, {systemJob, accountJob, 0}, {systemJob, familyJob, 1}} {
		if runs, _ := c.JobRuns(j.app, j.id); runs != j.runs {
			t.Errorf("%s %s: %d runs while warm, want %d", j.app, j.id, runs, j.runs)
		}
	}
	if why := c.JobHeld("com.example.mail", "sync"); why != "the phone is warm" {
		t.Errorf("held for %q", why)
	}
	c.thermalRead(battery(38))
	for _, j := range [][2]string{{"com.example.mail", "sync"}, {systemJob, accountJob}} {
		if runs, _ := c.JobRuns(j[0], j[1]); runs != 1 {
			t.Errorf("%s %s once cooled: %d runs", j[0], j[1], runs)
		}
	}
}

// Hot, the renderer is told 30 frames a second at most (a new renderer
// too), displayd the standard rate at most, the backlight is a fifth
// lower and a toast says so once; under the hot limit but not by
// thermalCoolBy nothing changes; warm again, all of it is lifted.
func TestThermalHot(t *testing.T) {
	dt := newDisplayTest(t)
	c := dt.c
	r, w := io.Pipe()
	c.gui = &GUI{c: c, in: w, info: RendererInfo{Features: []string{"fps"}}}
	lines := make(chan string, 16)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := r.Read(buf)
			if err != nil {
				return
			}
			for _, l := range strings.Split(strings.TrimSpace(string(buf[:n])), "\n") {
				lines <- l
			}
		}
	}()
	got := func() string {
		t.Helper()
		var l string
		dt.pump("a line to the renderer", func() bool {
			select {
			case l = <-lines:
				return true
			default:
				return false
			}
		})
		return l
	}
	var toasts []string
	c.onToast = func(s string) { toasts = append(toasts, s) }
	set := c.level()

	if err := c.SetThermal("gpu-top-thermal", 91); err != nil {
		t.Fatal(err)
	}
	if l := got(); c.ThermalLevel() != "hot" || l != `{"max":30,"t":"fps"}` {
		t.Fatalf("level %s, the renderer got %s", c.ThermalLevel(), l)
	}
	dt.wait(svc.DisplayCap, `"source":"heat"`, `"hz":60`)
	if l := c.level(); l != set*4/5 {
		t.Errorf("backlight %d%% while hot, want %d%%", l, set*4/5)
	}
	if len(toasts) != 1 || toasts[0] != tr.T("Phone is hot: slowing down to cool") {
		t.Errorf("toasts %q", toasts)
	}
	if r := c.thermalReport(); r["level"] != "hot" || r["fps"] != 30 || r["refresh_cap"] != 60 {
		t.Errorf("report %v", r)
	}

	c.displayRenderer()
	if l := got(); l != `{"max":30,"t":"fps"}` {
		t.Fatalf("a new renderer got %s", l)
	}
	dt.d.reset()
	if err := c.SetThermal("gpu-top-thermal", 88); err != nil {
		t.Fatal(err)
	}
	if c.ThermalLevel() != "hot" || len(toasts) != 1 || len(lines) > 0 {
		t.Fatalf("2 degrees under the hot limit: level %s, toasts %q, %d lines to the renderer", c.ThermalLevel(), toasts, len(lines))
	}

	if err := c.SetThermal("gpu-top-thermal", 86); err != nil {
		t.Fatal(err)
	}
	if l := got(); c.ThermalLevel() != "warm" || l != `{"max":0,"t":"fps"}` {
		t.Fatalf("level %s, the renderer got %s", c.ThermalLevel(), l)
	}
	dt.wait(svc.DisplayCap, `"source":"heat"`, `"hz":0`)
	if l := c.level(); l != set {
		t.Errorf("backlight %d%% once warm, want %d%%", l, set)
	}
}

// Critical: a notice on a lit screen; cooled before thermalOffAfter, the
// phone stays on; still critical after it, simulated zones power nothing
// off and the phone's own do (here, on no phone, the Shell only says so).
func TestThermalCritical(t *testing.T) {
	c, logged := saverCore(t)
	if err := c.SetThermal("bq27411-0", 61); err != nil {
		t.Fatal(err)
	}
	if c.ThermalLevel() != "critical" || c.banner == nil || c.banner.title != tr.T("Phone too hot") {
		t.Fatalf("level %s, banner %+v", c.ThermalLevel(), c.banner)
	}
	if left := time.Until(c.thermal.offAt); left <= thermalOffAfter-time.Second || left > thermalOffAfter {
		t.Fatalf("powering off in %s", left)
	}
	if err := c.SetThermal("bq27411-0", 50); err != nil {
		t.Fatal(err)
	}
	if c.ThermalLevel() != "hot" || c.banner != nil || !c.thermal.offAt.IsZero() || !strings.Contains(logged.String(), "not powering off") {
		t.Fatalf("cooled: level %s, banner %+v, off at %v", c.ThermalLevel(), c.banner, c.thermal.offAt)
	}

	if err := c.SetThermal("bq27411-0", 61); err != nil {
		t.Fatal(err)
	}
	c.thermal.offAt = time.Now().Add(-time.Millisecond)
	if err := c.SetThermal("bq27411-0", 61); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logged.String(), "simulated zones power nothing off") || strings.Contains(logged.String(), "power: poweroff") {
		t.Fatalf("simulated zones: %s", logged.String())
	}

	c.ThermalReal()
	c.thermalRead(battery(30))
	c.thermalRead(battery(61))
	if strings.Contains(logged.String(), "power: poweroff") {
		t.Fatal("powered off at once")
	}
	c.thermal.offAt = time.Now().Add(-time.Millisecond)
	c.thermalRead(battery(61))
	if !strings.Contains(logged.String(), "power: poweroff skipped (not a phone)") {
		t.Fatalf("the phone's own zones critical past the notice: %s", logged.String())
	}
}

// A read no zone can have (a fuel gauge not calibrated, the wrong unit,
// the kernel's invalid -274) is left out and logged once: it sets no
// level, so it never powers the phone off, and the other zones still
// count. Before, a battery stuck at 6553.5 C was critical and powered the
// phone off 10 s later, at every boot.
func TestThermalFaultIsNoLevel(t *testing.T) {
	c, logged := saverCore(t)
	c.ThermalReal()
	for _, deg := range []float64{6553.5, 6553.5, -274, 151} {
		c.thermalRead(battery(deg))
		if c.ThermalLevel() != "normal" || !c.thermal.offAt.IsZero() {
			t.Fatalf("at %.1f C: level %s, powering off at %v", deg, c.ThermalLevel(), c.thermal.offAt)
		}
	}
	if n := strings.Count(logged.String(), "not a temperature"); n != 1 {
		t.Fatalf("the fault logged %d times: %s", n, logged.String())
	}
	c.thermalRead(append(battery(6553.5), thermalZone{Name: "thermal_zone1", Type: "cpu0-thermal", Kind: thermalCPU, C: 91}))
	if c.ThermalLevel() != "hot" {
		t.Fatalf("with a good zone beside the fault: level %s, want hot", c.ThermalLevel())
	}
	c.thermalRead(battery(60))
	if c.ThermalLevel() != "critical" {
		t.Fatalf("the battery back at 60 C: level %s, want critical", c.ThermalLevel())
	}
	c.thermalRead(battery(30))
}

// The script's "thermal fps" checks what a renderer with "fps" was told,
// and the Shell's cap for one without it (the text renderer, told
// nothing). Before, it waited for a cap the text renderer never got.
func TestThermalFPSStep(t *testing.T) {
	c, _ := saverCore(t)
	r := &Runner{C: c, Out: io.Discard}
	if err := r.thermalStep("bq27411-0 48"); err != nil {
		t.Fatal(err)
	}
	if err := r.thermalStep("fps 30 100"); err != nil {
		t.Fatalf("no renderer with fps, hot: %v", err)
	}
	c.gui = &GUI{c: c, in: nopWriter{}, info: RendererInfo{Features: []string{"fps"}}}
	if err := r.thermalStep("fps 30 100"); err == nil {
		t.Fatal("a renderer with fps that was told nothing passed")
	}
	c.thermalRenderer()
	if err := r.thermalStep("fps 30 100"); err != nil {
		t.Fatalf("told: %v", err)
	}
	c.ThermalReal()
}

// The log names the zones watched, and says when there are none.
func TestThermalLogsTheZones(t *testing.T) {
	c := &Core{ev: make(chan func(), 8)}
	var out strings.Builder
	c.log = log.New(&out, "", 0)
	c.thermalWatched(nil)
	c.thermalWatched(nil)
	c.thermalWatched(battery(30))
	if s := out.String(); strings.Count(s, "no zone") != 1 || !strings.Contains(s, "watching bq27411-0 (battery)") {
		t.Fatalf("logged %q", s)
	}
}
