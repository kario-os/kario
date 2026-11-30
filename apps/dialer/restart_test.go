package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/kario-os/kario/ui"
)

var (
	logAwayText = tr.T("Recent calls are not available right now. They will show again by themselves.")
	noCallsText = tr.T("No calls yet")
	telRefused  = errors.New("telephonyd unavailable: dial unix telephonyd.sock: connect: connection refused")
	missedCall  = []ui.TelLogEntry{{Number: "13800000002", Dir: "in", Result: "missed", At: 1}}
)

// Opened while phone-telephonyd restarts, the dialer could not read the
// call log and said "No calls yet" until something made it read again. It
// now says the recent calls are not there yet, and shows them once the
// Shell's tel.log event says telephonyd answers again.
func TestStartedWhileTelephonydRestarts(t *testing.T) {
	f := &fakePages{refuse: map[string]error{ui.CapTelLog: telRefused}, answers: map[string]any{ui.CapTelLog: missedCall}}
	d := newDialer(f)
	d.reload(f.Reset)
	if s := text(f.top()); !strings.Contains(s, logAwayText) || strings.Contains(s, noCallsText) {
		t.Fatalf("opened with telephonyd away: %q", s)
	}
	delete(f.refuse, ui.CapTelLog)
	d.event(ui.EventTelLog, "")
	if s := text(f.top()); !strings.Contains(s, "13800000002") || strings.Contains(s, logAwayText) {
		t.Fatalf("telephonyd back: %q", s)
	}
}

// A call log read before stays while telephonyd restarts: Refresh (or
// coming back to the dialer) does not empty it; the tel.log event reads
// the new one.
func TestCallLogStaysWhileTelephonydRestarts(t *testing.T) {
	f := &fakePages{refuse: map[string]error{}, answers: map[string]any{ui.CapTelLog: missedCall}}
	d := newDialer(f)
	d.reload(f.Reset)
	f.refuse[ui.CapTelLog] = telRefused
	d.action(sdkAction("main", "refresh"))
	if s := text(f.top()); !strings.Contains(s, "13800000002") || strings.Contains(s, noCallsText) || strings.Contains(s, logAwayText) {
		t.Fatalf("telephonyd away: %q", s)
	}
	delete(f.refuse, ui.CapTelLog)
	f.answers[ui.CapTelLog] = append([]ui.TelLogEntry{{Number: "152", Dir: "out", Result: "outgoing", At: 2}}, missedCall...)
	d.event(ui.EventTelLog, "")
	if s := text(f.top()); !strings.Contains(s, "152") || !strings.Contains(s, "13800000002") {
		t.Fatalf("telephonyd back: %q", s)
	}
}
