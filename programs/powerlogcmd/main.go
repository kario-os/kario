// phone-powerlog turns the Shell's power log (hal/powerlog, 28-battery.md
// §5.1) into tables: where a night's time and battery went, what woke the
// phone and what kept it awake.
//
//	phone-powerlog report [-since TIME] [-until TIME] [-state-dir DIR] [FILE...]
//
// TIME is @<unix seconds> (date +%s), RFC 3339 or HH:MM (the last one
// before now). Without FILE it reads the log in the state directory (the
// one kept before it started over first). It runs on a computer too, on a
// log copied off the phone (kario device pull, a bug report's power.jsonl).
package powerlogcmd

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kario-os/kario/hal/powerlog"
)

// Main is the program: kario-system runs it by the name it was called by.
func Main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, time.Now())) }

func run(args []string, out, errOut io.Writer, now time.Time) int {
	say := func(f string, a ...any) { fmt.Fprintf(errOut, "phone-powerlog: "+f+"\n", a...) }
	if len(args) == 0 || args[0] != "report" {
		say("report [-since TIME] [-until TIME] [-state-dir DIR] [FILE...]")
		return 2
	}
	fs := flag.NewFlagSet("phone-powerlog report", flag.ContinueOnError)
	fs.SetOutput(errOut)
	since := fs.String("since", "", "from this time: @<unix seconds>, RFC 3339 or HH:MM")
	until := fs.String("until", "", "to this time")
	stateDir := fs.String("state-dir", "/var/lib/phone", "the Shell's state directory, where the log is")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	var from, to time.Time
	for _, t := range []struct {
		arg string
		at  *time.Time
	}{{*since, &from}, {*until, &to}} {
		if t.arg == "" {
			continue
		}
		at, err := parseTime(t.arg, now)
		if err != nil {
			say("%v", err)
			return 2
		}
		*t.at = at
	}
	files := fs.Args()
	if len(files) == 0 {
		p := filepath.Join(*stateDir, powerlog.Name)
		files = []string{p + ".1", p}
	}
	recs, bad, err := powerlog.ReadFiles(files...)
	if err != nil {
		say("%v", err)
		return 1
	}
	if err := powerlog.Report(out, recs, from, to); err != nil {
		say("%v", err)
		return 1
	}
	if bad > 0 {
		fmt.Fprintf(out, "Lines that did not parse (cut short when the power went): %d\n", bad)
	}
	return 0
}

func parseTime(s string, now time.Time) (time.Time, error) {
	if sec, ok := strings.CutPrefix(s, "@"); ok {
		n, err := strconv.ParseInt(sec, 10, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("%q: not @<unix seconds>", s)
		}
		return time.Unix(n, 0), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	hm, err := time.ParseInLocation("15:04", s, now.Location())
	if err != nil {
		return time.Time{}, fmt.Errorf("%q: not @<unix seconds>, RFC 3339 or HH:MM", s)
	}
	t := time.Date(now.Year(), now.Month(), now.Day(), hm.Hour(), hm.Minute(), 0, 0, now.Location())
	if t.After(now) {
		t = t.AddDate(0, 0, -1)
	}
	return t, nil
}
