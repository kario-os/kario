package shell

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kario-os/kario/hal/lastboot"
)

// keepRestart has phone-lastboot find a panic of boot b1 in boot b2, as it
// does at boot, in stateDir.
func keepRestart(t *testing.T, stateDir string) {
	t.Helper()
	d := t.TempDir()
	p := lastboot.Paths{Pstore: filepath.Join(d, "pstore"), State: stateDir, BootID: filepath.Join(d, "boot_id")}
	if err := os.MkdirAll(p.Pstore, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ boot, dmesg string }{{"b1", ""}, {"b2", "Panic#1 Part1\n<0>[ 57.4] Kernel panic - not syncing: sysrq triggered crash\n"}} {
		if err := os.WriteFile(p.BootID, []byte(step.boot+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if step.dmesg != "" {
			if err := os.WriteFile(filepath.Join(p.Pstore, "dmesg-ramoops-0"), []byte(step.dmesg), 0o444); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := lastboot.Collect(p, time.Now(), t.Logf); err != nil {
			t.Fatal(err)
		}
	}
}

// Settings › About › Last restart: how the boot before ended, from the
// record phone-lastboot keeps in the crash store; nothing where there is
// none (the developer machine).
func TestSettingsLastRestart(t *testing.T) {
	c := menuCore(t)
	get := func() map[string]any {
		raw, _ := json.Marshal(c.settingsGet())
		var got struct {
			LastRestart map[string]any `json:"last_restart"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		return got.LastRestart
	}
	if got := get(); got != nil {
		t.Fatalf("no record, yet settings.get says %v", got)
	}
	keepRestart(t, c.cfg.StateDir)
	got := get()
	if got["reason"] != lastboot.Panic || got["summary"] != "Kernel panic - not syncing: sysrq triggered crash" || got["boot"] != "b1" {
		t.Fatalf("last_restart: %v", got)
	}
}
