package nfcd

import (
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kario-os/kario/hal/nfc"
	"github.com/kario-os/kario/hal/se"
	"github.com/kario-os/kario/svc"
	"github.com/kario-os/kario/ui"
)

const (
	walletID = "com.phone.wallet"
	// walletKey is the wallet as the element's rules name it.
	walletKey = "C0FFEE"
)

var seCard = svc.NFCAppCard{App: walletID, AppName: "Feiqian", Card: "transit", Name: "Feiqian transit card", Category: ui.NFCOther,
	AIDs: []string{transitAID}, Express: true, SE: true}

func (w *world) commands() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cmds
}

func (w *world) purse(t *testing.T) int {
	t.Helper()
	return w.must(svc.NFCSimSE, svc.NFCSimSEArgs{AID: transitAID, Read: true}).(svc.NFCSimSERes).Balance
}

// The card's se setting decides where a gate's commands go: to the app
// (host card emulation), or to the purse in the element, which the app
// never hears of.
func TestRoutingFollowsTheCard(t *testing.T) {
	w := newWorld(t, t.TempDir())
	w.must(svc.NFCSimSE, svc.NFCSimSEArgs{AID: transitAID, Balance: 500, Allow: []string{walletKey}})
	gate := svc.NFCTapArgs{Kind: "gate", Name: "metro", AID: transitAID, Fare: 200}
	hce := seCard
	hce.SE = false
	w.policy(false, true, hce)
	w.tap(t, gate, true, "Feiqian transit card")
	if n, b := w.commands(), w.purse(t); n != 3 || w.balance != 1800 || b != 500 {
		t.Fatalf("an HCE card: the app got %d commands, its balance %d, the element's purse %d", n, w.balance, b)
	}
	w.policy(false, true, seCard)
	if r := w.tap(t, gate, true, "Feiqian transit card"); !r.OK || r.Card != walletID+"/transit" {
		t.Fatalf("the card in the element: %+v", r)
	}
	if n, b := w.commands(), w.purse(t); n != 3 || w.balance != 1800 || b != 300 {
		t.Fatalf("the card in the element: the app got %d more commands, the element's purse %d", n-3, b)
	}
	if st := w.must(svc.NFCState, nil).(ui.NFCState); len(st.Cards) != 1 || !st.Cards[0].SE {
		t.Fatalf("the card pack does not see the card is in the element: %+v", st.Cards)
	}
	w.policy(false, true, hce)
	w.tap(t, gate, true, "Feiqian transit card")
	if n, b := w.commands(), w.purse(t); n != 6 || b != 300 {
		t.Fatalf("back to HCE: the app got %d commands, the element's purse %d", n, b)
	}
}

// With the screen off and the phone locked, the express transit card in
// the element pays the gate while its app answers nothing (frozen, not
// running); the same card on the host times out.
func TestGateWithTheAppSilent(t *testing.T) {
	w := newWorld(t, t.TempDir())
	w.must(svc.NFCSimSE, svc.NFCSimSEArgs{AID: transitAID, Balance: 500})
	w.mu.Lock()
	w.silent = true
	w.mu.Unlock()
	w.policy(true, false, seCard)
	w.must(svc.NFCSet, ui.NFCSetArgs{Key: ui.NFCSetExpress, Card: walletID + "/transit"})
	gate := svc.NFCTapArgs{Kind: "gate", Name: "metro", AID: transitAID, Fare: 200}
	if r := w.tap(t, gate, true, "Feiqian transit card"); !r.OK {
		t.Fatalf("the element with the app silent: %+v", r)
	}
	if n, b := w.commands(), w.purse(t); n != 0 || b != 300 {
		t.Fatalf("the app got %d commands, the purse holds %d", n, b)
	}
	hce := seCard
	hce.SE = false
	w.policy(true, false, hce)
	if r := w.tap(t, gate, false, "Feiqian transit card"); r.Reason != "timeout" {
		t.Fatalf("the HCE card with the app silent: %+v", r)
	}
}

