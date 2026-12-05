package shell

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/kario-os/kario/hal"
)

// btSys is a sysfs whose Bluetooth controllers are virtual (hci_vhci's,
// btvirt's) or of the phone's own (the 6T's WCN3990 on its UART).
func btSys(t *testing.T, virtual map[string]bool) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "class", "bluetooth"), 0o755); err != nil {
		t.Fatal(err)
	}
	for hci, v := range virtual {
		dev := filepath.Join("devices", "platform", "soc@0", "8c0000.geniqup", "898000.serial", "serial0", "serial0-0", "bluetooth", hci)
		if v {
			dev = filepath.Join("devices", "virtual", "bluetooth", hci)
		}
		if err := os.MkdirAll(filepath.Join(root, dev), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join("..", "..", dev), filepath.Join(root, "class", "bluetooth", hci)); err != nil {
			t.Fatal(err)
		}
	}
	old := hal.SysRoot
	hal.SysRoot = root
	t.Cleanup(func() { hal.SysRoot = old })
}

func btObjs(hcis ...string) bluezObjs {
	o := bluezObjs{}
	for _, h := range hcis {
		o[dbus.ObjectPath("/org/bluez/"+h)] = map[string]map[string]dbus.Variant{bluezAdapter: {}}
	}
	return o
}

// The phone's adapter is its own controller even where virtual ones came
// first (btvirt's, started before the phone's controller was set up, as
// hci0 and hci1): Settings, airplane mode and the search work on the radio.
func TestBluezPhoneAdapterIsItsOwn(t *testing.T) {
	btSys(t, map[string]bool{"hci0": true, "hci1": true, "hci2": false})
	r := &bluezRadio{}
	if a := r.adapter(btObjs("hci0", "hci1", "hci2")); a != "/org/bluez/hci2" {
		t.Errorf("the phone's adapter is %s, not its own controller hci2", a)
	}
	btSys(t, map[string]bool{"hci0": true, "hci1": true})
	r.peer = "/org/bluez/hci1"
	if a := r.adapter(btObjs("hci0", "hci1")); a != "/org/bluez/hci0" {
		t.Errorf("virtual controllers only (the emulator): the phone's adapter is %s, not hci0", a)
	}
}

// The selftest's device is a virtual controller (btvirt), which reaches the
// other virtual ones only: beside the 6T's own controller, or on a kernel
// without hci_vhci, the cases that pair with it are skipped, saying why.
func TestBTPeerNeedsVirtualControllers(t *testing.T) {
	if !alone(t) {
		return
	}
	vhci := filepath.Join(t.TempDir(), "vhci")
	old := vhciDev
	vhciDev = vhci
	t.Cleanup(func() { vhciDev = old })
	r := &bluezRadio{}
	btSys(t, map[string]bool{"hci0": false, "hci1": true, "hci2": true})
	_ = os.WriteFile(vhci, nil, 0o600)
	if off := r.peerOff(btObjs("hci0", "hci1", "hci2")); !strings.Contains(off, "hci0 is a controller of its own") {
		t.Errorf("beside the phone's own controller: %q", off)
	}
	btSys(t, map[string]bool{"hci0": true, "hci1": true})
	if off := r.peerOff(btObjs("hci0", "hci1")); off != "" {
		t.Errorf("two virtual controllers (the emulator): %q", off)
	}
	os.Remove(vhci)
	btSys(t, map[string]bool{"hci0": false})
	if off := r.peerOff(btObjs()); !strings.Contains(off, "hci_vhci") {
		t.Errorf("no adapter, no hci_vhci (the 6T whose controller has no address): %q", off)
	}

	c := snapCore(t)
	bt := c.bt
	t.Cleanup(func() { c.bt = bt })
	var out strings.Builder
	r2 := &Runner{C: c, Out: &out}
	c.bt = nil
	r2.Run("== peer\nrequire-bt-peer\nbt-push notes.txt hello\n")
	if got, m := caseLine(r2.Cases), r2.Cases[0].Message; got != "peer SKIP" || m != "needs bt-peer: no Bluetooth" {
		t.Fatalf("no Bluetooth: %s %q\n%s", got, m, out.String())
	}
	c.bt = &simBT{enabled: true}
	r2.Run("== peer\nrequire-bt-peer\n")
	if got := caseLine(r2.Cases); got != "peer PASS" {
		t.Fatalf("the simulated radio: %s\n%s", got, out.String())
	}
}

