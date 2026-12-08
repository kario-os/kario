package shell

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/kario-os/kario/ui"
)

// Staying awake for the user's work (28-battery.md §4.1, 27-usb-typec.md
// §4.3). Two developer options, off by default, set only in developer
// mode and switched off with it, as Android resets its own:
//
//   - Stay awake while charging keeps the screen on while external power
//     is in (a charger or a computer): no dimming, no timeout. The power
//     key and a shut lid still turn it off.
//   - Keep awake for a trusted computer keeps the Shell from suspending
//     (sleepPlan, not a wake lock nor a busy CPU) while a computer the user
//     trusted has the link configured; the screen still goes off. It lets
//     go when the cable comes out (the charger's uevent at once, else the
//     controller at the next housekeeping, offTick with the screen off),
//     when the trust ends, when developer mode goes off, and below
//     usbAwakeLow of battery, holding again from usbAwakeAgain.
//
// Without the second, a trusted computer keeps the phone awake only while
// it uses the link: the sharing helper (network sharing or MTP) read or
// wrote within usbBusyFor, by its I/O counters, or a request over the
// developer link (devlink.go) runs or ended within it. An idle SSH
// session alone does not, which is what the option is for; an open MTP
// session does, as the helper relists the computer's folders every few
// seconds through the Shell. Neither looks at the form factor: a keyboard
// SKU, a slate and a flip behave alike.

const (
	usbAwakeLow   = 15 // percent
	usbAwakeAgain = 20
	usbBusyFor    = time.Minute
)

var errDevOptions = errors.New("developer options need developer mode (Settings › Developer mode)")

type awakeState struct {
	// screen, usb: what the options held at the last checkAwake (logged
	// as they change); low: the battery let the computer's hold go.
	screen, usb, low bool
	// The sharing helper's I/O counters (pid's, io) as read at sampledAt;
	// usedAt: when the computer last used the link. ioFailed: the counters
	// cannot be read, and the link counts as used.
	pid       int
	io        uint64
	sampledAt time.Time
	usedAt    time.Time
	ioFailed  bool
}

// helperIO is the bytes a process has read and written (tests replace it).
var helperIO = func(pid int) (uint64, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/io", pid))
	if err != nil {
		return 0, err
	}
	var sum uint64
	for _, l := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(l, ":"); ok && (k == "rchar" || k == "wchar") {
			n, err := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
			if err != nil {
				return 0, fmt.Errorf("%s: %v", k, err)
			}
			sum += n
		}
	}
	return sum, nil
}

// usbTrustedLink: a computer the user trusted has the link configured.
func (c *Core) usbTrustedLink() bool { return c.usb.trusted && c.usb.state == "configured" }

// stayAwake: Stay awake while charging holds the screen on now.
func (c *Core) stayAwake() bool {
	return c.settings.DeveloperMode && c.settings.StayAwake && c.screen.charging
}

// usbAwake: Keep awake for a trusted computer holds the phone up now.
func (c *Core) usbAwake() bool {
	return c.settings.DeveloperMode && c.settings.USBAwake && c.usbTrustedLink() && !c.sleep.awake.low
}

// usbInUse: the trusted computer is using the link, or did within
// usbBusyFor.
func (c *Core) usbInUse() bool {
	a := &c.sleep.awake
	return c.usbTrustedLink() && (c.dev.open > 0 || a.ioFailed || ago(c.now(), a.usedAt) < usbBusyFor)
}

// usbUsed: a request over the developer link ended.
func (c *Core) usbUsed() { c.sleep.awake.usedAt = c.now() }

