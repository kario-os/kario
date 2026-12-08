package nfc

import (
	"bytes"
	"encoding/binary"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// offHost is a secure element whose applet answers as card does; it
// counts the commands and the resets it got.
type offHost struct {
	mu     sync.Mutex
	card   func([]byte) []byte
	cmds   int
	resets int
}

func (o *offHost) Contactless(cmd []byte) []byte {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.cmds++
	return o.card(cmd)
}

func (o *offHost) Reset() {
	o.mu.Lock()
	o.resets++
	o.mu.Unlock()
}

func (o *offHost) seen() (int, int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.cmds, o.resets
}

func TestRoutesToTheSE(t *testing.T) {
	purse, hce := []byte{0xF0, 0x46, 0x51, 0x54, 0x52, 0x41}, []byte{0xF0, 0x01, 0x02, 0x03, 0x04, 0x05}
	balance := 500
	se := &offHost{card: func(apdu []byte) []byte {
		switch {
		case bytes.Equal(SelectAID(apdu), purse):
			return SWOK
		case bytes.Equal(apdu, GetBalance):
		case len(apdu) == 14 && apdu[1] == 0x54:
			balance -= int(binary.BigEndian.Uint32(apdu[5:9]))
		default:
			return SWNotFound
		}
		return append(binary.BigEndian.AppendUint32(nil, uint32(balance)), SWOK...)
	}}
	gate := func(aid []byte) TransitGate { return TransitGate{Name: "line 1", AID: aid, Fare: 200} }
	var host atomic.Int32
	toHost := func([]byte) []byte {
		host.Add(1)
		return SWNotFound
	}

	s := NewSim()
	if err := s.Present(&Identity{HCE: true, SE: [][]byte{purse}}); err != ErrNoSE {
		t.Fatalf("AIDs routed to a secure element the controller does not have: %v", err)
	}
	s.SetSE(se)
	h := runHost(s, &Identity{HCE: true, AIDs: [][]byte{hce}, SE: [][]byte{purse}}, toHost)
	if r := s.Tap(gate(purse), 300*time.Millisecond); !r.OK || r.Note != "balance 300" || !r.ISODep {
		t.Fatalf("the gate and the purse in the secure element: %+v", r)
	}
	if cmds, resets := se.seen(); host.Load() != 0 || cmds != 3 || resets != 1 {
		t.Fatalf("the host heard %d commands, the element %d (want 0 and 3), its field reset %d times", host.Load(), cmds, resets)
	}
	var told []string
	for end := time.Now().Add(time.Second); len(told) == 0 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		h.mu.Lock()
		told = slices.Clone(h.offHost)
		h.mu.Unlock()
	}
	if len(told) != 1 || told[0] != "f04651545241" {
		t.Fatalf("the host was told of the SELECTs the element answered: %v, want the purse's once", told)
	}
	if r := s.Tap(gate(hce), 300*time.Millisecond); r.OK || !strings.Contains(r.Note, "6A82") || host.Load() != 1 {
		t.Fatalf("an AID routed to the host reaches the host: %+v, the host heard %d", r, host.Load())
	}
	if cmds, _ := se.seen(); cmds != 3 {
		t.Fatalf("the element heard the host's AID: %d commands", cmds)
	}
	h.done()

	// Routed to the host from the next presentation on, the purse's AID no
	// longer reaches the element.
	s = NewSim()
	s.SetSE(se)
	h = runHost(s, &Identity{HCE: true}, toHost)
	if r := s.Tap(gate(purse), 300*time.Millisecond); r.OK || host.Load() != 2 {
		t.Fatalf("the purse's AID no longer routed to the element: %+v, the host heard %d", r, host.Load())
	}
	if cmds, _ := se.seen(); cmds != 3 {
		t.Fatalf("the element heard an AID routed to the host: %d commands", cmds)
	}
	h.done()

	// Only the element, no HCE: it answers with the host silent, and an AID
	// routed nowhere is not found.
	s = NewSim()
	s.SetSE(se)
	h = runHost(s, &Identity{SE: [][]byte{purse}}, toHost)
	if r := s.Tap(gate(purse), 300*time.Millisecond); !r.OK || r.Note != "balance 100" {
		t.Fatalf("the element alone: %+v", r)
	}
	if r := s.Tap(gate(hce), 300*time.Millisecond); r.OK || !strings.Contains(r.Note, "6A82") || host.Load() != 2 {
		t.Fatalf("an AID routed nowhere without HCE: %+v, the host heard %d", r, host.Load())
	}
	h.done()
}

func TestNCIRefusesSERoutes(t *testing.T) {
	var n NCI
	if err := n.Present(&Identity{HCE: true, SE: [][]byte{{0xF0, 0x01}}}); err != ErrNoSE {
		t.Fatalf("an NCI controller with no NFCEE discovered took AIDs for a secure element: %v", err)
	}
}
