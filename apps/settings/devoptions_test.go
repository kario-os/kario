package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/kario-os/kario/i18n"
	"github.com/kario-os/kario/sdk"
	"github.com/kario-os/kario/ui"
)

// Developer options is listed under Developer mode only while that is on;
// its page has both switches as the system reports them, and says what
// holds now and why the computer's hold let go.
func TestDevOptionsRowAndPage(t *testing.T) {
	defer i18n.SetLang("en")
	i18n.SetLang("en")
	var p app
	more := groupPrefix + "more"
	listed := func() bool {
		s, _ := p.groupScreen(more)
		for _, n := range s.Body {
			if n.ID == "devoptions" {
				return true
			}
		}
		return false
	}
	if _, ok := p.row("devoptions"); ok || listed() {
		t.Fatal("Developer options listed with developer mode off")
	}
	if err := json.Unmarshal([]byte(`{"settings": {"developer_mode": true}, "developer": {"stay_awake": false, "usb_awake": true, "usb_awake_holds": true, "usb_awake_below": 15}}`), &p.s); err != nil {
		t.Fatal(err)
	}
	if !listed() || groupOf("devoptions") != more {
		t.Fatal("Developer options not listed in developer mode")
	}
	if n, _ := p.row("devoptions"); n.Subtitle != "Keeps the phone awake: uses more battery" {
		t.Errorf("the row: %+v", n)
	}
	s := p.devOptionsScreen()
	stay, usb := node(s, ui.SettingStayAwake), node(s, ui.SettingUSBAwake)
	if stay.Role != ui.RoleSwitch || stay.Checked || usb.Role != ui.RoleSwitch || !usb.Checked {
		t.Fatalf("the switches: %+v %+v", stay, usb)
	}
	if usb.Subtitle != "On now: the trusted computer keeps the phone awake" {
		t.Errorf("holding: %q", usb.Subtitle)
	}
	p.s.Developer.USBAwakeHolds, p.s.Developer.USBAwakeLow = false, true
	if usb := node(p.devOptionsScreen(), ui.SettingUSBAwake); usb.Subtitle != "Not now: the battery is below 15%" {
		t.Errorf("let go on a low battery: %q", usb.Subtitle)
	}
	p.s.Developer.USBAwake = false
	if usb := node(p.devOptionsScreen(), ui.SettingUSBAwake); !strings.Contains(usb.Subtitle, "below 15%") || strings.HasPrefix(usb.Subtitle, "Not now") {
		t.Errorf("off: %q", usb.Subtitle)
	}
	if n, _ := p.row("devoptions"); n.Subtitle != "Nothing keeps the phone awake" {
		t.Errorf("the row with both off: %q", n.Subtitle)
	}
}

// The switches send 1 and 0 as pressed, kept at once.
func TestDevOptionsToggle(t *testing.T) {
	p, _, reqs := fakeShell(t)
	ready := make(chan struct{})
	p.a.Post(func() {
		p.s.Settings.DeveloperMode = true
		close(ready)
	})
	<-ready
	for _, key := range []string{ui.SettingStayAwake, ui.SettingUSBAwake} {
		for _, want := range []float64{1, 0} {
			p.a.Post(func() {
				p.action(sdk.ActionEvent{Screen: "devoptions", Node: key, Action: "toggle"})
			})
		wait:
			for {
				select {
				case m := <-reqs:
					if m.Cap != ui.CapSettingsSet {
						continue
					}
					var args ui.SettingArgs
					if err := json.Unmarshal(m.Args, &args); err != nil || args.Key != key || args.Value != want {
						t.Fatalf("sent %s, want %s %v", m.Args, key, want)
					}
					p.a.Post(func() { p.sets = nil })
					break wait
				case <-time.After(3 * time.Second):
					t.Fatalf("nothing sent for %s %v", key, want)
				}
			}
		}
	}
}

// Keypad lock offers the screen off after 10 and 30 minutes, which say
// they cost battery, as the Battery page does while one is chosen.
func TestLongScreenOffCostsBattery(t *testing.T) {
	defer i18n.SetLang("en")
	i18n.SetLang("en")
	var p app
	p.s.ScreenOffChoices = []int{15, 30, 60, 120, 300, 600, 1800}
	s := p.lockScreen()
	for _, ch := range []string{"screen:600", "screen:1800"} {
		if n := node(s, ch); n.ID == "" || !strings.Contains(n.Subtitle, "more battery") {
			t.Errorf("%s: %+v", ch, n)
		}
	}
	if n := node(s, "screen:300"); n.Subtitle != "" || n.Title != "5 min" {
		t.Errorf("5 minutes: %+v", n)
	}
	if n := node(s, "screen:1800"); n.Title != "30 min" {
		t.Errorf("30 minutes: %q", n.Title)
	}
	hint := func() bool {
		for _, n := range p.batteryScreen().Body {
			if strings.HasPrefix(n.Text, "The screen goes off only after") {
				return true
			}
		}
		return false
	}
	if hint() {
		t.Error("the Battery page warns with the default timeout")
	}
	p.s.Settings.ScreenOff = 1800
	if !hint() {
		t.Error("no word on the Battery page with 30 minutes")
	}
}
