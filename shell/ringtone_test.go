package shell

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/kario-os/kario/audio"
	"github.com/kario-os/kario/audio/musicfile"
	"github.com/kario-os/kario/media/testmedia"
	"github.com/kario-os/kario/ui"
)

// A MIDI file copied into Music is in the library with its length; picked
// in Settings as the ringtone and the notification sound, a call's ring
// has audiod play it over and over and a notification once. settings.set
// takes only a track of the library; one gone from it rings with the tone
// again, as does "". Before 2026-12-21 the library left MIDI files out and
// the tones alone played.
func TestPickedRingtone(t *testing.T) {
	f := &lateRequests{streams: map[string]audio.Stream{}}
	c := subscribedCore(t, f)
	dir := filepath.Join(c.musicDir(), "Tones")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "tone.mid")
	if err := os.WriteFile(file, testmedia.MIDITone(), 0o600); err != nil {
		t.Fatal(err)
	}
	const id = "music:Tones/tone.mid"
	tracks := c.music().scan()
	i := slices.IndexFunc(tracks, func(t musicTrack) bool { return t.ID == id })
	if i < 0 {
		t.Fatalf("the MIDI file is not in the library: %+v", tracks)
	}
	if got := tracks[i]; got.LenMS != testmedia.Seconds*1000 || got.Codec != musicfile.MIDI || got.Format != "MIDI" || got.Title != "Test tone 440 Hz" {
		t.Errorf("the library lists %+v", got.MediaItem)
	}
	set := func(key, text string) error {
		var err error
		done := false
		if !c.soundSetting(ui.SettingArgs{Key: key, Text: text}, func(e error) { err, done = e, true }) {
			t.Fatalf("%s is no sound setting", key)
		}
		runJobsUntil(t, c, func() bool { return done }, func() string { return "settings.set did not answer" })
		return err
	}
	if err := set(ui.SettingRingtone, "music:Tones/none.mid"); err == nil || c.settings.Ringtone != "" {
		t.Errorf("a track not in the library taken: %v", err)
	}
	if err := set(ui.SettingRingtone, id); err != nil || c.settings.Ringtone != id {
		t.Fatalf("the ringtone: %v, %q", err, c.settings.Ringtone)
	}
	if err := set(ui.SettingNotifySound, id); err != nil || c.settings.NotifySound != id {
		t.Fatalf("the notification sound: %v, %q", err, c.settings.NotifySound)
	}
	if v, _ := c.soundView()[ui.SettingRingtone].(map[string]string); v["id"] != id || v["name"] != "tone" {
		t.Errorf("settings.get's ringtone %v", v)
	}
	// played waits for audiod to have been asked for want.
	played := func(want string) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			f.mu.Lock()
			got := slices.Clone(f.got)
			f.mu.Unlock()
			if slices.Contains(got, want) {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("audiod got %q, want %q", got, want)
			}
		}
	}
	c.sound("ring:1", "ringtone", audio.Ring)
	played("play track " + id + " loop")
	c.ping()
	played("play track " + id)
	runJobsUntil(t, c, func() bool { return c.sysStream["ring:1"] != "" }, func() string { return "the ringtone's stream is not the Shell's" })
	c.quiet("ring:1")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if tracks := c.music().scan(); slices.ContainsFunc(tracks, func(t musicTrack) bool { return t.ID == id }) {
		t.Fatal("the removed file is still in the library")
	}
	c.sound("ring:2", "ringtone", audio.Ring)
	played("play tone:ringtone")
	runJobsUntil(t, c, func() bool { return c.sysStream["ring:2"] != "" }, func() string { return "the tone's stream is not the Shell's" })
	c.quiet("ring:2")
	if err := set(ui.SettingRingtone, ""); err != nil || c.settings.Ringtone != "" {
		t.Errorf("back to the tone: %v, %q", err, c.settings.Ringtone)
	}
}
