package shell

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/kario-os/kario/media"
	"github.com/kario-os/kario/ui"
)

// webPage puts an app showing one web node (screen "page", node "web") in
// front.
func webPage(c *Core, src string) *App {
	a := &App{M: &Manifest{ID: "com.test.web", Name: "Web"}, running: true, ready: true, out: make(chan outbound, 64)}
	a.stack = []*View{newView(ui.Screen{ID: "page", Title: "Web", Body: []ui.Node{{Kind: ui.KindWeb, ID: "web", Src: src}}})}
	c.apps = append(c.apps, a)
	c.fg = a
	return a
}

// webWaiting is what the frame's web node shows while it has no page.
func webWaiting(t *testing.T, f *Frame) string {
	t.Helper()
	for _, n := range f.Body {
		if n.Kind == ui.KindMedia && n.Fill {
			return n.Waiting
		}
	}
	t.Fatalf("no web node in %+v", f.Body)
	return ""
}

// webEvents are the "web" events the app has been sent.
func webEvents(t *testing.T, a *App) []ui.WebState {
	t.Helper()
	var got []ui.WebState
	for len(a.out) > 0 {
		o := <-a.out
		if o.m.T != ui.MsgEvent || o.m.Event != ui.EventWeb {
			continue
		}
		var s ui.WebState
		if err := json.Unmarshal([]byte(o.m.Value), &s); err != nil {
			t.Fatal(err)
		}
		got = append(got, s)
	}
	return got
}

// An image without the web view (the 6T's: 39 §14.29): the page says why
// instead of "Opening the web page…" for ever, its app is told once per
// page, the cause is logged once and the start is not tried at every frame.
func TestWebViewMissingSaysWhy(t *testing.T) {
	t.Setenv("PHONE_WEBVIEW", "")
	c := loopCore(t, t.TempDir())
	dev, _ := DeviceByID("bar-t9")
	_ = c.onLoop(func() error {
		var logged bytes.Buffer
		c.log = log.New(&logged, "", 0)
		a := webPage(c, "https://bing.com")
		why := tr.T("This phone's system has no web view: web pages cannot open")
		for i := range 5 {
			if got := webWaiting(t, c.Frame(dev)); i > 0 && got != why {
				t.Fatalf("frame %d: the page shows %q, want %q", i, got, why)
			}
		}
		ev := webEvents(t, a)
		if len(ev) != 1 || ev[0] != (ui.WebState{Screen: "page", Node: "web", URL: "https://bing.com", Error: why}) {
			t.Fatalf("web events %+v, want one with the reason", ev)
		}
		if n := strings.Count(logged.String(), "not started"); n != 1 || !strings.Contains(logged.String(), errNoWebView.Error()) {
			t.Fatalf("logged %d times:\n%s", n, logged.String())
		}
		a.top().S.Body[0].Src = "https://example.com"
		c.Frame(dev)
		if ev := webEvents(t, a); len(ev) != 1 || ev[0].URL != "https://example.com" || ev[0].Error != why {
			t.Fatalf("another page: web events %+v", ev)
		}
		a.stack = append(a.stack, newView(ui.Screen{ID: "other", Title: "Other"}))
		c.Frame(dev)
		a.stack = a.stack[:1]
		c.Frame(dev)
		if ev := webEvents(t, a); len(ev) != 1 || ev[0].Error != why {
			t.Fatalf("the page shown again: web events %+v", ev)
		}
		c.webFailed[a.M.ID].at = c.webFailed[a.M.ID].at.Add(-webRetry)
		c.Frame(dev)
		if n := strings.Count(logged.String(), "not started"); n != 2 {
			t.Fatalf("a minute on, the start was tried %d times, want 2:\n%s", n, logged.String())
		}
		webEvents(t, a)
		if err := c.webControl(a, ui.WebControlArgs{Screen: "page", Node: "web", Op: ui.WebZoom, Value: 2}); err == nil || err.Error() != why {
			t.Fatalf("zoom: %v, want the reason", err)
		}
		if err := c.webControl(a, ui.WebControlArgs{Screen: "page", Node: "web", Op: ui.WebReload}); err != nil {
			t.Fatalf("reload: %v", err)
		}
		c.Frame(dev)
		if n := strings.Count(logged.String(), "not started"); n != 3 {
			t.Fatalf("reload tried the start %d times, want 3:\n%s", n, logged.String())
		}
		if ev := webEvents(t, a); len(ev) != 1 || ev[0].Error != why {
			t.Fatalf("after reload: web events %+v", ev)
		}
		return nil
	})
}

