// phone-rescue is rescue mode's screen and keys for phone-initramfs (its
// rescue script, 43-phone-partitions.md §8.4): text on a VT in the
// kernel's console font, read with the phone's keys through evdev, no
// renderer.
//
//	phone-rescue held [-wait 2s] [-window 500ms] KEY...
//	phone-rescue ui [-lang TAG] [-tty /dev/tty1] [-idle 10m] SCREEN [ARG]...
//
// held: whether every KEY (a name such as volumedown, or the kernel's code)
// is down at the same time during the window, which starts once a device
// reporting each key is there (waiting at most -wait for them). Exit
// status 0: held; 1: not.
//
// ui: one screen, drawn on the tty and named in the kernel log (the
// emulator's test follows it there). The item chosen goes to stdout;
// "back" for the back key where the screen has one; "idle" once -idle
// passed without a key. The screens:
//
//	main keys|asked|boots N|verify|nowhere|stuck
//	                           why rescue mode started; the actions
//	wipe                       erasing all data, confirmed
//	bundles DIR FILE...        the update bundles found on DIR
//	install FILE               installing one, confirmed
//	view FILE                  a text to scroll through (the boot logs)
//	message ID [ARG]...        a result, until OK
//	busy ID [ARG]...           drawn, nothing read: the work is under way
package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "held":
		os.Exit(heldMain(os.Args[2:]))
	case "ui":
		os.Exit(uiMain(os.Args[2:]))
	}
	usage()
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: phone-rescue held [-wait D] [-window D] KEY...\n       phone-rescue ui [-lang TAG] [-tty PATH] [-idle D] SCREEN [ARG]...")
	os.Exit(2)
}

// keyNames are the kernel's codes (input-event-codes.h) of the keys a
// board's rescue chord may name.
var keyNames = map[string]int{
	"esc": 1, "backspace": 14, "enter": 28, "home": 102, "up": 103, "down": 108,
	"volumedown": 114, "volumeup": 115, "power": 116, "menu": 139, "back": 158,
	"camera": 212, "ok": 352, "select": 353,
}

func keyCode(name string) (int, error) {
	if c, ok := keyNames[strings.ToLower(name)]; ok {
		return c, nil
	}
	c, err := strconv.Atoi(name)
	if err != nil || c <= 0 || c > keyMax {
		return 0, fmt.Errorf("no key %q", name)
	}
	return c, nil
}

// kmsg is where the screens and decisions are logged: the kernel log, which
// the console shows and a warm reboot keeps in pstore.
var kmsg = "/dev/kmsg"

func logf(format string, args ...any) {
	line := "phone-rescue: " + fmt.Sprintf(format, args...)
	if len(line) > 900 {
		line = line[:900]
	}
	f, err := os.OpenFile(kmsg, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		fmt.Fprintln(os.Stderr, line)
		return
	}
	fmt.Fprintln(f, line)
	f.Close()
}

// now and sleep stand in for the clock in the tests.
var (
	now   = time.Now
	sleep = time.Sleep
)
