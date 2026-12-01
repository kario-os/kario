"""The A/B slot logic (R37): RAUC's backend (rauc-boot) and the boot-time
choice of phone-initramfs (slot-choose), run on one state directory the way
an update, boots and the health mark use it; and what phone-initramfs reads
where the bootloader keeps the slot (slot-abl, 43-phone-partitions.md).
RAUC's backend for that slot, rauc-abl, is kario-bsp's (its
tests/rauc-abl-test.py)."""
import hashlib
import os
import shutil
import subprocess
import sys
import tempfile
import time
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import sku  # noqa: E402

FW = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
FILES = os.path.join(FW, "yocto", "meta-phone", "recipes-phone", "phone-ota", "files")

# How systems before the boot state's copy read it (slot-choose's state;
# rauc-abl and the Shell parse the same lines): what an older slot an A/B
# disk falls back to reads.
OLD_STATE = r"""state() {
	slot=$(sed -n 's/^slot=\([ab]\)$/\1/p' "$1" 2>/dev/null)
	good=$(sed -n 's/^good=\([ab]\)$/\1/p' "$1" 2>/dev/null)
	tries=$(sed -n 's/^tries=\([0-9]\{1,2\}\)$/\1/p' "$1" 2>/dev/null)
	booted=$(sed -n 's/^booted=\([ab]\)$/\1/p' "$1" 2>/dev/null)
	: "${slot:=a}" "${good:=a}" "${tries:=0}" "${booted:=$slot}"
}
"""


def whole(lines):
    """A boot state as slot-choose's state_save writes it."""
    return lines + "md5=" + hashlib.md5(lines.encode()).hexdigest() + "\n"


