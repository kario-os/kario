package shell

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"
)

// An app whose program is missing or not executable may be started again
// and again (a push, a job, the user): a failed start leaves the Shell
// holding nothing, the app's log included.
func TestFailedStartLeavesNoDescriptor(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the app runs without phone-sandbox, which root refuses")
	}
	for name, prog := range map[string]string{"missing": "bin/gone", "not executable": "prog"} {
		t.Run(name, func(t *testing.T) {
			run, dir := t.TempDir(), t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "prog"), []byte("#!/bin/sh\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			c := &Core{cfg: Config{RunDir: run, StateDir: t.TempDir(), AppBinDir: t.TempDir()}, log: log.New(io.Discard, "", 0)}
			a := &App{M: &Manifest{ID: "com.example.broken", Name: "B", Exec: prog, dir: dir}}
			start := func() {
				if err := c.spawn(a); err == nil {
					t.Fatal("the app started")
				}
			}
			start()
			const starts = 20
			fds0 := openFDs()
			for range starts {
				start()
			}
			logPath, err := filepath.EvalSymlinks(filepath.Join(run, a.M.ID+".log"))
			if err != nil {
				t.Fatalf("no start got as far as opening the app's log: %v", err)
			}
			if n := fdsOn(logPath); n != 0 {
				t.Errorf("the Shell holds the app's log %d times after %d failed starts", n, starts+1)
			}
			if n := openFDs() - fds0; n >= starts/2 {
				t.Errorf("the Shell holds %d more descriptors after %d failed starts", n, starts)
			}
		})
	}
}

// fdsOn counts this process's descriptors open on path.
func fdsOn(path string) int {
	ents, _ := os.ReadDir("/proc/self/fd")
	n := 0
	for _, e := range ents {
		if p, err := os.Readlink(filepath.Join("/proc/self/fd", e.Name())); err == nil && p == path {
			n++
		}
	}
	return n
}
