package shell

import (
	"testing"
	"time"

	"github.com/kario-os/kario/ui"
)

// The apps hear of the network as their fetch needs it (netmove.go): on a
// phone whose radios carry their traffic, a move tells every app that runs
// (moved), the first look none; mobile data blocked for one is offline for
// it alone, none for all; a frozen app hears nothing and, thawed, what it
// missed; an app that starts offline is told at once, online not at all.
// Where the radios are simulated, none is not offline.
func TestNetMoveTellsApps(t *testing.T) {
	c, store, browser := netCore(t, "2026-11-20")
	c.cfg.SKU = SKU{ID: "test-phone", Modem: "modemmanager"}
	w := newSimWifi()
	if err := w.connect("Kario-Guest", ui.WifiArgs{}); err != nil {
		t.Fatal(err)
	}
	c.wifi = w
	s := &c.radios.netApps
	// settle runs what the Shell's looks off the loop post, until none is
	// out.
	settle := func() {
		for quiet := 0; quiet < 3; {
			time.Sleep(10 * time.Millisecond)
			if len(c.ev) == 0 {
				quiet++
				continue
			}
			quiet = 0
			for len(c.ev) > 0 {
				(<-c.ev)()
			}
		}
	}
	// look: the network may have changed; what each app heard.
	look := func(moves int) (st, br []ui.NetState) {
		t.Helper()
		c.pushNetCheck(false)
		settle()
		if s.moves != moves {
			t.Fatalf("%d moves, want %d (%q)", s.moves, moves, s.link)
		}
		return netEvents(store), netEvents(browser)
	}

	if st, br := look(0); len(st)+len(br) != 0 || s.link != ui.NetWifi+" Kario-Guest 192.168.50.23" {
		t.Fatalf("the first look: %+v %+v (%q)", st, br, s.link)
	}
	w.setEnabled(false)
	c.tel = &telStatus{DataState: "connected"}
	moved := ui.NetState{Network: ui.NetMobile, Metered: true, BackgroundData: true, Moved: true}
	if st, br := look(1); len(st) != 1 || st[0] != moved || len(br) != 1 || br[0] != moved {
		t.Fatalf("Wi-Fi to mobile data: %+v %+v", st, br)
	}
	if st, br := look(1); len(st)+len(br) != 0 {
		t.Fatalf("no move: %+v %+v", st, br)
	}

	setApp(t, c, ui.SettingAppBackgroundData, "com.phone.store", 0)
	settle()
	if st := netEvents(store); len(st) != 1 || st[0] != (ui.NetState{Network: ui.NetMobile, Metered: true, Blocked: ui.NetBlockedBackground, Offline: true}) {
		t.Fatalf("its mobile data blocked: %+v", st)
	}
	if br := netEvents(browser); len(br) != 0 {
		t.Fatalf("the other app told: %+v", br)
	}

	c.tel = &telStatus{DataState: "off"}
	browser.frozen = true
	if st, br := look(2); len(st) != 1 || st[0] != (ui.NetState{Network: ui.NetNone, Blocked: ui.NetBlockedBackground, Offline: true, Moved: true}) || len(br) != 0 {
		t.Fatalf("to none, the browser frozen: %+v %+v", st, br)
	}
	c.thaw(browser)
	settle()
	if br := netEvents(browser); len(br) != 1 || br[0] != (ui.NetState{Network: ui.NetNone, BackgroundData: true, Offline: true, Moved: true}) {
		t.Fatalf("thawed: %+v", br)
	}

	c.netAppStarted(store)
	settle()
	if st := netEvents(store); len(st) != 1 || st[0] != (ui.NetState{Network: ui.NetNone, Blocked: ui.NetBlockedBackground, Offline: true}) {
		t.Fatalf("started offline: %+v", st)
	}
	_ = w.setEnabled(true)
	_ = w.connect("Kario-Guest", ui.WifiArgs{})
	if st, br := look(3); len(st) != 1 || st[0].Offline || !st[0].Moved || len(br) != 1 || br[0].Network != ui.NetWifi || br[0].Offline {
		t.Fatalf("back on Wi-Fi: %+v %+v", st, br)
	}
	c.netAppStarted(browser)
	settle()
	if br := netEvents(browser); len(br) != 0 {
		t.Fatalf("started online, told %+v", br)
	}

	c.cfg.SKU = SKU{ID: "qemu-t9", Modem: "sim"}
	if st := c.netStateOf(browser, netNow{Kind: netNone}); st.Offline {
		t.Fatalf("none on the emulator: %+v", st)
	}
	if st := c.netStateOf(store, netNow{Kind: netMobile, Metered: true}); !st.Offline {
		t.Fatalf("blocked on the emulator's mobile data: %+v", st)
	}
}
