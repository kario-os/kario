package powerlog

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// squeeze is out with each run of spaces one space, so that tests do not
// depend on the columns' widths.
func squeeze(out string) string {
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		lines = append(lines, strings.Join(strings.Fields(l), " "))
	}
	return strings.Join(lines, "\n")
}

func wantLines(t *testing.T, got string, want ...string) {
	t.Helper()
	sq := squeeze(got)
	for _, w := range want {
		if !strings.Contains(sq, w) {
			t.Errorf("report lacks %q:\n%s", w, got)
		}
	}
}

// A standby night from 22:00 to 01:00: half an hour with the screen on,
// then two hours suspended, woken by the RTC at 23:31 and by the modem at
// 00:31, a push heartbeat and pushes in the seconds awake, a suspend a
// wake-up event called off. The spans across 23:00 and 00:00 go into
// both hours by their share; every number below is worked out by hand.
func TestStandbyNight(t *testing.T) {
	n := &night{t0: time.Date(2026, 12, 4, 22, 0, 0, 0, time.UTC)}
	n.add(EvStart, 0, 0, "", map[string]int64{
		"screen": 1, "bat.pct": 90, "bat.uah": 3000000, "bat.full_uah": 3300000, "bat.ua": -300000, "bat.ext": 0, "cpus": 8,
		"ws.alarmtimer.wake": 0, "ws.alarmtimer.ev": 0, "ws." + ipcrtr + ".wake": 0, "ws." + ipcrtr + ".ev": 0,
		"irq.120 ipa": 0, "irq.230 WLAN_CE_2": 0, "irq.11 arch_timer": 0, "susp.success": 0, "susp.fail": 0,
		"idle.cluster-pd.s2us": 0, "soc.aosd.ticks": 0, ShellTimers: 0, ShellEvents: 0, ShellBeats: 0, ShellPushes: 0,
	})
	n.add(EvScreenOff, 30*time.Minute, 0, "", map[string]int64{"screen": 0, "bat.uah": 2940000, "bat.pct": 88, "bat.ua": -100000})
	n.add(EvSuspend, time.Minute, 0, "until 23:31:00", map[string]int64{"bat.uah": 2938800, ShellTimers: 12, ShellEvents: 30})
	n.add(EvResume, 0, time.Hour, "", map[string]int64{"bat.uah": 2908800, "bat.pct": 87, "ws.alarmtimer.wake": 1, "ws.alarmtimer.ev": 1,
		"susp.success": 1, "idle.cluster-pd.s2us": 25_920_000_000, "soc.aosd.ticks": 19_200_000 * 1800, "irq.120 ipa": 40, "irq.11 arch_timer": 1000})
	n.add(EvSuspend, 10*time.Second, 0, "", map[string]int64{"bat.uah": 2907800, ShellTimers: 14, ShellBeats: 1, ShellPushes: 1,
		NetKey("com.example.chat", NetPush): 1})
	n.add(EvResume, 0, time.Hour, "", map[string]int64{"bat.uah": 2877800, "bat.pct": 86, "ws." + ipcrtr + ".wake": 1, "ws." + ipcrtr + ".ev": 3,
		"susp.success": 2, "idle.cluster-pd.s2us": 51_840_000_000, "soc.aosd.ticks": 19_200_000 * 3600, "irq.120 ipa": 100, "irq.230 WLAN_CE_2": 5})
	n.add(EvSuspend, 10*time.Second, 0, "", map[string]int64{"bat.uah": 2876800, ShellTimers: 16, ShellPushes: 3,
		NetKey("com.example.chat", NetPush): 2, NetKey("com.example.mail", NetPush): 1, NetKey("com.example.chat", NetBeat): 1})
	n.add(EvAborted, time.Second, 0, "", map[string]int64{"ws." + ipcrtr + ".ev": 4})

	var out bytes.Buffer
	if err := Standby(&out, n.recs, n.t0, n.t0.Add(3*time.Hour), nil); err != nil {
		t.Fatal(err)
	}
	// 2 h 31 min 21 s logged (2.5225 h), 2 h of it suspended; 123.2 mAh.
	wantLines(t, out.String(),
		"Standby report: 2026-12-04 22:00 to 2026-12-05 01:00 (3.0 h)",
		"Logged 2.5 h, 2.5 h of it on battery; the screen on 30.0 min",
		"Suspended 2.0 h (79 % of the time logged): 2 wakes, 1 suspends called off by a wake-up event, 0 failed; suspend_stats: 2 suspends, 0 failed",
		"s2idle share of the CPUs' time suspended in each idle state: cluster-pd 90 %",
		"SoC sleep modes' share of the time suspended: aosd 50 %",
		"Wakes: 0.8 an hour (RTC 0.4, modem 0.4)",
		"level 90 % to 86 %: 4.0 % used, 1.59 % an hour, 38 % a day at this rate",
		"charge 123 mAh used, 48.8 mA on average (charge_now); full charge 3300 mAh",
		"suspended 2.0 h (79 % of the time on battery)",
		"hour logged (min) power level used % mAh mA suspended screen on (min)",
		// 22:00: 30 + 1 min awake and 29 of the first suspend's 60.
		"22:00 60 battery 88 % 2.5 76 75.7 48 % 30.0",
		// 23:00: 31 min of the first suspend, 10 s awake, 1730 s of the second.
		"23:00 60 battery 87 % 1.0 31 30.9 100 % 0.0",
		// 00:00 to 00:31:21: 1870 s of the second suspend, 11 s awake.
		"00:00 31 battery 86 % 0.5 17 31.7 99 % 0.0",
		"hour wakes called off RTC modem Wi-Fi modem irqs Wi-Fi irqs Shell timers push beats pushes app net wakes",
		"22:00 0 0 0 0 0 0 0 12 0 0 0",
		"23:00 1 0 1 0 0 40 0 2 1 1 1",
		"00:00 1 1 0 1 0 60 5 2 0 2 3",
		"1 0.4 4 0.0 s modem "+ipcrtr,
		"1 0.4 1 0.0 s RTC alarmtimer",
		"16 6.3 the Shell's timers due with the screen off (its wake audit)",
		"30 11.9 the Shell's loop events with the screen off",
		"1 0.4 push heartbeats (lines on pushd's gateway connection)",
		"3 1.2 pushes",
		"100 39.6 modem interrupts (120 ipa: 100)",
		"5 2.0 Wi-Fi interrupts (230 WLAN_CE_2: 5)",
		"pushes data heartbeats per hour app",
		"2 0 1 1.2 com.example.chat",
		"1 0 0 0.4 com.example.mail",
	)
	if strings.Index(out.String(), "com.example.chat") > strings.Index(out.String(), "com.example.mail") {
		t.Errorf("the app with more network wakes is not first:\n%s", out.String())
	}

	out.Reset()
	if err := Standby(&out, nil, n.t0, n.t0.Add(3*time.Hour), nil); err != nil {
		t.Fatal(err)
	}
	wantLines(t, out.String(), "No power log lines in this time")
}

