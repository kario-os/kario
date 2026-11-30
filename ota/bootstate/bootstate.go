// Package bootstate reads phone-ota's A/B boot state, /var/lib/slots/boot
// (25-system-update.md §1.1), as the image's scripts do (slot-choose's
// state_read and state): the file, else its copy boot.bak, each four lines
// (slot=, good=, tries=, booted=) and an md5= line over them; an older
// system's file has the lines alone.
package bootstate

import (
	"crypto/md5"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// The boot state and its copy in the state partition's directory.
const (
	File = "boot"
	Copy = "boot.bak"
)

// Devices holds the running system's dm-verity devices, root_a or root_b:
// the slot running when neither copy is whole.
var Devices = "/dev/mapper"

// State: Slot boots next, Good was marked good last, Tries are the boots
// Slot has left while it is not Good, Booted runs now. Read from neither
// copy, it knows Booted at most.
type State struct {
	Slot, Good string
	Tries      int
	Booted     string
}

var (
	slotLine  = regexp.MustCompile(`^(slot|good|booted)=([ab])$`)
	triesLine = regexp.MustCompile(`^tries=([0-9]{1,2})$`)
)

// Parse is the state in one file and whether the file is whole: its md5=
// line sums the four lines as Format writes them, or it has no md5= line
// and a slot= and a good= line (tries 0 and booted the slot where it does
// not say, as older systems read it). Of a file that is not, it is the
// lines that still read.
func Parse(raw []byte) (State, bool) {
	vals := map[string][]string{}
	var sums []string
	for _, l := range strings.Split(string(raw), "\n") {
		if m := slotLine.FindStringSubmatch(l); m != nil {
			vals[m[1]] = append(vals[m[1]], m[2])
		} else if m := triesLine.FindStringSubmatch(l); m != nil {
			vals["tries"] = append(vals["tries"], m[1])
		} else if v, ok := strings.CutPrefix(l, "md5="); ok {
			sums = append(sums, v)
		}
	}
	one := func(k string) string {
		if len(vals[k]) == 1 {
			return vals[k][0]
		}
		return ""
	}
	s := State{Slot: one("slot"), Good: one("good"), Booted: one("booted")}
	tries := one("tries")
	s.Tries, _ = strconv.Atoi(tries)
	if len(sums) > 0 {
		whole := len(sums) == 1 && sums[0] == sum(s, tries) && s.Slot != "" && s.Good != "" && s.Booted != "" && tries != ""
		return s, whole
	}
	if s.Slot == "" || s.Good == "" {
		return s, false
	}
	if s.Booted == "" {
		s.Booted = s.Slot
	}
	return s, true
}

func lines(s State, tries string) string {
	return fmt.Sprintf("slot=%s\ngood=%s\ntries=%s\nbooted=%s\n", s.Slot, s.Good, tries, s.Booted)
}

func sum(s State, tries string) string {
	return fmt.Sprintf("%x", md5.Sum([]byte(lines(s, tries))))
}

// Format is the file slot-choose's state_save writes, both copies: the
// lines older readers parse, first and as they were, then the md5= line.
func Format(s State) []byte {
	t := strconv.Itoa(s.Tries)
	return []byte(lines(s, t) + "md5=" + sum(s, t) + "\n")
}

// Read reads the boot state in dir: the file, else its copy. With neither
// whole it takes nothing for the next slot or the good one, which only
// the next change or start writes again; Booted is the slot whose
// dm-verity device is open, else the one a booted= line in either still
// names. why says what was read when it was not the file as it is; err is
// the file's when neither is there.
func Read(dir string) (s State, why string, err error) {
	path := filepath.Join(dir, File)
	raw, err := os.ReadFile(path)
	if s, ok := Parse(raw); err == nil && ok {
		return s, "", nil
	}
	what := "damaged"
	if err != nil {
		what = "missing"
	}
	cp, cerr := os.ReadFile(filepath.Join(dir, Copy))
	if s, ok := Parse(cp); cerr == nil && ok {
		return s, fmt.Sprintf("%s is %s: read its copy", path, what), nil
	}
	if err != nil && cerr != nil {
		return State{}, "", err
	}
	if s.Booted = running(); s.Booted != "" {
		return s, fmt.Sprintf("%s and its copy are damaged: slot %s running, its dm-verity device open", path, s.Booted), nil
	}
	for _, b := range [][]byte{raw, cp} {
		if p, _ := Parse(b); p.Booted != "" {
			s.Booted = p.Booted
			return s, fmt.Sprintf("%s and its copy are damaged: slot %s running, as a booted= line says", path, s.Booted), nil
		}
	}
	return s, fmt.Sprintf("%s and its copy are damaged: no slot is known to run", path), nil
}

func running() string {
	var r []string
	for _, s := range []string{"a", "b"} {
		if _, err := os.Stat(filepath.Join(Devices, "root_"+s)); err == nil {
			r = append(r, s)
		}
	}
	if len(r) == 1 {
		return r[0]
	}
	return ""
}