class Slots(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.dir)
        # The dm-verity devices open (state_running): none, as in the initramfs.
        self.devs = os.path.join(self.dir, "mapper")
        os.makedirs(self.devs)
        self.env = {"PHONE_SLOTS": self.dir, "PHONE_SLOT_CHOOSE": os.path.join(FILES, "slot-choose"),
                    "PHONE_SLOT_DEVICES": self.devs, "PATH": os.environ["PATH"]}

    def rauc(self, *args):
        out = subprocess.run(["sh", os.path.join(FILES, "rauc-boot"), *args], env=self.env,
                             capture_output=True, text=True, check=True)
        return out.stdout.strip()

    def boot(self):
        """A boot: phone-initramfs picks the slot."""
        out = subprocess.run(["sh", "-c", f'. "{FILES}/slot-choose"; choose "$0"', self.dir],
                             capture_output=True, text=True, check=True, env=self.env)
        self.assertEqual(self.rauc("get-current"), out.stdout.strip())
        self.log = out.stderr
        return out.stdout.strip()

    def write(self, name, text):
        with open(os.path.join(self.dir, name), "w") as f:
            f.write(text)

    def read(self, name):
        with open(os.path.join(self.dir, name)) as f:
            return f.read()

    def install(self, slot):
        """What RAUC does around writing a slot."""
        self.rauc("set-state", slot, "bad")
        self.rauc("set-primary", slot)

    def test_update_then_healthy(self):
        self.assertEqual(self.boot(), "a")
        self.install("b")
        self.assertEqual(self.rauc("get-primary"), "b")
        self.assertEqual(self.rauc("get-state", "b"), "bad")
        self.assertEqual(self.boot(), "b")
        self.rauc("set-state", self.rauc("get-current"), "good")  # rauc status mark-good
        self.assertEqual(self.rauc("get-state", "b"), "good")
        for _ in range(5):
            self.assertEqual(self.boot(), "b")

    def test_update_that_never_comes_up_rolls_back(self):
        self.boot()
        self.install("b")
        self.assertEqual([self.boot() for _ in range(3)], ["b", "b", "b"])  # never marked good
        self.assertEqual(self.boot(), "a")
        self.assertEqual(self.rauc("get-primary"), "a")
        self.assertEqual(self.boot(), "a")

    def test_the_good_slot_marked_bad_is_left(self):
        self.boot()
        self.install("b")
        self.boot()
        self.rauc("set-state", "b", "bad")
        self.assertEqual(self.rauc("get-primary"), "a")
        self.assertEqual(self.boot(), "a")

    def test_a_slot_that_fails_verification_is_refused_at_once(self):
        self.boot()
        self.install("b")
        self.assertEqual(self.boot(), "b")
        out = subprocess.run(["sh", "-c", f'. "{FILES}/slot-choose"; refuse "$0"', self.dir],
                             capture_output=True, text=True, check=True)
        self.assertEqual(out.stdout.strip(), "a")
        self.assertIn("slot b failed verification", out.stderr)
        self.assertEqual(self.rauc("get-current"), "a")
        self.assertEqual(self.rauc("get-primary"), "a")
        self.assertEqual(self.boot(), "a")

    def test_a_broken_state_file_boots_slot_a(self):
        with open(os.path.join(self.dir, "boot"), "w") as f:
            f.write("slot=x\ngood=../etc\ntries=lots\n")
        self.assertEqual(self.boot(), "a")
        self.assertIn("no slot is known to have booted", self.log)

    def test_each_change_is_written_whole_with_its_copy(self):
        self.boot()
        self.install("b")
        self.assertEqual(self.read("boot"), whole("slot=b\ngood=a\ntries=3\nbooted=a\n"))
        self.assertEqual(self.read("boot.bak"), self.read("boot"))
        self.boot()
        self.assertEqual(self.read("boot"), whole("slot=b\ngood=a\ntries=2\nbooted=b\n"))
        self.assertEqual(self.read("boot.bak"), self.read("boot"))
        # A slot that is not a or b is never written.
        with self.assertRaises(subprocess.CalledProcessError):
            self.rauc("set-primary", "c")
        self.assertEqual(self.read("boot"), whole("slot=b\ngood=a\ntries=2\nbooted=b\n"))

    def test_an_empty_state_reads_its_copy(self):
        """Running b, a written and made primary, then the storage left boot
        empty: the copy still says a, on trial. Before the copy an empty
        boot read as slot a, good a (as it happens, a here), and the slot
        running as a."""
        self.write("boot", "")
        self.write("boot.bak", whole("slot=a\ngood=b\ntries=3\nbooted=b\n"))
        self.assertEqual((self.rauc("get-primary"), self.rauc("get-current"), self.rauc("get-state", "b")), ("a", "b", "good"))
        self.assertEqual(self.boot(), "a")
        self.assertIn("boot is damaged: read its copy", self.log)
        self.assertEqual(self.read("boot"), whole("slot=a\ngood=b\ntries=2\nbooted=a\n"))
        # The copy damaged (cut short), boot whole: boot.
        self.write("boot.bak", "slot=a\ngo")
        self.assertEqual(self.rauc("get-primary"), "a")
        # A changed value is damage too, whatever the copy says.
        self.write("boot", self.read("boot").replace("good=b", "good=a"))
        self.write("boot.bak", whole("slot=b\ngood=b\ntries=0\nbooted=b\n"))
        self.assertEqual(self.boot(), "b")

    def test_both_damaged_boot_the_slot_that_booted(self):
        """Running b, a half written: both copies damaged boot b, not the
        defaults' a (which has no descriptor and would leave no slot)."""
        garbled = "slot=\x00\x00\ngood=?\ntries=2\nbooted=b\nmd5=0123\n"
        self.write("boot", garbled)
        self.write("boot.bak", garbled[:20])
        self.assertEqual(self.boot(), "b")
        self.assertIn("boot and its copy are damaged: slot b, the slot that booted last", self.log)
        self.assertEqual(self.read("boot"), whole("slot=b\ngood=b\ntries=0\nbooted=b\n"))
        self.assertEqual(self.read("boot.bak"), self.read("boot"))
        # No booted= line left: the only slot with a descriptor.
        self.write("boot", "")
        self.write("boot.bak", "\x00" * 64)
        self.write("rootfs_b.verity", "b's descriptor")
        self.assertEqual(self.boot(), "b")
        self.assertIn("slot b, the only slot with a descriptor", self.log)
        # RAUC's backend in the running system: the slot whose dm-verity
        # device is open, before any booted= line.
        self.write("boot", "booted=a\n")
        self.write("boot.bak", "")
        os.remove(os.path.join(self.dir, "rootfs_b.verity"))
        open(os.path.join(self.devs, "root_b"), "w").close()
        self.assertEqual((self.rauc("get-current"), self.rauc("get-primary"), self.rauc("get-state", "a")), ("b", "b", "bad"))

    def test_an_older_systems_state_is_read_and_rewritten(self):
        """A state an older system wrote (no md5= line, no copy) reads as it
        did, and the next change writes it whole with its copy."""
        self.write("boot", "slot=b\ngood=a\ntries=3\nbooted=a\n")
        self.assertEqual((self.rauc("get-primary"), self.rauc("get-current")), ("b", "a"))
        self.assertEqual(self.boot(), "b")
        self.assertEqual(self.log, "")
        self.assertEqual(self.read("boot"), whole("slot=b\ngood=a\ntries=2\nbooted=b\n"))
        self.assertEqual(self.read("boot.bak"), self.read("boot"))
        # An older system's change after the copy was written (an A/B disk
        # gone back to it): boot, as it wrote it, not the stale copy.
        self.write("boot", "slot=a\ngood=a\ntries=0\nbooted=b\n")
        self.assertEqual(self.boot(), "a")
        # Older files without tries or booted (qemu-super.sh writes one).
        self.write("boot", "slot=b\ngood=b\n")
        self.assertEqual((self.rauc("get-primary"), self.rauc("get-current")), ("b", "b"))

    def test_an_older_reader_reads_the_new_state(self):
        """Each state written now reads the same to an older system's reader
        (an A/B disk falling back to an older slot): its four lines come
        first and as they were."""
        def old():
            out = subprocess.run(["sh", "-c", OLD_STATE + 'state "$0/boot"; echo "$slot $good $tries $booted"', self.dir],
                                 capture_output=True, text=True, check=True)
            return out.stdout.split()

        def new():
            out = subprocess.run(["sh", "-c", f'. "{FILES}/slot-choose"; state "$0/boot"; echo "$slot $good $tries $booted"',
                                  self.dir], capture_output=True, text=True, check=True, env=self.env)
            return out.stdout.split()

        self.boot()
        for step in (lambda: self.install("b"), self.boot, lambda: self.rauc("set-state", "b", "good"), self.boot,
                     lambda: self.install("a"), self.boot, self.boot, self.boot, self.boot):
            step()
            self.assertIn("\nmd5=", self.read("boot"))
            self.assertEqual(old(), new())
        self.assertEqual(new(), ["b", "b", "0", "b"])