// A web view that does not start says why too.
func TestWebViewStartFailureSaysWhy(t *testing.T) {
	t.Setenv("PHONE_WEBVIEW", "/nonexistent/phone-webview")
	c := loopCore(t, t.TempDir())
	if c.Sandboxed() {
		t.Skip("PHONE_WEBVIEW is not taken by a sandboxed Shell")
	}
	dev, _ := DeviceByID("bar-t9")
	_ = c.onLoop(func() error {
		a := webPage(c, "https://bing.com")
		c.Frame(dev)
		got := webWaiting(t, c.Frame(dev))
		if prefix := tr.T("The web view could not start: %s", ""); !strings.HasPrefix(got, prefix) || got == prefix {
			t.Fatalf("the page shows %q", got)
		}
		if ev := webEvents(t, a); len(ev) != 1 || ev[0].Error != got {
			t.Fatalf("web events %+v", ev)
		}
		return nil
	})
}

// A page that did not load (phone-webview's error page) is an error in the
// app's web event, and the next page that loads clears it.
func TestWebStateError(t *testing.T) {
	c := loopCore(t, t.TempDir())
	_ = c.onLoop(func() error {
		a := webPage(c, "https://bing.com")
		p := &webProc{app: a}
		c.webviews[a.M.ID+"/page/web"] = &webView{proc: p, id: 1, key: a.M.ID + "/page/web", src: "https://bing.com", loading: true}
		defer delete(c.webviews, a.M.ID+"/page/web")
		c.webMessage(p, webMsg{T: "state", View: 1, URL: "https://bing.com/", Title: "bing.com", Error: "No network"}, nil)
		c.webMessage(p, webMsg{T: "state", View: 1, URL: "https://bing.com/", Title: "Bing"}, nil)
		ev := webEvents(t, a)
		if len(ev) != 2 || ev[0].Error != "No network" || ev[0].Loading || ev[1].Error != "" || ev[1].Title != "Bing" {
			t.Fatalf("web events %+v", ev)
		}
		return nil
	})
}

