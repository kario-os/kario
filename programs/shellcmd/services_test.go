package shellcmd

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kario-os/kario/svc"
	"github.com/kario-os/kario/wire"
)

// fakeServices writes stand-ins for the services into a bin directory:
// each script gets the run directory as its second argument, as the real
// ones do (--run-dir DIR).
func fakeServices(t *testing.T, scripts map[string]string) (bin, run, state string) {
	t.Helper()
	root := t.TempDir()
	bin, run, state = filepath.Join(root, "bin"), filepath.Join(root, "run"), filepath.Join(root, "state")
	for _, d := range []string{bin, run, state} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	serve := func(socks ...string) string {
		var touch []string
		for _, s := range socks {
			touch = append(touch, `"$2/`+s+`"`)
		}
		return "touch " + strings.Join(touch, " ") + "\nexec sleep 60\n"
	}
	all := map[string]string{
		"phone-mediad":    serve(svc.MediadSock, svc.MediadFramesSock),
		"phone-keystored": serve(svc.KeystoredSock),
	}
	for name, body := range scripts {
		all[name] = body
	}
	for name, body := range all {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return bin, run, state
}

func runs(t *testing.T, run, name string) int {
	t.Helper()
	raw, _ := os.ReadFile(filepath.Join(run, name+".runs"))
	return strings.Count(string(raw), "\n")
}

// A service that exits with status 0 before its socket appears has nothing
// to serve on this board (phone-nfcd without an NFC controller): it is not
// started again and the Shell does not wait for it.
func TestADeclinedServiceStaysDown(t *testing.T) {
	bin, run, state := fakeServices(t, map[string]string{
		"phone-nfcd": "echo run >> \"$2/phone-nfcd.runs\"\necho 'this board has no NFC controller' >&2\nexit 0\n",
	})
	t0 := time.Now()
	s, err := startServices(bin, run, state, "", []string{"--sink", "auto"}, false, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer s.stop()
	if d := time.Since(t0); d > 2*time.Second {
		t.Errorf("the services took %v: waited for the declined one's socket", d)
	}
	time.Sleep(2500 * time.Millisecond)
	if n := runs(t, run, "phone-nfcd"); n != 1 || !s.hasDeclined("phone-nfcd") {
		t.Errorf("phone-nfcd ran %d times, declined %v", n, s.hasDeclined("phone-nfcd"))
	}
}

// The Shell's own keystored is a scratch device's (the selftest's, also on
// a 6T whose bootloader is unlocked): it takes no boot state from the
// command line, so the run's payment cases see a trusted device.
func TestOwnKeystoredHasNoBootState(t *testing.T) {
	bin, run, state := fakeServices(t, map[string]string{
		"phone-keystored": "printf '%s\\n' \"$@\" > \"$2/phone-keystored.args\"\ntouch \"$2/" + svc.KeystoredSock + "\"\nexec sleep 60\n",
	})
	s, err := startServices(bin, run, state, "", []string{"--sink", "auto"}, false, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer s.stop()
	raw, err := os.ReadFile(filepath.Join(run, "phone-keystored.args"))
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if i := slices.Index(args, "--cmdline"); i < 0 || i+1 >= len(args) || args[i+1] != "" {
		t.Fatalf("phone-keystored %q: not --cmdline \"\"", args)
	}
}

// A service slow to start under emulation (several emulators on a busy
// machine) is waited for by the run's timeout scale: phone-mediad's socket
// 3.5 seconds after its start failed QEMU's whole run at once (2026-11-25,
// two emulated processors). One still running is waited for up to
// socketWaitMax, and then named as still running.
func TestServiceSocketWaitScales(t *testing.T) {
	defer func(w, m time.Duration) { socketWait, socketWaitMax = w, m }(socketWait, socketWaitMax)
	socketWait, socketWaitMax = 200*time.Millisecond, time.Second
	slow := "echo 'phone-mediad: probing cameras'\nsleep 2\ntouch \"$2/" + svc.MediadSock + "\" \"$2/" + svc.MediadFramesSock + "\"\nexec sleep 60\n"
	bin, run, state := fakeServices(t, map[string]string{"phone-mediad": slow})
	s, err := startServices(bin, run, state, "", []string{"--sink", "auto"}, false, 1)
	if err == nil {
		s.stop()
		t.Fatal("a socket 2 s late was waited for past socketWaitMax at scale 1")
	}
	for _, want := range []string{"phone-mediad: its socket " + filepath.Join(run, svc.MediadSock), "it is still running (pid ",
		"the end of its log " + filepath.Join(run, "phone-mediad.log") + ":\n  phone-mediad: probing cameras"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("no %q in %q", want, err)
		}
	}
	bin, run, state = fakeServices(t, map[string]string{"phone-mediad": slow})
	s, err = startServices(bin, run, state, "", []string{"--sink", "auto"}, false, 4)
	if err != nil {
		t.Fatalf("at scale 4: %v", err)
	}
	s.stop()
}

// A service still starting when socketWait is up is waited for while its
// process runs: in release chain r100's make test (2026-11-30, every
// package's tests at once) phone-keystored had not served 3 s after the
// socket before it, and TestRunNativeApp's Shell gave up.
func TestAStartingServiceIsWaitedFor(t *testing.T) {
	slow := "sleep 4\ntouch \"$2/" + svc.KeystoredSock + "\"\nexec sleep 60\n"
	bin, run, state := fakeServices(t, map[string]string{"phone-keystored": slow})
	s, err := startServices(bin, run, state, "", []string{"--sink", "auto"}, false, 1)
	if err != nil {
		t.Fatalf("a service still running, its socket 4 s late: %v", err)
	}
	s.stop()
}

// A service that does not come up is named with how it ended and the end
// of what it wrote to its log in this run, not what an earlier run left in
// the same log.
func TestAFailedServiceSaysWhy(t *testing.T) {
	bin, run, state := fakeServices(t, map[string]string{
		"phone-keystored": "echo 'phone-keystored: open state/keystore/device.key: permission denied' >&2\nexit 3\n",
	})
	if err := os.WriteFile(filepath.Join(run, "phone-keystored.log"), []byte("phone-keystored: state in an earlier run\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := startServices(bin, run, state, "", []string{"--sink", "auto"}, false, 1)
	if err == nil {
		s.stop()
		t.Fatal("a service that exits at once came up")
	}
	t.Log(err)
	for _, want := range []string{"phone-keystored: its socket " + filepath.Join(run, svc.KeystoredSock), "it exited (exit status 3",
		"the end of its log " + filepath.Join(run, "phone-keystored.log") + ":\n  phone-keystored: open state/keystore/device.key: permission denied"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("no %q in %q", want, err)
		}
	}
	if strings.Contains(err.Error(), "earlier run") {
		t.Errorf("an earlier run's log in %q", err)
	}
}

// The Shell's own audiod plays and sets the card up as it is told: the
// board's PCM and UCM set-up on a phone whose SKU names them (privateAudio).
func TestPrivateAudiodSink(t *testing.T) {
	bin, run, state := fakeServices(t, map[string]string{
		"phone-audiod": "echo \"$*\" > \"$2/phone-audiod.args\"\ntouch \"$2/" + svc.AudiodSock + "\"\nexec sleep 60\n",
	})
	s, err := startServices(bin, run, state, "", []string{"--sink", "alsa:plughw:0,2", "--ucm-card", "hw:0", "--ucm-verb", "HiFi"}, false, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer s.stop()
	raw, _ := os.ReadFile(filepath.Join(run, "phone-audiod.args"))
	if got, want := strings.TrimSpace(string(raw)), "--run-dir "+run+" --sink alsa:plughw:0,2 --ucm-card hw:0 --ucm-verb HiFi"; got != want {
		t.Errorf("phone-audiod %q, want %q", got, want)
	}
}

// --service-goroutines: a line for each Go service that answers on its
// socket in the run directory; one that does not answer, or is not there,
// has none.
func TestServiceGoroutines(t *testing.T) {
	run := t.TempDir()
	for _, sock := range []string{svc.SmsdSock, svc.ImedSock} {
		go func() {
			_ = wire.Serve(filepath.Join(run, sock), func(string, json.RawMessage) (any, error) { return nil, nil })
		}()
	}
	silent, err := net.Listen("unix", filepath.Join(run, svc.AudiodSock))
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	go func() {
		for {
			c, err := silent.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	for _, sock := range []string{svc.SmsdSock, svc.ImedSock} {
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(filepath.Join(run, sock)); err == nil {
				break
			}
		}
	}
	var out strings.Builder
	printServiceGoroutines(run, &out)
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines %q, want one for each of the two services answering", out.String())
	}
	for _, l := range lines {
		f := strings.Fields(l)
		if len(f) != 2 || f[0] != strconv.Itoa(os.Getpid()) {
			t.Fatalf("line %q, want \"%d <goroutines>\"", l, os.Getpid())
		}
		if n, err := strconv.Atoi(f[1]); err != nil || n < 1 {
			t.Fatalf("line %q: goroutines", l)
		}
	}
}

// --keep-going after an in-place restart: the services an earlier image of
// the process started are its children, and the start over ends them.
func TestStopChildren(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopChildren()
	if err := syscall.Kill(cmd.Process.Pid, 0); err == nil {
		_ = cmd.Process.Kill()
		t.Fatal("the child still runs")
	}
}

// The services stopped while one waits to be started again (a service that
// failed to come up stops the rest): the next process is not left running,
// and stop did not wait for it.
func TestStopInARestartPause(t *testing.T) {
	bin, run, state := fakeServices(t, map[string]string{
		"phone-smsd": "echo run >> \"$2/phone-smsd.runs\"\n" +
			"if [ \"$(wc -l < \"$2/phone-smsd.runs\")\" -eq 1 ]; then touch \"$2/" + svc.SmsdSock + "\"; exit 1; fi\nexec sleep 60\n",
	})
	s, err := startServices(bin, run, state, "", []string{"--sink", "auto"}, false, 1)
	if err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Second); s.running("phone-smsd") && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	stopped := make(chan bool)
	go func() {
		s.stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("stop waited for the service started again in its pause")
	}
	if n := runs(t, run, "phone-smsd"); n > 2 || s.running("phone-smsd") {
		t.Errorf("phone-smsd ran %d times, running %v", n, s.running("phone-smsd"))
	}
}

// A non-zero exit is a crash, before the socket appears or after; so is a
// zero exit once the service has served.
func TestACrashedServiceIsRestarted(t *testing.T) {
	once := func(name, sock, first string) string {
		return "echo run >> \"$2/" + name + ".runs\"\n" +
			"if [ \"$(wc -l < \"$2/" + name + ".runs\")\" -eq 1 ]; then " + first + "; fi\n" +
			"touch \"$2/" + sock + "\"\nexec sleep 60\n"
	}
	bin, run, state := fakeServices(t, map[string]string{
		"phone-smsd": once("phone-smsd", svc.SmsdSock, "exit 1"),
		"phone-nfcd": once("phone-nfcd", svc.NfcdSock, "touch \"$2/"+svc.NfcdSock+"\"; exit 0"),
	})
	s, err := startServices(bin, run, state, "", []string{"--sink", "auto"}, false, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer s.stop()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && runs(t, run, "phone-nfcd") < 2 {
		time.Sleep(50 * time.Millisecond)
	}
	for _, name := range []string{"phone-smsd", "phone-nfcd"} {
		if n := runs(t, run, name); n != 2 || s.hasDeclined(name) {
			t.Errorf("%s ran %d times, declined %v", name, n, s.hasDeclined(name))
		}
	}
}