// A Shell that starts again counts its counters from zero: its start's
// line is what it counted, even above the last line of the one before.
// Without charge_now the mA are current_now's mean, on battery only; an
// hour partly on the charger says so, the charger's time leaves the
// battery's columns.
func TestStandbyRestartAndCharger(t *testing.T) {
	n := &night{t0: time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)}
	n.add(EvStart, 0, 0, "", map[string]int64{"screen": 0, "bat.pct": 50, "bat.ua": -40000, "bat.ext": 0, ShellTimers: 0, "cpus": 4})
	n.add(EvTick, 30*time.Minute, 0, "", map[string]int64{"bat.ua": -60000, ShellTimers: 5, "bat.pct": 49})
	n.add(EvStart, 15*time.Minute, 0, "", map[string]int64{"screen": 0, "bat.pct": 49, "bat.ua": -50000, "bat.ext": 0, ShellTimers: 8, "cpus": 4})
	n.recs[len(n.recs)-1].Full, n.recs[len(n.recs)-1].BootID = true, "b1"
	n.add(EvTick, 30*time.Minute, 0, "", map[string]int64{"bat.ext": 1, "bat.ua": 500000, "bat.pct": 52})
	n.add(EvTick, 30*time.Minute, 0, "", map[string]int64{"bat.pct": 55})

	var out bytes.Buffer
	if err := Standby(&out, n.recs, n.t0, n.t0.Add(2*time.Hour), nil); err != nil {
		t.Fatal(err)
	}
	wantLines(t, out.String(),
		"level 50 % to 55 %: 1.0 % used, 1.33 % an hour, 32 % a day at this rate",
		"charge 41 mAh used, 55.0 mA on average (current_now, read awake)",
		"Hour by hour: battery and time (mA from current_now, read awake, on battery;",
		"10:00 60 both 49 % 1.0 41 55.0 0 % 0.0",
		"11:00 45 external 55 % - - - 0 % 0.0",
		"13 7.4 the Shell's timers due with the screen off",
	)
}

