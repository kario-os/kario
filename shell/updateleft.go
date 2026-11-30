package shell

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/kario-os/kario/statefile"
	"github.com/kario-os/kario/ui"
)

// How the last install ended where the phone restarted since, for
// Settings: cut short by the restart (a power cut while RAUC wrote, or
// while a retry waited), or installed and rolled back, its system never
// marked good. Either way the phone runs the system it ran before; Settings
// says why the update is not there until the next install. An install
// whose system was marked good is told too: the version the phone now
// runs, with its release notes.

// leftOff is what a start found of the last install: why ("interrupted",
// "rollback", "updated", "" nothing), its version, and its release notes.
type leftOff struct {
	why     string
	version string
	notes   string
}

// text is why the update is not there, "" when it is.
func (l leftOff) text() string {
	switch l.why {
	case "interrupted":
		return tr.T("Installing %s did not finish: the phone turned off or restarted meanwhile. The system is unchanged; install the update again.", l.version)
	case "rollback":
		return tr.T("%s did not start properly, so the phone went back to the system it had before", l.version)
	}
	return ""
}

// tellUpdate has the start's finding on the last install shown in
// Settings and notified, in Settings' name: opening it shows System
// update.
func (c *Core) tellUpdate(l leftOff) {
	c.update.left = l
	s := c.appByID(healthApp)
	if s == nil {
		return
	}
	n := ui.Notification{ID: ui.NotifSystemUpdate, Title: tr.T("Updated to %s", l.version),
		Body: firstNonEmpty(firstLine(strings.TrimSpace(l.notes), updateNoteRunes), tr.T("The phone restarted into the new system"))}
	if l.why != "updated" {
		n.Title, n.Body = tr.T("System update not installed"), l.text()
	}
	c.addNotif(s, n)
}

// updateNoteRunes: as much of the release notes as the notice shows.
const updateNoteRunes = 120

// installing is the install under way, kept in the state directory while
// it runs and waits for its retries: its version, the slot running as it
// began, and the boot.
type installing struct {
	Version string `json:"version"`
	Slot    string `json:"slot"`
	Boot    string `json:"boot"`
}

// bootIDFile names this boot of the kernel (tests point it elsewhere).
var bootIDFile = "/proc/sys/kernel/random/boot_id"

func bootID() string {
	raw, _ := os.ReadFile(bootIDFile)
	return strings.TrimSpace(string(raw))
}

// writeUpdateState writes the update's records (tests fill the disk).
var writeUpdateState = statefile.Write

// updateRoom: the bytes kept on the data partition for the update's
// records (the install under way, its report, the day report), a few
// blocks each. RAUC installs on a full data partition, its state being
// elsewhere; without them a restart in the middle of the install would go
// unsaid and its outcome unreported. Another writer may take the room
// first once it is freed.
const updateRoom = 64 << 10

func (c *Core) updateRoomPath() string {
	return filepath.Join(c.cfg.StateDir, "shell", "update-room")
}

// keepUpdateRoom keeps the room for the update's records, where the
// phone installs updates, once there is space for it.
func (c *Core) keepUpdateRoom() {
	path := c.updateRoomPath()
	if fi, err := os.Stat(path); err == nil && fi.Size() == updateRoom {
		return
	}
	if !c.updateStatus().Supported {
		return
	}
	_ = writeUpdateState(path, make([]byte, updateRoom), 0o600)
}

// writeUpdate writes one of the update's records; on a full data partition
// into the room kept for them.
func (c *Core) writeUpdate(path string, raw []byte) error {
	err := writeUpdateState(path, raw, 0o600)
	if errors.Is(err, syscall.ENOSPC) && os.Remove(c.updateRoomPath()) == nil {
		c.log.Printf("system update: the data partition is full: %s goes into the room kept for it", filepath.Base(path))
		err = writeUpdateState(path, raw, 0o600)
	}
	return err
}

func (c *Core) installingPath() string {
	return filepath.Join(c.cfg.StateDir, "shell", "update-installing.json")
}

// noteInstalling keeps the install starting (on) or forgets the one that
// ended.
func (c *Core) noteInstalling(on bool) {
	path := c.installingPath()
	if !on {
		_ = os.Remove(path)
		return
	}
	raw, _ := json.Marshal(installing{Version: c.update.version, Slot: c.updateStatus().Slot, Boot: bootID()})
	if err := c.writeUpdate(path, raw); err != nil {
		c.log.Printf("system update: %v", err)
	}
}

// interruptedInstall: an install the shell left under way in an earlier
// boot ended there, RAUC's with it; the slot it wrote does not start (RAUC
// marked it bad and primary only after an install that succeeded, the
// hooks removed its descriptor). After the shell alone restarted, RAUC may
// still be writing: nothing to say.
func (c *Core) interruptedInstall() {
	path := c.installingPath()
	var n installing
	_, err := statefile.ReadJSON(path, &n)
	_ = os.Remove(path)
	if err != nil || n.Boot == bootID() {
		return
	}
	st := c.updateStatus()
	if !st.Supported || st.Pending != "" || st.Slot != n.Slot {
		return
	}
	c.update.left = leftOff{why: "interrupted", version: n.Version}
	c.log.Printf("system update: installing %s did not finish: the phone restarted meanwhile; still on slot %s", n.Version, st.Slot)
}
