package shell

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mem-fill's limit on the Shell's group goes back whether the app went as
// the kernel's OOM kill for the system's memory or some other way.
func TestMemFillPutsTheLimitBack(t *testing.T) {
	for _, kernel := range []bool{true, false} {
		c := snapCore(t)
		base := t.TempDir()
		for name, v := range map[string]string{"memory.max": "max\n", "memory.current": "1048576\n"} {
			if err := os.WriteFile(filepath.Join(base, name), []byte(v), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		c.cg = &cgroups{base: base, feat: cgFeatures{Memory: true}}
		a := &App{M: &Manifest{ID: "com.test.big", Name: "Big"}, running: true}
		c.apps = append(c.apps, a)
		var during string
		c.Post(func() {
			during = cgRead(filepath.Join(base, "memory.max"))
			a.running = false
			if kernel {
				c.lowMem.kernelKills++
			}
		})
		var out strings.Builder
		err := (&Runner{C: c, Out: &out}).memFill("com.test.big 64")
		if (err == nil) != kernel {
			t.Errorf("kernel OOM kill %v: %v\n%s", kernel, err, out.String())
		}
		if want := "34603008"; during != want {
			t.Errorf("limit while filling %q, want %q", during, want)
		}
		if got := cgRead(filepath.Join(base, "memory.max")); got != "max" {
			t.Errorf("limit afterwards %q, want max", got)
		}
	}
}
