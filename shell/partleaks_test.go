package shell

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kario-os/kario/svc"
	"github.com/kario-os/kario/ui"
	"github.com/kario-os/kario/wire"
)

// A part ends with the phone as a fresh boot left it: in one Shell (a
// serial make selftest, the baselines recorded) the parts after it see
// what it leaves, on a stack of its own (--parallel) none does. Night pass
// 209: the metered Wi-Fi case ended #part update on Kario-Office, and every
// later part's status bar showed Wi-Fi. What a part leaves fails its last case
// that ran, naming the item and both values; a part that puts back what it
// changed passes, and one does not answer for what the part before it left.
func TestPartEndsAsTheBootLeftIt(t *testing.T) {
	if !alone(t) {
		return
	}
	const (
		join    = "wifi-join Kario-Office kario1234\n"
		station = "#part a leaves Wi-Fi: on Kario-Office (a fresh boot: on no network)"
		known   = "#part a leaves known Wi-Fi networks with Kario-Office (unlike a fresh boot)"
	)
	for _, s := range []struct {
		name, script, only, cases string
		leaks                     []string
	}{
		{"joined", "sleep 10\n#part a\n== joins\n" + join + "#part b\n== b1\nsleep 10\n", "",
			"joins FAIL, b1 PASS", []string{station, known}},
		{"joined, the part's last case skipped", "sleep 10\n#part a\n== joins\n" + join + "== later\nrequire-env KARIO_TEST_NEVER_SET\nkey f4\n#part b\n== b1\nsleep 10\n", "",
			"joins FAIL, later SKIP, b1 PASS", []string{station, known}},
		{"forgotten again", "sleep 10\n#part a\n== joins\n" + join + "wifi-forget Kario-Office\n#part b\n== b1\nsleep 10\n", "",
			"joins PASS, b1 PASS", nil},
		{"at the end of a part on its own", "sleep 10\n#part a\n== joins\n" + join, "",
			"joins FAIL", []string{station, known}},
		{"with --only", "sleep 10\n#part a\n== joins\n" + join + "== forgets\nwifi-forget Kario-Office\n#part b\n== b1\nsleep 10\n", "joins|b1",
			"joins PASS, forgets SKIP, b1 PASS", nil},
		{"the clock kept for the part's next case", "sleep 10\n#part a\n== moves\ntimeshift 60\n# clock kept for: back\n#part b\n== b1\nsleep 10\n#part a\n== back\nclock-reset\n", "",
			"moves PASS, b1 PASS, back PASS", nil},
		{"the clock left moved", "sleep 10\n#part a\n== moves\ntimeshift 60\n#part b\n== b1\nsleep 10\n", "",
			"moves FAIL, b1 PASS", []string{"#part a leaves clock: 1m0s ahead (a fresh boot: the machine's)"}},
	} {
		t.Run(s.name, func(t *testing.T) {
			var out strings.Builder
			r := &Runner{C: snapCore(t), Out: &out}
			if s.only != "" {
				r.Only = regexp.MustCompile(s.only)
			}
			ok := r.Run(s.script)
			if line := caseLine(r.Cases); line != s.cases || ok != (s.leaks == nil) {
				t.Fatalf("cases %s (run passed %v)\n%s", line, ok, out.String())
			}
			var msg string
			for _, c := range r.Cases {
				if c.Status == "FAIL" {
					msg = c.Message
				}
			}
			for _, l := range s.leaks {
				if !strings.HasPrefix(msg, "ends its part unlike a fresh boot: ") || !strings.Contains(msg, l) {
					t.Errorf("the failure says %q, not %q", msg, l)
				}
			}
			if s.only != "" && !strings.Contains(out.String(), station) {
				t.Errorf("with --only the leak is not reported:\n%s", out.String())
			}
		})
	}
}

// A banner still up as a part ends is on the next part's first snapshot,
// though its notification is gone (a serial run: ota off took the
// update's notification away, and the calendar's month view showed its
// banner). One that goes by itself, as a notification's does in 4 s, is
// waited out past the grace; one that stays is left.
func TestPartLeavesNoBannerUp(t *testing.T) {
	if !alone(t) {
		return
	}
	c := snapCore(t)
	for _, s := range []struct {
		up    time.Duration
		leaks bool
	}{{time.Minute, true}, {4 * time.Second, false}} {
		r := &Runner{C: c, Out: &strings.Builder{}}
		r.bootState = r.partState()
		r.enterPart("update")
		c.banner = &banner{title: "System · System update installed", until: time.Now().Add(s.up)}
		leaks := strings.Join(r.partLeaks(false), "\n")
		want := "#part update leaves the banner: System · System update installed (a fresh boot: none)"
		if s.leaks && leaks != want || !s.leaks && leaks != "" {
			t.Errorf("a banner up for %v leaves %q", s.up, leaks)
		}
		c.banner = nil
	}
}

// A case outside #part phone that adds a call to telephonyd's log fails
// its part, named: the log cannot be cleaned on the phone, and the parts'
// recent calls differ whether they run in one Shell or each on its own
// (night pass 219: the case of a call while a message is sending, at the
// end of #part sms, put its caller under 47-sim-pin's dialog). The phone
// part's own calls are its, as
// are svccrash's (callParts) and those of a case that says why it keeps
// them (callsKept).
func TestPartCallsStayInThePhonePart(t *testing.T) {
	if !alone(t) {
		return
	}
	c := snapCore(t)
	var mu sync.Mutex
	var calls []ui.TelLogEntry
	if _, err := wire.ServeHub(filepath.Join(c.cfg.RunDir, svc.TelephonydSock), func(method string, _ json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		return calls, nil
	}); err != nil {
		t.Fatal(err)
	}
	c.tel = &telStatus{}
	ring := func(number string, at int64) {
		mu.Lock()
		calls = append(calls, ui.TelLogEntry{Number: number, Dir: "in", Result: "answered", At: at})
		mu.Unlock()
	}
	for i, s := range []struct {
		part  string
		kept  bool
		fails bool
	}{{"sms", false, true}, {"phone", false, false}, {"svccrash", false, false}, {"sms", true, false}} {
		r := &Runner{C: c, Out: &strings.Builder{}}
		r.bootState = r.partState()
		r.enterPart(s.part)
		r.caseCalls(true, "")
		ring("13800000002", int64(i))
		r.keepsCalls = s.kept
		r.caseCalls(true, "a call while sending")
		r.keepsCalls = false
		r.caseCalls(false, "quiet")
		leaks := strings.Join(r.partLeaks(false), "\n")
		want := `#part sms adds calls to telephonyd's log, which cannot be cleaned on the phone: "a call while sending" (13800000002)`
		if s.fails && !strings.Contains(leaks, want) || !s.fails && leaks != "" {
			t.Errorf("#part %s (calls kept %v) leaves %q", s.part, s.kept, leaks)
		}
	}
}
