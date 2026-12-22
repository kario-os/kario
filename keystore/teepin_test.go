package keystore

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kario-os/kario/datacrypt"
	"github.com/kario-os/kario/keystore/ta"
)

// teeLock is a lock store of dir ("": a new one) over the TEE backend of
// cfg.
func teeLock(t *testing.T, dir string, cfg TEE) *lockStore {
	t.Helper()
	ls := lockWith(t, dir, func(ls *lockStore) Backend {
		be, why, err := SelectBackend(ls.dir, cfg)
		if _, ok := be.(*teeBackend); err != nil || !ok {
			t.Fatalf("%T (%s), not the TEE backend: %v", be, why, err)
		}
		return be
	})
	t.Cleanup(ls.CancelSensor)
	return ls
}

// holding names the files under dir that hold b, or its hex.
func holding(t *testing.T, dir string, b []byte) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(raw, b) || bytes.Contains(raw, []byte(hex.EncodeToString(b))) {
			found = append(found, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// On a TEE phone whose TA speaks protocol 1.4 the lock screen's PIN is
// checked in the TA (43-phone-partitions.md §11.5): no file of the state
// directory, the seed beside it, holds what the PIN stretches to, so a
// copy of the data partition checks no guess; the TA counts each wrong
// one, gives ta.PINWaits' waits and refuses even the right PIN during
// one; the count is the TA's, which neither a state directory copied
// back from before the tries, a restart of phone-keystored nor a
// restart of the phone (the TEE's time starting again, the whole wait
// again) takes back; the right PIN after the wait unlocks, and a new PIN
// follows into the TA, its domain recorded.
func TestTEELockPIN(t *testing.T) {
	f := newFakeTA()
	dials := 0
	cfg := teeOf(t, f, &dials, nil)
	ls := teeLock(t, "", cfg)
	if r, err := ls.SetLockPIN("", "2468"); err != nil || !r.OK {
		t.Fatalf("lock PIN: %+v %v", r, err)
	}
	raw, err := os.ReadFile(ls.lockPath())
	if err != nil {
		t.Fatal(err)
	}
	var file lockFile
	if err := json.Unmarshal(raw, &file); err != nil || file.Hash != TEEPINHash || file.Salt == "" || file.Iter != 1000 {
		t.Fatalf("lock.json: %s %v", raw, err)
	}
	tb := ls.be.(*teeBackend)
	k := ls.derived(lockPIN)
	salt, _ := hex.DecodeString(file.Salt)
	if found := holding(t, ls.dir, hashPIN(tb.secret(k), "2468", salt, file.Iter)); len(found) > 0 {
		t.Errorf("what the right PIN stretches to, in %v", found)
	}
	class := teeClass(k)
	if rec := readDeviceTEE(t, ls.dir); !slices.Contains(rec.Data, hex.EncodeToString(ta.DataDomain(class))) {
		t.Errorf("the lock PIN's domain is not recorded: %+v", rec)
	}
	if f.data.PINRecords() != 1 {
		t.Errorf("%d PIN records in the TA", f.data.PINRecords())
	}

	before := t.TempDir()
	copyTree(t, ls.dir, before)
	f.data.Advance(time.Hour)
	for i := 1; i <= 5; i++ {
		want := PINResult{Failures: i, Left: 5 - i}
		if i == 5 {
			want = PINResult{Failures: 5, WaitMS: 30000}
		}
		if r, err := ls.VerifyLockPIN("1357", 0); err != nil || r != want {
			t.Fatalf("wrong PIN %d: %+v %v, want %+v", i, r, err, want)
		}
	}
	if r, err := ls.VerifyLockPIN("2468", 0); err != nil || r.OK || r.Failures != 5 || r.WaitMS != 30000 {
		t.Errorf("the right PIN during the wait: %+v %v", r, err)
	}
	if n, wait, _ := f.data.PINTries(class); n != 5 || wait != 30*time.Second {
		t.Errorf("the TA counted %d, a wait of %v", n, wait)
	}

	ls.CancelSensor()
	if err := os.RemoveAll(ls.dir); err != nil {
		t.Fatal(err)
	}
	copyTree(t, before, ls.dir)
	again := teeLock(t, ls.dir, cfg)
	if st := again.LockStatus(); !st.PIN || st.Failures != 5 || st.WaitMS != 30000 {
		t.Errorf("the state directory copied back from before the tries, phone-keystored restarted: %+v", st)
	}
	f.data.Advance(20 * time.Second)
	f.data.Reboot(time.Second)
	again = teeLock(t, ls.dir, cfg)
	if st := again.LockStatus(); st.Failures != 5 || st.WaitMS != 30000 {
		t.Errorf("after the phone restarted: %+v, want the whole wait again", st)
	}
	f.data.Advance(30 * time.Second)
	if r, err := again.VerifyLockPIN("2468", 0); err != nil || !r.OK {
		t.Fatalf("the right PIN after the wait: %+v %v", r, err)
	}
	if st := again.LockStatus(); st.Failures != 0 || st.WaitMS != 0 {
		t.Errorf("after the right PIN: %+v", st)
	}
	if r, err := again.SetLockPIN("2468", "1357"); err != nil || !r.OK {
		t.Fatalf("a new PIN: %+v %v", r, err)
	}
	if r, err := again.VerifyLockPIN("2468", 0); err != nil || r.OK || r.Failures != 1 {
		t.Errorf("the PIN before: %+v %v", r, err)
	}
	if r, err := again.VerifyLockPIN("1357", 0); err != nil || !r.OK {
		t.Errorf("the new PIN: %+v %v", r, err)
	}

	t.Run("a TA before 1.4", func(t *testing.T) {
		old := newFakeTA()
		old.proto = 0x00010003
		ls := teeLock(t, "", teeOf(t, old, &dials, nil))
		if r, err := ls.SetLockPIN("", "2468"); err != nil || !r.OK {
			t.Fatalf("lock PIN: %+v %v", r, err)
		}
		if ls.lk.file.Hash == TEEPINHash || old.data.PINRecords() != 0 {
			t.Errorf("enrolled in a TA that checks no PIN: %+v", ls.lk.file)
		}
		if r, err := ls.VerifyLockPIN("2468", 0); err != nil || !r.OK {
			t.Errorf("checked in software: %+v %v", r, err)
		}
		ls.lk.file.Hash = TEEPINHash
		if _, err := ls.VerifyLockPIN("2468", 0); err == nil || !strings.Contains(err.Error(), "checks no PIN") {
			t.Errorf("the TA's PIN on a TA that checks none: %v", err)
		}
	})
}

// The credential class's blob under the lock PIN counts its tries in the
// TA too: during the wait after five wrong ones even the right PIN does
// not open it, and phone-keystored says why; after the wait it does.
func TestTEECredentialPINWait(t *testing.T) {
	f := newFakeTA()
	dk, _ := teeDataKeys(t, f)
	if _, err := dk.Ensure(datacrypt.CE); err != nil {
		t.Fatal(err)
	}
	if err := dk.ChangePIN("", "2468", nil); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		if _, err := added(t, dk, datacrypt.CE, "1357"); !errors.Is(err, ErrDataKeyPIN) {
			t.Fatalf("wrong PIN %d: %v", i, err)
		}
	}
	_, err := added(t, dk, datacrypt.CE, "2468")
	if !ta.IsResult(err, ta.ResultAccessDenied) || !strings.Contains(err.Error(), "until the wait after its last wrong one is over") {
		t.Errorf("the right PIN during the wait: %v", err)
	}
	f.data.Advance(30 * time.Second)
	mustAdd(t, dk, datacrypt.CE, "2468")
	if n, wait, _ := f.data.PINTries(teeClass(dk.derived(dataLabels[datacrypt.CE]))); n != 0 || wait != 0 {
		t.Errorf("after the right PIN: %d, a wait of %v", n, wait)
	}
}

// phone-keystored's user, in a TA session of its own, cannot take back
// the count of wrong PINs at the credential class's key (protocol 1.6):
// after four it enrolls a verifier it knows into that class's domain and
// checks it right, which before set the count to 0 and so gave it guesses
// at the lock PIN without end; the TA refuses the enrolment, the check
// finds no verifier, PIN_FORGET keeps the record, and the fifth wrong PIN
// brings the wait, which refuses the right one. A verifier enrolled first
// keeps the class's key from going under the lock PIN, which the TEE
// backend says, until it is dropped.
func TestTEECredentialPINEnroll(t *testing.T) {
	f := newFakeTA()
	dk, _ := teeDataKeys(t, f)
	if _, err := dk.Ensure(datacrypt.CE); err != nil {
		t.Fatal(err)
	}
	if err := dk.ChangePIN("", "2468", nil); err != nil {
		t.Fatal(err)
	}
	class := teeClass(dk.derived(dataLabels[datacrypt.CE]))
	known := bytes.Repeat([]byte{0x5a}, ta.DataPINLen)
	for i := 1; i <= 4; i++ {
		if _, err := added(t, dk, datacrypt.CE, "1357"); !errors.Is(err, ErrDataKeyPIN) {
			t.Fatalf("wrong PIN %d: %v", i, err)
		}
	}
	if err := f.PINEnroll(class, known); !ta.IsResult(err, ta.ResultAccessConflict) {
		t.Errorf("a verifier enrolled into the credential class's domain: %v", err)
	}
	if n, wait, err := f.PINCheck(class, known); !ta.IsResult(err, ta.ResultItemNotFound) {
		t.Errorf("a check of it: %d wrong tries, a wait of %v, %v", n, wait, err)
	}
	if err := f.PINForget(class); !ta.IsResult(err, ta.ResultAccessConflict) {
		t.Errorf("the class's record forgotten: %v", err)
	}
	if n, wait, err := f.PINTries(class); err != nil || n != 4 || wait != 0 {
		t.Fatalf("after the enrolment and the check: %d wrong tries, a wait of %v, %v; want the 4 counted", n, wait, err)
	}
	if _, err := added(t, dk, datacrypt.CE, "1357"); !errors.Is(err, ErrDataKeyPIN) {
		t.Fatalf("wrong PIN 5: %v", err)
	}
	if _, err := added(t, dk, datacrypt.CE, "2468"); !ta.IsResult(err, ta.ResultAccessDenied) {
		t.Errorf("the right PIN during the wait after the fifth: %v", err)
	}
	f.data.Advance(30 * time.Second)
	mustAdd(t, dk, datacrypt.CE, "2468")

	t.Run("a verifier first", func(t *testing.T) {
		f := newFakeTA()
		dk, _ := teeDataKeys(t, f)
		if _, err := dk.Ensure(datacrypt.CE); err != nil {
			t.Fatal(err)
		}
		class := teeClass(dk.derived(dataLabels[datacrypt.CE]))
		if err := f.PINEnroll(class, known); err != nil {
			t.Fatal(err)
		}
		err := dk.ChangePIN("", "2468", nil)
		if !ta.IsResult(err, ta.ResultAccessConflict) || !strings.Contains(err.Error(), "puts none of its keys under a PIN") {
			t.Fatalf("the credential class's key put under the lock PIN beside a verifier: %v", err)
		}
		mustAdd(t, dk, datacrypt.CE, "")
		if err := f.PINForget(class); err != nil {
			t.Fatal(err)
		}
		if err := dk.ChangePIN("", "2468", nil); err != nil {
			t.Fatalf("the verifier dropped: %v", err)
		}
		mustAdd(t, dk, datacrypt.CE, "2468")
	})
}

// teeReset empties dir as a factory reset does on a TEE phone (package
// wipe): the factory's files, the seed and the TA's record stay, and a new
// data salt is written; the TA keeps what it kept.
func teeReset(t *testing.T, dir string) {
	t.Helper()
	keep := t.TempDir()
	for _, rel := range []string{"factory", "keystore/device-tee.json", "keystore/seed.key"} {
		if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(keep, rel)), 0o700); err != nil {
			t.Fatal(err)
		}
		copyTree(t, filepath.Join(dir, rel), filepath.Join(keep, rel))
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	copyTree(t, keep, dir)
	if err := NewDataSalt(dir); err != nil {
		t.Fatal(err)
	}
}

