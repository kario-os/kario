#!/bin/sh
# A power-off's stop on the emulator (phone-stoptimeout-test.service, run
# by yocto/qemu-stoptimeout.sh): one phone.gui=1 boot, the services as on
# a phone. Once the Shell is up and the boot's jobs are done, it tells the
# host the manager's DefaultTimeoutStopUSec and each running service with
# its TimeoutStopUSec, writes "PHONE-STOPTIMEOUT-TEST: poweroff" to the
# kernel's log, whose time stamp is where the power-off starts, and runs
# systemctl poweroff as the Shell's power menu does. With
# phone.stoptimeout-test=stubborn a transient service that ignores SIGTERM
# (it and its children) runs too. The host times the rest from the
# kernel's lines: systemd.log_target=kmsg puts PID 1's Stopping and
# Stopped there. The emulator has no modem: a stand-in for a Qualcomm
# board's rmtfs, whose stop takes the modem down, runs beside the services,
# for the host to see that what needs the modem as it stops (iwd,
# ModemManager) has stopped before it (39-oneplus-6t.md §16.25). Plain also
# has the development image's USB console with its cable pulled: the
# bring-up images' getty on ttyGS0, a serial gadget on the emulator's
# controller, the link suspended as the 6T's stays then.
mode=$(sed -n 's/.*phone\.stoptimeout-test=\([a-z]*\).*/\1/p' /proc/cmdline)
stubborn=phone-stoptimeout-stubborn.service
# tell <line>: the line for the host, straight to the console as the next
# line of this boot's console file (console-file: the host takes out a
# kernel line printed inside one). say <text>: "PHONE-STOPTIMEOUT-TEST: <text>".
said=/run/stoptimeout-test.txt
name=stoptimeout-$(cut -c1-8 /proc/sys/kernel/random/uuid).txt
: > $said
tell() {
	from=$(($(wc -l < $said) + 1))
	echo "$1" >> $said
	/usr/libexec/phone/console-file "$name" $said $from > /dev/console
}
say() { tell "PHONE-STOPTIMEOUT-TEST: $*"; }
sec() { cut -d. -f1 /proc/uptime; }
# wait_for <seconds> <command>...: until the command succeeds, at most
# that long.
wait_for() {
	end=$(($(sec) + $1))
	shift
	until "$@"; do
		[ "$(sec)" -lt $end ] || return 1
		sleep 2
	done
}
ready() { journalctl -b -u phone-display.service -o cat --no-pager 2> /dev/null | grep -a -q PHONE-GUI-READY; }
# The boot's jobs still running but the targets' and this unit's own (the
# units after multi-user.target wait for this one).
queued() { systemctl list-jobs --no-legend 2> /dev/null | awk '$4 == "running" && $2 !~ /\.target$/ && $2 != "phone-stoptimeout-test.service"'; }
settled() { [ -z "$(queued)" ]; }

# usb_console: ttyGS0 on dummy_hcd, whose host side plays the computer, its
# getty started, and the link suspended. The computer's side binds no driver
# to it (ModemManager would talk to its ttyACM0). Prints the console's state,
# or what is missing.
usb_console() {
	for udc in /sys/class/udc/*; do break; done
	[ -e "$udc" ] || { echo "no USB device controller"; return; }
	udc=${udc##*/}
	g=/sys/kernel/config/usb_gadget/stoptimeout
	mkdir -p $g/strings/0x409 $g/configs/c.1 $g/functions/acm.GS0
	echo 0x1d6b > $g/idVendor
	echo 0x0104 > $g/idProduct
	echo stoptimeout > $g/strings/0x409/serialnumber
	ln -s $g/functions/acm.GS0 $g/configs/c.1/
	echo 0 > /sys/bus/usb/drivers_autoprobe
	echo "$udc" > $g/UDC || { echo "$udc refused the gadget"; return; }
	wait_for 30 computer || { echo "the computer's side of $udc sees no device"; return; }
	echo "${dev##*/}" > /sys/bus/usb/drivers/usb/bind
	wait_for 30 grep -q configured "/sys/class/udc/$udc/state" || { echo "$udc is $(cat "/sys/class/udc/$udc/state")"; return; }
	systemctl start serial-getty@ttyGS0.service
	# Its login shell's prompt goes out while the link is up.
	wait_for 60 logged_in
	sleep 3
	echo 0 > "$dev/power/autosuspend_delay_ms"
	echo auto > "$dev/power/control"
	wait_for 30 grep -q suspended "$dev/power/runtime_status"
	echo "serial-getty@ttyGS0.service $(systemctl is-active serial-getty@ttyGS0.service), the link $(cat "$dev/power/runtime_status")"
}
logged_in() { [ "$(systemctl show -p TasksCurrent --value serial-getty@ttyGS0.service)" -ge 2 ] 2> /dev/null; }
computer() {
	for dev in /sys/bus/usb/devices/*; do
		[ "$(cat "$dev/serial" 2> /dev/null)" != stoptimeout ] || return 0
	done
	return 1
}

say "boot $(cat /proc/sys/kernel/random/boot_id), mode ${mode:-plain}"
wait_for 600 ready || say "no PHONE-GUI-READY from phone-display.service in 600 s: $(systemctl is-active phone-display.service)"
wait_for 300 settled || say "jobs still queued after 300 s: $(queued | tr '\n' ';')"
if [ "$mode" = stubborn ]; then
	systemd-run --quiet --unit=$stubborn --description=phone-stoptimeout-stubborn /bin/sh -c 'trap "" TERM; while :; do sleep 1; done'
	pid=$(systemctl show -p MainPID --value $stubborn)
	say "stubborn: $(systemctl is-active $stubborn), pid $pid, $(grep '^SigIgn:' /proc/"$pid"/status 2>&1)"
else
	say "console: $(usb_console)"
fi
mkdir -p /run/systemd/system
cat > /run/systemd/system/rmtfs.service << EOF
[Unit]
Description=phone-stoptimeout-modem
[Service]
ExecStart=/bin/sleep infinity
EOF
systemctl daemon-reload
systemctl start rmtfs.service
say "modem: rmtfs.service $(systemctl is-active rmtfs.service), iwd.service $(systemctl is-active iwd.service), ModemManager.service $(systemctl is-active ModemManager.service)"
say "default stop timeout: $(systemctl show -p DefaultTimeoutStopUSec --value)"
systemctl list-units --type=service --state=running --no-legend --plain 2> /dev/null | while read -r unit _; do
	say "running: $unit, stop timeout $(systemctl show -p TimeoutStopUSec --value "$unit")"
done
say "powering off"
echo "PHONE-STOPTIMEOUT-TEST: poweroff" > /dev/kmsg
systemctl poweroff