class Fallback(unittest.TestCase):
    """phone-initramfs on an A/B disk when the slot it chose fails
    verification: slot-init's own choice, with open_state_slot a stand-in
    that refuses the slots in BAD. A new slot on trial is refused for the
    good one; the good one falls back to the other, once, and only to a
    slot marked good as it is now (the root hash it had then, which RAUC's
    backend and the factory's state partition record), and the boot state
    says so; otherwise rescue mode."""

    BOOT_ID = "0b6f1c2e-5d3a-4f7e-9a1b-2c3d4e5f6a7b"

    def setUp(self):
        self.dir = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.dir)
        self.state = os.path.join(self.dir, "state")
        os.makedirs(self.state)
        self.kmsg = os.path.join(self.dir, "kmsg")
        self.tried = os.path.join(self.dir, "tried")
        self.opened = os.path.join(self.dir, "opened")
        with open(os.path.join(self.dir, "boot_id"), "w") as f:
            f.write(self.BOOT_ID + "\n")
        self.env = {"PATH": os.environ["PATH"], "PHONE_BOOT_ID": os.path.join(self.dir, "boot_id"),
                    "PHONE_SLOTS": self.state, "PHONE_SLOT_CHOOSE": os.path.join(FILES, "slot-choose"),
                    "PHONE_SLOT_DEVICES": os.path.join(self.dir, "mapper")}
        for s in "ab":
            self.descriptor(s, s * 64)

    def write(self, name, text):
        with open(os.path.join(self.state, name), "w") as f:
            f.write(text)

    def read(self, name):
        with open(os.path.join(self.state, name)) as f:
            return f.read()

    def exists(self, name):
        return os.path.exists(os.path.join(self.state, name))

    def descriptor(self, slot, root):
        self.write(f"rootfs_{slot}.verity", f"data_blocks=150\nhash_offset=614400\nsalt=00\nroot_hash={root}\n")

    def factory(self):
        """Both slots as the factory wrote them, marked good."""
        for s in "ab":
            self.write(f"rootfs_{s}.good", f"root_hash={s * 64}\n")

    def start(self, bad=""):
        """A start: the slots tried in turn, the one started ("rescue" for
        rescue mode), and the kernel log."""
        with open(os.path.join(FILES, "slot-init")) as f:
            init = f.read()
        funcs = init[init.index("# open_slot <slot>"):init.index(". /usr/lib/phone/slot-abl")]
        at = init.index('slot=$(choose /state 2> /dev/kmsg)')
        block = init[at:init.index('data=$(part "$data_part")', at)]
        script = (funcs + f'. "{FILES}/slot-choose"\n'
                  'log() { echo "phone-initramfs: $*" >> /dev/kmsg; }\n'
                  'open_state_slot() { echo "$1" >> "$TRIED"; case " $BAD " in *" $1 "*) return 1 ;; esac; echo "$1" > "$OPENED"; }\n'
                  'rescue() { echo rescue > "$OPENED"; exit 0; }\n' + block)
        script = script.replace("2> /dev/kmsg", "2>> /dev/kmsg").replace("/dev/kmsg", self.kmsg).replace("/state", self.state)
        for f in (self.tried, self.opened, self.kmsg):
            if os.path.exists(f):
                os.remove(f)
        subprocess.run(["sh", "-c", script], env={**self.env, "BAD": bad, "TRIED": self.tried, "OPENED": self.opened},
                       check=True, capture_output=True, text=True)
        out = []
        for f in (self.tried, self.opened, self.kmsg):
            with open(f) if os.path.exists(f) else open(os.devnull) as fh:
                out.append(fh.read())
        return out[0].split(), out[1].strip(), out[2]

    def test_the_good_slot_falls_back_to_the_other(self):
        self.factory()
        self.write("boot", whole("slot=a\ngood=a\ntries=0\nbooted=a\n"))
        tried, started, log = self.start(bad="a")
        self.assertEqual((tried, started), (["a", "b"], "b"))
        self.assertIn("slot a, the good one, failed verification: trying slot b, marked good before", log)
        self.assertEqual(self.read("boot"), whole("slot=b\ngood=b\ntries=0\nbooted=b\n"))
        self.assertEqual(self.read("boot.bak"), self.read("boot"))
        self.assertEqual(self.read("fallback"), f"from=a\nto=b\nboot={self.BOOT_ID}\n")
        self.assertEqual((self.exists("rootfs_a.good"), self.exists("rootfs_b.good")), (False, True))
        # b from now on; b failing later goes to rescue mode, never back to a.
        self.assertEqual(self.start()[:2], (["b"], "b"))
        self.assertEqual(self.start(bad="a b")[:2], (["b"], "rescue"))

    def test_both_copies_damaged_and_the_slot_chosen_does_not_verify(self):
        """Both copies of the boot state damaged, nothing says which slot
        booted (both have descriptors): a, which fails; b, marked good,
        starts and is the good slot from then on."""
        self.factory()
        self.write("boot", "\0" * 64)
        self.write("boot.bak", "\0" * 64)
        tried, started, log = self.start(bad="a")
        self.assertEqual((tried, started), (["a", "b"], "b"))
        self.assertIn("boot and its copy are damaged: slot a, no slot is known to have booted", log)
        self.assertEqual(self.read("boot"), whole("slot=b\ngood=b\ntries=0\nbooted=b\n"))
        self.assertEqual(self.read("fallback"), f"from=a\nto=b\nboot={self.BOOT_ID}\n")

    def test_never_to_a_slot_not_marked_good_as_it_is(self):
        self.write("boot", whole("slot=a\ngood=a\ntries=0\nbooted=a\n"))
        # Never marked good (an update installed and rolled back).
        self.write("rootfs_a.good", f"root_hash={'a' * 64}\n")
        tried, started, log = self.start(bad="a")
        self.assertEqual((tried, started), (["a"], "rescue"))
        self.assertIn("slot b was never marked good as it is: not tried", log)
        # Marked good, then written anew (by a system that left the mark).
        self.write("rootfs_b.good", f"root_hash={'b' * 64}\n")
        self.descriptor("b", "c" * 64)
        self.assertEqual(self.start(bad="a")[:2], (["a"], "rescue"))
        # Marked good as it is, but it fails too: each tried once, nothing
        # written for a fallback.
        self.descriptor("b", "b" * 64)
        self.assertEqual(self.start(bad="a b")[:2], (["a", "b"], "rescue"))
        self.assertEqual(self.read("boot"), whole("slot=a\ngood=a\ntries=0\nbooted=a\n"))
        self.assertEqual((self.exists("fallback"), self.exists("rootfs_a.good")), (False, True))

    def test_a_new_slot_on_trial_is_refused_for_the_good_one(self):
        self.factory()
        os.remove(os.path.join(self.state, "rootfs_b.good"))
        self.write("boot", whole("slot=b\ngood=a\ntries=3\nbooted=a\n"))
        self.assertEqual(self.start(bad="b")[:2], (["b", "a"], "a"))
        self.assertEqual(self.read("boot"), whole("slot=a\ngood=a\ntries=0\nbooted=a\n"))
        self.assertFalse(self.exists("fallback"))
        # The good one failing as well: rescue mode, no third try.
        self.write("boot", whole("slot=b\ngood=a\ntries=3\nbooted=a\n"))
        self.assertEqual(self.start(bad="a b")[:2], (["b", "a"], "rescue"))

    def rauc(self, *args):
        return subprocess.run(["sh", os.path.join(FILES, "rauc-boot"), *args], env=self.env, capture_output=True, text=True)

    def test_rauc_records_the_slot_marked_good(self):
        self.write("boot", whole("slot=b\ngood=a\ntries=2\nbooted=b\n"))
        self.assertEqual(self.rauc("set-state", "b", "good").returncode, 0)
        self.assertEqual(self.read("rootfs_b.good"), f"root_hash={'b' * 64}\n")
        # Marked good again at each start: written only when it changed.
        ino = os.stat(os.path.join(self.state, "rootfs_b.good")).st_ino
        self.rauc("set-state", "b", "good")
        self.assertEqual(os.stat(os.path.join(self.state, "rootfs_b.good")).st_ino, ino)
        # Marked bad before RAUC writes it: the record goes.
        self.assertEqual(self.rauc("set-state", "b", "bad").returncode, 0)
        self.assertFalse(self.exists("rootfs_b.good"))
        # No descriptor to record: the slot is marked good all the same.
        os.remove(os.path.join(self.state, "rootfs_a.verity"))
        r = self.rauc("set-state", "a", "good")
        self.assertEqual(r.returncode, 0)
        self.assertIn("cannot record slot a as marked good", r.stderr)
        self.assertEqual(self.rauc("get-state", "a").stdout, "good\n")


