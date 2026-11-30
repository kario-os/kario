package shell

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kario-os/kario/audio"
	"github.com/kario-os/kario/ime"
	"github.com/kario-os/kario/svc"
	"github.com/kario-os/kario/ui"
	"github.com/kario-os/kario/wire"
)

// fakeProc is one process of a stand-in system service: it serves path and
// pushes events to its subscribers until it dies as a killed service does
// (crash): its connections break at once, with nothing said.
type fakeProc struct {
	ln    net.Listener
	mu    sync.Mutex
	conns []*wire.Conn
	subs  []*wire.Conn
	asked []string
}

func startFakeProc(t *testing.T, path string, h wire.Handler) *fakeProc {
	t.Helper()
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	p := &fakeProc{ln: ln}
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			c := wire.New(nc)
			p.mu.Lock()
			p.conns = append(p.conns, c)
			p.mu.Unlock()
			go wire.ServeConn(c, func(method string, params json.RawMessage) (any, error) {
				p.mu.Lock()
				p.asked = append(p.asked, method)
				if method == wire.Subscribe {
					p.subs = append(p.subs, c)
				}
				p.mu.Unlock()
				if method == wire.Subscribe {
					return map[string]bool{"ok": true}, nil
				}
				return h(method, params)
			})
		}
	}()
	t.Cleanup(p.crash)
	return p
}

func (p *fakeProc) event(v any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.subs {
		_ = c.Send(v)
	}
}

func (p *fakeProc) was(method string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Contains(p.asked, method)
}

func (p *fakeProc) crash() {
	p.ln.Close()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		c.Close()
	}
}

// fakeTelephonyd answers as a telephonyd process that has these calls.
func fakeTelephonyd(t *testing.T, c *Core, calls ...ui.TelCall) *fakeProc {
	return startFakeProc(t, c.telSock(), func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case svc.TelStatus:
			return telStatus{Registered: true, Operator: "Kario Mobile", Sim: "ready", Radio: true}, nil
		case svc.TelCalls:
			return append([]ui.TelCall{}, calls...), nil
		}
		return map[string]bool{"ok": true}, nil
	})
}

// telRig is a Shell with a stand-in dialer and a first telephonyd process
// that told it of these calls.
func telRig(t *testing.T, calls ...ui.TelCall) (*callRig, *fakeProc) {
	r := &callRig{t: t, c: loopCore(t, t.TempDir())}
	r.dialer = &App{M: &Manifest{ID: appDialer, Name: "Phone", Icon: "P", Permissions: []string{ui.PermPhone}}, running: true, ready: true,
		out: make(chan outbound, appOutQueue)}
	r.loop(func() {
		r.c.apps = append(r.c.apps, r.dialer)
		r.dialer.stack = []*View{newView(ui.Screen{ID: "main"})}
	})
	p := fakeTelephonyd(t, r.c)
	until(t, r.c, "the telephony subscription", func() bool { return r.c.tel != nil && p.was(wire.Subscribe) })
	for _, call := range calls {
		p.event(map[string]any{"event": svc.TelEventCall, "call": call})
	}
	until(t, r.c, "the calls", func() bool { return len(r.c.cells) == len(calls) })
	r.sent()
	return r, p
}

func (r *callRig) incomingUp() bool {
	return slices.ContainsFunc(r.c.overlays, func(o overlay) bool { _, ok := o.(*cellIncomingOverlay); return ok })
}

// telephonyd killed mid-call and while a call rang (selftest part svccrash):
// the process that comes back has neither. The Shell used to keep both
// forever: the call screen, the status bar's mark, the incoming screen, the
// ringtone. The connected call now ends as failed, saying why; the one
// that rang is a missed call.
func TestTelephonydRestartEndsTheCallsItLost(t *testing.T) {
	active := ui.TelCall{ID: "c1", Number: "152", Dir: "out", State: "active", Connected: time.Now().Unix() - 30}
	ringing := ui.TelCall{ID: "c2", Number: "13800000002", Dir: "in", State: "incoming"}
	r, p := telRig(t, active, ringing)
	r.loop(func() {
		if r.c.cellStatus() == "" || !r.incomingUp() {
			t.Fatalf("before: status %q, incoming screen %v", r.c.cellStatus(), r.incomingUp())
		}
	})
	p.crash()
	fakeTelephonyd(t, r.c)
	until(t, r.c, "the lost calls ended", func() bool { return len(r.c.cells) == 0 })
	r.loop(func() {
		if r.c.cellStatus() != "" || r.incomingUp() || r.c.ringing() || len(r.c.sysWant) > 0 {
			t.Errorf("after: status %q, incoming screen %v, ringing %v, sounds wanted %v", r.c.cellStatus(), r.incomingUp(), r.c.ringing(), r.c.sysWant)
		}
		if !slices.ContainsFunc(r.c.notifs, func(n *notif) bool { return n.n.ID == "missed:13800000002" }) {
			t.Error("the call that rang is not a missed call")
		}
	})
	var ended ui.TelCall
	for _, ev := range r.sent() {
		if v, ok := strings.CutPrefix(ev, ui.EventTelCall+" "); ok && json.Unmarshal([]byte(v), &ended) == nil && ended.ID == "c1" {
			break
		}
	}
	if ended.State != "ended" || ended.Reason != "failed" || ended.Error == "" {
		t.Errorf("the dialer was told %+v of the connected call, want it ended as failed with a reason", ended)
	}
}

