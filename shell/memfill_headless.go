package shell

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// memFillOver is how far above what the Shell's delegated group uses
// mem-fill puts its limit.
const memFillOver = 32 << 20

// memFill (mem-fill <app-id> <max-MB>) runs the kernel's OOM killer for
// real: the Shell's delegated group gets a limit memFillOver above what it
// uses, and the Shell fills shared memory, charged to its group and never
// reclaimed without swap, a megabyte at a time until the app has gone or
// max-MB are written. The app must have gone as the system's memory
// (killedForSystemMemory): its own limit was never reached. The limit and
// the memory go again whatever happens.
func (r *Runner) memFill(arg string) error {
	f := strings.Fields(arg)
	maxMB := 0
	if len(f) == 2 {
		maxMB, _ = strconv.Atoi(f[1])
	}
	if maxMB <= 0 {
		return errors.New("usage: mem-fill <app-id> <max-MB>")
	}
	a := r.C.appByID(f[0])
	if a == nil || !a.running {
		return fmt.Errorf("%s is not running", f[0])
	}
	g := r.C.cg
	if g == nil || g.base == "" || !g.feat.Memory {
		return errors.New("no delegated group with the memory controller")
	}
	maxFile := filepath.Join(g.base, "memory.max")
	old := cgRead(maxFile)
	used, err := strconv.ParseInt(cgRead(filepath.Join(g.base, "memory.current")), 10, 64)
	if err != nil {
		return fmt.Errorf("memory.current: %w", err)
	}
	if err := cgWrite(maxFile, strconv.FormatInt(used+memFillOver, 10)); err != nil {
		return err
	}
	defer func() { _ = cgWrite(maxFile, old) }()
	fd, err := unix.MemfdCreate("kario-mem-fill", unix.MFD_CLOEXEC)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	kills, chunk := r.C.KernelOOMKills(), make([]byte, 1<<20)
	written, refused := 0, 0
	for written < maxMB && refused < maxMB && a.running {
		// The low-memory cleanup waits as after a kill of its own: the
		// stall the filling causes would have it end the app first.
		r.C.lowMem.killed = time.Now()
		if _, err := unix.Write(fd, chunk); err != nil {
			refused++
		} else {
			written++
		}
		r.pump(20 * time.Millisecond)
	}
	r.waitFor(func(string) bool { return !a.running }, 5000)
	fmt.Fprintf(r.Out, "PHONE-MEMFILL: group %s used %d MB, limit +%d MB; wrote %d MB (%d refused); %s running %v; kernel OOM kills for the system's memory %d\n",
		g.base, used>>20, memFillOver>>20, written, refused, a.M.ID, a.running, r.C.KernelOOMKills()-kills)
	if a.running {
		return fmt.Errorf("%s still runs after %d MB over the limit", a.M.ID, written)
	}
	if r.C.KernelOOMKills() == kills {
		return fmt.Errorf("%s ended, but not as the kernel's OOM kill for the system's memory", a.M.ID)
	}
	return nil
}