// testBus is a message bus of the test's own (dbus-daemon), its address.
func testBus(t *testing.T) string {
	t.Helper()
	daemon, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("no dbus-daemon")
	}
	dir := t.TempDir()
	conf, sock := filepath.Join(dir, "bus.conf"), filepath.Join(dir, "bus")
	if err := os.WriteFile(conf, []byte(`<busconfig>
  <type>session</type>
  <listen>unix:path=`+sock+`</listen>
  <auth>EXTERNAL</auth>
  <policy context="default">
    <allow send_destination="*" eavesdrop="true"/>
    <allow eavesdrop="true"/>
    <allow own="*"/>
  </policy>
</busconfig>
`), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(daemon, "--config-file="+conf, "--nofork", "--nopidfile")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return "unix:path=" + sock
}

func busConn(t *testing.T, addr string) *dbus.Conn {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		c, err := dbus.Connect(addr)
		if err == nil {
			t.Cleanup(func() { c.Close() })
			return c
		}
		if time.Now().After(end) {
			t.Fatal(err)
		}
	}
}

// fakeBluez is a bluetoothd on a test bus: BlueZ's name, one adapter
// (powered up as it starts, as AutoEnable leaves it), and what was asked
// of it: agents, profiles (UUID and role) and the adapter's Powered.
type fakeBluez struct {
	conn    *dbus.Conn
	mu      sync.Mutex
	powered bool
	asked   []string
}

func (f *fakeBluez) did(format string, v ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, fmt.Sprintf(format, v...))
}

func (f *fakeBluez) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

type fakeAgentManager struct{ f *fakeBluez }

func (m fakeAgentManager) RegisterAgent(agent dbus.ObjectPath, capability string) *dbus.Error {
	m.f.did("agent %s %s", agent, capability)
	return nil
}

func (m fakeAgentManager) RequestDefaultAgent(agent dbus.ObjectPath) *dbus.Error {
	m.f.did("default agent %s", agent)
	return nil
}

type fakeProfileManager struct{ f *fakeBluez }

func (m fakeProfileManager) RegisterProfile(_ dbus.ObjectPath, uuid string, opts map[string]dbus.Variant) *dbus.Error {
	role, _ := opts["Role"].Value().(string)
	m.f.did("profile %s %q", uuid[4:8], role)
	return nil
}

type fakeBluezObjects struct{ f *fakeBluez }

func (o fakeBluezObjects) GetManagedObjects() (bluezObjs, *dbus.Error) {
	o.f.mu.Lock()
	defer o.f.mu.Unlock()
	return bluezObjs{"/org/bluez/hci0": {bluezAdapter: {"Powered": dbus.MakeVariant(o.f.powered),
		"PowerState": dbus.MakeVariant(map[bool]string{true: "on", false: "off"}[o.f.powered])}}}, nil
}

type fakeAdapterProps struct{ f *fakeBluez }

func (p fakeAdapterProps) Set(iface, name string, v dbus.Variant) *dbus.Error {
	if iface == bluezAdapter && name == "Powered" {
		on, _ := v.Value().(bool)
		p.f.mu.Lock()
		p.f.powered = on
		p.f.mu.Unlock()
		p.f.did("powered %v", on)
	}
	return nil
}