// A telephonyd that comes back with the call still up (a modem that kept
// it) keeps it on screen; one that does not come back at all ends it after
// telLostGrace.
func TestTelephonydRestartKeepsTheCallsItHas(t *testing.T) {
	active := ui.TelCall{ID: "c1", Number: "152", Dir: "out", State: "active", Connected: time.Now().Unix() - 30}
	r, p := telRig(t, active)
	p.crash()
	p = fakeTelephonyd(t, r.c, active)
	until(t, r.c, "the new process's calls", func() bool { return r.c.tel != nil && p.was(svc.TelCalls) })
	// Its answers come in any order; the one to calls is in by now.
	time.Sleep(300 * time.Millisecond)
	r.loop(func() {
		if r.c.cells["c1"].State != "active" {
			t.Fatalf("the call the new process has: %+v", r.c.cells)
		}
	})
	p.crash()
	lost := time.Now()
	until(t, r.c, "the call ended without telephonyd", func() bool { return len(r.c.cells) == 0 })
	if d := time.Since(lost); d < telLostGrace-time.Second {
		t.Errorf("the call ended %v after telephonyd went, before its grace of %v", d, telLostGrace)
	}
}

// A dialer opened while telephonyd restarted could not read the call log
// and said "No calls yet" until something made it read again. Once the
// new process answers, the Shell now tells it to read the log again.
func TestDialerHearsTelephonydBack(t *testing.T) {
	r, p := telRig(t)
	p.crash()
	until(t, r.c, "telephonyd gone", func() bool { return r.c.tel == nil })
	if slices.Contains(r.sent(), ui.EventTelLog+" ") {
		t.Fatal("the dialer was told to read the call log while telephonyd was away")
	}
	fakeTelephonyd(t, r.c)
	until(t, r.c, "the new process's status", func() bool { return r.c.tel != nil })
	if sent := r.sent(); !slices.Contains(sent, ui.EventTelLog+" ") {
		t.Fatalf("after the restart the dialer was sent %q, no %s", sent, ui.EventTelLog)
	}
}

// The card pack, back in front while phone-nfcd restarted, could not read
// the cards and said the phone had no NFC until something made it read
// again. Once the new process is there, the Shell now tells it to.
func TestCardPackHearsNfcdBack(t *testing.T) {
	c := loopCore(t, t.TempDir())
	cards := &App{M: &Manifest{ID: appCards, Name: "Cards", Permissions: []string{ui.PermSystem}}, running: true, ready: true, out: make(chan outbound, appOutQueue)}
	_ = c.onLoop(func() error { c.apps = append(c.apps, cards); return nil })
	nfcd := func(string, json.RawMessage) (any, error) { return map[string]bool{"ok": true}, nil }
	p := startFakeProc(t, c.nfcSock(), nfcd)
	until(t, c, "the NFC subscription", func() bool { return c.nfc.up && p.was(wire.Subscribe) })
	heard := func() bool {
		told := false
		for len(cards.out) > 0 {
			if o := <-cards.out; o.m.T == ui.MsgEvent && o.m.Event == ui.EventNFCState {
				told = true
			}
		}
		return told
	}
	heard()
	p.crash()
	until(t, c, "phone-nfcd gone", func() bool { return !c.nfc.up })
	if heard() {
		t.Fatal("the card pack was told to read the cards while phone-nfcd was away")
	}
	startFakeProc(t, c.nfcSock(), nfcd)
	until(t, c, "the new process", func() bool { return c.nfc.up })
	if !heard() {
		t.Fatalf("after the restart the card pack was not sent %s", ui.EventNFCState)
	}
}