// Without an element (any controller but the simulated one today) an se
// card's AIDs go nowhere: never to the host, whose app would answer for
// the element.
func TestNoElementNoRoute(t *testing.T) {
	b := &noElement{Sim: nfc.NewSim()}
	w := newWorldOn(t, t.TempDir(), b.Sim, b)
	w.policy(false, true, seCard, walletCards[1])
	r := w.sim.Tap(nfc.TransitGate{Name: "metro", AID: []byte{0xF0, 0x46, 0x51, 0x54, 0x52, 0x41}, Fare: 200}, 500*time.Millisecond)
	if r.OK || !strings.Contains(r.Note, "6A82") || w.commands() != 0 {
		t.Fatalf("an se card with no element: %+v, the app got %d commands", r, w.commands())
	}
	if out := w.must(svc.NFCSEReaders, svc.NFCSEArgs{App: walletID}).([]ui.SEReader); len(out) != 0 {
		t.Fatalf("readers without an element: %+v", out)
	}
	if _, err := w.call(svc.NFCSEOpen, svc.NFCSEArgs{App: walletID, Identity: walletKey, Reader: "eSE1"}); err == nil || err.Error() != ui.ErrSENoReader {
		t.Fatalf("a session without an element: %v", err)
	}
}

// noElement is a controller with card emulation and no secure element (an
// NCI one today).
type noElement struct{ *nfc.Sim }

func (w *world) seCall(t *testing.T, method string, a svc.NFCSEArgs, want string) any {
	t.Helper()
	out, err := w.call(method, a)
	got := ""
	if err != nil {
		got = err.Error()
	}
	if got != want {
		t.Fatalf("%s %+v: %q, want %q", method, a, got, want)
	}
	return out
}

func TestAppSessions(t *testing.T) {
	w := newWorld(t, t.TempDir())
	w.must(svc.NFCSimSE, svc.NFCSimSEArgs{AID: transitAID, Balance: 500, Allow: []string{walletKey}})
	if out := w.must(svc.NFCSEReaders, svc.NFCSEArgs{App: walletID}).([]ui.SEReader); len(out) != 1 || out[0] != (ui.SEReader{Name: "eSE1", Present: true}) {
		t.Fatalf("readers: %+v", out)
	}
	me := svc.NFCSEArgs{App: walletID, Identity: walletKey, Reader: "eSE1"}
	w.seCall(t, svc.NFCSEOpen, svc.NFCSEArgs{App: walletID, Identity: walletKey, Reader: "SIM1"}, ui.ErrSENoReader)
	me.Session = w.seCall(t, svc.NFCSEOpen, me, "").(ui.SESession).Session
	me.AID = transitAID
	ch := w.seCall(t, svc.NFCSEChannel, me, "").(ui.SEChannel)
	if ch.Select != "9000" {
		t.Fatalf("the SELECT's answer: %q", ch.Select)
	}
	me.Channel = ch.Channel
	balance := func(cmd []byte) int {
		t.Helper()
		a := me
		a.APDU = hex.EncodeToString(cmd)
		r, _ := hex.DecodeString(w.seCall(t, svc.NFCSETransmit, a, "").(ui.SETransmitRes).APDU)
		if nfc.SW(r) != 0x9000 || len(r) != 6 {
			t.Fatalf("% X: % X", cmd, r)
		}
		return int(binary.BigEndian.Uint32(r))
	}
	if b := balance(nfc.GetBalance); b != 500 {
		t.Fatalf("balance %d", b)
	}
	if b := balance(se.Credit(1000)); b != 1500 || w.purse(t) != 1500 {
		t.Fatalf("after a top-up: %d", b)
	}

	// Refusals: another app (the rules name only the wallet), an applet
	// not there, MANAGE CHANNEL, a handle of another app.
	other := svc.NFCSEArgs{App: "com.example.game", Identity: "BADBAD", Reader: "eSE1"}
	other.Session = w.seCall(t, svc.NFCSEOpen, other, "").(ui.SESession).Session
	other.AID = transitAID
	w.seCall(t, svc.NFCSEChannel, other, ui.ErrSEDenied)
	gone := []byte{0xF0, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06}
	w.must(svc.NFCSimSE, svc.NFCSimSEArgs{AID: hex.EncodeToString(gone), Allow: []string{walletKey}})
	w.e.se.el.Install(gone, nil)
	a := me
	a.AID = hex.EncodeToString(gone)
	w.seCall(t, svc.NFCSEChannel, a, ui.ErrSENoApplet)
	a = me
	a.APDU = "0070000001"
	w.seCall(t, svc.NFCSETransmit, a, ui.ErrSEForbidden)
	a.APDU = hex.EncodeToString(nfc.Select([]byte{0xF0, 0x01, 0x02, 0x03, 0x04}))
	w.seCall(t, svc.NFCSETransmit, a, ui.ErrSEForbidden)
	stolen := other
	stolen.Channel, stolen.APDU = me.Channel, hex.EncodeToString(nfc.GetBalance)
	w.seCall(t, svc.NFCSETransmit, stolen, ui.ErrSEClosed)
	stolen.Session = me.Session
	w.seCall(t, svc.NFCSEChannel, stolen, ui.ErrSEClosed)
	w.seCall(t, svc.NFCSEClose, stolen, "")
	if s, c := w.e.se.held(walletID); s != 1 || c != 1 {
		t.Fatalf("another app closed the wallet's session: %d sessions, %d channels", s, c)
	}

	// Sessions per app; channels of the whole element.
	for range ui.MaxSESessions - 1 {
		w.seCall(t, svc.NFCSEOpen, me, "")
	}
	w.seCall(t, svc.NFCSEOpen, me, ui.ErrSESessions)
	for range se.MaxChannels - 1 {
		w.seCall(t, svc.NFCSEChannel, me, "")
	}
	w.seCall(t, svc.NFCSEChannel, me, ui.ErrSENoChannel)

	// The app ended: every session and channel of it goes, the other
	// app's stays.
	w.seCall(t, svc.NFCSEEnd, svc.NFCSEArgs{App: walletID}, "")
	if s, c := w.e.se.held(walletID); s != 0 || c != 0 {
		t.Fatalf("after the app ended: %d sessions, %d channels", s, c)
	}
	a = me
	a.APDU = hex.EncodeToString(nfc.GetBalance)
	w.seCall(t, svc.NFCSETransmit, a, ui.ErrSEClosed)
	if s, _ := w.e.se.held("com.example.game"); s != 1 {
		t.Fatalf("the other app's session went too: %d", s)
	}
	me.Session = w.seCall(t, svc.NFCSEOpen, me, "").(ui.SESession).Session
	w.seCall(t, svc.NFCSEChannel, me, "")
}