// startBluez starts a fakeBluez on the bus once BlueZ's name is free.
func startBluez(t *testing.T, addr string) *fakeBluez {
	t.Helper()
	f := &fakeBluez{conn: busConn(t, addr), powered: true}
	for _, e := range []struct {
		v    any
		path dbus.ObjectPath
		name string
	}{{fakeAgentManager{f}, "/org/bluez", bluezName + ".AgentManager1"}, {fakeProfileManager{f}, "/org/bluez", bluezName + ".ProfileManager1"},
		{fakeBluezObjects{f}, "/", "org.freedesktop.DBus.ObjectManager"}, {fakeAdapterProps{f}, "/org/bluez/hci0", "org.freedesktop.DBus.Properties"}} {
		if err := f.conn.Export(e.v, e.path, e.name); err != nil {
			t.Fatal(err)
		}
	}
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		reply, err := f.conn.RequestName(bluezName, dbus.NameFlagDoNotQueue)
		if err == nil && reply == dbus.RequestNameReplyPrimaryOwner {
			return f
		}
		if time.Now().After(end) {
			t.Fatalf("BlueZ's name: %v %v", reply, err)
		}
	}
}

// wt-btrestart: bluetoothd started again (systemd restarts it since
// phone-restart.conf) knew nothing of the Shell's agent and profiles,
// so pairing and file transfer were gone, and it powered the adapter up
// (AutoEnable) though the user had turned Bluetooth off. Each new
// bluetoothd gets them, and the user's switch, again.
func TestBluezStartedAgain(t *testing.T) {
	btSys(t, map[string]bool{"hci0": false})
	oldWait, oldPoll := radioBootWait, radioBootPoll
	radioBootWait, radioBootPoll = 10*time.Second, 10*time.Millisecond
	t.Cleanup(func() { radioBootWait, radioBootPoll = oldWait, oldPoll })
	addr := testBus(t)
	first := startBluez(t, addr)
	c := localeCore(t)
	said := &syncBuffer{}
	c.log, c.ev = log.New(said, "", 0), make(chan func(), 64)
	c.settings.BTOff = true
	r := &bluezRadio{bus: busConn(t, addr), logf: c.log.Printf}
	c.takeBluez(r)
	registered := []string{"agent /org/kario/bluetooth/agent DisplayYesNo", "default agent /org/kario/bluetooth/agent",
		`profile 1105 ""`, `profile 112f ""`, `profile 112e "server"`, `profile 1132 "client"`}
	if got := first.got(); !slices.Equal(got, registered) {
		t.Fatalf("at the start: %q, want %q", got, registered)
	}

	restart := func(old *fakeBluez, want []string, line string) *fakeBluez {
		t.Helper()
		old.conn.Close()
		next := startBluez(t, addr)
		pumpFor(c, 10*time.Second, func() bool { return len(next.got()) >= len(want) && strings.Contains(said.String(), line) })
		if got := next.got(); !slices.Equal(got, want) {
			t.Errorf("bluetoothd started again was asked %q, want %q\n%s", got, want, said.String())
		}
		return next
	}
	second := restart(first, append(slices.Clone(registered), "powered false"),
		"radios: after bluetoothd started again: Bluetooth off (the user turned it off)\n")
	hasAll(t, said.String(), "bluetooth: bluetoothd started again (:", "); agent and profiles registered with it\n")
	if st, err := r.state(); err != nil || st.Enabled {
		t.Errorf("Bluetooth the user turned off: on %v (%v)", st.Enabled, err)
	}

	// Left on, it stays as bluetoothd powers it; the selftest's old phone's
	// message server is published for both sides again.
	c.settings.BTOff = false
	r.mu.Lock()
	r.masServer = true
	r.mu.Unlock()
	said.mu.Lock()
	said.b.Reset()
	said.mu.Unlock()
	third := restart(second, append(slices.Clone(registered[:5]), `profile 1132 ""`), "agent and profiles registered with it\n")
	pumpFor(c, 200*time.Millisecond, func() bool { return false })
	if got := third.got(); len(got) != 6 || strings.Contains(said.String(), "radios:") {
		t.Errorf("Bluetooth left on: asked %q\n%s", got, said.String())
	}
}
