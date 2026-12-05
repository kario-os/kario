package shell

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kario-os/kario/media"
)

// The web view as the Shell starts it on the OnePlus 6T: in its sandbox
// (the web uid, namespaces, Landlock where the kernel has it, seccomp),
// with the 6T's options and no GPU (39 §14.29). make web-sandbox-test runs
// these in webview/sandbox.Containerfile's image, which has the phone's
// Mesa; PHONE_WEB_SANDBOX is the directory with phone-webview and
// phone-sandbox. Elsewhere they are skipped.

const webSandboxUID = 20001

type sandboxedWeb struct {
	t    *testing.T
	ctl  int
	log  string
	msgs chan webMsg
	surf chan *media.Surface
}

func startSandboxedWeb(t *testing.T, extraEnv ...string) *sandboxedWeb {
	dir := os.Getenv("PHONE_WEB_SANDBOX")
	if dir == "" {
		t.Skip("make web-sandbox-test runs this, in the web view's container")
	}
	if _, err := os.Stat("/run/.containerenv"); err != nil || os.Getuid() != 0 {
		t.Skip("needs the container's root: it trusts a test CA and switches to the web uid")
	}
	tmp := t.TempDir()
	data := filepath.Join(tmp, "web", "com.test.web")
	for _, d := range []string{"cache", "data", "config", "run", "tmp"} {
		if err := os.MkdirAll(filepath.Join(data, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := chownTree(data, webSandboxUID); err != nil {
		t.Fatal(err)
	}
	for d := filepath.Dir(data); d != os.TempDir() && d != "/"; d = filepath.Dir(d) {
		if err := os.Chmod(d, 0o711); err != nil {
			t.Fatal(err)
		}
	}
	c := &Core{}
	c.cfg.SKU.MemoryMB = 2048 // the 6T's memory tier
	p := webPolicy(data, true, false)
	p.UID, p.Namespaces = webSandboxUID, true
	raw, _ := json.Marshal(p)
	cmd := exec.Command(filepath.Join(dir, "phone-sandbox"), append([]string{string(raw), filepath.Join(dir, "phone-webview")}, c.webArgs(false)...)...)
	cmd.Env = append(webEnv(data, "en", "UTC"), extraEnv...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: webCloneflags(true), Pdeathsig: syscall.SIGKILL}
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	child := os.NewFile(uintptr(fds[1]), "webview-ctl-child")
	defer child.Close()
	cmd.ExtraFiles = []*os.File{child}
	w := &sandboxedWeb{t: t, ctl: fds[0], log: filepath.Join(tmp, "webview.log"), msgs: make(chan webMsg, 256), surf: make(chan *media.Surface, 1)}
	lf, err := os.Create(w.log)
	if err != nil {
		t.Fatal(err)
	}
	defer lf.Close()
	cmd.Stdout, cmd.Stderr = lf, lf
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		syscall.Close(w.ctl)
		if t.Failed() {
			raw, _ := os.ReadFile(w.log)
			t.Logf("webview.log:\n%s", raw)
		}
	})
	go w.read()
	return w
}

func (w *sandboxedWeb) read() {
	defer close(w.msgs)
	buf, oob := make([]byte, 1<<16), make([]byte, syscall.CmsgSpace(4))
	for {
		n, oobn, _, _, err := syscall.Recvmsg(w.ctl, buf, oob, 0)
		if err == syscall.EINTR {
			continue
		}
		if err != nil || n == 0 {
			return
		}
		var m webMsg
		if json.Unmarshal(buf[:n], &m) != nil {
			continue
		}
		if cms, _ := syscall.ParseSocketControlMessage(oob[:oobn]); len(cms) > 0 {
			if fds, _ := syscall.ParseUnixRights(&cms[0]); len(fds) == 1 {
				f := os.NewFile(uintptr(fds[0]), "surface")
				if s, err := media.OpenSurface(f); err == nil && m.T == "surface" {
					w.surf <- s
				} else {
					f.Close()
				}
			}
		}
		w.msgs <- m
	}
}

func (w *sandboxedWeb) send(m map[string]any) {
	raw, _ := json.Marshal(m)
	if err := syscall.Sendto(w.ctl, raw, 0, nil); err != nil {
		w.t.Fatal(err)
	}
}

// until reads messages until ok says so, and fails the test after d.
func (w *sandboxedWeb) until(d time.Duration, what string, ok func(webMsg) bool) webMsg {
	w.t.Helper()
	deadline := time.After(d)
	for {
		select {
		case m, open := <-w.msgs:
			if !open {
				w.t.Fatalf("phone-webview ended while waiting for %s", what)
			}
			if ok(m) {
				return m
			}
		case <-deadline:
			w.t.Fatalf("no %s in %v", what, d)
		}
	}
}

func (w *sandboxedWeb) logText() string {
	raw, _ := os.ReadFile(w.log)
	return string(raw)
}

// serveTestHTTPS serves a page over https on the loopback, with a
// certificate from a CA the container's system now trusts.
func serveTestHTTPS(t *testing.T) string {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caT := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Kario web sandbox test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caT, caT, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leafT := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "127.0.0.1"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafT, ca, &leafKey.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := os.OpenFile("/etc/ssl/certs/ca-certificates.crt", os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	err = pem.Encode(bundle, &pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	bundle.Close()
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{TLSConfig: &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}}},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<!doctype html><meta name=viewport content="width=device-width"><title>Kario https test</title>
<body style="margin:0;background:#fff"><div style="background:#c33;height:60px"></div><h1>Secure page</h1>
<div style="background:linear-gradient(#36c,#3c6);height:200px;border-radius:20px;transform:rotate(3deg);opacity:.8"></div>`)
		})}
	go func() { _ = srv.ServeTLS(ln, "", "") }()
	t.Cleanup(func() { _ = srv.Close() })
	return "https://" + ln.Addr().String() + "/"
}

// A local https page opens and paints at the 6T's size and scale, composed
// by Mesa's software rasterizer, asked for: no hardware or Zink attempt
// (the 6T's log had Zink failing without a Vulkan loader).
func TestWebSandboxHTTPS(t *testing.T) {
	w := startSandboxedWeb(t)
	url := serveTestHTTPS(t)
	w.until(30*time.Second, "ready", func(m webMsg) bool { return m.T == "ready" })
	w.send(map[string]any{"t": "open", "view": 1, "url": url, "w": 1026, "h": 1892, "scale": 4.5})
	w.until(90*time.Second, "the loaded page's state", func(m webMsg) bool {
		if m.T == "state" && m.Error != "" {
			t.Fatalf("the page did not load: %s", m.Error)
		}
		return m.T == "state" && !m.Loading && m.Title == "Kario https test"
	})
	var surf *media.Surface
	select {
	case surf = <-w.surf:
	default:
		t.Fatal("no surface")
	}
	deadline := time.Now().Add(90 * time.Second)
	for {
		if f := surf.Latest(); f != nil && varied(f.Pix) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the page is not painted: its frames are a single colour")
		}
		select {
		case _, open := <-w.msgs:
			if !open {
				t.Fatal("phone-webview ended")
			}
		case <-time.After(time.Second):
		}
	}
	log := w.logText()
	for _, bad := range []string{"ZINK", "failed to create dri2 screen", "the web process ended"} {
		if strings.Contains(log, bad) {
			t.Errorf("webview.log has %q", bad)
		}
	}
}

// A web process that cannot start (its EGL fails, as when Mesa has no
// driver for it) is reloaded twice, then left: the state says why and that
// the surface is not the page, and nothing starts it again in a loop.
func TestWebSandboxCrash(t *testing.T) {
	w := startSandboxedWeb(t, "GALLIUM_DRIVER=kario-none")
	const url = "https://127.0.0.1:9/"
	w.until(30*time.Second, "ready", func(m webMsg) bool { return m.T == "ready" })
	w.send(map[string]any{"t": "open", "view": 1, "url": url, "w": 456, "h": 512, "scale": 2})
	const why = "This page crashed repeatedly: Reloading stopped."
	m := w.until(120*time.Second, "the state of a page that stopped reloading", func(m webMsg) bool {
		return m.T == "state" && m.Crashed && m.Error == why
	})
	if m.URL != url {
		t.Errorf("the state's address is %q, want %q", m.URL, url)
	}
	time.Sleep(10 * time.Second)
	if n := strings.Count(w.logText(), "the web process ended: "); n != 3 {
		t.Errorf("the web process ended %d times, want 3", n)
	}
}
