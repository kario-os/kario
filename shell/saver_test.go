package shell

import (
	"log"
	"strings"
	"testing"
	"time"

	"github.com/kario-os/kario/push"
	"github.com/kario-os/kario/ui"
)

// saverCore is a Shell on a test's battery, half full, its log in the
// returned buffer.
func saverCore(t *testing.T) (*Core, *syncBuffer) {
	t.Helper()
	c := snapCore(t)
	logged := &syncBuffer{}
	c.log = log.New(logged, "", 0)
	c.SetPower(Power{Level: 50, Plug: true})
	return c, logged
}

// saverParts are the parts of the battery saver that do not show it in
// force as want says.
func saverParts(c *Core, want bool) []string {
	var wrong []string
	check := func(name string, on bool) {
		if on != want {
			wrong = append(wrong, name)
		}
	}
	check("saverOn", c.saverOn())
	check("motion", c.motion() == motionReduced)
	check("screen timeout", c.screenTimeout() == saverScreenOff*time.Second)
	check("status bar", c.frameStatus().Saver)
	check("text status bar", strings.Contains(c.statusMarks(0), saverMark))
	check("settings.get", c.settingsGet()["saver"].(map[string]any)["in_force"] == true)
	return wrong
}

// Manual: on, every part follows it, none of the user's settings is
// written; on external power it is on but not in force; charging from
// below 90% to 90% turns it off. Before, there was no battery saver.
func TestBatterySaverManual(t *testing.T) {
	c, logged := saverCore(t)
	mustSet(t, c, ui.SettingScreenOff, 60)
	before := c.settings
	if wrong := saverParts(c, false); len(wrong) > 0 {
		t.Fatalf("in force before it was turned on: %v", wrong)
	}
	mustSet(t, c, ui.SettingBatterySaver, 1)
	if wrong := saverParts(c, true); len(wrong) > 0 {
		t.Fatalf("on, these do not follow it: %v", wrong)
	}
	c.SetPower(Power{Level: 50, Charging: true, Plug: true})
	if wrong := saverParts(c, false); len(wrong) > 0 || !c.settings.BatterySaver {
		t.Fatalf("on external power, in force: %v (on: %v)", wrong, c.settings.BatterySaver)
	}
	c.SetPower(Power{Level: 50, Plug: true})
	if wrong := saverParts(c, true); len(wrong) > 0 {
		t.Fatalf("unplugged, not back: %v", wrong)
	}
	_ = c.settingsSet(ui.SettingMotion, 2)
	if m := c.motion(); m != motionOff {
		t.Errorf("motion off is reduced: %q", m)
	}
	_ = c.settingsSet(ui.SettingMotion, 0)
	mustSet(t, c, ui.SettingScreenOff, 15)
	if d := c.screenTimeout(); d != 15*time.Second {
		t.Errorf("a timeout under the saver's: %v", d)
	}
	mustSet(t, c, ui.SettingScreenOff, 60)

	c.SetPower(Power{Level: 89, Charging: true, Plug: true})
	c.SetPower(Power{Level: 90, Charging: true, Plug: true})
	if c.settings.BatterySaver {
		t.Fatal("still on, charged to 90%")
	}
	c.SetPower(Power{Level: 90, Plug: true})
	if wrong := saverParts(c, false); len(wrong) > 0 {
		t.Fatalf("off, these did not come back: %v", wrong)
	}
	if after := c.settings; after.ScreenOff != before.ScreenOff || after.Motion != before.Motion || after.RefreshRate != before.RefreshRate {
		t.Errorf("the user's settings changed: %+v, before %+v", after, before)
	}
	// Turned on while charging at 95%, it stays on: the level did not
	// rise to 90% while it was.
	c.SetPower(Power{Level: 95, Charging: true, Plug: true})
	mustSet(t, c, ui.SettingBatterySaver, 1)
	c.SetPower(Power{Level: 96, Charging: true, Plug: true})
	if !c.settings.BatterySaver {
		t.Error("turned on at 95% while charging, it went off")
	}
	c.SetPower(Power{Level: 96, Plug: true})
	mustSet(t, c, ui.SettingBatterySaver, 0)
	for _, line := range []string{"battery saver: on (the user)", "battery saver: in force", "battery saver: not in force (external power)",
		"battery saver: off (charged to 90%)", "battery saver: not in force (off)"} {
		if !strings.Contains(logged.String(), line+"\n") {
			t.Errorf("no %q in the log:\n%s", line, logged.String())
		}
	}
}

