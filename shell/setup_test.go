package shell

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/kario-os/kario/ime"
	"github.com/kario-os/kario/ui"
)

// setupCore is stCore on a new phone whose product asks for the setup
// wizard, with Wi-Fi, a modem without a SIM card and an account server.
func setupCore(t *testing.T, state string) (*locTest, map[string]*App) {
	lt, apps := stCore(t)
	c := lt.c
	if state != "" {
		c.cfg.StateDir = state
	}
	_ = os.MkdirAll(c.cfg.StateDir+"/shell", 0o700)
	c.cfg.Setup, c.profile = true, &Profile{Setup: true}
	c.screen.alsSim = true
	c.wifi = newSimWifi()
	c.tel = &telStatus{Sim: "absent"}
	c.cfg.AccountURL = "http://127.0.0.1:1"
	return lt, apps
}

func setupFileOf(t *testing.T, c *Core) setupFile {
	t.Helper()
	var f setupFile
	raw, err := os.ReadFile(c.setupPath())
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func atScreen(t *testing.T, c *Core, want string) {
	t.Helper()
	if got := c.ScreenID(); got != "system/"+want {
		t.Fatalf("the screen is %s, want %s", got, want)
	}
}

// focusOn moves the focus down to the row with that ID.
func focusOn(t *testing.T, c *Core, id string) {
	t.Helper()
	for range 20 {
		if v := c.sys.top(); v.focus == id {
			return
		}
		c.Key(Named(KeyDown))
	}
	t.Fatalf("no row %s on %s (focus %s)", id, c.ScreenID(), c.sys.top().focus)
}

func rowOf(c *Core, id string) (ui.Node, bool) {
	for _, n := range c.sys.top().S.Body {
		if n.ID == id {
			return n, true
		}
	}
	return ui.Node{}, false
}

// A new phone's first boot shows the wizard in front of standby, with
// location off; each step goes on with Next or the right softkey, Back
// goes to the step before, the end key does not leave it, and the last
// step ends it at standby. setup.json says how each step ended.
func TestSetupWizardSteps(t *testing.T) {
	lt, _ := setupCore(t, "")
	c := lt.c
	c.loadSetup(true)
	atScreen(t, c, "sys.setup:language")
	if !c.settings.LocationOff {
		t.Fatal("location is on on a new phone")
	}
	if f := setupFileOf(t, c); f.Done || f.Step != setupLanguage {
		t.Fatalf("setup.json %+v", f)
	}
	c.Key(Named(KeyF4))
	atScreen(t, c, "sys.setup:language")
	c.Key(Named(KeyEsc))
	atScreen(t, c, "sys.setup:language")
	c.Key(Named(KeyEnter))
	atScreen(t, c, "sys.setup:time")
	focusOn(t, c, "time-24")
	c.Key(Named(KeyEnter))
	if !c.settings.Clock12 {
		t.Fatal("the 24-hour clock did not go off")
	}
	if n, _ := rowOf(c, "time-24"); n.Checked || n.Role != ui.RoleSwitch {
		t.Fatalf("the switch shown: %+v", n)
	}
	c.Key(Named(KeyEsc))
	atScreen(t, c, "sys.setup:language")
	c.Key(Named(KeyEnter))
	c.Key(Named(KeyF2))
	atScreen(t, c, "sys.setup:wifi")
	c.Key(Named(KeyF2))
	atScreen(t, c, "sys.setup:sim")
	if _, ok := rowOf(c, "sim-pin"); ok {
		t.Fatal("a PIN row without a locked SIM")
	}
	c.tel = &telStatus{Sim: "pin"}
	c.refreshSystemTop()
	if _, ok := rowOf(c, "sim-pin"); !ok {
		t.Fatal("no PIN row for a locked SIM")
	}
	c.Key(Named(KeyF2))
	atScreen(t, c, "sys.setup:account")
	c.Key(Named(KeyF2))
	atScreen(t, c, "sys.setup:privacy")
	focusOn(t, c, "priv-loc")
	c.Key(Named(KeyEnter))
	if c.settings.LocationOff {
		t.Fatal("location did not come on")
	}
	focusOn(t, c, "setup-next")
	c.Key(Named(KeyEnter))
	atScreen(t, c, "sys.setup:keys")
	focusOn(t, c, "setup-next")
	c.Key(Named(KeyEnter))
	atScreen(t, c, "sys.idle")
	if c.setup.on || len(c.sys.stack) != 1 {
		t.Fatalf("the wizard is on %v, stack %d", c.setup.on, len(c.sys.stack))
	}
	f := setupFileOf(t, c)
	want := map[string]string{setupLanguage: setupDone, setupTime: setupSkipped, setupWifi: setupSkipped, setupSIM: setupSkipped,
		setupAccount: setupSkipped, setupPrivacy: setupDone, setupKeys: setupDone}
	if !f.Done || f.Step != "" || len(f.Steps) != len(want) {
		t.Fatalf("setup.json %+v", f)
	}
	for k, v := range want {
		if f.Steps[k] != v {
			t.Errorf("step %s: %q, want %q", k, f.Steps[k], v)
		}
	}
	c.GoHome()
	atScreen(t, c, "sys.idle")
}

// The wizard comes back to its step after a restart, and not once it has
// ended; steps the phone has nothing for are left out.
func TestSetupResumesAfterARestart(t *testing.T) {
	lt, _ := setupCore(t, "")
	c := lt.c
	c.loadSetup(true)
	c.Key(Named(KeyF2))
	c.Key(Named(KeyF2))
	atScreen(t, c, "sys.setup:wifi")
	again, _ := setupCore(t, c.cfg.StateDir)
	again.c.settings.LocationOff = false
	again.c.loadSetup(false)
	atScreen(t, again.c, "sys.setup:wifi")
	if again.c.settings.LocationOff {
		t.Fatal("the defaults were applied again")
	}
	again.c.wifi, again.c.tel, again.c.cfg.AccountURL = nil, nil, ""
	again.c.refreshSystemTop()
	if got := again.c.setupOrder(); !slices.Equal(got, []string{setupLanguage, setupTime, setupPrivacy, setupKeys}) {
		t.Fatalf("steps without Wi-Fi, a modem and accounts: %v", got)
	}
	atScreen(t, again.c, "sys.setup:privacy")
	again.c.Key(Named(KeyEsc))
	atScreen(t, again.c, "sys.setup:time")
	again.c.setupFinish()
	third, _ := setupCore(t, c.cfg.StateDir)
	third.c.loadSetup(true)
	atScreen(t, third.c, "sys.idle")
}

// Only a new data partition, with the product asking and no script
// running, starts the wizard; a phone in use before it came never shows it.
func TestSetupOnlyOnANewPhone(t *testing.T) {
	for _, tc := range []struct {
		name          string
		fresh, script bool
		product       bool
		on            bool
		written       bool
	}{
		{"new phone", true, false, true, true, true},
		{"in use before", false, false, true, false, true},
		{"a script", true, true, true, false, false},
		{"the product does not ask", true, false, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lt, _ := setupCore(t, "")
			c := lt.c
			c.cfg.Setup, c.profile.Setup = !tc.script, tc.product
			c.loadSetup(tc.fresh)
			if c.setup.on != tc.on {
				t.Fatalf("on %v", c.setup.on)
			}
			_, err := os.Stat(c.setupPath())
			if (err == nil) != tc.written {
				t.Fatalf("setup.json written: %v", err)
			}
			if tc.written && !tc.on && !setupFileOf(t, c).Done {
				t.Fatal("not done")
			}
			if !tc.on && c.settings.LocationOff {
				t.Fatal("a new phone's defaults on a phone without the wizard")
			}
		})
	}
}

