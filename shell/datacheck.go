package shell

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/kario-os/kario/ota/bootstate"
	"github.com/kario-os/kario/statefile"
	"github.com/kario-os/kario/ui"
)

// tellDataCheck: phone-initramfs checked the data partition this boot
// after an unclean shutdown, and the check repaired files or could not
// repair it (bootstate.DataCheck). The user is told once, in Settings'
// name: a restart of the shell in the same boot does not tell again, nor
// does a later boot.
func (c *Core) tellDataCheck() {
	d, ok := bootstate.ReadDataCheck(c.update.slots)
	if !ok || d.Boot != bootID() {
		return
	}
	told := filepath.Join(c.cfg.StateDir, "shell", "data-check-told")
	if raw, _ := os.ReadFile(told); strings.TrimSpace(string(raw)) == d.Boot {
		return
	}
	n := ui.Notification{ID: ui.NotifDataCheck, Title: tr.T("Some files were repaired"),
		Body: tr.T("The phone switched off unexpectedly; its storage was checked and repaired as it started again.")}
	if d.Result == bootstate.Unrepaired {
		n.Title, n.Body = tr.T("The phone's storage has errors"),
			tr.T("The phone switched off unexpectedly, and the check as it started again could not repair its storage. Back up what matters to you.")
	}
	c.log.Printf("storage: the data partition, not unmounted cleanly, was checked as the phone started: %s", d.Result)
	if err := statefile.Write(told, []byte(d.Boot+"\n"), 0o600); err != nil {
		c.log.Printf("storage: %v", err)
	}
	c.Post(func() {
		if s := c.appByID(healthApp); s != nil {
			c.addNotif(s, n)
		}
	})
}