// checkAwake runs with the housekeeping (before the sleep's decision) and
// after a change of the options: it follows the battery for the
// computer's hold, reads the sharing helper's counters, and logs each
// hold as it starts and ends.
func (c *Core) checkAwake() {
	a := &c.sleep.awake
	if c.settings.DeveloperMode && c.settings.USBAwake && c.usbTrustedLink() {
		switch level := c.power().Level; {
		case !a.low && level < usbAwakeLow:
			a.low = true
		case a.low && level >= usbAwakeAgain:
			a.low = false
		}
	} else {
		a.low = false
	}
	c.sampleHelper()
	if on := c.stayAwake(); on != a.screen {
		a.screen = on
		if on {
			c.screenLog("screen: kept on while charging (developer option)")
		} else {
			c.screenLog("screen: no longer kept on (%s)", c.awakeEnd(c.settings.StayAwake, "external power out"))
		}
	}
	if on := c.usbAwake(); on != a.usb {
		a.usb = on
		if on {
			c.screenLog("sleep: kept awake for the trusted computer (developer option)")
		} else {
			why := c.awakeEnd(c.settings.USBAwake, "the computer is gone")
			if a.low {
				why = fmt.Sprintf("battery at %d%%, below %d%%", c.power().Level, usbAwakeLow)
			}
			c.screenLog("sleep: no longer kept awake for the computer (%s)", why)
		}
	}
}

// awakeEnd says why an option's hold ended.
func (c *Core) awakeEnd(set bool, gone string) string {
	switch {
	case !c.settings.DeveloperMode:
		return "developer mode off"
	case !set:
		return "option off"
	}
	return gone
}

// sampleHelper reads the sharing helper's counters, every offTick at
// most: the computer used the link when they moved.
func (c *Core) sampleHelper() {
	a := &c.sleep.awake
	h := c.usb.helper
	if !c.usbTrustedLink() || h == nil || h.cmd == nil || h.cmd.Process == nil {
		a.pid, a.ioFailed = 0, false
		return
	}
	now, pid := c.now(), h.cmd.Process.Pid
	if pid == a.pid && ago(now, a.sampledAt) < offTick {
		return
	}
	n, err := helperIO(pid)
	if err != nil {
		if !a.ioFailed {
			c.log.Printf("usb: the sharing helper's I/O: %v; the link counts as in use", err)
		}
		a.ioFailed = true
		return
	}
	if pid == a.pid && n != a.io {
		a.usedAt = now
	}
	a.pid, a.io, a.sampledAt, a.ioFailed = pid, n, now, false
}

// setDevOption sets one of the developer options.
func (c *Core) setDevOption(key string, on bool) error {
	if on && !c.settings.DeveloperMode {
		return errDevOptions
	}
	p := map[string]*bool{ui.SettingStayAwake: &c.settings.StayAwake, ui.SettingUSBAwake: &c.settings.USBAwake,
		ui.SettingNoDeepStandby: &c.settings.NoDeepStandby}[key]
	if *p != on {
		*p = on
		c.screenLog("developer option %s %s", key, onOff(on))
	}
	c.checkAwake()
	c.standbyCheck()
	return nil
}

// devOptionsOff: developer mode went off, and its options with it.
func (c *Core) devOptionsOff() {
	for _, o := range []struct {
		key string
		p   *bool
	}{{ui.SettingStayAwake, &c.settings.StayAwake}, {ui.SettingUSBAwake, &c.settings.USBAwake},
		{ui.SettingNoDeepStandby, &c.settings.NoDeepStandby}} {
		if *o.p {
			*o.p = false
			c.screenLog("developer option %s off (developer mode off)", o.key)
		}
	}
	c.checkAwake()
	c.standbyCheck()
	c.oemOff("developer mode off")
}

// developerView is settings.get's "developer".
func (c *Core) developerView() map[string]any {
	out := map[string]any{ui.SettingStayAwake: c.settings.StayAwake, ui.SettingUSBAwake: c.settings.USBAwake,
		ui.SettingNoDeepStandby: c.settings.NoDeepStandby, "standby": c.standbyPhase(),
		"stay_awake_holds": c.stayAwake(), "usb_awake_holds": c.usbAwake(),
		"usb_awake_low": c.settings.USBAwake && c.sleep.awake.low, "usb_awake_below": usbAwakeLow}
	if v := c.oemView(); v != nil {
		out[ui.SettingOEMUnlock] = v
	}
	return out
}

// awakeStatus is the status bar's word on the holds in force.
func (c *Core) awakeStatus() string {
	screen, usb := c.stayAwake(), c.usbAwake()
	switch {
	case screen && usb:
		return tr.T("● Awake: charging, computer")
	case screen:
		return tr.T("● Screen on while charging")
	case usb:
		return tr.T("● Awake for the computer")
	}
	return ""
}
