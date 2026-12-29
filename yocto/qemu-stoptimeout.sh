#!/bin/sh
# Run inside `kas-container shell`: how long a power-off takes on QEMU
# (11-platform-architecture.md §5, 28-battery.md §7). Two boots of the
# image with phone.gui=1, so the Shell runs under phone-display.service as
# on a phone, and phone.stoptimeout-test (phone-stoptimeout-test.service,
# stoptimeout-test.sh), which powers the machine off once the Shell is up:
# plain, every service as it is; stubborn, with a service beside them that
# ignores SIGTERM. In both a stand-in for a Qualcomm board's rmtfs runs,
# whose stop takes the modem down; in plain also the bring-up images' getty
# on a USB serial gadget (dummy_hcd) whose link is suspended, as the 6T's
# with the cable pulled. systemd.log_target=kmsg puts PID 1's Stopping and
# Stopped lines in the kernel's log, so they reach the console with the
# kernel's time stamps (systemd.log_ratelimit_kmsg=0: else it drops all
# but 200 lines in 5 s, a power-off's first second): from the test's mark
# to "reboot: Power down" is the power-off, from a unit's Stopping to its
# Stopped its stop. Checks:
# the machine powered off; plain, no unit's stop timed out (nothing cut
# short by the stop timeouts); PID 1 was never silent for $silent_max s
# (closing ttyGS0 held it 15 s, and the 6T's watchdog restarted the phone);
# iwd had stopped before the stand-in's stop began, and ModemManager where
# it runs, not in the emulator's image (stopped beside it, the 6T's
# power-off took up to 44 s with the screen black, 39-oneplus-6t.md
# §16.25); stubborn, the stubborn service's stop timed out and held the
# power-off for at most $stubborn_max s, no other unit's did; both
# power-offs within $poweroff_max s (systemd's own 90 s before SIGKILL
# fails the stubborn boot). A boot that gets stuck is cut off
# (qemu-boot.sh).
set -u
here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=yocto/qemu-boot.sh
. "$here"/qemu-boot.sh
cd /work/build || exit 1
deploy=tmp/deploy/images/qemuarm64
w=/work/build/stoptimeout-test
log=/work/build/qemu-stoptimeout.log
rm -rf "$w" && mkdir -p "$w"
rootfs=$w/phone-image.rootfs.ext4
zstd -q -d -o "$rootfs" "$(readlink -f $deploy/phone-image-qemuarm64.rootfs.ext4.zst)" || exit 2
conf=$(readlink -f $deploy/phone-image-qemuarm64.rootfs.qemuboot.conf)
export QB_SLIRP_OPT="-netdev user,id=net0"
: > "$log"
stubborn=phone-stoptimeout-stubborn.service
stubborn_says=phone-stoptimeout-stubborn
stubborn_max=20
poweroff_max=60
silent_max=10

failed=0
result() {
	echo "PHONE-STOPTIMEOUT: $1: $2 ($3)" | tee -a "$log"
	[ "$2" = PASS ] || failed=1
}
# stops: of the console's text from the test's mark on, "<seconds>
# <description>" for each unit stopped (PID 1's Stopping and Stopped lines
# name units by their description), "timeout <unit>" for each whose stop
# timed out, and "total <seconds>" once the machine powered down. A
# kernel line can start after systemd's own status line on the same console
# line ("Stopping <description>..." with no newline yet).
stops() {
	awk '
	!match($0, /\[ *[0-9]+\.[0-9]+\] /) { next }
	{ t = substr($0, RSTART + 1, RLENGTH - 3) + 0; rest = substr($0, RSTART + RLENGTH) }
	!start { if (rest == "PHONE-STOPTIMEOUT-TEST: poweroff") start = t; next }
	rest ~ /^systemd\[1\]: Stopping / { k = substr(rest, 22); sub(/\.\.\.$/, "", k); began[k] = t; next }
	rest ~ /^systemd\[1\]: Stopped / { k = substr(rest, 21); sub(/\.$/, "", k); if (k in began) took[k] = t - began[k]; next }
	rest ~ /^systemd\[1\]: [^ ]+: .*timed out\. (Killing|Skipping)/ { u = substr(rest, 13); sub(/: .*/, "", u); out[u] = 1; next }
	rest ~ /^reboot: Power down/ { end = t }
	END {
		for (k in took) printf "%.1f %s\n", took[k], k
		for (u in out) print "timeout " u
		if (start && end) printf "total %.1f\n", end - start
	}'
}
# modem_order <units>: of the same text, "before <unit>..." for those of the
# units that ended before PID 1 began to stop the stand-in for rmtfs,
# "beside <unit>..." for those that ended after, or did not.
modem_order() {
	awk -v units="$1" '
	!match($0, /\[ *[0-9]+\.[0-9]+\] /) { next }
	{ rest = substr($0, RSTART + RLENGTH) }
	!start { if (rest == "PHONE-STOPTIMEOUT-TEST: poweroff") start = 1; next }
	rest ~ /^systemd\[1\]: [^ ]+\.service: (Deactivated successfully|Failed with result)/ && !began { u = substr(rest, 13); sub(/: .*/, "", u); ended[u] = 1; next }
	rest ~ /^systemd\[1\]: Stopping phone-stoptimeout-modem/ { began = 1 }
	END {
		if (!began) { print "the stand-in for rmtfs was not stopped"; exit }
		n = split(units, want, " ")
		for (i = 1; i <= n; i++) if (want[i] in ended) before = before " " want[i]; else beside = beside " " want[i]
		if (before) printf "before%s", before
		if (beside) printf "%sbeside%s", before ? ", " : "", beside
		print ""
	}'
}
# silent: of the same text, the longest PID 1 wrote nothing for from the
# test's mark to the machine's power-down: "<seconds> s after <its last
# line>".
silent() {
	awk '
	!match($0, /\[ *[0-9]+\.[0-9]+\] /) { next }
	{ t = substr($0, RSTART + 1, RLENGTH - 3) + 0; rest = substr($0, RSTART + RLENGTH) }
	!start { if (rest == "PHONE-STOPTIMEOUT-TEST: poweroff") { start = 1; last = t; said = rest } next }
	rest ~ /^systemd\[1\]: / || rest ~ /^reboot: Power down/ {
		if (t - last > most) { most = t - last; after = said }
		last = t; said = rest
	}
	END { if (start) printf "%.1f s after %s\n", most, after }'
}
within() { awk -v a="$1" -v b="$2" 'BEGIN { exit !(a <= b) }'; }

