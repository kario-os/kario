package nfcd

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"path/filepath"
	"strings"
	"sync"

	"github.com/kario-os/kario/hal/se"
	"github.com/kario-os/kario/statefile"
	"github.com/kario-os/kario/svc"
	"github.com/kario-os/kario/ui"
)

// The secure element (30-nfc.md §10). phone-nfcd owns it as it owns the
// controller that routes readers to it: one process decides which AIDs a
// reader reaches in it and which app holds which channel, and the element
// answers readers while the Shell or the app is away. On the simulated
// controller it is hal/se's stand-in, eSE1, kept in <state>/nfc/se.json
// (its applets' state and its access rules, as a real element keeps them
// in its own flash); no other controller has one yet (the NCI backend
// discovers no NFCEE, the kernel's NFC subsystem only reads).

// element is the simulated element and its file, written whenever what it
// holds changed: after a reader's command (a gate's debit) and after an
// app's.
type element struct {
	*se.Sim
	path  string
	mu    sync.Mutex
	saved []byte
}

var appletKinds = map[string]func(json.RawMessage) (se.Applet, error){se.PurseKind: se.LoadPurse}

func openElement(stateDir string) *element {
	el := &element{Sim: se.NewSim("eSE1"), path: filepath.Join(stateDir, "nfc", "se.json")}
	var im se.Image
	_, err := statefile.ReadJSON(el.path, &im)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		log.Printf("the secure element's state: %v; it starts empty", err)
	default:
		if err := el.Restore(im, appletKinds); err != nil {
			log.Printf("the secure element's state: %v", err)
		}
	}
	el.saved, _ = json.Marshal(el.Image())
	return el
}

func (el *element) Contactless(cmd []byte) []byte {
	r := el.Sim.Contactless(cmd)
	el.save()
	return r
}

func (el *element) save() {
	el.mu.Lock()
	defer el.mu.Unlock()
	raw, _ := json.Marshal(el.Image())
	if bytes.Equal(raw, el.saved) {
		return
	}
	if err := statefile.WriteKeep(el.path, raw, 0o600); err != nil {
		log.Printf("the secure element's state: %v", err)
		return
	}
	el.saved = raw
}

// seApps are the apps' sessions and channels, by the handles the shell
// passes, each with the app it belongs to; el is nil without an element.
type seApps struct {
	mu       sync.Mutex
	el       *element
	seq      int
	sessions map[string]*seSession
	channels map[string]*seChannel
}

type seSession struct {
	app string
	s   *se.Session
}

type seChannel struct {
	app, session string
	c            *se.Channel
}

func newSEApps(el *element) *seApps {
	return &seApps{el: el, sessions: map[string]*seSession{}, channels: map[string]*seChannel{}}
}

// seRefusal is an error of hal/se in the words apps get (ui.ErrSE*).
func seRefusal(err error) error {
	for _, m := range []struct {
		err  error
		text string
	}{{se.ErrDenied, ui.ErrSEDenied}, {se.ErrNoApplet, ui.ErrSENoApplet}, {se.ErrNoChannel, ui.ErrSENoChannel},
		{se.ErrForbidden, ui.ErrSEForbidden}, {se.ErrClosed, ui.ErrSEClosed}} {
		if errors.Is(err, m.err) {
			return errors.New(m.text)
		}
	}
	return err
}

func (h *seApps) handle(method string, a svc.NFCSEArgs) (any, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if a.App == "" {
		return nil, errors.New("no app")
	}
	switch method {
	case svc.NFCSEReaders:
		out := []ui.SEReader{}
		if h.el != nil {
			out = append(out, ui.SEReader{Name: h.el.Name(), Present: true})
		}
		return out, nil
	case svc.NFCSEOpen:
		return h.open(a)
	case svc.NFCSEChannel:
		return h.channel(a)
	case svc.NFCSETransmit:
		return h.transmit(a)
	case svc.NFCSEClose:
		if c := h.channels[a.Channel]; c != nil && c.app == a.App {
			c.c.Close()
			delete(h.channels, a.Channel)
		}
		if s := h.sessions[a.Session]; s != nil && s.app == a.App {
			h.closeSession(a.Session)
		}
		return map[string]bool{"ok": true}, nil
	case svc.NFCSEEnd:
		for id, s := range h.sessions {
			if s.app == a.App {
				h.closeSession(id)
			}
		}
		return map[string]bool{"ok": true}, nil
	}
	return nil, fmt.Errorf("unknown method %q", method)
}

