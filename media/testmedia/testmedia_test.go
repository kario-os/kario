package testmedia_test

import (
	"archive/tar"
	"bytes"
	"compress/zlib"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kario-os/kario/audio/musicfile"
	"github.com/kario-os/kario/media/codecs"
	"github.com/kario-os/kario/media/testmedia"
	"github.com/kario-os/kario/media/testmedia/testmediatest"
)

// TestClips: the list has each format the inventory names
// (11-platform-architecture.md §18.1) once, the patented flag is the
// switch's, and every codec is one of the image's.
func TestClips(t *testing.T) {
	seen := map[string]bool{}
	var video, audio []string
	for _, c := range testmedia.Clips() {
		if seen[c.Name] {
			t.Errorf("%s twice", c.Name)
		}
		seen[c.Name] = true
		for _, codec := range []string{c.Video, c.Audio} {
			if codec != "" && !slices.Contains(codecs.Free, codecs.Name(codec)) && !slices.Contains(codecs.Synthesized, codec) && !codecs.IsPatented(codec) {
				t.Errorf("%s: %s is no codec of the image's", c.Name, codec)
			}
		}
		if want := codecs.IsPatented(c.Video) || codecs.IsPatented(c.Audio); c.Patented != want {
			t.Errorf("%s: patented %v", c.Name, c.Patented)
		}
		if c.IsVideo() {
			video = append(video, c.Video)
		}
		audio = append(audio, codecs.Name(c.Audio))
	}
	for _, v := range []string{"h264", "hevc", "mpeg4", "h263", "vp8", "vp9", "av1"} {
		if !slices.Contains(video, v) {
			t.Errorf("no clip of %s video", v)
		}
	}
	for _, a := range []string{"aac", "amrnb", "amrwb", "ac3", "eac3", "mp3", "flac", "alac", "opus", "vorbis", "pcm_s16le", "pcm_u8", "midi"} {
		if !slices.Contains(audio, a) {
			t.Errorf("no clip of %s sound", a)
		}
	}
}

// TestWant: a phone whose image decodes every codec plays every clip; one
// without the patented ones refuses a clip whose picture (or, without
// one, whose sound) is patented and plays a royalty-free picture without
// its patented sound.
func TestWant(t *testing.T) {
	for _, c := range testmedia.Clips() {
		if w := c.Want(); w != testmedia.Play {
			t.Errorf("all codecs: %s: %s", c.Name, w)
		}
	}
	defer codecs.Pretend(nil)()
	want := map[string]testmedia.Want{"h264-aac.mp4": testmedia.Refuse, "vp9-aac.mp4": testmedia.Silent, "vp9-opus.webm": testmedia.Play,
		"aac-lc.m4a": testmedia.Refuse, "amr-nb.3gp": testmedia.Refuse, "mp3.mp3": testmedia.Play, "pcm-u8.wav": testmedia.Play}
	for _, c := range testmedia.Clips() {
		w := c.Want()
		if exp, ok := want[c.Name]; ok && w != exp {
			t.Errorf("royalty-free: %s: %s, want %s", c.Name, w, exp)
		}
		if (w == testmedia.Play) == c.Patented {
			t.Errorf("royalty-free: %s (patented %v): %s", c.Name, c.Patented, w)
		}
	}
}

// aacProfiles are the profiles ffprobe may read in a clip's AAC: AAC-LC
// from FFmpeg's encoder, and the vectors' HE-AAC with its SBR. FFmpeg's
// decoder takes a mono HE-AAC without an explicit signal (ADTS, and the
// M4A muxed from it) for v2, as it may carry parametric stereo, so v1's
// reads as either.
var aacProfiles = map[string][]string{"he-aac.m4a": {"HE-AAC", "HE-AACv2"}, "he-aac-v2.aac": {"HE-AACv2"}}

