package shell

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kario-os/kario/svc"
	"github.com/kario-os/kario/tools/prebuilt"
	"github.com/kario-os/kario/ui"
	"github.com/kario-os/kario/wire"
)

// fakeProber is mediad's side of probeVideos: each probe answered after
// wait, the first fail of them with an error, the others with a 640×360
// video of 15 s and its still.
type fakeProber struct {
	fail  int32
	wait  time.Duration
	calls atomic.Int32
}

func (p *fakeProber) serve(t *testing.T, runDir string) {
	still := testJPEG(t, 320, 180)
	dir := t.TempDir()
	go wire.ServeFiles(filepath.Join(runDir, svc.MediadSock), func(method string, _ json.RawMessage, files []*os.File) (any, error) {
		closeFiles(files)
		if method != svc.MediaPlayerProbe {
			return nil, errors.New("not here")
		}
		n := p.calls.Add(1)
		time.Sleep(p.wait)
		if n <= p.fail {
			return nil, wire.ErrTimeout
		}
		f, err := os.Create(filepath.Join(dir, fmt.Sprintf("still%d.jpg", n)))
		if err != nil {
			return nil, err
		}
		if _, err := f.Write(still); err != nil {
			f.Close()
			return nil, err
		}
		_, _ = f.Seek(0, 0)
		return wire.Files{Result: map[string]any{"w": 640, "h": 360, "duration": 15.0}, Files: []*os.File{f}}, nil
	})
}

// addVideo puts a video into c's library, as the samples go in: without
// its size and still.
func addVideo(t *testing.T, c *Core) *mediaItem {
	src := filepath.Join(t.TempDir(), "clip.webm")
	if err := os.WriteFile(src, []byte("a video mediad reads"), 0o600); err != nil {
		t.Fatal(err)
	}
	it, err := c.media.addVideo(src, "clip", "webm", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return it
}

// A video's probe that failed is made again. Made once as the phone
// started, one mediad did not answer in time (every service starting with
// it) left the video without its size and still until the next start:
// its tile in the gallery stayed blank.
func TestVideoProbeMadeAgainAfterAFailure(t *testing.T) {
	c := loopCore(t, t.TempDir())
	p := &fakeProber{fail: 1}
	p.serve(t, c.cfg.RunDir)
	var it *mediaItem
	_ = c.onLoop(func() error {
		it = addVideo(t, c)
		c.probeVideos()
		return nil
	})
	until(t, c, "the video's size and still after a failed probe", func() bool {
		_, err := os.Stat(c.media.thumb(it.ID))
		return it.W == 640 && it.DurMS == 15000 && err == nil
	})
	if n := p.calls.Load(); n != 2 {
		t.Errorf("mediad was asked %d times, want 2", n)
	}
}

// One that keeps failing is made probeTries times, not again while one
// is out, and then no more: the stills a snapshot waits for are none.
func TestVideoProbeGivesUp(t *testing.T) {
	c := loopCore(t, t.TempDir())
	p := &fakeProber{fail: 1 << 20}
	p.serve(t, c.cfg.RunDir)
	_ = c.onLoop(func() error {
		addVideo(t, c)
		c.probeVideos()
		c.probeVideos()
		if !c.probingVideos() {
			t.Error("no probe out after probeVideos")
		}
		return nil
	})
	until(t, c, "the probes given up", func() bool { return !c.probingVideos() })
	if n := p.calls.Load(); n != probeTries {
		t.Errorf("mediad was asked %d times, want %d", n, probeTries)
	}
}

// A snapshot waits for the videos mediad is asked about. Before, a grid's
// tile of one whose still had not come had no thumbnail for GUI.Snap to
// wait for: under load the sample video's still came after the gallery's
// snapshot (36-gallery), which showed its tile blank.
func TestSnapWaitsForAVideosStill(t *testing.T) {
	paint := prebuilt.Paint(t)
	dev, _ := DeviceByID("bar-t9")
	c, g, _ := paintCore(t, paint, dev)
	p := &fakeProber{wait: 500 * time.Millisecond}
	p.serve(t, c.cfg.RunDir)
	jpg := testJPEG(t, 64, 48)
	var body []ui.Node
	tile := func(it *mediaItem) ui.Node {
		return ui.Node{Kind: ui.KindItem, Style: ui.StyleTile, ID: it.ID, Title: it.Name, Src: ui.MediaPrefix + it.ID, Actions: pick}
	}
	for i := range 4 {
		it, err := c.media.add(jpg, fmt.Sprintf("p%d", i), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		body = append(body, tile(it))
	}
	body = append(body, tile(addVideo(t, c)))
	c.sys.stack = append(c.sys.stack, newView(ui.Screen{ID: "grid", Title: "Photos", Columns: 3, Body: body}))
	c.probeVideos()
	r := &Runner{C: c, GUI: g, Out: io.Discard}
	if err := r.step("snap", "grid"); err != nil {
		t.Fatal(err)
	}
	var f Frame
	if err := json.Unmarshal([]byte(g.last), &f); err != nil {
		t.Fatal(err)
	}
	if have, shown := gridPixels(&f); shown != len(body) || have != shown {
		t.Errorf("the snapshot's grid: %d of %d tiles with pixels, of %d", have, shown, len(body))
	}
}