// phone-audiod killed while music played and a call's voice sounded
// (selftest part svccrash): the music app used to show playing forever and
// the call stayed silent once a new audiod ran. The app now learns its
// stream stopped, and the voice, still wanted, plays on the new process.
func TestAudiodRestartStopsAppStreamsAndStartsSystemSoundsAgain(t *testing.T) {
	c := loopCore(t, t.TempDir())
	sock := filepath.Join(c.cfg.RunDir, svc.AudiodSock)
	var mu sync.Mutex
	n := 0
	audiod := func(method string, _ json.RawMessage) (any, error) {
		if method == "play" {
			mu.Lock()
			defer mu.Unlock()
			n++
			return audio.Stream{ID: fmt.Sprintf("s%d", n), App: "system", Category: audio.Call, State: ui.PlayPlaying}, nil
		}
		return map[string]bool{"ok": true}, nil
	}
	p := startFakeProc(t, sock, audiod)
	music := &App{M: &Manifest{ID: "com.phone.music", Name: "Music"}, running: true, ready: true, out: make(chan outbound, appOutQueue)}
	_ = c.onLoop(func() error { c.apps = append(c.apps, music); return nil })
	until(t, c, "the audio subscription", func() bool { return c.audioUp && p.was(wire.Subscribe) })
	p.event(map[string]any{"event": svc.AudioEventStream, "stream": audio.Stream{ID: "m1", App: "com.phone.music", Category: audio.Media, State: ui.PlayPlaying}})
	until(t, c, "the music stream", func() bool { _, ok := c.streams["m1"]; return ok })
	_ = c.onLoop(func() error { c.sound("voice:c1", "voice", audio.Call); return nil })
	first := ""
	until(t, c, "the call's voice", func() bool { first = c.sysStream["voice:c1"]; return first != "" })
	for len(music.out) > 0 {
		<-music.out
	}

	p.crash()
	p = startFakeProc(t, sock, audiod)
	until(t, c, "the call's voice on the new process", func() bool { id := c.sysStream["voice:c1"]; return id != "" && id != first })
	_ = c.onLoop(func() error {
		if len(c.streams) != 0 || c.nowPlaying() != nil {
			t.Errorf("the old process's streams are still playing: %+v", c.streams)
		}
		return nil
	})
	var told audio.Stream
	for len(music.out) > 0 {
		if o := <-music.out; o.m.Event == ui.EventAudio {
			_ = json.Unmarshal([]byte(o.m.Value), &told)
		}
	}
	if told.ID != "m1" || told.State != ui.PlayStopped {
		t.Errorf("the music app was told %+v, want m1 stopped", told)
	}
}

// phone-mediad killed during a Hongyan call (selftest part svccrash): the
// Shell used to keep counting the call (the status bar's mark, the media
// keys, no notification sound) and the app never learned, its call screen up on a call nobody
// carried. The call now ends with the process and the app is told why; a
// call the app ended itself is not ended again.
func TestMediadRestartEndsTheAppsCalls(t *testing.T) {
	c := loopCore(t, t.TempDir())
	sock := filepath.Join(c.cfg.RunDir, svc.MediadSock)
	var mu sync.Mutex
	n := 0
	mediad := func(method string, _ json.RawMessage) (any, error) {
		if method == svc.MediaCallStart {
			mu.Lock()
			defer mu.Unlock()
			n++
			id := fmt.Sprintf("call%d", n)
			return ui.CallStartResult{CallID: id, Local: id + ".local", Remote: id + ".remote"}, nil
		}
		return map[string]int{"seconds": 1}, nil
	}
	p := startFakeProc(t, sock, mediad)
	chat := &App{M: &Manifest{ID: "com.phone.chat", Name: "Hongyan"}, running: true, ready: true, out: make(chan outbound, appOutQueue)}
	_ = c.onLoop(func() error { c.apps = append(c.apps, chat); return nil })
	ask := func(cp string, args any) {
		t.Helper()
		raw, _ := json.Marshal(args)
		var err error
		answered := false
		_ = c.onLoop(func() error {
			c.broker.dispatch(chat, ui.Msg{Cap: cp, Args: raw}, func(_ any, e error) { err, answered = e, true })
			return nil
		})
		until(t, c, "the answer to "+cp, func() bool { return answered })
		if err != nil {
			t.Fatalf("%s: %v", cp, err)
		}
	}
	told := func() []string {
		var ev []string
		for len(chat.out) > 0 {
			if o := <-chat.out; o.m.Event == ui.EventCallEnded {
				ev = append(ev, o.m.Value+" "+o.m.Text)
			}
		}
		return ev
	}

	ask(ui.CapCallStart, ui.CallStartArgs{Peer: "zhangsan", Video: true})
	ask(ui.CapCallEnd, ui.CallControlArgs{CallID: "call1"})
	ask(ui.CapCallStart, ui.CallStartArgs{Peer: "zhangsan", Video: true})
	_ = c.onLoop(func() error {
		if _, kind := c.statusMid(); len(c.calls) != 1 || kind != "call" {
			t.Fatalf("before: calls %v, status bar %q", c.calls, kind)
		}
		return nil
	})
	p.crash()
	startFakeProc(t, sock, mediad)
	until(t, c, "the lost call ended", func() bool { return len(c.calls) == 0 })
	_ = c.onLoop(func() error {
		if mid, kind := c.statusMid(); kind == "call" {
			t.Errorf("after: the status bar still shows %q", mid)
		}
		return nil
	})
	if ev := told(); len(ev) != 1 || ev[0] != "call2 "+tr.T("the media service stopped") {
		t.Errorf("the app was told %q, want call2 ended once, saying why", ev)
	}
}