// Automatic: on at the level set (15% by default), once a discharge:
// turned off below it, it stays off until the phone is charged, a Shell
// started again included; 0 never.
func TestBatterySaverTurnsOnByItself(t *testing.T) {
	c, logged := saverCore(t)
	if c.settings.BatterySaverAt != 15 {
		t.Fatalf("the default level: %d", c.settings.BatterySaverAt)
	}
	c.SetPower(Power{Level: 16})
	if c.saverOn() {
		t.Fatal("on at 16%")
	}
	c.SetPower(Power{Level: 15})
	if !c.saverOn() || !c.settings.BatterySaver {
		t.Fatal("not on at 15%")
	}
	if c.toast == nil || c.toast.body != tr.T("Battery saver on: battery at %d%%", 15) {
		t.Errorf("the toast: %+v", c.toast)
	}
	if !strings.Contains(logged.String(), "battery saver: on by itself (battery at 15%, set to turn on at 15%)\n") {
		t.Errorf("the log:\n%s", logged.String())
	}
	mustSet(t, c, ui.SettingBatterySaver, 0)
	c.SetPower(Power{Level: 14})
	if c.saverOn() {
		t.Fatal("turned off at 15%, on again at 14%")
	}
	c.settings = defaultSettings()
	c.loadSettings()
	c.SetPower(Power{Level: 13})
	if c.saverOn() {
		t.Fatal("on again after a restart")
	}
	c.SetPower(Power{Level: 13, Charging: true})
	c.SetPower(Power{Level: 13})
	if !c.saverOn() {
		t.Fatal("charged, unplugged at 13%, not on")
	}

	if err := c.settingsSet(ui.SettingBatterySaverAt, 7); err == nil {
		t.Error("7% taken")
	}
	if err := c.settingsSet(ui.SettingBatterySaverAt, 10.5); err == nil {
		t.Error("10.5% taken")
	}
	mustSet(t, c, ui.SettingBatterySaverAt, 0)
	mustSet(t, c, ui.SettingBatterySaver, 0)
	c.SetPower(Power{Level: 5, Charging: true})
	c.SetPower(Power{Level: 5})
	if c.saverOn() {
		t.Fatal("on by itself, set to never")
	}
	mustSet(t, c, ui.SettingBatterySaverAt, 30)
	if !c.saverOn() {
		t.Fatal("set to 30% at 5%, not on")
	}
	if v := c.settingsGet()["saver"].(map[string]any); v["at"] != 30 || v["on"] != true {
		t.Errorf("settings.get: %v", v)
	}
}

// Jobs: an app's job out of the front and the contacts sync wait, and
// their deadlines wake nothing; the family check runs; the app in front
// gets its own. Leaving the saver runs what waited.
func TestBatterySaverDefersJobs(t *testing.T) {
	c, _ := saverCore(t)
	now := c.now()
	c.jobs = []*job{
		{App: "com.example.mail", ID: "sync", Every: 15, Next: now.Add(-time.Hour)},
		{App: "com.example.news", ID: "fetch", Every: 15, Next: now.Add(-time.Hour)},
		{App: systemJob, ID: accountJob, Every: 60, Next: now.Add(-2 * time.Hour)},
		{App: systemJob, ID: familyJob, Every: 60, Next: now.Add(-2 * time.Hour)},
	}
	mustSet(t, c, ui.SettingBatterySaver, 1)
	c.fg = &App{M: &Manifest{ID: "com.example.news"}}
	c.runJobs()
	c.fg = nil
	for _, j := range []struct {
		app, id string
		runs    int
	}{{"com.example.mail", "sync", 0}, {"com.example.news", "fetch", 1}, {systemJob, accountJob, 0}, {systemJob, familyJob, 1}} {
		if runs, _ := c.JobRuns(j.app, j.id); runs != j.runs {
			t.Errorf("%s %s: %d runs, want %d", j.app, j.id, runs, j.runs)
		}
	}
	if why := c.JobHeld("com.example.mail", "sync"); why != "battery saver" {
		t.Errorf("held for %q", why)
	}
	if wake := c.nextWake(now); !wake.After(now.Add(time.Minute)) {
		t.Fatalf("the phone wakes at %v for jobs the saver holds", wake)
	}
	mustSet(t, c, ui.SettingBatterySaver, 0)
	c.runJobs()
	for _, j := range [][2]string{{"com.example.mail", "sync"}, {systemJob, accountJob}} {
		if runs, _ := c.JobRuns(j[0], j[1]); runs != 1 {
			t.Errorf("%s %s after the saver: %d runs", j[0], j[1], runs)
		}
	}
}

