package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/kario-os/kario/i18n"
	"github.com/kario-os/kario/sdk"
	"github.com/kario-os/kario/ui"
)

// Settings › Battery › Battery saver: the switch and the levels as the
// Shell reports them, what it does now, nothing from a Shell without it;
// the switch and a level go to settings.set.
func TestBatterySaverRows(t *testing.T) {
	defer i18n.SetLang("en")
	i18n.SetLang("en")
	var p app
	if s := p.batteryScreen(); node(s, ui.SettingBatterySaver).ID != "" {
		t.Fatal("a battery saver from a Shell without it")
	}
	raw := `{"battery": {"level": 12}, "saver": {"on": true, "in_force": true, "at": 15, "at_choices": [5, 10, 15, 20, 30], "off_at": 90, "timeout": 15}}`
	if err := json.Unmarshal([]byte(raw), &p.s); err != nil {
		t.Fatal(err)
	}
	s := p.batteryScreen()
	sw := node(s, ui.SettingBatterySaver)
	if sw.Role != ui.RoleSwitch || !sw.Checked || sw.Subtitle != "On: less motion, a lower refresh rate, background jobs and background location held back, the screen off after 15 s" {
		t.Fatalf("the switch: %+v", sw)
	}
	if n := node(s, "saverat:15"); n.Badge != "Current" || n.Title != "Turn on by itself at 15%" {
		t.Errorf("the level: %+v", n)
	}
	if n := node(s, "saverat:0"); n.Title != "Never turn on by itself" || n.Badge != "" {
		t.Errorf("never: %+v", n)
	}
	if got := p.batterySummary(); got != "12% · battery saver" {
		t.Errorf("the summary: %q", got)
	}
	p.s.Saver.InForce = false
	if sw := node(p.batteryScreen(), ui.SettingBatterySaver); sw.Subtitle != "On, waiting while external power is in" {
		t.Errorf("on external power: %q", sw.Subtitle)
	}

	f, _, reqs := fakeShell(t)
	for _, step := range []struct {
		ev   sdk.ActionEvent
		want ui.SettingArgs
	}{
		{sdk.ActionEvent{Screen: "battery", Node: ui.SettingBatterySaver, Action: "toggle"}, ui.SettingArgs{Key: ui.SettingBatterySaver, Value: 1}},
		{sdk.ActionEvent{Screen: "battery", Node: "saverat:20", Action: "choose"}, ui.SettingArgs{Key: ui.SettingBatterySaverAt, Value: 20}},
		{sdk.ActionEvent{Screen: "battery", Node: "saverat:0", Action: "choose"}, ui.SettingArgs{Key: ui.SettingBatterySaverAt, Value: 0}},
	} {
		f.a.Post(func() { f.action(step.ev) })
	wait:
		for {
			select {
			case m := <-reqs:
				if m.Cap != ui.CapSettingsSet {
					continue
				}
				var args ui.SettingArgs
				if err := json.Unmarshal(m.Args, &args); err != nil || args.Key != step.want.Key || args.Value != step.want.Value {
					t.Fatalf("%s: sent %s, want %+v", step.ev.Node, m.Args, step.want)
				}
				f.a.Post(func() { f.sets = nil })
				break wait
			case <-time.After(3 * time.Second):
				t.Fatalf("%s: nothing sent", step.ev.Node)
			}
		}
	}
}

// Settings › Battery lists the apps' own connections with their wakes and
// charge; one with no CPU to speak of is not in the CPU list.
func TestBatteryOwnConnections(t *testing.T) {
	p := &app{}
	p.s.Energy = []ui.EnergyEntry{
		{App: "com.phone.calc", Name: "Calculator", BackgroundMS: 40000},
		{App: "org.example.chat", Name: "Chat", Keepalive: &ui.KeepaliveUse{Own: 3, Shared: 40, Data: 2, MAh: 2.3}},
	}
	s := p.batteryScreen()
	if node(s, "e:org.example.chat").ID != "" || node(s, "e:com.phone.calc").ID == "" {
		t.Fatalf("the CPU list: %+v", s.Body)
	}
	k := node(s, "k:org.example.chat")
	if k.Trailing != tr.T("about %.1f mAh", 2.3) || k.Subtitle != tr.T("Woke the phone %d times · %d heartbeats rode other wakes · woken %d times for data", 3, 40, 2) {
		t.Fatalf("the own connection: %+v", k)
	}

	p.s.Energy = p.s.Energy[:1]
	if s := p.batteryScreen(); node(s, "k:org.example.chat").ID != "" {
		t.Fatal("an own connection without any app having one")
	}
}
