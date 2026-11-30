// phone-avb checks a slot's vbmeta image (Android Verified Boot 2.0,
// package ota/avb) for phone-initramfs, before it maps the slot through
// dm-verity (slot-avb, 43-phone-partitions.md §7.1):
//
//	phone-avb check [-raise] -key avb.pub.pem -rollback FILE -partition rootfs -verity DESC [-image boot=FILE]... VBMETA
//
// The vbmeta must be signed with the key (Kario's AVB key), its rollback
// index not below the minimum FILE stores (rollback_index=<n>; no file: 0),
// and its one hashtree descriptor for the partition the slot's verity
// descriptor DESC, whose CMS signature the caller has checked: the two are
// signed apart and must describe the same tree. Each -image is checked
// against the vbmeta's hash descriptor of that name. Without a VBMETA file
// (a slot written before Kario made vbmeta images) the check passes only
// while no minimum above 0 is stored. -raise (the slot is the good one,
// marked so after it came up healthy): the stored minimum rises to the
// slot's rollback index.
//
// Exit status 1, the reason on stderr: the slot is refused.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/kario-os/kario/ota/avb"
	"github.com/kario-os/kario/ota/verity"
)

func main() {
	if len(os.Args) < 2 || os.Args[1] != "check" {
		usage()
	}
	msg, err := check(os.Args[2:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "phone-avb:", err)
		os.Exit(1)
	}
	fmt.Println(msg)
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: phone-avb check [-raise] -key KEY -rollback FILE -partition NAME -verity DESC [-image NAME=FILE]... VBMETA")
	os.Exit(2)
}

type images map[string]string

func (m images) String() string { return fmt.Sprint(map[string]string(m)) }

func (m images) Set(s string) error {
	name, file, ok := strings.Cut(s, "=")
	if !ok || name == "" || file == "" {
		return errors.New("NAME=FILE")
	}
	m[name] = file
	return nil
}

func check(args []string) (string, error) {
	fl := flag.NewFlagSet("check", flag.ExitOnError)
	keyPath := fl.String("key", "", "Kario's AVB public key (PEM, or AVB's encoding)")
	rollbackPath := fl.String("rollback", "", "the stored minimum rollback index")
	partition := fl.String("partition", "", "the root partition's name, without its slot suffix")
	descPath := fl.String("verity", "", "the slot's verity descriptor, its signature checked")
	raise := fl.Bool("raise", false, "the slot is the good one: raise the stored minimum to its rollback index")
	imgs := images{}
	fl.Var(imgs, "image", "NAME=FILE: a partition checked against its hash descriptor (repeatable)")
	_ = fl.Parse(args)
	if *keyPath == "" || *rollbackPath == "" || *partition == "" || *descPath == "" || fl.NArg() != 1 {
		usage()
	}
	stored, err := avb.ReadRollback(*rollbackPath)
	if err != nil {
		return "", err
	}
	f, err := os.Open(fl.Arg(0))
	if errors.Is(err, os.ErrNotExist) {
		if stored > 0 {
			return "", fmt.Errorf("no vbmeta image, and the stored minimum rollback index is %d", stored)
		}
		return "no vbmeta image (the slot was written before vbmeta images): the verity descriptor alone", nil
	}
	if err != nil {
		return "", err
	}
	b, err := io.ReadAll(io.LimitReader(f, avb.MaxSize))
	f.Close()
	if err != nil {
		return "", err
	}
	keyFile, err := os.ReadFile(*keyPath)
	if err != nil {
		return "", err
	}
	key, err := avb.ReadPublicKey(keyFile)
	if err != nil {
		return "", err
	}
	v, err := avb.Parse(b)
	if err != nil {
		return "", err
	}
	if err := v.Verify(key); err != nil {
		return "", err
	}
	if v.RollbackIndex < stored {
		return "", fmt.Errorf("vbmeta: rollback index %d, below the stored minimum %d", v.RollbackIndex, stored)
	}
	t, err := v.Hashtree(*partition)
	if err != nil {
		return "", err
	}
	got, err := t.Verity()
	if err != nil {
		return "", err
	}
	descFile, err := os.ReadFile(*descPath)
	if err != nil {
		return "", err
	}
	want, err := verity.ParseDescriptor(descFile)
	if err != nil {
		return "", err
	}
	if !got.Equal(want) {
		return "", fmt.Errorf("vbmeta: the hashtree descriptor of %s is not the slot's verity descriptor", *partition)
	}
	for name, file := range imgs {
		h, ok := v.Hash(name)
		if !ok {
			return "", fmt.Errorf("vbmeta: no hash descriptor for %s", name)
		}
		img, err := os.Open(file)
		if err != nil {
			return "", err
		}
		err = h.Check(img)
		img.Close()
		if err != nil {
			return "", err
		}
	}
	msg := fmt.Sprintf("vbmeta signed with Kario's AVB key, rollback index %d (stored minimum %d), %s as its verity descriptor", v.RollbackIndex, stored, *partition)
	if len(imgs) > 0 {
		msg += fmt.Sprintf(", %d hash descriptors match", len(imgs))
	}
	// The good slot starts whether or not the minimum can be raised: it is
	// the slot the phone falls back to.
	if *raise && v.RollbackIndex > stored {
		if err := avb.WriteRollback(*rollbackPath, v.RollbackIndex); err != nil {
			msg += fmt.Sprintf("; the stored minimum stays %d: %v", stored, err)
		} else {
			msg += fmt.Sprintf("; the stored minimum is now %d", v.RollbackIndex)
		}
	}
	return msg, nil
}