// An app's own connection: the system wakes for its heartbeat at twice
// its interval, half as many times an hour; the app in front keeps its
// own.
func TestBatterySaverKeepalive(t *testing.T) {
	c, _ := saverCore(t)
	chat := &App{M: &Manifest{ID: "com.example.chat"}, running: true, ready: true, out: make(chan outbound, 8)}
	c.apps = append(c.apps, chat)
	now := c.now()
	k := &keepConn{beat: push.Beat{Every: 10 * time.Minute, Last: now}}
	c.keep.conns = map[string]*keepConn{chat.M.ID: k}
	if got := c.keepaliveNextWake(); !got.Equal(now.Add(10 * time.Minute)) {
		t.Fatalf("without the saver: %v", got.Sub(now))
	}
	mustSet(t, c, ui.SettingBatterySaver, 1)
	if got := c.keepaliveNextWake(); !got.Equal(now.Add(20 * time.Minute)) {
		t.Fatalf("with the saver: %v", got.Sub(now))
	}
	if left := c.ownBudget(chat.M.ID).Left(now); left != 3 {
		t.Fatalf("with the saver: %d wakes an hour", left)
	}
	k.beat.Last = now.Add(-15 * time.Minute)
	c.keepaliveTick()
	if !k.beat.Last.Equal(now.Add(-15 * time.Minute)) {
		t.Fatal("woke for a heartbeat 15 minutes on, every 10 minutes, with the saver")
	}
	c.fg = chat
	c.keepaliveTick()
	c.fg = nil
	if k.beat.Last.Before(now) {
		t.Fatal("the app in front did not get its heartbeat")
	}
	mustSet(t, c, ui.SettingBatterySaver, 0)
	if left := c.ownBudget(chat.M.ID).Left(now); left != 6 {
		t.Fatalf("after the saver: %d wakes an hour", left)
	}
}

// Location: an app allowed it all the time gets none out of the
// foreground, and says why; its watch pauses and it may freeze. Leaving
// the saver wakes it, and the watch goes on. The app in front still has
// it; one never allowed it all the time hears the usual reason.
func TestBatterySaverLocation(t *testing.T) {
	maps, fg, other := locApp("com.example.maps"), locApp("com.example.fg"), locApp("com.example.other")
	maps.M.Permissions = append(maps.M.Permissions, ui.PermLocationBackground)
	maps.M.Background = []string{"location"}
	lt := newLocTest(t, maps, fg, other)
	c := lt.c
	lt.grant(maps, "granted")
	c.broker.perms[maps.M.ID][ui.PermLocationBackground] = "granted"
	lt.grant(other, "granted")
	c.setForeground(maps)
	lt.req(maps, ui.CapLocationWatch, nil)
	lt.reply(maps)
	lt.pump("the receiver on", lt.gnss.on.Load)
	c.setForeground(fg)
	w := c.loc.watches[maps]
	if !c.locActive(w) || !c.runsInBackground(maps) {
		t.Fatal("not watching in the background before the saver")
	}
	if err := c.setSaver(ui.SettingBatterySaver, 1); err != nil || !c.saverOn() {
		t.Fatalf("on: %v", err)
	}
	if c.locActive(w) || c.runsInBackground(maps) {
		t.Fatal("watching in the background with the saver")
	}
	lt.req(maps, ui.CapLocationGet, nil)
	if r := lt.reply(maps); r.Err != ui.ErrLocationSaver {
		t.Fatalf("a get in the background: %+v", r)
	}
	if err := c.locRefused(other, ui.CapLocationGet, other.M.ID); err == nil || err.Error() != ui.ErrLocationBackground {
		t.Fatalf("never allowed all the time: %v", err)
	}
	maps.frozen = true
	if err := c.setSaver(ui.SettingBatterySaver, 0); err != nil {
		t.Fatal(err)
	}
	if maps.frozen || !c.locActive(w) || !c.runsInBackground(maps) {
		t.Fatalf("after the saver: frozen %v, watching %v", maps.frozen, c.locActive(w))
	}
	_ = c.setSaver(ui.SettingBatterySaver, 1)
	c.setForeground(maps)
	if err := c.locCheck(maps, maps.M.ID); err != nil {
		t.Fatalf("in front, with the saver: %v", err)
	}
}