// While the state directory is read-only (the data partition mounted
// read-only, or on A/B not at all, when every phone looks new) the wizard
// neither begins nor comes back to its step, and writes nothing; a start
// that looks new keeps a new phone's defaults. The first start with the
// storage writable begins the wizard, or comes back to its step.
func TestSetupNotWhileTheStorageIsReadOnly(t *testing.T) {
	readOnly := func(state string) *Core {
		lt, _ := setupCore(t, state)
		lt.c.readOnly.Store(true)
		return lt.c
	}

	c := readOnly("")
	c.loadSetup(true)
	atScreen(t, c, "sys.idle")
	if c.setup.on {
		t.Fatal("the wizard began")
	}
	if _, err := os.Stat(c.setupPath()); err == nil {
		t.Fatal("setup.json written")
	}
	if !c.settings.LocationOff {
		t.Fatal("location is on on a start that looks new")
	}

	writable, _ := setupCore(t, c.cfg.StateDir)
	writable.c.loadSetup(true)
	atScreen(t, writable.c, "sys.setup:language")
	writable.c.Key(Named(KeyF2))
	writable.c.Key(Named(KeyF2))
	atScreen(t, writable.c, "sys.setup:wifi")

	ro := readOnly(c.cfg.StateDir)
	ro.loadSetup(false)
	atScreen(t, ro, "sys.idle")
	if ro.setup.on {
		t.Fatal("the wizard came back")
	}
	if f := setupFileOf(t, ro); f.Done || f.Step != setupWifi {
		t.Fatalf("setup.json %+v", f)
	}

	again, _ := setupCore(t, c.cfg.StateDir)
	again.c.loadSetup(false)
	atScreen(t, again.c, "sys.setup:wifi")
}