class SlotAbl(unittest.TestCase):
    """What phone-initramfs reads where the bootloader keeps the slot
    (slot-abl): the board's partitions.conf, and whether a data partition
    holds a file system, which it makes only on a blank one."""

    def setUp(self):
        self.dir = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.dir)

    def sh(self, script, *args, path=None):
        env = {"PATH": (path + os.pathsep if path else "") + os.environ["PATH"]}
        return subprocess.run(["sh", "-c", f'. "{FILES}/slot-abl"; log() {{ echo "log: $*"; }}; {script}', "sh", *args],
                              capture_output=True, text=True, env=env)

    def conf(self, text):
        path = os.path.join(self.dir, "partitions.conf")
        with open(path, "w") as f:
            f.write(text)
        return path

    def parts(self, path):
        return self.sh('parts_conf "$1"; echo "$slots|$root_part|$data_part|$state_part"', path).stdout

    def test_parts_conf(self):
        board = sku.load("boards", "oneplus-fajita")
        self.assertEqual(self.parts(self.conf(sku.partitions_conf(board))), "abl|system|userdata|\n")
        self.assertEqual(self.parts(self.conf(sku.partitions_conf(sku.load("boards", "qemuarm64")))), "state|rootfs|data|state\n")
        # No file (a board without [partitions]): the emulator's disk.
        self.assertEqual(self.parts(os.path.join(self.dir, "none")), "state|rootfs|data|state\n")
        self.assertEqual(self.parts(self.conf("")), "state|rootfs|data|\n")
        # Parsed, never run.
        bad = self.conf("slots=abl; reboot\nroot=$(reboot)\ndata=../etc\nstate=a b\n")
        self.assertEqual(self.parts(bad), "state|rootfs|data|\n")

    def image(self, name, at=0, data=b""):
        path = os.path.join(self.dir, name)
        with open(path, "wb") as f:
            f.write(b"\0" * 8192)
            f.seek(at)
            f.write(data)
        return path

    def test_fs_kind(self):
        for name, at, data, kind in (("ext4", 1080, b"\x53\xef", "ext4"), ("f2fs", 1024, b"\x10\x20\xf5\xf2", "f2fs"),
                                     ("blank", 0, b"", "none"), ("other", 1080, b"\x53\xee", "none")):
            r = self.sh('fs_kind "$1"', self.image(name, at, data))
            self.assertEqual(r.stdout, kind + "\n", name)

    def test_data_ready(self):
        bindir = os.path.join(self.dir, "bin")
        os.makedirs(bindir)
        made = os.path.join(self.dir, "made")
        with open(os.path.join(bindir, "mkfs.ext4"), "w") as f:
            f.write(f'#!/bin/sh\necho "$*" >> {made}\n')
        os.chmod(os.path.join(bindir, "mkfs.ext4"), 0o755)
        blank = self.image("blank")
        r = self.sh('data_ready "$1" userdata', blank, path=bindir)
        self.assertEqual(r.returncode, 0)
        self.assertIn("log: userdata: no file system on", r.stdout)
        with open(made) as f:
            self.assertEqual(f.read(), f"-F -q -L userdata {blank}\n")
        os.remove(made)
        r = self.sh('data_ready "$1" userdata', self.image("ext4", 1080, b"\x53\xef"), path=bindir)
        self.assertEqual((r.returncode, os.path.exists(made)), (0, False))
        r = self.sh('data_ready "$1" userdata', self.image("f2fs", 1024, b"\x10\x20\xf5\xf2"), path=bindir)
        self.assertEqual((r.returncode, os.path.exists(made)), (1, False))
        self.assertIn("another file system", r.stdout)