// A factory reset of a TEE phone without phone-datakeys (an image without
// the user data's encryption) ends the lock screen PIN's record of the
// installation it wiped at phone-keystored's next start: EndInstallations,
// as root, has the TA destroy its domain, so its count, waits and verifier
// go, PIN_TRIES finds no record, and the TA's record of the state
// directory names it no more. A TA failing the destroy keeps the domain
// recorded, destroyed at the next start; a start with nothing ended dials
// no TA, nor does one where the state directory has no record or no data
// salt yet. The new installation's PIN is then the TA's only record.
// Before, only phone-datakeys' first data key ended an installation.
func TestTEELockPINReset(t *testing.T) {
	f := newFakeTA()
	dials := 0
	cfg := teeOf(t, f, &dials, nil)
	ls := teeLock(t, "", cfg)
	if r, err := ls.SetLockPIN("", "2468"); err != nil || !r.OK {
		t.Fatalf("lock PIN: %+v %v", r, err)
	}
	f.data.Advance(time.Hour)
	for range 3 {
		if r, err := ls.VerifyLockPIN("1357", 0); err != nil || r.OK {
			t.Fatalf("a wrong PIN: %+v %v", r, err)
		}
	}
	oldClass := teeClass(ls.derived(lockPIN))
	oldDom := hex.EncodeToString(ta.DataDomain(oldClass))
	dir := ls.dir
	ls.CancelSensor()
	before := dials
	if ended, err := EndInstallations(dir, cfg); err != nil || len(ended) != 0 || dials != before {
		t.Errorf("before a reset: %v %v, %d dials", ended, err, dials-before)
	}

	teeReset(t, dir)
	if n, _, err := f.data.PINTries(oldClass); err != nil || n != 3 {
		t.Fatalf("the wiped installation's record before keystored's start: %d %v", n, err)
	}
	f.destroyFail = taErr(ta.ResultBusy)
	if _, err := EndInstallations(dir, cfg); !ta.IsResult(err, ta.ResultBusy) || !slices.Contains(readDeviceTEE(t, dir).Data, oldDom) || !f.data.PINKept(oldClass) {
		t.Errorf("the TA failing the destroy: %v, recorded %v", err, readDeviceTEE(t, dir).Data)
	}
	f.destroyFail = nil
	ended, err := EndInstallations(dir, cfg)
	if err != nil || !slices.Equal(ended, []string{oldDom}) {
		t.Fatalf("ended %v: %v", ended, err)
	}
	if _, _, err := f.data.PINTries(oldClass); !ta.IsResult(err, ta.ResultItemNotFound) || f.data.PINKept(oldClass) {
		t.Errorf("the wiped installation's PIN record after keystored's start: %v", err)
	}
	if rec := readDeviceTEE(t, dir); slices.Contains(rec.Data, oldDom) {
		t.Errorf("the ended domain still recorded: %v", rec.Data)
	}
	before = dials
	if ended, err := EndInstallations(dir, cfg); err != nil || len(ended) != 0 || dials != before {
		t.Errorf("the next start: %v %v, %d dials", ended, err, dials-before)
	}

	again := teeLock(t, dir, cfg)
	if st := again.LockStatus(); st.PIN || st.Failures != 0 {
		t.Errorf("the new installation: %+v", st)
	}
	if r, err := again.SetLockPIN("", "1357"); err != nil || !r.OK {
		t.Fatalf("the new installation's PIN: %+v %v", r, err)
	}
	newDom := hex.EncodeToString(ta.DataDomain(teeClass(again.derived(lockPIN))))
	if f.data.PINRecords() != 1 || !slices.Equal(readDeviceTEE(t, dir).Data, []string{newDom}) {
		t.Errorf("%d PIN records in the TA, recorded %v, want %s alone", f.data.PINRecords(), readDeviceTEE(t, dir).Data, newDom)
	}

	before = dials
	for name, setup := range map[string]func(dir string){
		"no record": func(string) {},
		"no data salt": func(dir string) {
			copyTree(t, DeviceTEEPath(ls.dir), filepath.Join(dir, "keystore", "device-tee.json"))
		},
	} {
		state := t.TempDir()
		if err := os.MkdirAll(filepath.Join(state, "keystore"), 0o700); err != nil {
			t.Fatal(err)
		}
		setup(state)
		if ended, err := EndInstallations(state, cfg); err != nil || len(ended) != 0 || dials != before {
			t.Errorf("%s: %v %v, %d dials", name, ended, err, dials-before)
		}
	}
}

