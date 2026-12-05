package shell

import (
	"errors"
	"fmt"
	"syscall"
)

// bluezUnit is the service bluetoothd runs as.
const bluezUnit = "bluetooth.service"

// btKill is the step bt-kill: bluetoothd ends abruptly, as a crash or the
// kernel's OOM killer ends it (SIGKILL to systemd's main process of
// bluetooth.service), and the step goes on once systemd's next one has
// BlueZ's name; what the Shell does with it is the case's to wait for
// (shell-log).
func (r *Runner) btKill() error {
	b, ok := r.C.bt.(*bluezRadio)
	if !ok {
		return errors.New("bt-kill: Bluetooth here is not BlueZ")
	}
	old, err := unitPID(bluezUnit)
	if err != nil {
		return fmt.Errorf("bt-kill: %w", err)
	}
	if err := syscall.Kill(old, syscall.SIGKILL); err != nil {
		return fmt.Errorf("bt-kill: bluetoothd (process %d): %w", old, err)
	}
	now := 0
	if _, ok := r.waitFor(func(string) bool {
		p, err := unitPID(bluezUnit)
		now = p
		return err == nil && p != old && b.owned()
	}, 15000); !ok {
		return fmt.Errorf("bluetoothd (process %d) did not come back", old)
	}
	fmt.Fprintf(r.Out, "PHONE-SVC-KILLED bluetoothd (pid %d → %d)\n", old, now)
	return nil
}