// TestMake: each clip made is what the list says it is, as ffprobe reads
// it (the clips phone-midi synthesizes, which FFmpeg does not read, as
// the music library does), and the tar holds them all.
func TestMake(t *testing.T) {
	dir, clips := testmediatest.For(t)
	probe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("no ffprobe")
	}
	if len(clips) < len(testmedia.Clips())/2 {
		t.Fatalf("%d clips made of %d", len(clips), len(testmedia.Clips()))
	}
	got, err := testmedia.Read(dir)
	if err != nil || len(got) != len(clips) {
		t.Fatalf("manifest: %d clips, %v", len(got), err)
	}
	for _, c := range clips {
		if c.Audio == "midi" {
			i, err := musicfile.Probe(filepath.Join(dir, c.Name))
			if err != nil || i.Codec != musicfile.MIDI || i.Frames != int64(testmedia.Seconds*i.Rate) || i.Rate != c.Rate {
				t.Errorf("%s: %+v, %v", c.Name, i, err)
			}
			continue
		}
		out, err := exec.Command(probe, "-v", "error", "-show_entries", "stream=codec_type,codec_name,profile,width,height,sample_rate,channels:format=duration",
			"-of", "json", filepath.Join(dir, c.Name)).Output()
		if err != nil {
			t.Errorf("%s: ffprobe: %v", c.Name, err)
			continue
		}
		var p struct {
			Streams []struct {
				Type     string `json:"codec_type"`
				Codec    string `json:"codec_name"`
				Profile  string `json:"profile"`
				W        int    `json:"width"`
				H        int    `json:"height"`
				Rate     string `json:"sample_rate"`
				Channels int    `json:"channels"`
			} `json:"streams"`
			Format struct {
				Duration string `json:"duration"`
			} `json:"format"`
		}
		if err := json.Unmarshal(out, &p); err != nil {
			t.Fatal(err)
		}
		var v, a string
		for _, s := range p.Streams {
			switch s.Type {
			case "video":
				v = s.Codec
				if s.W != c.Width || s.H != c.Height {
					t.Errorf("%s: %dx%d", c.Name, s.W, s.H)
				}
			case "audio":
				a = s.Codec
				want, ok := aacProfiles[c.Name]
				if !ok {
					want = []string{"LC"}
				}
				if s.Codec == "aac" && !slices.Contains(want, s.Profile) {
					t.Errorf("%s: AAC profile %q, want one of %q", c.Name, s.Profile, want)
				}
			}
		}
		if v != c.Video || a != c.Audio {
			t.Errorf("%s: ffprobe reads %q + %q, want %q + %q", c.Name, v, a, c.Video, c.Audio)
		}
		if !strings.HasPrefix(p.Format.Duration, "2.") && !strings.HasPrefix(p.Format.Duration, "3.") && p.Format.Duration != "N/A" {
			t.Errorf("%s: %s s long", c.Name, p.Format.Duration)
		}
	}
	var buf bytes.Buffer
	if err := testmedia.WriteTar(&buf, dir, clips); err != nil {
		t.Fatal(err)
	}
	if buf.Len()%512 != 0 {
		t.Errorf("tar of %d bytes, not whole blocks of a disk", buf.Len())
	}
	tr := tar.NewReader(&buf)
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		if want, _ := os.ReadFile(filepath.Join(dir, h.Name)); !bytes.Equal(b, want) {
			t.Errorf("%s differs in the tar", h.Name)
		}
		names = append(names, h.Name)
	}
	if len(names) != len(clips)+1 || names[0] != testmedia.Manifest {
		t.Errorf("tar holds %q", names)
	}
}