class UserdataLayout(unittest.TestCase):
    """phone-initramfs in the userdata layout (slot-abl): the root file
    system is the board's data partition, found by its name in sysfs and
    mounted read-write, whatever root= the bootloader put on the command
    line (the OnePlus 6T booted nothing with its own root= appended,
    39-oneplus-6t.md §1)."""

    def setUp(self):
        self.dir = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.dir)
        self.sys = os.path.join(self.dir, "sys")
        self.dev = os.path.join(self.dir, "dev")
        self.bin = os.path.join(self.dir, "bin")
        self.log = os.path.join(self.dir, "mounts")
        for d in (os.path.join(self.sys, "class", "block"), self.dev, self.bin):
            os.makedirs(d)
        # mount copies <device>.tree, the file system's contents; sleep
        # passes no time.
        self.stub("mount", f'echo "mount $*" >> {self.log}\neval "dev=\\${{$(($#-1))}} dir=\\${{$#}}"\n'
                           '[ -d "$dev.tree" ] || exit 32\ncp -R "$dev.tree/." "$dir/"\n')
        self.stub("umount", f'echo "umount $*" >> {self.log}\n')
        self.stub("sleep", "")

    def stub(self, name, body):
        path = os.path.join(self.bin, name)
        with open(path, "w") as f:
            f.write("#!/bin/sh\n" + body)
        os.chmod(path, 0o755)

    def disk(self, devname, partname=None, fs=None, init=False):
        """A block device the kernel names devname, a GPT partition named
        partname, with an ext4 or f2fs superblock and /sbin/init."""
        d = os.path.join(self.sys, "class", "block", devname)
        os.makedirs(d)
        with open(os.path.join(d, "uevent"), "w") as f:
            f.write(f"MAJOR=8\nMINOR=1\nDEVNAME={devname}\nDEVTYPE={'partition' if partname else 'disk'}\n"
                    + (f"PARTN=1\nPARTNAME={partname}\n" if partname else ""))
        img = bytearray(8192)
        if fs == "ext4":
            # Unmounted cleanly: valid, no errors, no journal to recover.
            img[1080:1083] = b"\x53\xef\x01"
        elif fs == "f2fs":
            img[1024:1028] = b"\x10\x20\xf5\xf2"
        with open(os.path.join(self.dev, devname), "wb") as f:
            f.write(img)
        os.makedirs(os.path.join(self.dev, devname + ".tree", "etc"))
        if init:
            os.makedirs(os.path.join(self.dev, devname + ".tree", "sbin"))
            os.symlink("/lib/systemd/systemd", os.path.join(self.dev, devname + ".tree", "sbin", "init"))

    def sh(self, script, *args):
        env = {"PATH": self.bin + os.pathsep + os.environ["PATH"], "PHONE_SYSFS": self.sys, "PHONE_DEV": self.dev}
        return subprocess.run(["sh", "-c", f'. "{FILES}/slot-abl"; log() {{ echo "log: $*"; }}; data_part=userdata; {script}',
                               "sh", *args], capture_output=True, text=True, env=env)

    def mounts(self):
        if not os.path.exists(self.log):
            return []
        with open(self.log) as f:
            return f.read().splitlines()

    def test_boot_layout(self):
        path = os.path.join(self.dir, "layout")
        for text, want in (("layout=userdata\n", "userdata"), ("layout=ab\n", ""), ("layout=userdata; reboot\n", ""), ("", "")):
            with open(path, "w") as f:
                f.write(text)
            self.assertEqual(self.sh('boot_layout "$1"', path).stdout, want + ("\n" if want else ""), text)
        self.assertEqual(self.sh('boot_layout "$1"', os.path.join(self.dir, "none")).stdout, "")

    def test_part_by_name(self):
        self.disk("sda")
        self.disk("sda16", "userdata2")
        self.disk("sda17", "userdata", "ext4")
        self.disk("sde11", "boot_a")
        self.assertEqual(self.sh("part userdata").stdout, os.path.join(self.dev, "sda17") + "\n")
        self.assertEqual(self.sh("part boot_a").stdout, os.path.join(self.dev, "sde11") + "\n")
        self.assertEqual(self.sh("part system_a").stdout, "")
        self.assertEqual(self.sh('part ""').stdout, "")

    def test_wait_part(self):
        self.disk("sda17", "userdata", "ext4")
        r = self.sh('wait_part userdata 30 && echo "found after $waited"')
        self.assertEqual(r.stdout, "found after 0\n")
        # The partition shows up while it waits (the UFS's units come up
        # one after the other).
        self.stub("sleep", f'n=$(cat {self.dir}/slept 2>/dev/null || echo 0); echo $((n + 1)) > {self.dir}/slept\n'
                           f'[ "$n" != 2 ] || {{ mkdir -p {self.sys}/class/block/sdf1; printf "DEVNAME=sdf1\\nPARTNAME=late\\n" > {self.sys}/class/block/sdf1/uevent; }}\n')
        r = self.sh('wait_part late 30 && echo "found after $waited"')
        self.assertEqual(r.stdout, "found after 3\n")
        r = self.sh('wait_part never 5 || echo "gave up after $waited"')
        self.assertEqual(r.stdout, "gave up after 5\n")

    def test_userdata_root(self):
        root = os.path.join(self.dir, "root")
        os.makedirs(root)
        # A root file system on system_a too, as a bootloader's root= names it.
        self.disk("sda17", "userdata", "ext4", init=True)
        self.disk("sde16", "system_a", "ext4", init=True)
        r = self.sh('userdata_root "$1"', root)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertEqual(self.mounts(), [f"mount -t ext4 -o rw {self.dev}/sda17 {root}"])
        self.assertIn(f"log: the root file system: {self.dev}/sda17, the partition userdata (found after 0 s)", r.stdout)

    def test_userdata_root_refuses_what_is_not_kario(self):
        root = os.path.join(self.dir, "root")
        os.makedirs(root)
        # Android's data (f2fs), never made anew.
        self.disk("sda17", "userdata", "f2fs", init=True)
        r = self.sh('userdata_root "$1"', root)
        self.assertEqual((r.returncode, self.mounts()), (1, []))
        self.assertIn("no ext4 on", r.stdout)
        shutil.rmtree(self.sys)
        shutil.rmtree(self.dev)
        os.makedirs(os.path.join(self.sys, "class", "block"))
        os.makedirs(self.dev)
        # An ext4 without /sbin/init: not Kario's root file system.
        self.disk("sda17", "userdata", "ext4")
        r = self.sh('userdata_root "$1"', root)
        self.assertEqual(r.returncode, 1)
        self.assertEqual(self.mounts(), [f"mount -t ext4 -o rw {self.dev}/sda17 {root}", f"umount {root}"])
        self.assertIn("has no /sbin/init", r.stdout)
        # No partition named userdata: it waits 30 s, then names what the kernel has.
        r = self.sh('data_part=data; userdata_root "$1"', root)
        self.assertEqual(r.returncode, 1)
        self.assertIn("log: no partition data after 30 s; block devices: sda17", r.stdout)

    def test_userdata_root_checks_it_after_an_unclean_shutdown(self):
        root = os.path.join(self.dir, "root")
        os.makedirs(root)
        self.disk("sda17", "userdata", "ext4", init=True)
        dev = os.path.join(self.dev, "sda17")
        r = self.sh('userdata_root "$1" && echo "checked=$checked"', root)
        self.assertEqual(self.mounts(), [f"mount -t ext4 -o rw {dev} {root}"], "unmounted cleanly: not checked")
        os.remove(self.log)
        # The journal still to recover: a power cut. Checked before the mount
        # (its watchdog counts real seconds).
        with open(dev, "r+b") as f:
            f.seek(1120)
            f.write(b"\x04")
        self.stub("e2fsck", f'echo "e2fsck $*" >> {self.log}\nexit 1\n')
        self.stub("sleep", f'exec {shutil.which("sleep")} "$@"\n')
        r = self.sh('userdata_root "$1" && echo "checked=$checked"', root)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertEqual(self.mounts(), [f"e2fsck -f -p {dev}", f"mount -t ext4 -o rw {dev} {root}"])
        self.assertIn("log: userdata: checked and repaired", r.stdout)
        self.assertIn("checked=repaired", r.stdout)

    def test_userdata_root_mounts_read_only_when_nothing_else_does(self):
        root = os.path.join(self.dir, "root")
        os.makedirs(root)
        self.disk("sda17", "userdata", "ext4", init=True)
        dev = os.path.join(self.dev, "sda17")
        self.stub("mount", f'echo "mount $*" >> {self.log}\ncase " $* " in *" rw "*) exit 32 ;; esac\n'
                           'eval "dev=\\${$(($#-1))} dir=\\${$#}"\ncp -R "$dev.tree/." "$dir/"\n')
        r = self.sh('userdata_root "$1"', root)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertEqual(self.mounts(), [f"mount -t ext4 -o rw {dev} {root}", f"mount -t ext4 -o ro {dev} {root}"])
        self.assertIn(f"log: userdata: {dev} mounts read-only only", r.stdout)


    def test_the_command_line_in_the_log(self):
        cmdline = os.path.join(self.dir, "cmdline")
        own = "root=PARTLABEL=userdata console=ttyMSM0,115200 phone.gui=1 console=tty0"
        appended = " ".join(f"androidboot.x{i}=" + "y" * 40 for i in range(30)) + " skip_initramfs rootwait ro init=/init root=/dev/dm-0"
        with open(cmdline, "w") as f:
            f.write(own + " " + appended + " *\n")
        r = self.sh('log_cmdline "$1"', cmdline)
        lines = r.stdout.splitlines()
        self.assertGreater(len(lines), 1)
        self.assertTrue(all(len(("phone-initramfs: " + l[len("log: "):]).encode()) < 1024 for l in lines))
        self.assertTrue(lines[0].startswith("log: command line: root=PARTLABEL=userdata "))
        self.assertTrue(all(l.startswith("log: command line, continued: ") for l in lines[1:]))
        words = " ".join(l.split(": ", 2)[2] for l in lines)
        self.assertEqual(words, own + " " + appended + " *")
        r = self.sh('root_words "$1"', cmdline)
        self.assertEqual(r.stdout, "root=PARTLABEL=userdata skip_initramfs rootwait ro init=/init root=/dev/dm-0 ")


