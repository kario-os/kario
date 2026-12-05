package powerlog

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/kario-os/kario/hal"
)

// The standby report (28-battery.md §5.1; phone-dev standby-report,
// phone-powerlog standby): where a standby night's battery went, hour by
// hour: the gauge's level and charge, the time suspended, the wakes by
// what ended them, the modem's and Wi-Fi's interrupts, the Shell's
// timers, pushd's heartbeats and pushes, each app's network wakes and the
// minutes the screen was on; then the kernel's counters since boot (Now).

// The Shell's own counters in a line, counted from its start (its line at
// a start, EvStart, counts them from zero): its timers due and its loop's
// events with the screen off (the wake audit, shell/wakes.go), the lines
// (heartbeats) and pushes on pushd's gateway connection, and each app's
// network wakes (NetKey).
const (
	ShellTimers = "sh.timers"
	ShellEvents = "sh.events"
	ShellBeats  = "sh.push.beats"
	ShellPushes = "sh.push.msgs"
	shellPrefix = "sh."
	netPrefix   = "sh.net."
)

// An app's network wakes: pushes for it, data on its own connection that
// woke it, and the wakes the system made for its own connection's
// heartbeat (21-push.md §8).
const (
	NetPush = "push"
	NetData = "data"
	NetBeat = "beat"
)

// NetKey is the counter of an app's network wakes of a kind (NetPush...).
func NetKey(app, kind string) string { return netPrefix + app + "." + kind }

// Now is the counters as they are, as a full line (not logged).
func Now() Record {
	s := take("now")
	r := Record{T: s.t, Ev: "now", Mono: s.mono.Milliseconds(), Boot: s.boot.Milliseconds(), Full: true, BootID: bootID(), V: s.v, L: map[string][]string{}}
	for k, l := range s.lists {
		if len(l) > 0 {
			r.L[k] = l
		}
	}
	return r
}

// hourStats is one hour of the standby report: the time logged in it, of
// that suspended and with the screen on, and on battery the time, the
// time suspended and the charge and level used, split by the share of
// each span in the hour; the gauge's level, current samples, wakes and
// counters' rises at the lines in it.
type hourStats struct {
	start, end             time.Time
	logged, asleep, screen time.Duration
	battery, batAsleep     time.Duration
	uah, pct               float64
	ua                     float64
	uaN                    int
	level                  int64
	hasLevel, ext          bool
	wakes, aborted, failed int
	kinds                  map[string]int
	d                      map[string]int64
}

func (h *hourStats) addUp(o hourStats) {
	h.logged += o.logged
	h.asleep += o.asleep
	h.screen += o.screen
	h.battery += o.battery
	h.batAsleep += o.batAsleep
	h.uah += o.uah
	h.pct += o.pct
	h.ua += o.ua
	h.uaN += o.uaN
	h.wakes += o.wakes
	h.aborted += o.aborted
	h.failed += o.failed
	for k, v := range o.kinds {
		h.kinds[k] += v
	}
	for k, v := range o.d {
		h.d[k] += v
	}
}

func scale(d time.Duration, f float64) time.Duration { return time.Duration(float64(d) * f) }

func hourStart(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), 0, 0, 0, t.Location())
}

// wakeKinds: the kinds of what ended a suspend (wokenBy's sources, else
// the wake interrupt), each once; "unnamed" when neither says.
func wakeKinds(s span) []string {
	var kinds []string
	for k, v := range s.d {
		if name, ok := strings.CutPrefix(k, "ws."); ok && v > 0 {
			if src, ok := strings.CutSuffix(name, ".wake"); ok {
				kinds = append(kinds, kindOr(src))
			}
		}
	}
	if len(kinds) == 0 && s.cur.WakeIRQ != "" {
		kinds = append(kinds, kindOr(s.cur.WakeIRQ))
	}
	if len(kinds) == 0 {
		kinds = append(kinds, "unnamed")
	}
	slices.Sort(kinds)
	return slices.Compact(kinds)
}

func kindOr(name string) string {
	if k := kind(name); k != "" {
		return k
	}
	return "other"
}

// wakeKindOrder: the kinds' columns, in this order; the first three always.
var wakeKindOrder = []string{"RTC", "modem", "Wi-Fi", "keys", "charger", "DSP", "other", "unnamed"}

