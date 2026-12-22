package keystore

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"time"

	"github.com/kario-os/kario/keystore/ta"
)

// The PINs Kario's TA checks (protocol 1.4, 43-phone-partitions.md §11.5,
// 31-lock-and-biometrics.md §12.7): the lock screen's, stretched here as
// the software backend stretches it (hashPIN, peppered from the seed),
// its verifier the TA's alone, in its RPMB storage, where the TA counts
// the wrong tries and refuses a try during the wait after one; the PIN's
// file keeps the salt and rounds, and TEEPINHash for the hash: nothing a
// copy of the data partition could check a guess against. The credential
// class's blob, under the same PIN, counts its tries in the TA too, in
// its own domain, where from protocol 1.6 the TA enrolls no verifier: no
// right check of one the REE knows takes that count back. A PIN enrolled
// before (a hash in its file) stays the software backend's until it is
// set again.

// TEEPINHash is a PIN record's Hash where Kario's TA keeps its verifier.
const TEEPINHash = "tee"

// teePINs are the PINs the TA checks, by label.
var teePINs = map[string]bool{lockPIN: true}

// PINTA is Kario's TA's PINs: protocol 1.4's commands (ta.Client).
type PINTA interface {
	PINEnroll(class, pin []byte) error
	PINCheck(class, pin []byte) (failures int, wait time.Duration, err error)
	PINTries(class []byte) (failures int, wait time.Duration, err error)
}

// TEELockClass is the lock screen PIN's class as Kario's TA takes it for
// stateDir, under its data salt now: the selftest's, to reach its record.
func TEELockClass(stateDir string) ([]byte, error) {
	salt, err := os.ReadFile(DataSaltPath(stateDir))
	if err != nil {
		return nil, err
	}
	return teeClass(Derived{Label: lockPIN, Salt: salt}), nil
}

// PINForgetTA is protocol 1.5's command that drops a PIN's verifier
// (ta.Client).
type PINForgetTA interface {
	PINForget(class []byte) error
}

// pinForgetter is a backend that keeps a PIN's verifier where its file
// does not (the TEE's), to drop when the PIN goes.
type pinForgetter interface {
	ForgetPIN(k Derived) error
}

// pinTA is the TA where it checks k's PIN, nil where the software
// backend does.
func (t *teeBackend) pinTA(k Derived) PINTA {
	p, ok := t.ta.(PINTA)
	if !ok || !teePINs[k.Label] || t.proto < ta.PINProtocol {
		return nil
	}
	return p
}

// EnrollPIN has the TA keep the verifier of k's PIN, its domain recorded
// first (keepDomain). The count of the wrong tries stays the TA's as it
// is: a new PIN follows a right one, which cleared it.
func (t *teeBackend) EnrollPIN(k Derived, pin string, iter int) (PINRecord, error) {
	p := t.pinTA(k)
	if p == nil {
		return t.software.EnrollPIN(k, pin, iter)
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return PINRecord{}, err
	}
	stretched := hashPIN(t.secret(k), pin, salt, iter)
	defer clear(stretched)
	if err := t.keepDomain(k); err != nil {
		return PINRecord{}, err
	}
	if err := p.PINEnroll(teeClass(k), stretched); err != nil {
		return PINRecord{}, fmt.Errorf("the TA's PIN: %w", err)
	}
	if err := t.software.forgetTries(k.Label); err != nil {
		return PINRecord{}, err
	}
	return PINRecord{Salt: hex.EncodeToString(salt), Hash: TEEPINHash, Iter: iter}, nil
}

// ForgetPIN has the TA drop the verifier of k's PIN, removed: its count
// stays there until a right try or the domain's end (ta.CmdPINForget). A
// TA before protocol 1.5 keeps it until the PIN is set again or a factory
// reset ends the domain.
func (t *teeBackend) ForgetPIN(k Derived) error {
	f, ok := t.ta.(PINForgetTA)
	if t.pinTA(k) == nil || !ok || t.proto < ta.ForgetProtocol {
		return nil
	}
	if err := f.PINForget(teeClass(k)); err != nil {
		return fmt.Errorf("the TA's verifier of %s: %w", k.Label, err)
	}
	return nil
}

// CheckPIN has the TA check a PIN it keeps, the try counted there; the
// waits are the TA's (ta.PINWaits), started again when the phone
// restarts.
func (t *teeBackend) CheckPIN(k Derived, pin string, rec PINRecord, challenge uint64) (PINResult, error) {
	if rec.Hash != TEEPINHash {
		return t.software.CheckPIN(k, pin, rec, challenge)
	}
	p := t.pinTA(k)
	if p == nil {
		return PINResult{}, fmt.Errorf("Kario's TA keeps %s's verifier, and this one (protocol %d.%d) checks no PIN", k.Label, t.proto>>16, t.proto&0xffff)
	}
	salt, err := hex.DecodeString(rec.Salt)
	if err != nil || len(salt) == 0 {
		return PINResult{}, fmt.Errorf("corrupt PIN record of %s", k.Label)
	}
	stretched := hashPIN(t.secret(k), pin, salt, rec.Iter)
	defer clear(stretched)
	n, wait, err := p.PINCheck(teeClass(k), stretched)
	if err != nil {
		return PINResult{}, fmt.Errorf("the TA's check of %s: %w", k.Label, err)
	}
	if n > 0 {
		r := PINResult{Failures: n, WaitMS: waitMS(wait)}
		if wait == 0 {
			r.Left = wrongTry(n).Left
		}
		return r, nil
	}
	r := PINResult{OK: true}
	if typ := pinAuth[k.Label]; typ != 0 {
		r.Token = t.mint(AuthToken{Challenge: challenge, User: rec.User, Type: typ})
	}
	return r, nil
}

// PINTries is the larger of the software backend's count and the TA's,
// and of their waits: a PIN enrolled in either.
func (t *teeBackend) PINTries(k Derived) PINResult {
	r := t.software.PINTries(k)
	p := t.pinTA(k)
	if p == nil {
		return r
	}
	n, wait, err := p.PINTries(teeClass(k))
	if err != nil {
		return r
	}
	r.Failures = max(r.Failures, n)
	r.WaitMS = max(r.WaitMS, waitMS(wait))
	return r
}