// The purse and the rules survive phone-nfcd's restart: a gate's debit
// and an app's top-up are in the next process's element, in a file only
// nfcd reads.
func TestElementSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	w := newWorld(t, dir)
	w.must(svc.NFCSimSE, svc.NFCSimSEArgs{AID: transitAID, Balance: 500, Allow: []string{walletKey}})
	w.policy(false, true, seCard)
	w.tap(t, svc.NFCTapArgs{Kind: "gate", Name: "metro", AID: transitAID, Fare: 200}, true, "Feiqian transit card")
	me := svc.NFCSEArgs{App: walletID, Identity: walletKey, Reader: "eSE1", AID: transitAID}
	me.Session = w.seCall(t, svc.NFCSEOpen, me, "").(ui.SESession).Session
	me.Channel = w.seCall(t, svc.NFCSEChannel, me, "").(ui.SEChannel).Channel
	me.APDU = hex.EncodeToString(se.Credit(50))
	w.seCall(t, svc.NFCSETransmit, me, "")

	st, err := os.Stat(filepath.Join(dir, "nfc", "se.json"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the element's file: %v, mode %v", err, st.Mode())
	}
	again := newWorld(t, dir)
	if b := again.purse(t); b != 350 {
		t.Fatalf("the purse after a restart: %d, want 350", b)
	}
	me.Session = again.seCall(t, svc.NFCSEOpen, me, "").(ui.SESession).Session
	again.seCall(t, svc.NFCSEChannel, me, "")
	other := svc.NFCSEArgs{App: "com.example.game", Identity: "BADBAD", Reader: "eSE1", AID: transitAID}
	other.Session = again.seCall(t, svc.NFCSEOpen, other, "").(ui.SESession).Session
	again.seCall(t, svc.NFCSEChannel, other, ui.ErrSEDenied)
	again.must(svc.NFCSimSE, svc.NFCSimSEArgs{AID: transitAID, Remove: true})
	if b := again.purse(t); b != -1 {
		t.Fatalf("the purse taken out: %d", b)
	}
}