// hoursOf splits the spans into the wall clock's hours from..to.
func hoursOf(rp replay, from, to time.Time) []hourStats {
	var hs []hourStats
	for t := hourStart(from); t.Before(to) || len(hs) == 0; {
		hs = append(hs, hourStats{start: t, kinds: map[string]int{}, d: map[string]int64{}})
		next := hourStart(t.Add(time.Hour + time.Minute))
		if !next.After(t) {
			next = t.Add(time.Hour)
		}
		t = next
	}
	for i := range hs {
		hs[i].end = to
		if i+1 < len(hs) {
			hs[i].end = hs[i+1].start
		}
	}
	at := func(t time.Time) int {
		i := sort.Search(len(hs), func(i int) bool { return hs[i].start.After(t) }) - 1
		return max(0, min(i, len(hs)-1))
	}
	for _, s := range rp.spans {
		add := func(h *hourStats, f float64) {
			h.logged += scale(s.total(), f)
			h.asleep += scale(s.asleep, f)
			if s.screen {
				h.screen += scale(s.total(), f)
			}
			if s.ext {
				h.ext = true
				return
			}
			h.battery += scale(s.total(), f)
			h.batAsleep += scale(s.asleep, f)
			if s.hasUAh {
				h.uah += f * float64(s.uah)
			}
			if s.hasPct {
				h.pct += f * float64(s.pct)
			}
		}
		t0, t1 := s.prev.T, s.cur.T
		end := &hs[at(t1)]
		if !t1.After(t0) {
			add(end, 1)
		} else {
			for i := at(t0); i <= at(t1); i++ {
				lo, hi := t0, t1
				if hs[i].start.After(lo) {
					lo = hs[i].start
				}
				if hs[i].end.Before(hi) {
					hi = hs[i].end
				}
				if hi.After(lo) {
					add(&hs[i], float64(hi.Sub(lo))/float64(t1.Sub(t0)))
				}
			}
		}
		for k, v := range s.d {
			end.d[k] += v
		}
		if v, ok := s.upNow["bat.pct"]; ok {
			end.level, end.hasLevel = v, true
		}
		if v, ok := s.upNow["bat.ua"]; ok && !s.ext {
			end.ua += float64(max(v, -v))
			end.uaN++
		}
		if s.suspend {
			switch s.cur.Ev {
			case EvResume:
				end.wakes++
				for _, k := range wakeKinds(s) {
					end.kinds[k]++
				}
			case EvAborted:
				end.aborted++
			case EvFailed:
				end.failed++
			}
		}
	}
	return hs
}

// Standby writes the standby report of the records from..to, and the
// kernel's counters since boot from now (nil: none).
func Standby(w io.Writer, recs []Record, from, to time.Time, now *Record) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	p := func(format string, a ...any) { fmt.Fprintf(tw, format+"\n", a...) }
	p("Standby report: %s to %s (%.1f h)", from.Format("2006-01-02 15:04"), to.Format("2006-01-02 15:04"), to.Sub(from).Hours())
	rp := replayOf(recs, from, to)
	if rp.first == nil || len(rp.spans) == 0 {
		p("No power log lines in this time (two lines of one boot at least): the Shell writes them on a phone that sleeps (28-battery.md §5.1)")
	} else {
		standbyLog(p, rp, hoursOf(rp, from, to))
	}
	if now != nil {
		p("")
		sinceBoot(p, *now)
	}
	return tw.Flush()
}

