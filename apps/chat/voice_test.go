package main

import (
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/kario-os/kario/audio"
	"github.com/kario-os/kario/sdk"
	"github.com/kario-os/kario/statefile/statefiletest"
)

// A recording saved past a full disk (or cut by a power cut) leaves no
// part of itself in the app's data: before, a torn voice-N.opus stayed.
func TestVoiceCutShortLeavesNothing(t *testing.T) {
	c, _, _ := started(t)
	dir := t.TempDir()
	done := make(chan struct{})
	statefiletest.FailPast(t, 64, func() {
		c.app.Post(func() {
			defer close(done)
			c.app.DataDir = dir
			cv := c.find("zhangsan")
			c.open = cv.id
			c.app.Push(c.chatScreen(cv))
			c.rec = &recorder{cv: cv, s: &sdk.AudioStream{}, pcm: make([]int16, audio.Rate), done: make(chan struct{})}
			c.sendVoice()
		})
		<-done
	})
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("left in the app's data: %v", ents)
	}
}

// A sent recording's bubble and Zhang San's reply give the same length: a
// short one 1 s, never 0:00; longer ones rounded down as before.
func TestVoiceLength(t *testing.T) {
	for _, tc := range []struct {
		ms           int
		bubble, said string
	}{
		{600, "[Voice 0:01]", "Got your voice message (1 s)"},
		{1500, "[Voice 0:01]", "Got your voice message (1 s)"},
		{2400, "[Voice 0:02]", "Got your voice message (2 s)"},
	} {
		t.Run(fmt.Sprintf("%dms", tc.ms), func(t *testing.T) {
			c, _, msgs := started(t)
			dir := t.TempDir()
			c.app.Post(func() {
				c.app.DataDir = dir
				cv := c.find("zhangsan")
				c.open = cv.id
				c.app.Push(c.chatScreen(cv))
				c.rec = &recorder{cv: cv, s: &sdk.AudioStream{}, pcm: make([]int16, tc.ms*audio.Rate/1000), done: make(chan struct{})}
				c.sendVoice()
			})
			end := time.After(3 * time.Second)
			var shown []string
			for !slices.Contains(shown, tc.bubble) || !slices.Contains(shown, tc.said) {
				select {
				case m := <-msgs:
					if m.Screen != nil && m.Screen.ID == "chat:zhangsan" {
						shown = shown[:0]
						for _, n := range m.Screen.Body {
							shown = append(shown, n.Title)
						}
					}
				case <-end:
					t.Fatalf("want %q and %q, the chat shows %q", tc.bubble, tc.said, shown)
				}
			}
		})
	}
}
