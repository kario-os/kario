package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/kario-os/kario/i18n"
	"github.com/kario-os/kario/ui"
)

// Every row and group of the top is a palette command labelled as the row
// reads in each language, and every command finds its row.
func TestMenuCommands(t *testing.T) {
	var m struct {
		Name     string `json:"name"`
		Commands []struct {
			ID    string `json:"id"`
			Label string `json:"label"`
			Arg   string `json:"arg"`
		} `json:"commands"`
		Locales map[string]struct {
			Commands map[string]string `json:"commands"`
		} `json:"locales"`
	}
	raw, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	var p app
	nfcState.tried, locState.tried, hsState.tried = true, true, true
	p.radio.Cellular = "4G"
	if err := json.Unmarshal([]byte(`{"sim": {"state": "ready"}, "display": {"rates": [60, 120]}, "power_ends_call": true, "soft_keypad_t9": false, "settings": {"developer_mode": true}}`), &p.s); err != nil {
		t.Fatal(err)
	}
	titles := func() map[string]string {
		out := map[string]string{}
		for _, g := range groups() {
			if g.id != "" {
				out[g.id] = g.title
			}
			for _, id := range g.rows {
				n, ok := p.row(id)
				if !ok {
					t.Fatalf("row %q is missing", id)
				}
				out[id] = n.Title
			}
		}
		for _, n := range p.soundScreen().Body {
			if n.ID == ui.SettingSilent {
				out[n.ID] = n.Title
			}
		}
		return out
	}
	defer i18n.SetLang("en")
	i18n.SetLang("zh-Hans")
	want := titles()
	seen := map[string]bool{}
	for _, c := range m.Commands {
		if c.Arg != c.ID || want[c.ID] == "" || seen[c.ID] {
			t.Errorf("command %q (arg %q): not a row of the top, or twice", c.ID, c.Arg)
		}
		seen[c.ID] = true
		if c.Label != want[c.ID] {
			t.Errorf("command %q is labelled %q, the row reads %q", c.ID, c.Label, want[c.ID])
		}
	}
	for id := range want {
		if !seen[id] {
			t.Errorf("row %q has no command", id)
		}
	}
	for _, lang := range []string{"zh-Hant", "en", "es"} {
		i18n.SetLang(lang)
		want := titles()
		for id, label := range m.Locales[lang].Commands {
			if label != want[id] {
				t.Errorf("%s: command %q is labelled %q, the row reads %q", lang, id, label, want[id])
			}
		}
		if len(m.Locales[lang].Commands) != len(m.Commands) {
			t.Errorf("%s: %d command labels for %d commands", lang, len(m.Locales[lang].Commands), len(m.Commands))
		}
	}
}

// The top is in Xiaomi's blocks, an untitled section between two and none
// at the ends; My device is first and the crash record last (the selftest
// goes there by key first and key last). The status bar's page has the
// status bar's switches and what gives way, then the notifications.
func TestMenuBlocks(t *testing.T) {
	var p app
	nfcState.tried, locState.tried, hsState.tried = true, true, true
	want := [][]string{
		{"g.device", "accounts"},
		{"g.mobile", "wifi", "bt", "hotspot", "vpn", "g.connect"},
		{"lock", "g.display", "sound", "g.status", "wallpaper"},
		{"security", "g.privacy", "battery", "g.apps"},
		{"g.wellbeing", a11yGroup, "g.more", "crashes"},
	}
	var got [][]string
	cur := []string{}
	for _, n := range p.root().Body {
		switch {
		case n.Kind == ui.KindSection && n.Text == "":
			got, cur = append(got, cur), []string{}
		case n.Kind == ui.KindItem:
			cur = append(cur, n.ID)
		default:
			t.Fatalf("on the top: %+v", n)
		}
	}
	got = append(got, cur)
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("the top's blocks:\n%v\nwant\n%v", got, want)
	}
	s, _ := p.groupScreen("g.status")
	var kinds []string
	for _, n := range s.Body {
		kinds = append(kinds, n.Kind+":"+n.ID+n.Text[:min(len(n.Text), 10)])
	}
	if want := "section:Status bar item:net_speed item:battery_percent text:When the b section:Notificati item:alerts"; strings.Join(kinds, " ") != want {
		t.Fatalf("the status bar's page: %s\nwant %s", strings.Join(kinds, " "), want)
	}
}

// A deep link to a row of a group shows the group's page with the row
// focused; one to a row of the top focuses it there.
func TestMenuGroupOf(t *testing.T) {
	for row, want := range map[string]string{"update": "g.device", "net_speed": "g.status", "wifi": "", "g.mobile": "", "perms": "g.privacy", "location": "g.privacy"} {
		if got := groupOf(row); got != want {
			t.Errorf("groupOf(%q) = %q, want %q", row, got, want)
		}
	}
}
