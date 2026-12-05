package main

import (
	"github.com/kario-os/kario/sdk"
	"github.com/kario-os/kario/ui"
)

// Settings › More settings › Developer options (28-battery.md §4.1),
// listed while developer mode is on: what keeps the phone awake for the
// developer, both off by default; the system turns them off with
// developer mode. Below them, the problem reports (reports.go).

type devInfo struct {
	Developer struct {
		StayAwake      bool `json:"stay_awake"`
		USBAwake       bool `json:"usb_awake"`
		StayAwakeHolds bool `json:"stay_awake_holds"`
		USBAwakeHolds  bool `json:"usb_awake_holds"`
		USBAwakeLow    bool `json:"usb_awake_low"`
		USBAwakeBelow  int  `json:"usb_awake_below"`
	} `json:"developer"`
}

func (p *app) devOptionsItem() ui.Node {
	d := p.s.Developer
	sub := tr.T("Nothing keeps the phone awake")
	if d.StayAwake || d.USBAwake {
		sub = tr.T("Keeps the phone awake: uses more battery")
	}
	return ui.Node{Kind: ui.KindItem, ID: "devoptions", Title: tr.T("Developer options"), Subtitle: sub, Actions: []ui.Action{sdk.Open(tr.T("Open"))}}
}

func (p *app) devOptionsScreen() ui.Screen {
	d := p.s.Developer
	toggle := func(id, title, sub string, on bool) ui.Node {
		return ui.Node{Kind: ui.KindItem, ID: id, Title: title, Subtitle: sub, Role: ui.RoleSwitch, Checked: on,
			Trailing: onOff(on), Actions: []ui.Action{{ID: "toggle", Label: tr.T("Switch"), Primary: true}}}
	}
	stay := tr.T("The screen stays on while a charger or a computer powers the phone; the power key still turns it off")
	if d.StayAwakeHolds {
		stay = tr.T("On now: external power is in")
	}
	usb := tr.T("No sleep while a computer you trusted is on the cable, so SSH and file transfers go on with the screen off; ends when the cable comes out or the battery is below %d%%", d.USBAwakeBelow)
	switch {
	case d.USBAwake && d.USBAwakeLow:
		usb = tr.T("Not now: the battery is below %d%%", d.USBAwakeBelow)
	case d.USBAwakeHolds:
		usb = tr.T("On now: the trusted computer keeps the phone awake")
	}
	return ui.Screen{ID: "devoptions", Title: tr.T("Developer options"), Body: []ui.Node{
		toggle(ui.SettingStayAwake, tr.T("Stay awake while charging"), stay, d.StayAwake),
		toggle(ui.SettingUSBAwake, tr.T("Keep awake for a trusted computer"), usb, d.USBAwake),
		sdk.Styled(ui.StyleDim, tr.T("Both use more battery and show in the status bar while they hold. Turning developer mode off turns them off")),
		p.reportsItem(),
	}}
}

// devOptionsAction handles the Developer options page; false for the rest.
func (p *app) devOptionsAction(e sdk.ActionEvent) bool {
	d := &p.s.Developer
	switch {
	case onMenu(e.Screen) && e.Node == "devoptions":
		p.push(p.devOptionsScreen())
	case e.Screen == "devoptions" && e.Action == "toggle" && (e.Node == ui.SettingStayAwake || e.Node == ui.SettingUSBAwake):
		// Kept at once, as the other switches are.
		flag := map[string]*bool{ui.SettingStayAwake: &d.StayAwake, ui.SettingUSBAwake: &d.USBAwake}[e.Node]
		*flag = !*flag
		p.set(e.Node, map[bool]float64{true: 1, false: 0}[*flag])
	default:
		return false
	}
	return true
}