func standbyLog(p func(string, ...any), rp replay, hs []hourStats) {
	tot := hourStats{kinds: map[string]int{}, d: map[string]int64{}}
	charge := false
	for _, s := range rp.spans {
		charge = charge || s.hasUAh && !s.ext
	}
	for _, h := range hs {
		tot.addUp(h)
	}
	// mA on battery: from charge_now where the gauge gives it, else the
	// mean of current_now, read at the lines (the phone awake).
	ma := func(h hourStats) (float64, bool) {
		switch {
		case h.battery <= 0:
			return 0, false
		case charge:
			return h.uah / 1000 / h.battery.Hours(), true
		case h.uaN > 0:
			return h.ua / float64(h.uaN) / 1000, true
		}
		return 0, false
	}
	perHour := func(n int64) string {
		if tot.logged <= 0 {
			return "-"
		}
		return fmt.Sprintf("%.1f", float64(n)/tot.logged.Hours())
	}
	source := "charge_now"
	if !charge {
		source = "current_now, read awake"
	}

	p("Logged %s, %s of it on battery; the screen on %s", dur(tot.logged), dur(tot.battery), dur(tot.screen))
	p("Suspended %s (%s of the time logged): %d wakes, %d suspends called off by a wake-up event, %d failed; suspend_stats: %d suspends, %d failed",
		dur(tot.asleep), share(tot.asleep, tot.logged), tot.wakes, tot.aborted, tot.failed, tot.d["susp.success"], tot.d["susp.fail"])
	if line := s2idleLine(strip(tot.d, "idle."), rp.cpus, tot.asleep); line != "" {
		p("  s2idle\t%s", line)
	}
	if line := socLine(strip(tot.d, "soc."), tot.asleep, tot.logged); line != "" {
		p("  SoC\t%s", line)
	}
	if tot.wakes > 0 {
		var parts []string
		for _, k := range wakeKindOrder {
			if n := tot.kinds[k]; n > 0 {
				parts = append(parts, fmt.Sprintf("%s %s", k, perHour(int64(n))))
			}
		}
		p("Wakes: %s an hour (%s)", perHour(int64(tot.wakes)), strings.Join(parts, ", "))
	}
	if tot.battery > 0 {
		used := tot.pct
		line := fmt.Sprintf("%d %% to %d %%: %.1f %% used", rp.firstV["bat.pct"], rp.lastV["bat.pct"], used)
		if tot.battery >= time.Minute {
			line += fmt.Sprintf(", %.2f %% an hour, %.0f %% a day at this rate", used/tot.battery.Hours(), 24*used/tot.battery.Hours())
		}
		p("On battery")
		p("  level\t%s", line)
		if m, ok := ma(tot); ok {
			full := ""
			if rp.full > 0 {
				full = fmt.Sprintf("; full charge %d mAh", rp.full/1000)
			}
			p("  charge\t%.0f mAh used, %.1f mA on average (%s)%s", m*tot.battery.Hours(), m, source, full)
		}
		p("  suspended\t%s (%s of the time on battery)", dur(tot.batAsleep), share(tot.batAsleep, tot.battery))
	} else {
		p("On battery: never (on external power all the time)")
	}
	p("")

	p("Hour by hour: battery and time (mA from %s, on battery; suspended: share of the time logged)", source)
	p("  hour\tlogged (min)\tpower\tlevel\tused %%\tmAh\tmA\tsuspended\tscreen on (min)")
	for _, h := range hs {
		power := "-"
		switch {
		case h.ext && h.battery > 0:
			power = "both"
		case h.ext:
			power = "external"
		case h.logged > 0:
			power = "battery"
		}
		level, used, mah, mA := "-", "-", "-", "-"
		if h.hasLevel {
			level = fmt.Sprintf("%d %%", h.level)
		}
		if h.battery > 0 {
			used = fmt.Sprintf("%.1f", h.pct)
			if m, ok := ma(h); ok {
				mah, mA = fmt.Sprintf("%.0f", m*h.battery.Hours()), fmt.Sprintf("%.1f", m)
			}
		}
		p("  %s\t%.0f\t%s\t%s\t%s\t%s\t%s\t%s\t%.1f", h.start.Format("15:04"), h.logged.Minutes(), power, level, used, mah, mA, share(h.asleep, h.logged), h.screen.Minutes())
	}
	p("")

	kinds := slices.Clone(wakeKindOrder[:3])
	for _, k := range wakeKindOrder[3:] {
		if tot.kinds[k] > 0 {
			kinds = append(kinds, k)
		}
	}
	irqs := func(d map[string]int64, k string) (int64, map[string]int64) {
		by := map[string]int64{}
		var n int64
		for label, v := range strip(d, "irq.") {
			if kind(label) == k && v > 0 {
				by[label] += v
				n += v
			}
		}
		return n, by
	}
	netSum := func(d map[string]int64) int64 {
		var n int64
		for k, v := range d {
			if strings.HasPrefix(k, netPrefix) {
				n += v
			}
		}
		return n
	}
	p("Hour by hour: wake-ups (wakes: suspends a wake-up ended, under each kind of what ended it; called off: by a wake-up event; the rest counted over the hour)")
	p("  hour\twakes\tcalled off\t%s\tmodem irqs\tWi-Fi irqs\tShell timers\tpush beats\tpushes\tapp net wakes", strings.Join(kinds, "\t"))
	for _, h := range hs {
		row := []string{h.start.Format("15:04"), fmt.Sprint(h.wakes), fmt.Sprint(h.aborted)}
		for _, k := range kinds {
			row = append(row, fmt.Sprint(h.kinds[k]))
		}
		modem, _ := irqs(h.d, "modem")
		wifi, _ := irqs(h.d, "Wi-Fi")
		row = append(row, fmt.Sprint(modem), fmt.Sprint(wifi), fmt.Sprint(h.d[ShellTimers]), fmt.Sprint(h.d[ShellBeats]), fmt.Sprint(h.d[ShellPushes]), fmt.Sprint(netSum(h.d)))
		p("  %s", strings.Join(row, "\t"))
	}
	p("")

	ws := strip(tot.d, "ws.")
	if names := sources(ws); len(names) > 0 {
		p("Kernel wake-up sources (wakeups: ended or called off a suspend; per hour: of the time logged)")
		p("  wakeups\tper hour\tevents\tactive\tkind\tsource")
		for _, name := range names[:min(len(names), 15)] {
			p("  %d\t%s\t%d\t%s\t%s\t%s", ws[name+".wake"], perHour(ws[name+".wake"]), ws[name+".ev"], dur(time.Duration(ws[name+".ms"])*time.Millisecond), kind(name), name)
		}
		p("")
	}

	p("Other wake-ups (per hour: of the time logged)")
	p("  count\tper hour\twhat")
	p("  %d\t%s\tthe Shell's timers due with the screen off (its wake audit)", tot.d[ShellTimers], perHour(tot.d[ShellTimers]))
	p("  %d\t%s\tthe Shell's loop events with the screen off", tot.d[ShellEvents], perHour(tot.d[ShellEvents]))
	p("  %d\t%s\tpush heartbeats (lines on pushd's gateway connection)", tot.d[ShellBeats], perHour(tot.d[ShellBeats]))
	p("  %d\t%s\tpushes", tot.d[ShellPushes], perHour(tot.d[ShellPushes]))
	for _, k := range []string{"modem", "Wi-Fi"} {
		n, by := irqs(tot.d, k)
		var top3 []string
		for _, label := range top(by, 3) {
			top3 = append(top3, fmt.Sprintf("%s: %d", label, by[label]))
		}
		what := k + " interrupts"
		if len(top3) > 0 {
			what += " (" + strings.Join(top3, ", ") + ")"
		}
		p("  %d\t%s\t%s", n, perHour(n), what)
	}
	p("")

	type appWakes struct{ push, data, beat int64 }
	apps := map[string]*appWakes{}
	for k, v := range tot.d {
		rest, ok := strings.CutPrefix(k, netPrefix)
		i := strings.LastIndex(rest, ".")
		if !ok || i <= 0 || v <= 0 {
			continue
		}
		a := apps[rest[:i]]
		if a == nil {
			a = &appWakes{}
			apps[rest[:i]] = a
		}
		switch rest[i+1:] {
		case NetPush:
			a.push += v
		case NetData:
			a.data += v
		case NetBeat:
			a.beat += v
		}
	}
	if len(apps) == 0 {
		p("Network wakes by app: none")
		return
	}
	total := map[string]int64{}
	for id, a := range apps {
		total[id] = a.push + a.data + a.beat
	}
	p("Network wakes by app (pushes for it; data on its own connection that woke it; the system's wakes for its own heartbeat)")
	p("  pushes\tdata\theartbeats\tper hour\tapp")
	for _, id := range top(total, 0) {
		a := apps[id]
		p("  %d\t%d\t%d\t%s\t%s", a.push, a.data, a.beat, perHour(total[id]), id)
	}
}