// TestMIDITone: the MIDI clip is a type 1 file of a tempo track and one
// held A4 on MIDIProgram, Seconds long. Before 2026-12-21 there was none.
func TestMIDITone(t *testing.T) {
	b := testmedia.MIDITone()
	if !bytes.HasPrefix(b, []byte("MThd\x00\x00\x00\x06\x00\x01\x00\x02\x01\xe0")) {
		t.Fatalf("header % x", b[:min(len(b), 14)])
	}
	if bytes.Count(b, []byte("MTrk")) != 2 {
		t.Errorf("%d tracks", bytes.Count(b, []byte("MTrk")))
	}
	if !bytes.Contains(b, []byte{0xc0, testmedia.MIDIProgram, 0x00, 0x90, 69}) || !bytes.Contains(b, []byte{0x96, 0x40, 0x80, 69}) {
		t.Errorf("no A4 held 2880 ticks: % x", b)
	}
	c := clipNamed(t, "midi.mid")
	if c.Audio != "midi" || !c.NoWeb || c.Patented || c.Hz != 440 || c.Rate != 44100 || c.Want() != testmedia.Play {
		t.Errorf("the MIDI clip %+v", c)
	}
}

func clipNamed(t *testing.T, name string) testmedia.Clip {
	t.Helper()
	for _, k := range testmedia.Clips() {
		if k.Name == name {
			return k
		}
	}
	t.Fatalf("no clip %s", name)
	return testmedia.Clip{}
}

// TestRingtoneClips: the ringtone clips (RTTTL, iMelody, OTA) and the
// packed Mobile XMF one are each a held A4 that phone-midi synthesizes,
// in the format's own terms: a whole A in octave 4 at 80 beats a minute,
// the OTA one in the scale whose A is 440 Hz, the iMelody and OTA ones
// at full volume (RTTTL has no volume, EAS plays it at full); the XMF one
// MIDITone packed with zlib. Before 2026-12-21 there were none.
func TestRingtoneClips(t *testing.T) {
	if got := string(testmedia.RTTTLTone()); got != "Test tone 440 Hz:d=1,o=4,b=80:a\n" {
		t.Errorf("RTTTL %q", got)
	}
	imy := "BEGIN:IMELODY\r\nVERSION:1.2\r\nFORMAT:CLASS1.0\r\nNAME:Test tone 440 Hz\r\nBEAT:80\r\nSTYLE:S1\r\nVOLUME:V15\r\nMELODY:a0\r\nEND:IMELODY\r\n"
	if got := string(testmedia.IMelodyTone()); got != imy {
		t.Errorf("iMelody %q", got)
	}
	// Two commands (ringing tone, sound), a basic song of OTATitle, one
	// pattern of five instructions: tempo 80, legato, scale 1, volume 15,
	// a whole A.
	ota := testmedia.OTATone()
	bits := 8 + 8 + 7 + 3 + 4 + 8*len(testmedia.OTATitle) + 8 + 17 + 8 + 5 + 5 + 7 + 12
	if !bytes.HasPrefix(ota, []byte{0x02, 0x4a, 0x3a}) || len(ota) != (bits+7)/8 {
		t.Errorf("OTA % x", ota)
	}
	x := testmedia.PackedXMFTone()
	z := bytes.Index(x, []byte{0x78, 0x9c})
	if !bytes.HasPrefix(x, []byte("XMF_2.00\x00\x00\x00\x02\x00\x00\x00\x01")) || z < 0 {
		t.Fatalf("XMF % x", x)
	}
	r, err := zlib.NewReader(bytes.NewReader(x[z:]))
	if err != nil {
		t.Fatal(err)
	}
	if b, err := io.ReadAll(r); err != nil || !bytes.Equal(b, testmedia.MIDITone()) {
		t.Errorf("XMF: % x, %v", b, err)
	}
	for _, name := range []string{"xmf-zlib.mxmf", "rtttl.rtttl", "imelody.imy", "ota.ota"} {
		c := clipNamed(t, name)
		if c.Audio != "midi" || !c.NoWeb || c.Patented || c.Hz != 440 || c.Rate != 44100 || c.Want() != testmedia.Play {
			t.Errorf("%+v", c)
		}
	}
}
