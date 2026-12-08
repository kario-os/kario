package shell

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kario-os/kario/jsrt/nativetest"
)

// e2eSlowDiskEnv tells the child of TestCalDAVPartOnASlowDisk to run.
const e2eSlowDiskEnv = "KARIO_E2E_SLOW_DISK"

// slowDiskDelay is how much longer each fsync of the apps takes there.
const slowDiskDelay = "700"

// An app's storage is written on a thread of its own after the app has
// gone on (jsrt/src/store.c), and appstop ends an app with SIGKILL, which
// loses the write under way. The first case of #part caldav ended on
// deleting the event it had made, and the next case began with appstop
// com.phone.calendar: where the disk took a moment, the event came back
// at the calendar's next start, and with it its reminder, which that case
// then failed for leaving waiting (a whole make selftest on cirun,
// 2026-12-08). Here every fsync of the apps takes slowDiskDelay ms longer.
func TestCalDAVPartOnASlowDisk(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end stack skipped in -short mode")
	}
	if os.Getenv(e2eSlowDiskEnv) != "" {
		calDAVPartSlowDisk(t)
		return
	}
	go stagedPrefix()
	t.Parallel()
	prefix, err := stagedPrefix()
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(filepath.Dir(prefix), "run-"+t.Name())
	r := runChild(t, nil, e2eSlowDiskEnv+"=1", e2ePrefixEnv+"="+prefix, e2eRunFileEnv+"="+file)
	reapChild(file)
	r.report(t)
}

// calDAVPartSlowDisk is TestCalDAVPartOnASlowDisk in its child: the boot,
// then #part caldav, with the apps' fsyncs slowed (jsrt/testdata/slowfs).
// The sandbox lets an app read only its code's directories and write only
// its data directory: the library goes beside kario-jsrt, and the log into
// the calendar's directory.
func calDAVPartSlowDisk(t *testing.T) {
	built := nativetest.SlowFS(t)
	var log string
	c, svcs := e2eStackWith(t, func(_ string, cfg *Config) {
		lib := filepath.Join(cfg.AppBinDir, "slowfs.so")
		raw, err := os.ReadFile(built)
		if err == nil {
			err = os.WriteFile(lib, raw, 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
		log = filepath.Join(cfg.StateDir, "apps", "com.phone.calendar", "slowfs.log")
		cfg.AppEnv = append(cfg.AppEnv, "LD_PRELOAD="+lib, "SLOWFS_DELAY_MS="+slowDiskDelay, "SLOWFS_LOG="+log)
	})
	script, err := SelectParts(SelftestScript, []string{"caldav"})
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	ok := (&Runner{C: c, Out: &out, Scale: raceScale, KillService: svcs.kill}).Run(script)
	if raw, _ := os.ReadFile(log); !strings.Contains(string(raw), "worker fsync") {
		t.Fatalf("no app's storage write went through the slowed fsync (log %q):\n%s", raw, out.String())
	}
	if !ok {
		t.Fatalf("#part caldav with each fsync of the apps %s ms longer:\n%s", slowDiskDelay, out.String())
	}
	t.Log("\n" + out.String())
}
