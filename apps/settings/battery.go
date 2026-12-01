package main

import (
	"fmt"
	"strings"

	"github.com/kario-os/kario/sdk"
	"github.com/kario-os/kario/ui"
)

// The Battery page: the charge, the battery saver (shell/saver.go), the
// CPU each app used over the last day, background first (the Shell counts
// it: shell/cpustats.go), and what the apps' own connections woke the
// phone for (shell/keepalive.go).

// longScreenOff: screen timeouts from this many seconds on are said to
// cost battery.
const longScreenOff = 600

type batteryInfo struct {
	Level     int  `json:"level"`
	Charging  bool `json:"charging"`
	Simulated bool `json:"simulated"`
}

// saverInfo is settings.get's "saver"; AtChoices is empty from a Shell
// without the battery saver.
type saverInfo struct {
	Saver struct {
		On        bool  `json:"on"`
		InForce   bool  `json:"in_force"`
		At        int   `json:"at"`
		AtChoices []int `json:"at_choices"`
		OffAt     int   `json:"off_at"`
		ScreenOff int   `json:"timeout"`
	} `json:"saver"`
}

func (p *app) batterySummary() string {
	switch {
	case p.s.Battery.Charging:
		return tr.T("%d%% · charging", p.s.Battery.Level)
	case p.s.Saver.InForce:
		return tr.T("%d%% · battery saver", p.s.Battery.Level)
	}
	return fmt.Sprintf("%d%%", p.s.Battery.Level)
}

// saverRows are the battery saver's switch and the levels it may turn on
// by itself at.
func (p *app) saverRows() []ui.Node {
	v := p.s.Saver
	if len(v.AtChoices) == 0 {
		return nil
	}
	sub := tr.T("Less motion, a lower refresh rate, background jobs and background location held back, the screen off after %d s", v.ScreenOff)
	switch {
	case v.InForce:
		sub = tr.T("On: less motion, a lower refresh rate, background jobs and background location held back, the screen off after %d s", v.ScreenOff)
	case v.On:
		sub = tr.T("On, waiting while external power is in")
	}
	rows := []ui.Node{sdk.Section(tr.T("Battery saver")),
		{Kind: ui.KindItem, ID: ui.SettingBatterySaver, Title: tr.T("Battery saver"), Subtitle: sub, Role: ui.RoleSwitch, Checked: v.On,
			Trailing: onOff(v.On), Actions: []ui.Action{{ID: "toggle", Label: tr.T("Switch"), Primary: true}}}}
	for _, at := range append([]int{0}, v.AtChoices...) {
		title := tr.T("Turn on by itself at %d%%", at)
		if at == 0 {
			title = tr.T("Never turn on by itself")
		}
		n := ui.Node{Kind: ui.KindItem, ID: fmt.Sprint("saverat:", at), Title: title, Actions: []ui.Action{{ID: "choose", Label: tr.T("Choose"), Primary: true}}}
		if at == v.At {
			n.Badge = tr.T("Current")
		}
		rows = append(rows, n)
	}
	return append(rows, sdk.Styled(ui.StyleDim, tr.T("While it is on, the status bar's battery changes colour. It waits while external power is in, and turns off by itself once charging reaches %d%%. Your own settings stay as they are and are back when it ends", v.OffAt)))
}

func (p *app) batteryItem() ui.Node {
	return ui.Node{Kind: ui.KindItem, ID: "battery", Title: tr.T("Battery"), Subtitle: p.batterySummary(), Actions: []ui.Action{sdk.Open(tr.T("Open"))}}
}

// cpuLabel is a CPU time for people: seconds, minutes, hours.
func cpuLabel(ms int64) string {
	s := ms / 1000
	switch {
	case s < 1:
		return tr.T("under 1 s")
	case s < 60:
		return tr.T("%d s", s)
	case s < 3600:
		return tr.T("%d min %d s", s/60, s%60)
	}
	return tr.T("%d h %d min", s/3600, s%3600/60)
}