// Removing the lock screen PIN the TA checks has the TA drop its verifier
// (PIN_FORGET, protocol 1.5): its record goes with the PIN's file's hash,
// after a wrong try too (the right PIN that removes it clears the count),
// and the TA checks the old PIN no more. A TA before 1.5 keeps it. Before,
// the verifier stayed in the TA after the PIN was removed.
func TestTEEClearLockPIN(t *testing.T) {
	for _, c := range []struct {
		name  string
		proto uint32
		kept  bool
	}{{"protocol 1.5 and later", ta.Protocol, false}, {"a TA of 1.4", ta.PINProtocol, true}} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeTA()
			f.proto = c.proto
			dials := 0
			ls := teeLock(t, "", teeOf(t, f, &dials, nil))
			if r, err := ls.SetLockPIN("", "2468"); err != nil || !r.OK {
				t.Fatalf("lock PIN: %+v %v", r, err)
			}
			class := teeClass(ls.derived(lockPIN))
			f.data.Advance(time.Hour)
			if r, err := ls.VerifyLockPIN("1357", 0); err != nil || r.OK || r.Failures != 1 {
				t.Fatalf("a wrong PIN: %+v %v", r, err)
			}
			if r, err := ls.ClearLockPIN("2468"); err != nil || !r.OK {
				t.Fatalf("clear: %+v %v", r, err)
			}
			if st := ls.LockStatus(); st.PIN || st.Failures != 0 {
				t.Errorf("after the PIN was removed: %+v", st)
			}
			if kept := f.data.PINKept(class); kept != c.kept {
				t.Errorf("the TA keeps the removed PIN's record: %v, want %v", kept, c.kept)
			}
		})
	}
}