// Wi-Fi and the account open Settings at their pages; its last Back, and
// the end key there, come back to the wizard's step, which shows the
// network the phone joined.
func TestSetupOpensSettingsAndComesBack(t *testing.T) {
	lt, apps := setupCore(t, "")
	c := lt.c
	c.loadSetup(true)
	c.Key(Named(KeyF2))
	c.Key(Named(KeyF2))
	atScreen(t, c, "sys.setup:wifi")
	focusOn(t, c, "wifi-pick")
	c.Key(Named(KeyEnter))
	if c.fg != apps[appSettings] {
		t.Fatalf("in front: %v", c.fg)
	}
	c.setup.wifi = "Home"
	c.backOut()
	atScreen(t, c, "sys.setup:wifi")
	if c.fg != nil || c.sys.top().focus != "setup-next" {
		t.Fatalf("in front %v, focus %s", c.fg, c.sys.top().focus)
	}
	found := false
	for _, n := range c.sys.top().S.Body {
		found = found || n.Text == tr.T("Connected to %s", "Home")
	}
	if !found {
		t.Fatal("the network joined is not shown")
	}
	c.Key(Named(KeyEnter))
	c.Key(Named(KeyF2))
	atScreen(t, c, "sys.setup:account")
	focusOn(t, c, "acct-sign")
	c.Key(Named(KeyEnter))
	if c.fg != apps[appSettings] {
		t.Fatalf("in front: %v", c.fg)
	}
	c.GoHome()
	atScreen(t, c, "sys.setup:account")
}

// The selftest's setup step starts the wizard on a phone in use and, at
// the case's end, even after a restart, puts back what it changed and the
// setup.json it found.
func TestSetupSelftestStepPutsBack(t *testing.T) {
	lt, _ := setupCore(t, "")
	c := lt.c
	c.cfg.RunDir = t.TempDir()
	c.cfg.Setup = false
	c.settings.AutoSystemUpdate = true
	c.setup.file = setupFile{Done: true, At: 7}
	c.saveSetup()
	r := &Runner{C: c}
	if err := r.setupStep("start"); err != nil {
		t.Fatal(err)
	}
	if err := r.setupStep("start"); err == nil {
		t.Fatal("started twice")
	}
	atScreen(t, c, "sys.setup:language")
	c.Key(Named(KeyEnter))
	focusOn(t, c, "time-24")
	c.Key(Named(KeyEnter))
	again, _ := setupCore(t, c.cfg.StateDir)
	again.c.cfg.RunDir, again.c.cfg.Setup = c.cfg.RunDir, false
	again.c.settings = c.settings
	again.c.loadSetup(false)
	atScreen(t, again.c, "sys.setup:time")
	r = &Runner{C: again.c}
	r.setupEnd()
	s := again.c.settings
	if s.Clock12 || s.LocationOff || !s.AutoSystemUpdate || again.c.setup.on {
		t.Fatalf("not put back: %+v, on %v", s, again.c.setup.on)
	}
	atScreen(t, again.c, "sys.idle")
	if f := setupFileOf(t, again.c); !f.Done || f.At != 7 || f.Step != "" {
		t.Fatalf("setup.json %+v", f)
	}
	if _, err := os.Stat(r.setupKeptPath()); err == nil {
		t.Fatal("the kept settings are left behind")
	}
	r.setupEnd()
}

// "Skip the rest" asks once, then ends the wizard with the steps left
// skipped.
func TestSetupSkipTheRest(t *testing.T) {
	lt, _ := setupCore(t, "")
	c := lt.c
	c.loadSetup(true)
	c.Key(Named(KeyEnter))
	atScreen(t, c, "sys.setup:time")
	c.Key(Named(KeyTab))
	m, ok := overlayOf[*menuOverlay](c)
	if !ok {
		t.Fatal("no options menu")
	}
	for range len(m.visible()) {
		if m.visible()[m.sel].label == tr.T("Skip the rest of setup") {
			break
		}
		c.Key(Named(KeyDown))
	}
	c.Key(Named(KeyEnter))
	o, ok := overlayOf[*confirmOverlay](c)
	if !ok {
		t.Fatal("no confirmation")
	}
	c.overlayShown[o] = time.Now().Add(-overlayArmDelay)
	c.Key(Named(KeyEnter))
	if len(c.overlays) != 0 {
		t.Fatalf("overlays left: %T", c.overlays[0])
	}
	atScreen(t, c, "sys.idle")
	f := setupFileOf(t, c)
	if !f.Done || f.Steps[setupLanguage] != setupDone || f.Steps[setupTime] != setupSkipped || f.Steps[setupKeys] != setupSkipped {
		t.Fatalf("setup.json %+v", f)
	}
}

// The keys step names the phone's own keys: the 9-key pad's or the
// keyboard's, and touch where the phone has a touchscreen.
func TestSetupKeysFollowTheKeypad(t *testing.T) {
	lt, _ := setupCore(t, "")
	c := lt.c
	firsts := func() []string {
		var out []string
		for _, l := range c.setupKeyLines() {
			out = append(out, l[0])
		}
		return out
	}
	c.ime = &imeClient{keypad: ime.T9Pad}
	if got := firsts(); !slices.Contains(got, tr.T("Left softkey")) || slices.Contains(got, "Tab") || slices.Contains(got, tr.T("Tap")) {
		t.Fatalf("9-key pad: %q", got)
	}
	c.ime = &imeClient{keypad: ime.QWERTY}
	c.cfg.SKU.Touch = true
	if got := firsts(); !slices.Contains(got, "Tab") || !slices.Contains(got, tr.T("Tap")) {
		t.Fatalf("keyboard and touch: %q", got)
	}
}