// phone-nfcd killed while an app read a card held to the phone: the sheet
// "Keep the card on the phone" used to stay up over a session no process
// had, until the user pressed Back (it waited for nfcd's reader.end). It
// now goes with the process, and the app's next exchange is refused.
func TestNfcdRestartEndsTheReaderSheet(t *testing.T) {
	c := loopCore(t, t.TempDir())
	nfcd := func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case svc.NFCReaderOpen:
			return map[string]string{"session": "r1"}, nil
		case svc.NFCReaderWait:
			return ui.NFCTag{UID: "04C0FFEE", ISODep: true, Session: "r1"}, nil
		}
		return map[string]bool{"ok": true}, nil
	}
	p := startFakeProc(t, c.nfcSock(), nfcd)
	until(t, c, "the NFC subscription", func() bool { return c.nfc.up && p.was(wire.Subscribe) })
	wallet := &App{M: &Manifest{ID: "com.phone.wallet", Name: "Wallet", Permissions: []string{ui.PermNFC}}, running: true, ready: true,
		out: make(chan outbound, appOutQueue)}
	var tag ui.NFCTag
	var err error
	answered := false
	_ = c.onLoop(func() error {
		c.apps, c.fg = append(c.apps, wallet), wallet
		c.nfcRead(wallet, ui.NFCReadArgs{}, func(v any, e error) { tag, _ = v.(ui.NFCTag); err, answered = e, true })
		return nil
	})
	until(t, c, "the card read", func() bool { return answered })
	_ = c.onLoop(func() error {
		if err != nil || tag.Session != "r1" || c.nfc.reader == nil || !c.nfc.reader.kept {
			t.Fatalf("before: %+v, %v; sheet %+v", tag, err, c.nfc.reader)
		}
		return nil
	})
	p.crash()
	startFakeProc(t, c.nfcSock(), nfcd)
	until(t, c, "the reader sheet gone", func() bool {
		return c.nfc.reader == nil && !slices.ContainsFunc(c.overlays, func(o overlay) bool { _, ok := o.(*readerOverlay); return ok })
	})
	refused := false
	_ = c.onLoop(func() error {
		c.nfcTransceive(wallet, ui.NFCTransceiveArgs{Session: "r1", APDU: "00B0950000"}, func(_ any, e error) { refused = e != nil })
		return nil
	})
	if !refused {
		t.Error("an exchange on the lost session was not refused")
	}
}

// TestImedLostMidWordKeepsTheKey: imed dies half-way through a word; the
// next key was for that word and must not reach the field (Backspace
// deleting committed text, Enter sending the message). The key after it
// goes to the built-in engine.
func TestImedLostMidWordKeepsTheKey(t *testing.T) {
	for _, name := range []string{"backspace", "enter"} {
		sock := filepath.Join(t.TempDir(), svc.ImedSock)
		p := startFakeProc(t, sock, func(method string, _ json.RawMessage) (any, error) {
			if method == svc.IMEKey {
				return imeKeyReply{Handled: true, State: ime.State{Keypad: ime.QWERTY, Mode: ime.Zh, Composing: true, Active: true,
					Preedit: "bei", Rows: []ime.Row{{Items: []string{"x", "y"}, Active: true, Numbered: true}}}}, nil
			}
			return ime.State{Keypad: ime.QWERTY, Mode: ime.Zh}, nil
		})
		c := newIMEClient(sock, "", ime.QWERTY, t.Logf)
		if ok, _ := c.Handle(ime.Key{Name: "rune", Rune: 'b'}); !ok || !c.Remote() || !c.Composing() {
			t.Fatalf("handled=%v remote=%v composing=%v, want a composition in imed", ok, c.Remote(), c.Composing())
		}
		p.crash()
		ok, text := c.Handle(ime.Key{Name: name, Before: "ok"})
		if !ok || text != "" {
			t.Errorf("%s after imed died mid-word: handled=%v text=%q, want it kept from the field", name, ok, text)
		}
		if c.Composing() || len(c.Rows()) != 0 || c.Remote() {
			t.Errorf("%s: composing=%v rows=%v remote=%v, want the lost word's bar gone", name, c.Composing(), c.Rows(), c.Remote())
		}
		if ok, _ := c.Handle(ime.Key{Name: "enter", Before: "ok"}); ok {
			t.Errorf("enter after %s: handled by the built-in engine, want it for the field", name)
		}
	}
}