// Now reads the counters as they are; the report's part since boot says
// how long the phone was up and suspended, the battery as the gauge has
// it, s2idle's residency and the wake-up sources. RawFiles holds the
// kernel's files as they are, the attribute directories grep -H style,
// never /sys/power/wakeup_count (it waits while a wake-up is handled) and
// never what is not a file.
func TestStandbyNowAndRawFiles(t *testing.T) {
	mono, boot := 2*time.Hour, 10*time.Hour
	set := fakeBoard(t, &mono, &boot)
	set("sys/devices/system/cpu/cpu0/cpuidle/state1/s2idle/time", "25920000000")
	set("sys/class/power_supply/bq27411-0/uevent", "POWER_SUPPLY_NAME=bq27411-0\nPOWER_SUPPLY_CHARGE_NOW=2000000")
	set("sys/power/wakeup_count", "12")
	set("sys/power/mem_sleep", "[s2idle]")
	set("sys/kernel/debug/wakeup_sources", "name\t\tactive_count\nalarmtimer\t2")
	if err := os.Symlink(boardPath("sys/devices"), boardPath("sys/class/wakeup/wakeup0/device")); err != nil {
		t.Fatal(err)
	}

	now := Now()
	if !now.Full || now.Ev != "now" || now.BootID != "boot-1" || now.V["bat.uah"] != 2000000 || now.Boot != boot.Milliseconds() {
		t.Fatalf("Now: %+v", now)
	}
	var out bytes.Buffer
	if err := Standby(&out, nil, now.T.Add(-12*time.Hour), now.T, &now); err != nil {
		t.Fatal(err)
	}
	wantLines(t, out.String(),
		"up 10.0 h, suspended 8.0 h (80 %)",
		"suspend_stats 4 suspends, 0 failed",
		"battery 80 %, 3.900 V, current_now -60.0 mA, charge_now 2000 mAh (full charge 2700 mAh), on battery",
		"s2idle share of the CPUs' time suspended in each idle state: little-rail-power-collapse 90 %",
		"SoC sleep modes' share of the time suspended: aosd 0 %; subsystems asleep: modem 0 %",
		"active now none",
		"7 0.7 9 0.0 s modem "+ipcrtr,
		"2 0.2 2 0.0 s RTC pm8xxx_rtc_alarm",
	)

	files := map[string]string{}
	for _, f := range RawFiles() {
		files[f.Name] = string(f.Body)
	}
	for name, want := range map[string]string{
		"interrupts":       "167:          3          0  pmic_arb 3 Edge      pm8xxx_rtc_alarm",
		"wakeup_sources":   "alarmtimer\t2",
		"wakeup.txt":       "/sys/class/wakeup/wakeup1/wakeup_count:7\n",
		"power.txt":        "/sys/power/suspend_stats/success:4\n",
		"power_supply.txt": "/sys/class/power_supply/bq27411-0/uevent:POWER_SUPPLY_CHARGE_NOW=2000000\n",
		"cpuidle.txt":      "/sys/devices/system/cpu/cpu0/cpuidle/state1/s2idle/time:25920000000\n",
		"qcom_stats.txt":   "/sys/kernel/debug/qcom_stats/modem:Accumulated Duration: 19200000\n",
		"pm_genpd.txt":     "/sys/kernel/debug/pm_genpd/cluster-pd/idle_states:S0             40",
	} {
		if !strings.Contains(files[name], want) {
			t.Errorf("%s lacks %q:\n%s", name, want, files[name])
		}
	}
	if !strings.Contains(files["power.txt"], "/sys/power/mem_sleep:[s2idle]\n") || strings.Contains(files["power.txt"], "wakeup_count") {
		t.Errorf("power.txt:\n%s", files["power.txt"])
	}
	if strings.Contains(files["wakeup.txt"], "/device") {
		t.Errorf("wakeup.txt followed a link:\n%s", files["wakeup.txt"])
	}
}

// boardPath is a path in the fake board's tree (fakeBoard).
func boardPath(rel string) string {
	root := filepath.Dir(ProcRoot)
	return filepath.Join(root, rel)
}
