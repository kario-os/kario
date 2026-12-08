package shell

import (
	"fmt"
	"time"
)

// Wi-Fi in deep standby (28-battery.md §13.3). While its station is on no
// network iwd scans by itself to join a saved network: a quick scan of the
// saved networks' channels, then full scans 10 s, 20 s and so on up to
// every 300 s apart (station.c's autoconnect states, scan.c's periodic
// scan). Its timers run on the monotonic clock, which stops while the
// phone sleeps, so those scans fall in the wakes. In deep standby the
// Shell holds them: with the station on no network it calls iwd's
// Station.Disconnect, which on such a station turns its autoconnect off,
// ending the periodic scan, and does nothing else (station_dbus_disconnect,
// station_set_autoconnect; nothing is written to disk). iwd 3.12 has no
// other way: a known network's AutoConnect is written into its file and
// leaves the periodic scan on, and the station's own AutoConnect property
// is there only in iwd's developer mode. Out of deep standby (the screen
// on, motion, external power) only a Connect that starts or a new station
// turns autoconnect on again, so the Shell powers the device off and on,
// as at boot (station_create). With no saved network iwd joins by itself
// there is nothing to join: autoconnect stays off until the user's next
// join, the network list and the network location scanning as before.

// wifiHolder is a Wi-Fi radio whose own scans the Shell holds in deep
// standby.
type wifiHolder interface {
	// holdScans stops them while the station is on no network: whether
	// it did.
	holdScans() (bool, error)
	// resumeScans lets them go on again: what it did.
	resumeScans() (string, error)
}

// wifiHold is the hold on the radio's own scans: held by the Shell; busy,
// a change under way off the loop; looked, when the station was last
// looked at in deep standby without being held (it is looked at again at
// the next wake, should it have left its network).
type wifiHold struct {
	held, busy bool
	looked     time.Time
}

// wifiStandby holds the radio's own scans in deep standby while the
// station is on no network and lets them go on out of it, on the loop;
// the radio is asked off it, after the changes the apps asked for.
func (c *Core) wifiStandby() {
	q, ok := c.wifi.(wifiHolder)
	h := &c.radios.wifiHold
	if !ok || h.busy {
		return
	}
	deep := c.standbyPhase() == standbyDeep
	switch {
	case !deep && h.held:
		h.busy = true
		why := c.standby.phase + " (" + c.standby.why + ")"
		c.wifiOrder.run(func() {
			said, err := q.resumeScans()
			c.Post(func() {
				h.busy, h.held = false, false
				if err != nil {
					c.screenLog("wifi: standby %s: iwd's own scans not let go on again: %v", why, err)
				} else {
					c.screenLog("wifi: standby %s: iwd's own scans go on again: %s", why, said)
				}
				c.wifiStandby()
			})
		})
	case !deep:
		h.looked = time.Time{}
	case h.held || !h.looked.IsZero() && !h.looked.Before(c.sleep.woke):
	default:
		h.busy, h.looked = true, c.now()
		c.wifiOrder.run(func() {
			held, err := q.holdScans()
			c.Post(func() {
				h.busy, h.held = false, held
				switch {
				case err != nil:
					c.screenLog("wifi: deep standby: iwd's own scans not held: %v", err)
				case held:
					c.screenLog("wifi: deep standby: iwd's own scans held (the station is on no network)")
				}
				c.wifiStandby()
			})
		})
	}
}

// holdScans has iwd's station, on no network and not joining one, give
// up its autoconnect.
func (r *iwdRadio) holdScans() (bool, error) {
	o, err := r.load()
	if err != nil {
		return false, err
	}
	dev := o.device()
	if _, ok := o[dev][iwdSta]; !ok || o.prop(dev, iwdDevice, "Powered") != true || o.prop(dev, iwdSta, "State") != "disconnected" {
		return false, nil
	}
	// iwd's State is "disconnected" while it autoconnects too: a join it
	// begins after this look is given up, as if it had found nothing.
	if err := busCall(r.bus.Object(iwdName, dev), iwdSta+".Disconnect").Err; err != nil {
		return false, err
	}
	return true, nil
}

// resumeScans gives iwd's station its autoconnect back after holdScans.
// A station on a network or joining one has it from that Connect, a
// station powered off gets it when it is powered on.
func (r *iwdRadio) resumeScans() (string, error) {
	o, err := r.load()
	if err != nil {
		return "", err
	}
	dev := o.device()
	if _, ok := o[dev][iwdSta]; !ok || o.prop(dev, iwdDevice, "Powered") != true {
		return "no station", nil
	}
	if st, _ := o.prop(dev, iwdSta, "State").(string); st != "disconnected" {
		return "the station is " + st, nil
	}
	auto := false
	for p := range o {
		if _, ok := o.prop(p, iwdKnown, "Name").(string); ok {
			a, set := o.prop(p, iwdKnown, "AutoConnect").(bool)
			auto = auto || a || !set
		}
	}
	if !auto {
		return "no saved network is joined automatically; autoconnect stays off until the next join", nil
	}
	if err := r.setEnabled(false); err != nil {
		return "", err
	}
	if err := r.setEnabled(true); err != nil {
		return "", fmt.Errorf("Wi-Fi turned off, not on again: %w", err)
	}
	return "Wi-Fi turned off and on", nil
}