// strip is v's keys with prefix, without it.
func strip(v map[string]int64, prefix string) map[string]int64 {
	out := map[string]int64{}
	for k, n := range v {
		if rest, ok := strings.CutPrefix(k, prefix); ok {
			out[rest] = n
		}
	}
	return out
}

// sources are the wake-up sources in ws (<name>.wake, .ev, .ms) that woke
// the phone or reported events, by wakeups, then events.
func sources(ws map[string]int64) []string {
	var out []string
	for k := range ws {
		if name, ok := strings.CutSuffix(k, ".ev"); ok && (ws[k] > 0 || ws[name+".wake"] > 0) {
			out = append(out, name)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if ws[a+".wake"] != ws[b+".wake"] {
			return ws[a+".wake"] > ws[b+".wake"]
		}
		if ws[a+".ev"] != ws[b+".ev"] {
			return ws[a+".ev"] > ws[b+".ev"]
		}
		return a < b
	})
	return out
}

// s2idleLine: each CPU idle state's share of the CPUs' time suspended
// (idle's <state>.s2us), "" without any.
func s2idleLine(idle map[string]int64, cpus int64, asleep time.Duration) string {
	if cpus <= 0 || asleep <= 0 {
		return ""
	}
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(idle)) {
		if st, ok := strings.CutSuffix(k, ".s2us"); ok {
			parts = append(parts, fmt.Sprintf("%s %.0f %%", st, 100*float64(idle[k])/float64(asleep.Microseconds()*cpus)))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "share of the CPUs' time suspended in each idle state: " + strings.Join(parts, ", ")
}

// socLine: qcom_stats' SoC sleep modes (aosd, cxsd, ddr) as a share of
// the time suspended, the subsystems' sleep as one of the whole time; ""
// without any.
func socLine(soc map[string]int64, asleep, whole time.Duration) string {
	var sleep, subs []string
	for _, k := range slices.Sorted(maps.Keys(soc)) {
		n, ok := strings.CutSuffix(k, ".ticks")
		if !ok {
			continue
		}
		switch n {
		case "aosd", "cxsd", "ddr":
			sleep = append(sleep, n+" "+share(ticks(soc[k]), asleep))
		default:
			subs = append(subs, n+" "+share(ticks(soc[k]), whole))
		}
	}
	var parts []string
	if len(sleep) > 0 {
		parts = append(parts, "sleep modes' share of the time suspended: "+strings.Join(sleep, ", "))
	}
	if len(subs) > 0 {
		parts = append(parts, "subsystems asleep: "+strings.Join(subs, ", "))
	}
	return strings.Join(parts, "; ")
}

func long(d time.Duration) string {
	if d >= 48*time.Hour {
		return fmt.Sprintf("%.1f days", d.Hours()/24)
	}
	return dur(d)
}

// sinceBoot: the kernel's counters in now, which count from the boot.
func sinceBoot(p func(string, ...any), now Record) {
	v := now.V
	up := time.Duration(now.Boot) * time.Millisecond
	asleep := time.Duration(now.Boot-now.Mono) * time.Millisecond
	p("Since boot (the kernel's counters at %s): up %s, suspended %s (%s)", now.T.Format("2006-01-02 15:04:05"), long(up), long(asleep), share(asleep, up))
	if _, ok := v["susp.success"]; ok {
		line := fmt.Sprintf("%d suspends, %d failed", v["susp.success"], v["susp.fail"])
		if f := now.L[ListFail]; len(f) > 0 {
			line += "; last failure: " + strings.Join(f, ", ")
		}
		p("  suspend_stats\t%s", line)
	}
	if pct, ok := v["bat.pct"]; ok {
		parts := []string{fmt.Sprintf("%d %%", pct)}
		if n, ok := v["bat.uv"]; ok {
			parts = append(parts, fmt.Sprintf("%.3f V", float64(n)/1e6))
		}
		if n, ok := v["bat.ua"]; ok {
			parts = append(parts, fmt.Sprintf("current_now %.1f mA", float64(n)/1000))
		}
		if n, ok := v["bat.uah"]; ok {
			parts = append(parts, fmt.Sprintf("charge_now %d mAh%s", n/1000, fullOf(v["bat.full_uah"])))
		}
		if n, ok := v["bat.temp"]; ok {
			parts = append(parts, fmt.Sprintf("%.1f C", float64(n)/10))
		}
		parts = append(parts, map[bool]string{false: "on battery", true: "on external power"}[v["bat.ext"] == 1])
		p("  battery\t%s", strings.Join(parts, ", "))
	}
	if line := s2idleLine(strip(v, "idle."), v["cpus"], asleep); line != "" {
		p("  s2idle\t%s", line)
	}
	if line := socLine(strip(v, "soc."), asleep, up); line != "" {
		p("  SoC\t%s", line)
	}
	active := "none"
	if l := now.L[ListActive]; len(l) > 0 {
		active = strings.Join(l, ", ")
	}
	p("  active now\t%s", active)
	ws := strip(v, "ws.")
	if names := sources(ws); len(names) > 0 {
		p("Wake-up sources since boot (per hour: of the time up)")
		p("  wakeups\tper hour\tevents\tactive\tkind\tsource")
		for _, name := range names[:min(len(names), 15)] {
			per := "-"
			if up > 0 {
				per = fmt.Sprintf("%.1f", float64(ws[name+".wake"])/up.Hours())
			}
			p("  %d\t%s\t%d\t%s\t%s\t%s", ws[name+".wake"], per, ws[name+".ev"], dur(time.Duration(ws[name+".ms"])*time.Millisecond), kind(name), name)
		}
	}
}

// RawFile is a file of the standby report's pack.
type RawFile struct {
	Name string
	Body []byte
}

// rawMax: a raw file longer than this goes in by its beginning.
const rawMax = 1 << 20

// RawFiles are the kernel's files the counters come from, as they are
// now: whole where the kernel writes a table (/proc/interrupts, debugfs'
// wakeup_sources, suspend_stats and pm_genpd_summary), and the attribute
// directories as grep -H would print them (the wake-up sources,
// /sys/power and its suspend_stats, the power supplies' uevent, the CPU
// idle states with their s2idle counts, qcom_stats, the power domains'
// idle states). /sys/power/wakeup_count is left out: reading it waits
// while a wake-up event is being handled.
func RawFiles() []RawFile {
	var out []RawFile
	add := func(name string, body []byte) {
		if len(body) > rawMax {
			body = append(body[:rawMax:rawMax], "\n(cut at 1 MB)\n"...)
		}
		out = append(out, RawFile{name, body})
	}
	for _, f := range []struct{ name, path string }{
		{"interrupts", filepath.Join(ProcRoot, "interrupts")},
		{"wakeup_sources", sys("kernel", "debug", "wakeup_sources")},
		{"suspend_stats", sys("kernel", "debug", "suspend_stats")},
		{"pm_genpd_summary", sys("kernel", "debug", "pm_genpd", "pm_genpd_summary")},
	} {
		if raw, err := hal.ReadAttr(f.path); err == nil {
			add(f.name, raw)
		}
	}
	for _, g := range []struct {
		name string
		pats []string
	}{
		{"wakeup.txt", []string{"class/wakeup/wakeup*/*"}},
		{"power.txt", []string{"power/state", "power/mem_sleep", "power/pm_wakeup_irq", "power/wake_lock", "power/suspend_stats/*"}},
		{"power_supply.txt", []string{"class/power_supply/*/uevent"}},
		{"cpuidle.txt", []string{"devices/system/cpu/cpu[0-9]*/cpuidle/state*/*", "devices/system/cpu/cpu[0-9]*/cpuidle/state*/s2idle/*"}},
		{"qcom_stats.txt", []string{"kernel/debug/qcom_stats/*"}},
		{"pm_genpd.txt", []string{"kernel/debug/pm_genpd/*/idle_states"}},
	} {
		var buf bytes.Buffer
		for _, pat := range g.pats {
			paths, _ := filepath.Glob(filepath.Join(hal.SysRoot, pat))
			for _, p := range paths {
				if st, err := os.Lstat(p); err != nil || !st.Mode().IsRegular() {
					continue
				}
				rel, _ := filepath.Rel(hal.SysRoot, p)
				name := "/sys/" + filepath.ToSlash(rel)
				raw, err := hal.ReadAttr(p)
				if err != nil {
					fmt.Fprintf(&buf, "%s: (%v)\n", name, err)
					continue
				}
				for _, line := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
					fmt.Fprintf(&buf, "%s:%s\n", name, line)
				}
			}
		}
		if buf.Len() > 0 {
			add(g.name, buf.Bytes())
		}
	}
	return out
}