func (p *app) batteryScreen() ui.Screen {
	s := ui.Screen{ID: "battery", Title: tr.T("Battery"), Actions: []ui.Action{{ID: "refresh", Label: tr.T("Refresh"), Key: "r"}}}
	s.Body = append(s.Body, ui.Node{Kind: ui.KindText, Style: ui.StyleTitle, Text: p.batterySummary()})
	if p.s.Battery.Simulated {
		s.Body = append(s.Body, sdk.Styled(ui.StyleDim, tr.T("This machine has no battery: the level is simulated")))
	}
	if t := screenOff(p.s.Settings.ScreenOff); t >= longScreenOff {
		s.Body = append(s.Body, sdk.Styled(ui.StyleDim, tr.T("The screen goes off only after %s without a key, and it draws the most: a shorter time in Keypad lock lasts longer", lockLabel(t))))
	}
	if d := p.s.Developer; d.StayAwakeHolds || d.USBAwakeHolds {
		s.Body = append(s.Body, sdk.Styled(ui.StyleDim, tr.T("A developer option keeps the phone awake now, which uses more battery")))
	}
	s.Body = append(s.Body, p.saverRows()...)
	s.Body = append(s.Body, ui.Node{Kind: ui.KindSection, Text: tr.T("CPU by app, last 24 hours")})
	cpu, keep := 0, []ui.EnergyEntry{}
	for _, e := range p.s.Energy {
		if e.Keepalive != nil {
			keep = append(keep, e)
		}
		if e.Keepalive != nil && e.BackgroundMS+e.ForegroundMS < 100 {
			continue
		}
		cpu++
		s.Body = append(s.Body, ui.Node{Kind: ui.KindItem, ID: "e:" + e.App, Title: e.Name, Trailing: cpuLabel(e.BackgroundMS),
			Subtitle: tr.T("Background %s · foreground %s", cpuLabel(e.BackgroundMS), cpuLabel(e.ForegroundMS))})
	}
	if cpu == 0 {
		s.Body = append(s.Body, sdk.Styled(ui.StyleDim, tr.T("No app has used the CPU yet")))
	}
	s.Body = append(s.Body, sdk.Styled(ui.StyleDim, tr.T("Counted every 30 seconds. An app that is not in a call and not playing sound but uses more than 5 percent of a core in the background over 10 minutes gets a notification, and you can stop it from there")))
	if len(keep) > 0 {
		s.Body = append(s.Body, ui.Node{Kind: ui.KindSection, Text: tr.T("Own connections, last 24 hours")})
		for _, e := range keep {
			k := e.Keepalive
			s.Body = append(s.Body, ui.Node{Kind: ui.KindItem, ID: "k:" + e.App, Title: e.Name, Trailing: tr.T("about %.1f mAh", k.MAh),
				Subtitle: tr.T("Woke the phone %d times · %d heartbeats rode other wakes · woken %d times for data", k.Own, k.Shared, k.Data)})
		}
		s.Body = append(s.Body, sdk.Styled(ui.StyleDim, tr.T("These apps keep a connection of their own while frozen. Their heartbeats go out when the phone wakes anyway; it wakes for an app alone at most 6 times an hour. The charge is an estimate of those wakes")))
	}
	return s
}

func (p *app) batteryAction(e sdk.ActionEvent) bool {
	switch {
	case onMenu(e.Screen) && e.Node == "battery":
		p.push(p.batteryScreen())
	case e.Screen == "battery" && e.Action == "toggle" && e.Node == ui.SettingBatterySaver:
		p.s.Saver.On = !p.s.Saver.On
		p.set(ui.SettingBatterySaver, map[bool]float64{true: 1, false: 0}[p.s.Saver.On])
	case e.Screen == "battery" && e.Action == "choose" && strings.HasPrefix(e.Node, "saverat:"):
		var at int
		fmt.Sscanf(e.Node, "saverat:%d", &at)
		p.s.Saver.At = at
		p.set(ui.SettingBatterySaverAt, float64(at))
	case e.Screen == "battery" && e.Action == "refresh":
		p.a.Go(ui.CapSettingsGet, nil, &p.s, func(err error) {
			if err != nil {
				p.a.Toast(sdk.Reason(err))
			}
			p.refresh()
		})
	default:
		return false
	}
	return true
}