@unittest.skipUnless(all(shutil.which(t) for t in ("e2fsck", "mkfs.ext4", "debugfs")), "no e2fsprogs")
class DataCheck(unittest.TestCase):
    """The data partition's check after an unclean shutdown (slot-abl's
    data_check), by e2fsprogs on a small ext4 damaged as the QEMU test
    damages the userdata partition (yocto/qemu-userdata.sh): a preen
    first, a repair where a preen is not enough, each pass bounded."""

    def setUp(self):
        self.dir = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.dir)
        self.bin = os.path.join(self.dir, "bin")
        os.makedirs(self.bin)
        self.img = os.path.join(self.dir, "data.img")
        with open(self.img, "wb") as f:
            f.truncate(16 << 20)
        subprocess.run(["mkfs.ext4", "-q", "-F", self.img], check=True, capture_output=True)
        src = os.path.join(self.dir, "note")
        with open(src, "w") as f:
            f.write("a note\n" * 100)
        self.debugfs("mkdir d", "cd d", f"write {src} f1", f"write {src} f2", f"write {src} f3")

    def debugfs(self, *cmds):
        r = subprocess.run(["debugfs", "-w", "-f", "-", self.img], input="\n".join(cmds) + "\n", text=True,
                           capture_output=True, check=True)
        return r.stdout

    def check(self, seconds=None):
        env = {"PATH": self.bin + os.pathsep + os.environ["PATH"], "TMPDIR": self.dir}
        if seconds:
            env["FSCK_SECONDS"] = str(seconds)
        return subprocess.run(["sh", "-c", f'. "{FILES}/slot-abl"; log() {{ echo "log: $*"; }}; data_check "$1" userdata; '
                               'echo "checked=$checked"', "sh", self.img], capture_output=True, text=True, env=env)

    def whole(self):
        return subprocess.run(["e2fsck", "-fn", self.img], capture_output=True).returncode == 0

    def stub(self, body):
        path = os.path.join(self.bin, "e2fsck")
        with open(path, "w") as f:
            f.write(f'#!/bin/sh\necho "$*" >> {self.dir}/passes\n' + body)
        os.chmod(path, 0o755)

    def passes(self):
        with open(os.path.join(self.dir, "passes")) as f:
            return f.read().splitlines()

    def test_a_clean_shutdown_is_not_checked(self):
        r = self.check()
        self.assertEqual(r.stdout, "checked=\n")

    def test_a_power_cut_that_damaged_nothing_repairs_nothing(self):
        self.debugfs("feature needs_recovery")
        r = self.check()
        self.assertIn("log: userdata: not unmounted cleanly", r.stdout)
        self.assertIn("log: userdata: checked, nothing to repair", r.stdout)
        self.assertTrue(r.stdout.endswith("checked=\n"), r.stdout)
        self.assertTrue(self.whole())

    def test_a_preen_mends_the_inode_bitmap(self):
        self.debugfs("freei /d/f2", "feature needs_recovery")
        r = self.check()
        self.assertNotIn("more than a preen", r.stdout)
        self.assertIn("checked=repaired", r.stdout)
        self.assertTrue(self.whole())

    def test_a_lost_directory_entry_needs_more_than_a_preen(self):
        ino = self.debugfs("stat /d/f1").split("Inode: ")[1].split()[0]
        self.debugfs("unlink /d/f1", "feature needs_recovery")
        self.assertFalse(self.whole())
        r = self.check()
        self.assertIn("log: userdata: more than a preen can fix: repairing", r.stdout)
        self.assertIn("log: userdata: e2fsck -y: ", r.stdout)
        self.assertIn("checked=repaired", r.stdout)
        self.assertTrue(self.whole())
        self.assertIn(f"#{ino}", self.debugfs("ls /lost+found"))
        # The next start finds it clean.
        self.assertEqual(self.check().stdout, "checked=\n")

    def test_nothing_of_the_check_outlives_it(self):
        # What is left of it would run on into the system started.
        self.debugfs("feature needs_recovery")
        env = {"PATH": os.environ["PATH"], "TMPDIR": self.dir}
        p = subprocess.Popen(["sh", "-c", f'. "{FILES}/slot-abl"; log() {{ :; }}; data_check "$1" userdata',
                              "sh", self.img], env=env, start_new_session=True)
        self.addCleanup(lambda: subprocess.run(["kill", "-KILL", f"-{p.pid}"], capture_output=True))
        self.assertEqual(p.wait(timeout=60), 0)
        time.sleep(2)
        with self.assertRaises(ProcessLookupError):
            os.killpg(p.pid, 0)

    def test_errors_the_kernel_marked_are_checked(self):
        self.debugfs("ssv state 3")
        self.assertIn("checked, nothing to repair", self.check().stdout)

    def test_errors_left_are_told(self):
        self.debugfs("feature needs_recovery")
        self.stub("exit 4\n")
        r = self.check()
        self.assertEqual(self.passes(), [f"-f -p {self.img}", f"-f -y {self.img}"])
        self.assertIn("log: userdata: not repaired (e2fsck's exit code 4): mounted as it is", r.stdout)
        self.assertIn("checked=unrepaired", r.stdout)

    def test_a_check_that_takes_too_long_is_cut_short(self):
        # Cancelled with errors found and left (32 | 4): no second pass after it.
        self.debugfs("feature needs_recovery")
        self.stub("trap 'echo canceled; exit 36' TERM\nwhile :; do sleep 0.2; done\n")
        start = time.monotonic()
        r = self.check(seconds=1)
        self.assertLess(time.monotonic() - start, 8)
        self.assertEqual(self.passes(), [f"-f -p {self.img}"])
        self.assertIn("log: userdata: e2fsck -p: canceled", r.stdout)
        self.assertIn("log: userdata: not repaired (e2fsck's exit code 36)", r.stdout)
        self.assertIn("checked=unrepaired", r.stdout)

    def test_not_ext4_is_left_alone(self):
        with open(self.img, "r+b") as f:
            f.seek(1080)
            f.write(b"\0\0")
        self.stub("exit 8\n")
        self.assertEqual(self.check().stdout, "checked=\n")
        self.assertFalse(os.path.exists(os.path.join(self.dir, "passes")))


if __name__ == "__main__":
    unittest.main()
