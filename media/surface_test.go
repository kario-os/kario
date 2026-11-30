package media

import (
	"bufio"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func TestSurface(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "frames.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		nc, err := ln.Accept()
		if err != nil {
			return
		}
		defer nc.Close()
		var req SubscribeReq
		line, _ := bufio.NewReader(nc).ReadBytes('\n')
		_ = json.Unmarshal(line, &req)
		surf, err := NewSurface(req.W, req.H)
		if err != nil || ServeSurface(nc.(*net.UnixConn), surf) != nil {
			return
		}
		defer surf.Close()
		f := NewFrame(req.W, req.H)
		for seq := uint32(1); seq <= 3; seq++ {
			for i := range f.Pix {
				f.Pix[i] = byte(seq)
			}
			f.Seq = seq
			surf.Publish(f)
			if Notify(nc, seq) != nil {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(time.Second)
	}()
	got := make(chan uint32, 8)
	sub, err := SubscribeSurface(sock, "cam", 32, 24, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	view, err := OpenSurface(sub.File)
	if err != nil {
		t.Fatal(err)
	}
	if view.W != 32 || view.H != 24 {
		t.Fatalf("surface %dx%d", view.W, view.H)
	}
	go func() {
		for {
			if seq, n := sub.Seq(); n >= 3 {
				got <- seq
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	select {
	case seq := <-got:
		f := view.Latest()
		if seq != 3 || f == nil || f.Seq != 3 || f.Pix[0] != 3 || f.Pix[len(f.Pix)-1] != 3 {
			t.Fatalf("frame %d: %+v", seq, f)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no frames")
	}
}

// Seq and View read the newest frame in place; View says when the writer
// flipped twice while it read.
func TestSurfaceView(t *testing.T) {
	surf, err := NewSurface(4, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer surf.Close()
	view, err := OpenSurface(surf.File())
	if err != nil {
		t.Fatal(err)
	}
	if view.Seq() != 0 {
		t.Errorf("seq before the first frame: %d", view.Seq())
	}
	f := NewFrame(4, 2)
	for seq := uint32(1); seq <= 2; seq++ {
		for i := range f.Pix {
			f.Pix[i] = byte(10 * seq)
		}
		f.Seq = seq
		surf.Publish(f)
	}
	if view.Seq() != 2 {
		t.Errorf("seq %d, want 2", view.Seq())
	}
	var got Frame
	if !view.View(func(f *Frame) { got = Frame{W: f.W, H: f.H, Seq: f.Seq, Pix: append([]byte(nil), f.Pix...)} }) {
		t.Error("an undisturbed view was torn")
	}
	if got.W != 4 || got.H != 2 || got.Seq != 2 || len(got.Pix) != 24 || got.Pix[0] != 20 || got.Pix[23] != 20 {
		t.Errorf("view %+v", got)
	}
	torn := view.View(func(*Frame) {
		f.Seq = 3
		surf.Publish(f)
		f.Seq = 4
		surf.Publish(f)
	})
	if torn {
		t.Error("two flips during a view went unnoticed")
	}
}
