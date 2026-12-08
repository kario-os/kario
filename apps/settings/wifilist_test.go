package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/kario-os/kario/ui"
)

// Each network on the Wi-Fi page has its signal as the row's icon, the
// status bar's fan with a lock for a secured network (report 017 §9.5),
// not a block of trailing text.
func TestWifiRowsHaveTheFan(t *testing.T) {
	p := &app{wifi: ui.WifiState{Backend: "iwd", Enabled: true, Networks: []ui.WifiNet{
		{SSID: "Home", Security: "psk", Signal: 3, Connected: true},
		{SSID: "Cafe", Security: "open", Signal: 1},
		{SSID: "Office", Security: "8021x", Signal: 0},
	}}}
	want := map[string]ui.WifiIcon{"net:Home": {Bars: 3, Secured: true}, "net:Cafe": {Bars: 1}, "net:Office": {Bars: 0, Secured: true}}
	for _, n := range p.wifiScreen().Body {
		w, ok := want[n.ID]
		if !ok {
			continue
		}
		delete(want, n.ID)
		if n.Wifi == nil || *n.Wifi != w || n.Trailing != "" {
			t.Errorf("%s: wifi %+v, trailing %q; want %+v and no trailing text", n.ID, n.Wifi, n.Trailing, w)
		}
	}
	if len(want) > 0 {
		t.Fatalf("rows missing: %v", want)
	}
}

// The setup wizard's network ("wifi:<ssid>") opens the Wi-Fi page joining
// it as its row's Connect does: one that needs a password asks for it.
func TestWifiLinkJoins(t *testing.T) {
	f := newShownFirst(t)
	f.do(func() { f.p.show("wifi:Cafe 2G") })
	join := f.req(ui.CapWifiConnect)
	var args ui.WifiArgs
	if err := json.Unmarshal(join.Args, &args); err != nil || args.SSID != "Cafe 2G" || args.Passphrase != "" {
		t.Fatalf("joined %s (%v)", join.Args, err)
	}
	f.answer(join, nil, "iwd: "+ui.ErrNeedPassphrase)
	end := time.After(2 * time.Second)
	var seen []string
	for {
		select {
		case s := <-f.pages:
			seen = append(seen, s.ID)
			if s.ID == "wifipass:Cafe 2G" {
				for _, id := range seen {
					if id == "wifi" {
						return
					}
				}
				t.Fatalf("the password page without the Wi-Fi page under it: %v", seen)
			}
		case <-end:
			t.Fatalf("no password page; pages %v", seen)
		}
	}
}
