// Package btbridge is phone-btbridge: a vendor's Bluetooth chip that
// speaks HCI only in user space (through a character device of the
// vendor's, with no HCI driver in the kernel) offered to BlueZ as an
// ordinary controller through the kernel's VHCI (/dev/vhci,
// CONFIG_BT_HCIVHCI), as Sailfish's bluebinder does for Android's
// Bluetooth HAL (24-sku-framework.md §8.10.4). A chip on a UART that
// speaks plain H4 needs no bridge: btattach hands it to the kernel.
//
//	phone-btbridge [--setup <name>] [--vhci /dev/vhci] <device>
//
// The setup runs first (the vendor's bring-up: firmware, patches,
// address; "none" by default, "reset" checks the chip answers HCI_Reset),
// then VHCI makes the controller, which BlueZ sees from then on, and
// packets cross whole both ways: VHCI reads and takes one packet at a
// time, while the device's stream splits and joins them (H4 framing). A
// terminal device is put into raw mode first. It ends, with an error,
// when either side fails or the chip's stream is out of step; closing
// /dev/vhci removes the controller, and the unit starting it again
// brings the chip up from its setup.
package btbridge

import (
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// Main is the program: kario-system runs it by the name it was called by.
func Main() {
	setup := flag.String("setup", "none", "the chip's bring-up before BlueZ sees it: "+strings.Join(setupNames(), ", "))
	vhci := flag.String("vhci", "/dev/vhci", "the kernel's maker of virtual controllers")
	flag.Parse()
	log.SetPrefix("phone-btbridge: ")
	if flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "phone-btbridge [--setup <name>] [--vhci /dev/vhci] <the vendor's device>")
		os.Exit(2)
	}
	s, ok := setups[*setup]
	if !ok {
		log.Fatalf("no setup %q (%s)", *setup, strings.Join(setupNames(), ", "))
	}
	dev, err := os.OpenFile(flag.Arg(0), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		log.Fatal(err)
	}
	if err := raw(dev); err != nil {
		log.Fatalf("%s: raw mode: %v", dev.Name(), err)
	}
	log.Fatal(run(dev, s, func() (io.ReadWriteCloser, error) { return os.OpenFile(*vhci, os.O_RDWR, 0) }, log.Printf))
}

// run bridges the chip to a controller of VHCI's: its setup first, then
// the controller, then packets both ways until either side fails. It
// returns why it ended.
func run(dev io.ReadWriteCloser, setup Setup, openVHCI func() (io.ReadWriteCloser, error), say func(string, ...any)) error {
	defer dev.Close()
	c := newChip(dev, say)
	if setup != nil {
		if err := setup(c); err != nil {
			return fmt.Errorf("the chip's setup: %w", err)
		}
	}
	v, err := openVHCI()
	if err != nil {
		return err
	}
	defer v.Close()
	index, err := create(v)
	if err != nil {
		return err
	}
	say("the chip is hci%d", index)
	return bridge(c, v, say)
}

// bridge moves packets between the chip and VHCI until either side fails.
func bridge(c *Chip, v io.ReadWriter, say func(string, ...any)) error {
	errs := make(chan error, 2)
	go func() {
		for p := range c.in {
			if len(p) > maxFrame {
				errs <- fmt.Errorf("a packet of %d bytes from the chip (type 0x%02x): VHCI takes at most %d", len(p), p[0], maxFrame)
				return
			}
			if _, err := v.Write(p); err != nil {
				errs <- fmt.Errorf("to VHCI: %w", err)
				return
			}
		}
		errs <- fmt.Errorf("the chip: %w", c.ended())
	}()
	go func() {
		b := make([]byte, readSize)
		for {
			n, err := v.Read(b)
			if err != nil {
				errs <- fmt.Errorf("from VHCI: %w", err)
				return
			}
			if n == 0 || !toChip[b[0]] {
				say("from VHCI, not for the chip: % x", b[:min(n, 8)])
				continue
			}
			if err := c.Send(b[:n]); err != nil {
				errs <- fmt.Errorf("to the chip: %w", err)
				return
			}
		}
	}()
	return <-errs
}