// A page whose web process ended says why in place of its last frame (of
// the dead page), and shows frames again once phone-webview has a new one.
func TestWebCrashShowsWhy(t *testing.T) {
	c := loopCore(t, t.TempDir())
	dev, _ := DeviceByID("bar-t9")
	s, err := media.NewSurface(8, 8)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	f := media.NewFrame(8, 8)
	f.Seq = 1
	s.Publish(f)
	const why = "This page crashed: Reloading it…"
	var events []ui.WebState
	err = c.onLoop(func() error {
		a := webPage(c, "https://bing.com")
		key := a.M.ID + "/page/web"
		p := &webProc{app: a}
		c.webviews[key] = &webView{proc: p, id: 1, key: key, src: "https://bing.com", file: s.File(), w: 8, h: 8, visible: true}
		defer delete(c.webviews, key)
		send := func(raw string) error {
			var m webMsg
			if err := json.Unmarshal([]byte(raw), &m); err != nil {
				return err
			}
			c.webMessage(p, m, nil)
			return nil
		}
		node := func() FrameNode {
			for _, n := range c.Frame(dev).Body {
				if n.Kind == ui.KindMedia && n.Fill {
					return n
				}
			}
			return FrameNode{Waiting: "(no web node)"}
		}
		if err := errors.Join(send(`{"t":"frame","view":1,"seq":1}`),
			send(`{"t":"state","view":1,"url":"https://www.bing.com/","title":"Bing"}`)); err != nil {
			return err
		}
		if n := node(); n.Image == nil {
			return fmt.Errorf("a drawn page shows no frame: %+v", n)
		}
		if err := send(`{"t":"state","view":1,"url":"https://www.bing.com/","title":"Bing","loading":true,"error":"` + why + `","crashed":true}`); err != nil {
			return err
		}
		if n := node(); n.Image != nil || n.Waiting != why {
			return fmt.Errorf("after the crash the page shows a frame %v, %q; want %q", n.Image != nil, n.Waiting, why)
		}
		if ok, reason := c.WebPainted(); ok || !strings.Contains(reason, why) {
			return fmt.Errorf("WebPainted after the crash: %v %q", ok, reason)
		}
		for len(a.out) > 0 {
			if o := <-a.out; o.m.T == ui.MsgEvent && o.m.Event == ui.EventWeb {
				var st ui.WebState
				_ = json.Unmarshal([]byte(o.m.Value), &st)
				events = append(events, st)
			}
		}
		if err := errors.Join(send(`{"t":"frame","view":1,"seq":2}`),
			send(`{"t":"state","view":1,"url":"https://www.bing.com/","title":"Bing","loading":true}`)); err != nil {
			return err
		}
		if n := node(); n.Image == nil {
			return fmt.Errorf("the reloaded page shows no frame: %+v", n)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) == 0 || events[len(events)-1].Error != why {
		t.Fatalf("the app's web events %+v, want the last with error %q", events, why)
	}
}

// A view that never drew (refused, or silent) is opened again on reload;
// one showing a page or phone-webview's error page reloads in place.
func TestWebViewReloadReopens(t *testing.T) {
	c := loopCore(t, t.TempDir())
	srv, cli, err := sidePair()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	defer cli.Close()
	err = c.onLoop(func() error {
		a := webPage(c, "https://bing.com")
		p := &webProc{app: a, ctl: srv}
		key := a.M.ID + "/page/web"
		defer delete(c.webviews, key)
		reload := func() error {
			return c.webControl(a, ui.WebControlArgs{Screen: "page", Node: "web", Op: ui.WebReload})
		}
		refused := &webView{proc: p, id: 1, key: key, src: "https://bing.com", loading: true, visible: true}
		c.webviews[key] = refused
		c.webMessage(p, webMsg{T: "refused", View: 1}, nil)
		if refused.err == "" {
			return errors.New("a refused view has no error")
		}
		if err := reload(); err != nil {
			return err
		}
		if c.webviews[key] != nil {
			return errors.New("reload kept the refused view")
		}
		drawn := &webView{proc: p, id: 2, key: key, src: "https://bing.com", frames: 3, err: "an error page"}
		c.webviews[key] = drawn
		if err := reload(); err != nil {
			return err
		}
		if c.webviews[key] != drawn {
			return errors.New("reload dropped a view showing phone-webview's error page")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A view phone-webview never answers for is logged with the end of its
// log, and the page says so instead of "Opening the web page…".
func TestWebViewSilentSaysWhy(t *testing.T) {
	c := loopCore(t, t.TempDir())
	dev, _ := DeviceByID("bar-t9")
	_ = c.onLoop(func() error {
		var logged bytes.Buffer
		c.log = log.New(&logged, "", 0)
		if err := os.WriteFile(c.webLog(), []byte("== start\nphone-webview: bad view 1 (1026x1892 at 4.50)\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		a := webPage(c, "https://bing.com")
		p := &webProc{app: a}
		key := a.M.ID + "/page/web"
		wv := &webView{proc: p, id: 1, key: key, src: "https://bing.com", loading: true, visible: true}
		c.webviews[key] = wv
		defer delete(c.webviews, key)
		c.webSilentCheck(wv)
		why := tr.T("The web view did not answer in %d seconds: its log is %s", 20, c.webLog())
		if got := webWaiting(t, c.Frame(dev)); got != why {
			t.Fatalf("the page shows %q, want %q", got, why)
		}
		if ev := webEvents(t, a); len(ev) != 1 || ev[0].Error != why {
			t.Fatalf("web events %+v", ev)
		}
		if !strings.Contains(logged.String(), "no answer from phone-webview in 20s") || !strings.Contains(logged.String(), "== start | phone-webview: bad view 1") {
			t.Fatalf("logged:\n%s", logged.String())
		}
		answered := &webView{proc: p, id: 2, key: key, answered: true}
		c.webviews[key] = answered
		logged.Reset()
		c.webSilentCheck(answered)
		if logged.Len() != 0 || answered.err != "" {
			t.Fatalf("a view that answered: %q, logged %q", answered.err, logged.String())
		}
		return nil
	})
}

// A page's origin is what grants are kept under and what system dialogs
// name, so only http(s) pages with a host get one; anything else is refused.
func TestWebOrigin(t *testing.T) {
	for raw, want := range map[string]string{
		"https://mp.weixin.qq.com/s/abc?x=1": tr.T("Web page %s", "mp.weixin.qq.com"),
		"http://127.0.0.1:8080/article":      tr.T("Web page %s", "127.0.0.1:8080"),
		"javascript:alert(1)":                "",
		"file:///etc/passwd":                 "",
		"data:text/html,hi":                  "",
		"about:blank":                        "",
		"https:///nohost":                    "",
		"":                                   "",
	} {
		if got := webOrigin(raw); got != want {
			t.Errorf("webOrigin(%q) = %q, want %q", raw, got, want)
		}
	}
}

// Pages get a short allowlist; signing keys, scanning, the camera, photos and
// files stay with apps.
// The system screen in front is redrawn twice a second; a page's prompt
// there keeps its text and stays up, while the task list follows the apps.
func TestPromptSurvivesRefresh(t *testing.T) {
	c := &Core{sys: &App{system: true}}
	prompt := newView(ui.Screen{ID: "sys.prompt", Title: tr.T("The page asks"), Body: []ui.Node{{Kind: ui.KindInput, ID: "text"}}})
	prompt.inputs["text"] = "keyboard phone"
	c.sys.stack = []*View{prompt}
	c.refreshSystemTop()
	if top := c.sys.top(); top.S.ID != "sys.prompt" || top.inputs["text"] != "keyboard phone" {
		t.Fatalf("after a refresh the prompt became %s %q", top.S.ID, top.inputs["text"])
	}
	tasks := newView(ui.Screen{ID: "sys.tasks", Title: "old"})
	c.sys.stack = []*View{tasks}
	c.refreshSystemTop()
	if tasks.S.Title != tr.T("Switch apps") {
		t.Fatalf("the task list was not redrawn: %q", tasks.S.Title)
	}
}

// F3 again, the task list still the system screen under the app switched
// to from it: the apps in their order now, at once. F3, Down, Down, OK
// pressed together landed on a row of the old order, which the refresh
// above replaced only up to half a second later.
func TestTaskListReopenedFollowsTheApps(t *testing.T) {
	app := func(id string) *App { return &App{M: &Manifest{ID: id, Name: id}} }
	a, b, d := app("a"), app("b"), app("d")
	c := &Core{sys: &App{system: true}}
	c.mru = []*App{a, b, d}
	c.openSystem("sys.tasks")
	c.mru = []*App{d, a, b}
	c.openSystem("sys.tasks")
	if len(c.sys.stack) != 1 {
		t.Fatalf("%d system screens, want the one task list", len(c.sys.stack))
	}
	var got []string
	for _, n := range c.sys.top().S.Body {
		got = append(got, n.ID)
	}
	if want := []string{"app:d", "app:a", "app:b"}; !slices.Equal(got, want) {
		t.Fatalf("the task list shows %v, want %v", got, want)
	}
}

func TestWebCaps(t *testing.T) {
	for _, c := range []string{ui.CapKeySign, ui.CapScanQR, ui.CapCameraCapture, ui.CapMediaList, ui.CapFilePick, ui.CapSettingsSet} {
		if webCaps[c] {
			t.Errorf("%s is open to web pages", c)
		}
	}
	for _, c := range []string{ui.CapShareOpen, ui.CapClipboardSet, ui.CapLocationGet, ui.CapAuthConfirm} {
		if !webCaps[c] {
			t.Errorf("%s is not open to web pages", c)
		}
	}
}

// A blank page (black before WebKit paints, or all white) is not painted.
func TestVaried(t *testing.T) {
	black, white := make([]byte, 30), make([]byte, 30)
	for i := range white {
		white[i] = 0xff
	}
	page := append([]byte(nil), white...)
	page[16] = 0x40
	if varied(black) || varied(white) || !varied(page) {
		t.Fatalf("varied: black %v, white %v, page %v", varied(black), varied(white), varied(page))
	}
}
