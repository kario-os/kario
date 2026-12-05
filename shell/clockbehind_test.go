package shell

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kario-os/kario/account"
	"github.com/kario-os/kario/carddav"
	"github.com/kario-os/kario/hal/rtc"
	"github.com/kario-os/kario/ui"
)

// certServer is an HTTPS server for h whose certificate is valid from
// from to until.
func certServer(t *testing.T, h http.Handler, from, until time.Time) *httptest.Server {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "127.0.0.1"}, NotBefore: from, NotAfter: until,
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewUnstartedServer(h)
	s.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

// notValidYet is a server whose certificate starts in two days, as every
// server's does to a phone whose clock stands months back.
func notValidYet(t *testing.T, h http.Handler) *httptest.Server {
	return certServer(t, h, time.Now().Add(48*time.Hour), time.Now().Add(90*24*time.Hour))
}

func getErr(t *testing.T, url string) error {
	t.Helper()
	resp, err := http.Get(url)
	if err == nil {
		resp.Body.Close()
		t.Fatalf("%s answered", url)
	}
	return err
}

// The clock is behind only when TLS found a certificate not valid yet,
// however the error is wrapped; an expired certificate, one no authority
// signed, a server away are not the clock's.
func TestClockBehind(t *testing.T) {
	early := getErr(t, notValidYet(t, http.NotFoundHandler()).URL)
	for _, err := range []error{early, &account.NetError{Err: early}, &carddav.NetError{Err: early}, fmt.Errorf("antitheft: %w", early)} {
		if !clockBehind(err) {
			t.Errorf("not the clock: %v", err)
		}
	}
	expired := getErr(t, certServer(t, http.NotFoundHandler(), time.Now().Add(-90*24*time.Hour), time.Now().Add(-time.Hour)).URL)
	unknown := getErr(t, certServer(t, http.NotFoundHandler(), time.Now().Add(-time.Hour), time.Now().Add(time.Hour)).URL)
	away := httptest.NewServer(http.NotFoundHandler())
	away.Close()
	for _, err := range []error{expired, unknown, getErr(t, away.URL), errors.New("x509: certificate has expired or is not yet valid"), nil} {
		if clockBehind(err) {
			t.Errorf("the clock: %v", err)
		}
	}
}

// A phone whose clock is behind (a fresh flash before its first network
// time, an RTC that started over) takes every server's certificate for not
// valid yet: signing in, with a password or a code, says the phone's date
// is wrong, not that the server cannot be reached; a server that is away
// still cannot be reached.
func TestSignInWhenTheClockIsBehind(t *testing.T) {
	at := newAccountTest(t)
	away := at.ts.URL
	at.c.cfg.AccountURL = notValidYet(t, at.srv).URL
	if _, err := at.call(ui.CapAccountAdd, ui.AccountArgs{Kind: ui.AccountKario, User: acctUser, Password: acctPass}); err == nil || err.Error() != clockBehindText() {
		t.Fatalf("with a password: %v", err)
	}
	if _, err := at.sendCode(acctUser); err == nil || err.Error() != clockBehindText() {
		t.Fatalf("a code: %v", err)
	}
	if len(at.c.accounts.file.Accounts) != 0 {
		t.Fatal("an account kept")
	}
	at.ts.Close()
	at.c.cfg.AccountURL = away
	if _, err := at.sendCode(acctUser); err == nil || err.Error() != tr.T("Cannot reach the Kario account server") {
		t.Fatalf("a server away: %v", err)
	}
}

// A network's time (NITZ) before the image's date is wrong (a network
// sending a default date): it does not set the clock; one after it does.
func TestNITZNeverBeforeTheImage(t *testing.T) {
	c := localeCore(t)
	var logged strings.Builder
	c.log = log.New(&logged, "", 0)
	can, synced, set, write := canSetClock, ntpSynced, setSystemClock, writeRTC
	t.Cleanup(func() { canSetClock, ntpSynced, setSystemClock, writeRTC = can, synced, set, write })
	var got []time.Time
	canSetClock, ntpSynced = func() bool { return true }, func() bool { return false }
	writeRTC = func(time.Time) error { return nil }
	setSystemClock = func(at time.Time, _ string) error { got = append(got, at); return nil }
	now := time.Now().Unix()
	c.cfg.SKU.ImageDate = time.Unix(now+30*86_400, 0)
	c.syncFromNITZ(&nitz{Time: now + 3600, Received: now})
	if len(got) != 0 || !strings.Contains(logged.String(), "before the image's date") {
		t.Fatalf("a NITZ before the image's date set the clock: %v\n%s", got, logged.String())
	}
	c.cfg.SKU.ImageDate = time.Unix(now-86_400, 0)
	c.syncFromNITZ(&nitz{Time: now + 3600, Received: now})
	if len(got) != 1 || got[0].Unix() < now+3599 {
		t.Fatalf("a NITZ after the image's date: %v", got)
	}
}

// The image's date is read with its sku.json.
func TestSKUImageDate(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sku.json"), []byte(`{"id": "oneplus-fajita-t9"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if s, err := LoadSKU(dir); err != nil || !s.ImageDate.IsZero() {
		t.Fatalf("without a date: %v %v", s.ImageDate, err)
	}
	if err := os.WriteFile(filepath.Join(dir, rtc.ImageDateFile), []byte("2026-11-30T09:50:00Z\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if s, err := LoadSKU(dir); err != nil || !s.ImageDate.Equal(time.Date(2026, 11, 30, 9, 50, 0, 0, time.UTC)) {
		t.Fatalf("the image's date: %v %v", s.ImageDate, err)
	}
}

// An account signed in already, its server's certificate not valid yet by
// the clock: Settings says the phone's date is wrong; the log has TLS's
// own words.
func TestAccountSyncWhenTheClockIsBehind(t *testing.T) {
	at := newAccountTest(t)
	at.signIn()
	r := at.record()
	srv := notValidYet(t, at.srv)
	r.Server = strings.Replace(r.Server, at.ts.URL, srv.URL, 1)
	for _, b := range r.Books {
		b.Book.URL = strings.Replace(b.Book.URL, at.ts.URL, srv.URL, 1)
	}
	at.ts.Close()
	at.c.accountsDue()
	at.synced()
	if v := at.view(); r.Problem != problemClock || v.State != ui.AccountFailed || v.Error != clockBehindText() {
		t.Fatalf("problem %q, the view %+v", r.Problem, v)
	}
	if !strings.Contains(at.log.String(), "not yet valid") {
		t.Errorf("the log:\n%s", at.log.String())
	}
}