# boot <mode>: one boot, its console in $w/console-<mode>.log; sets code,
# took, clean, stopped, total and timeouts. The run lasts as long as the
# machine prints (its disk a snapshot, whose writes go to a temporary
# file); a cut-off is said as a failure, <mode> run (qemu-boot.sh).
boot() {
	c=$w/console-$1.log
	params="phone.gui=1 phone.stoptimeout-test=$1 systemd.log_target=kmsg systemd.log_ratelimit_kmsg=0 printk.devkmsg=on"
	echo "booting qemuarm64: $params; console: $c"
	start=$(date +%s)
	qemu_boot "$1" "$c" "" "$conf" "$rootfs" nographic slirp snapshot bootparams="$params"
	code=$?
	took=$(($(date +%s) - start))
	clean=$(python3 "$here"/qemu-console.py text "$c" 2> "$w/console-$1.wrong")
	stopped=$(echo "$clean" | stops)
	total=$(echo "$stopped" | sed -n 's/^total //p')
	timeouts=$(echo "$stopped" | sed -n 's/^timeout //p' | sort | tr '\n' ' ')
	{
		echo "== $1: qemu exited with $code after $took s"
		echo "$clean" | grep -a -e 'PHONE-STOPTIMEOUT-TEST' -e 'timed out' -e 'reboot: '
		echo "== $1: the power-off took ${total:-?} s; the slowest stops:"
		echo "$stopped" | grep -E '^[0-9.]+ ' | sort -g -r | head -n 10
	} >> "$log"
	[ -z "$qemu_cut" ] || result "$1 run" FAIL "$qemu_cut"
}

for mode in plain stubborn; do
	boot $mode
	[ ! -s "$w/console-$mode.wrong" ] || result "$mode console" FAIL "$(tr '\n' ';' < "$w/console-$mode.wrong")"
	if [ "$code" = 0 ] && echo "$clean" | grep -aq 'reboot: Power down'; then
		result "$mode poweroff" PASS "the machine powered off"
	else
		result "$mode poweroff" FAIL "qemu exited with $code after $took s"
	fi
	if [ -z "$total" ]; then
		result "$mode took" FAIL "no PHONE-STOPTIMEOUT-TEST: poweroff mark, or no power-down after it"
	elif within "$total" $poweroff_max; then
		result "$mode took" PASS "the power-off took $total s, at most $poweroff_max"
	else
		result "$mode took" FAIL "the power-off took $total s, more than $poweroff_max"
	fi
	case $mode in
	plain)
		if [ -z "$timeouts" ]; then
			result "$mode no-timeout" PASS "no unit's stop timed out"
		else
			result "$mode no-timeout" FAIL "timed out: $timeouts"
		fi
		quiet=$(echo "$clean" | silent)
		console=$(echo "$clean" | sed -n 's/^PHONE-STOPTIMEOUT-TEST: console: //p')
		if [ "$console" = "serial-getty@ttyGS0.service active, the link suspended" ] && [ -n "$quiet" ] && within "${quiet%% *}" $silent_max; then
			result "$mode pid1" PASS "PID 1 silent for at most $quiet, the USB console's cable pulled"
		else
			result "$mode pid1" FAIL "PID 1 silent for ${quiet:-?}, more than $silent_max s, or no pulled USB console: ${console:-not said}"
		fi
		runs=$(echo "$clean" | sed -n 's/^PHONE-STOPTIMEOUT-TEST: modem: //p')
		ran=$(echo "$runs" | tr ',' '\n' | awk '$2 == "active" && $1 != "rmtfs.service" { printf "%s%s", n++ ? " " : "", $1 }')
		order=$(echo "$clean" | modem_order "$ran")
		case "$ran/$order" in
		*iwd.service*/before*beside*) verdict=FAIL ;;
		*iwd.service*/before*) verdict=PASS ;;
		*) verdict=FAIL ;;
		esac
		result "$mode modem-last" $verdict "against the stand-in for the modem's rmtfs: $order (ran: ${runs:-not said})"
		;;
	stubborn)
		held=$(echo "$stopped" | awk -v d=$stubborn_says '$1 ~ /^[0-9.]+$/ && substr($0, index($0, " ") + 1) == d { print $1 }')
		if [ "$timeouts" = "$stubborn " ] && [ -n "$held" ] && within "$held" $stubborn_max; then
			result "$mode held" PASS "the stubborn service killed after its stop timed out, $held s after its stop began; no other unit's timed out"
		else
			result "$mode held" FAIL "the stubborn service's stop took ${held:-?} s (at most $stubborn_max); timed out: ${timeouts:-none}"
		fi
		;;
	esac
done
rm -f "$rootfs"
cat "$log"
exit $failed
