package shell

import (
	"encoding/json"
	"strings"

	"github.com/kario-os/kario/ui"
)

// What an app's fetch needs to fail at once rather than at its timeout
// (22-developer-api.md §9.4): the TypeScript runtimes read net.state's
// offline and moved before the app's handler does. An app with the network
// permission that runs and is not frozen is told by a net.state event when
// the phone moves to another network (moved: the connections it was still
// making went out on the old one) and when it has no network it may use,
// or has one again (offline); at start only when it starts offline (the
// runtimes take a network to be there until told), and once thawed what
// it missed while frozen. A move is what the push connection follows
// (pushNetCheck's callers): another Wi-Fi network or address, mobile
// data's link up, down or at another address, none.

// netTold is what an app was last told: the moves until then, and whether
// it was offline.
type netTold struct {
	moves   int
	offline bool
}

// netAppsState is the network as the apps are told it: the last look's
// network and link ("" before the first look) and default routes, the
// moves since the Shell started, what each app was told.
type netAppsState struct {
	order  inOrder
	link   string
	routes netRoutes
	moves  int
	told   map[string]netTold
	// readRoutes, when set (tests), gives the links of the default routes
	// instead of the kernel (kernelDefaultRoutes).
	readRoutes func() ([]string, error)
}

// netLinkNow is the network the phone is on and its link, with a look at
// Wi-Fi (off the loop); st is the radios' state, read on it.
func netLinkNow(wifi wifiRadio, st ui.RadioState) pushNetLink {
	var l wifiLink
	if wifi != nil {
		l, _ = wifi.link()
	}
	switch {
	case l.ssid != "" && l.addr != "":
		return pushNetLink{Network: ui.NetWifi, Link: l.ssid + " " + l.addr}
	case st.Data == "connected" && !st.Airplane:
		return pushNetLink{Network: ui.NetMobile, Link: st.Address}
	}
	return pushNetLink{Network: ui.NetNone}
}

// netAppsCheck looks at the network where it may have changed and tells
// the apps once the phone moved, or its default routes changed while it
// is not on Wi-Fi. On the loop; the look is off it.
func (c *Core) netAppsCheck() {
	wifi, st, routes := c.wifi, c.radioState(), c.routeLook()
	c.radios.netApps.order.run(func() {
		l := netLinkNow(wifi, st)
		var r netRoutes
		if routes != nil && l.Network != ui.NetWifi {
			r = routes()
		}
		c.Post(func() { c.netAppsLink(l.Network+" "+l.Link, r) })
	})
}

// netAppsLink takes a look's network and link, and default routes: a move
// when the last look found another network or link; the apps told what
// changed for them.
func (c *Core) netAppsLink(link string, r netRoutes) {
	s := &c.radios.netApps
	if link == s.link && r == s.routes {
		return
	}
	if s.link != "" && link != s.link {
		s.moves++
		kind, _, _ := strings.Cut(link, " ")
		c.log.Printf("net: the phone moved to %s; the apps are told", kind)
	}
	if r != s.routes {
		c.log.Printf("net: default routes over mobile data %v, over another link %v", r.Mobile, r.Other)
	}
	s.link, s.routes = link, r
	c.lookNetwork(func(n netNow) {
		for _, a := range c.apps {
			c.netTell(a, n, false)
		}
	})
}

// netTell sends a net.state event to a, if it has the network permission,
// runs and is not frozen, when the phone moved since it was last told or
// it went offline or online; always: regardless, its block changed
// (netPolicyCheck).
func (c *Core) netTell(a *App, n netNow, always bool) {
	if !a.M.Has(ui.PermNet) || !a.running || a.frozen || a.killed {
		return
	}
	s := &c.radios.netApps
	st := c.netStateOf(a, n)
	was := s.told[a.M.ID]
	st.Moved = was.moves != s.moves
	if !always && !st.Moved && st.Offline == was.offline {
		return
	}
	if s.told == nil {
		s.told = map[string]netTold{}
	}
	s.told[a.M.ID] = netTold{moves: s.moves, offline: st.Offline}
	raw, _ := json.Marshal(st)
	c.deliver(a, ui.Msg{T: ui.MsgEvent, Event: ui.EventNetState, Value: string(raw)})
}

// netAppStarted: a's runtime takes a network to be there, the one the
// phone is on now; it is told if it has none.
func (c *Core) netAppStarted(a *App) {
	if !a.M.Has(ui.PermNet) {
		return
	}
	s := &c.radios.netApps
	if s.told == nil {
		s.told = map[string]netTold{}
	}
	s.told[a.M.ID] = netTold{moves: s.moves}
	c.lookNetwork(func(n netNow) { c.netTell(a, n, false) })
}

// netThawed: a frozen app is told nothing; thawed, what it missed.
func (c *Core) netThawed(a *App) {
	if a.M.Has(ui.PermNet) && a.running && !a.killed {
		c.lookNetwork(func(n netNow) { c.netTell(a, n, false) })
	}
}