func (h *seApps) open(a svc.NFCSEArgs) (any, error) {
	switch {
	case h.el == nil || a.Reader != h.el.Name():
		return nil, errors.New(ui.ErrSENoReader)
	case a.Identity == "":
		return nil, errors.New("no identity for the access rules")
	}
	n := 0
	for _, s := range h.sessions {
		if s.app == a.App {
			n++
		}
	}
	if n >= ui.MaxSESessions {
		return nil, errors.New(ui.ErrSESessions)
	}
	h.seq++
	id := fmt.Sprintf("e%d", h.seq)
	h.sessions[id] = &seSession{app: a.App, s: h.el.OpenSession(a.Identity)}
	return ui.SESession{Session: id}, nil
}

func (h *seApps) channel(a svc.NFCSEArgs) (any, error) {
	s := h.sessions[a.Session]
	if s == nil || s.app != a.App {
		return nil, errors.New(ui.ErrSEClosed)
	}
	aid, err := ui.ParseAID(a.AID)
	if err != nil {
		return nil, err
	}
	c, sel, err := s.s.OpenLogicalChannel(aid)
	if err != nil {
		return nil, seRefusal(err)
	}
	h.seq++
	id := fmt.Sprintf("c%d", h.seq)
	h.channels[id] = &seChannel{app: a.App, session: a.Session, c: c}
	return ui.SEChannel{Channel: id, Select: strings.ToUpper(hex.EncodeToString(sel))}, nil
}

func (h *seApps) transmit(a svc.NFCSEArgs) (any, error) {
	c := h.channels[a.Channel]
	if c == nil || c.app != a.App {
		return nil, errors.New(ui.ErrSEClosed)
	}
	cmd, err := hex.DecodeString(a.APDU)
	if err != nil || len(cmd) < 4 || len(cmd) > 261 {
		return nil, errors.New("a command APDU is 4 to 261 bytes in hex")
	}
	r, err := c.c.Transmit(cmd)
	if errors.Is(err, se.ErrClosed) {
		delete(h.channels, a.Channel)
	}
	if err != nil {
		return nil, seRefusal(err)
	}
	h.el.save()
	return ui.SETransmitRes{APDU: strings.ToUpper(hex.EncodeToString(r))}, nil
}

func (h *seApps) closeSession(id string) {
	h.sessions[id].s.Close()
	delete(h.sessions, id)
	for cid, c := range h.channels {
		if c.session == id {
			delete(h.channels, cid)
		}
	}
}

// held counts the app's sessions and channels open (tests).
func (h *seApps) held(app string) (sessions, channels int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, s := range h.sessions {
		if s.app == app {
			sessions++
		}
	}
	for _, c := range h.channels {
		if c.app == app {
			channels++
		}
	}
	return sessions, channels
}

// sim is the card issuer's side of the simulated element (svc.NFCSimSE):
// what a TSM installs and the rules it writes.
func (h *seApps) sim(a svc.NFCSimSEArgs) (svc.NFCSimSERes, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.el == nil {
		return svc.NFCSimSERes{}, errors.New(ui.ErrSENoReader)
	}
	aid, err := ui.ParseAID(a.AID)
	if err != nil {
		return svc.NFCSimSERes{}, err
	}
	balance := func() svc.NFCSimSERes {
		if p, ok := h.el.Applet(aid).(*se.Purse); ok {
			return svc.NFCSimSERes{Balance: p.Balance()}
		}
		return svc.NFCSimSERes{Balance: -1}
	}
	if a.Read {
		return balance(), nil
	}
	if a.Balance < 0 {
		return svc.NFCSimSERes{}, errors.New("a balance of 0 or more cents")
	}
	var rules []se.Rule
	for _, r := range h.el.Image().Rules {
		if !bytes.Equal(r.AID, aid) {
			rules = append(rules, r)
		}
	}
	if a.Remove {
		h.el.Install(aid, nil)
	} else {
		h.el.Install(aid, se.NewPurse(a.Balance))
		for _, id := range a.Allow {
			rules = append(rules, se.Rule{AID: aid, App: id, Allow: true})
		}
	}
	h.el.SetRules(rules)
	h.el.save()
	return balance(), nil
}
