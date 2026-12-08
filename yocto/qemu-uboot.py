#!/usr/bin/env python3
"""Kario's verified A/B boot on QEMU (qemu-uboot.sh,
43-phone-partitions.md §8.8.4): U-Boot as QEMU's firmware (-bios), its
kario_boot command (yocto/meta-phone/recipes-bsp/u-boot) on a disk laid
out like the reference phones' (§8.8.3): boot_a/b, vbmeta_a/b, misc, frp,
super with system_a/b, state and userdata. U-Boot takes the slot from
AOSP's bootloader_control in misc, verifies that slot's vbmeta and boot
image with Kario's AVB key built into it, and boots the kernel and the
initramfs from the boot image with the bootloader rules' words
(androidboot.slot_suffix, androidboot.verifiedbootstate,
androidboot.vbmeta.digest); the lock state and the rollback indexes are in
a record on QEMU's second pflash (boot/policy's store record). On this disk
phone-initramfs still keeps the root slot in its state partition
(slots=state): following androidboot.slot_suffix (slots=bootctl, through
phone-bootctl) needs phone-bootctl and the root slot's descriptor in the
boot image, and rauc-bootctl in the system, not here yet.

board: the disk's partitions as a board file has them, checked as
tools/sku.py checks a board's; its partitions.conf is printed.

test <deploy dir> <slot image> <native sysroot> <keys dir> <work dir>: the
cases, each a QEMU run per boot (-no-reboot: a reset ends the run, the
next run is the next boot), its console in <work dir>/<case>-<n>.log:

  good         slot a marked successful, vbmeta signed by Kario's key with
               rollback index 2: green, the index stored rises to 2, the
               kernel gets the words, the system starts (the selftest's
               first case)
  boot-changed a byte of boot_a changed: refused, slot a marked
               unbootable, the next boot is slot b's, green
  key-locked   vbmeta_a signed by another key, locked: refused
  key-unlocked the same, unlocked: orange, 10 s, booted with the words
  tries        slot b on trial (2 tries) whose system does not start:
               two boots of b, then slot a
  rollback     stored index 5, vbmeta_a's 3: refused; slot b's 5 boots
  trial        slot b on trial with index 7 boots and leaves the stored
               index at 0; marked successful, its next boot raises it to 7

The fastboot cases (misc's bootloader message says bootonce-bootloader;
U-Boot's fastboot over UDP, QEMU's port forwarded to the host, where the
Fastboot class below speaks fastboot's UDP protocol):

  fb-locked    locked: the state getvars answer; download, flash, erase,
               boot, set_active, continue, oem, getvar all and partition
               sizes refused; nothing on the disk or in the store
               changes; reboot-bootloader comes back to fastboot
  fb-unlock    flashing unlock refused while frp's bit is clear; with it
               set: userdata wiped, unlocked, the next boot orange
  fb-lock      unlocked: erase, download and flash, set_active work, a
               vendor oem command is still refused; flashing lock wipes
               userdata again, the next boot green
  fb-ship      locked, not shipped (kario.factory=1): oem kario-ship sets
               the flag, again is a no-op, there is no command clearing
               it; the next boot has no kario.factory=1
  fb-boot      unlocked: fastboot boot boots the downloaded image orange
               with the words, after the 10 s warning

Each prints PHONE-UBOOT: <case>: PASS or FAIL (why); the last line is
PHONE-UBOOT-RESULT: PASS or FAIL.

    qemu-uboot.py board
    qemu-uboot.py test <deploy dir> <slot image> <native sysroot> <keys dir> <work dir> [<case>...]
"""
import configparser
import hashlib
import importlib.util
import os
import re
import shutil
import signal
import socket
import struct
import subprocess
import sys
import threading
import time
import zlib

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.join(os.path.dirname(HERE), "tools"))
import sku  # noqa: E402

spec = importlib.util.spec_from_file_location("qemu_super", os.path.join(HERE, "qemu-super.py"))
qsuper = importlib.util.module_from_spec(spec)
spec.loader.exec_module(qsuper)
lp = qsuper.lp
cpio = qsuper.userdata.cpio

MIB = 1 << 20
SLOT = 1024 * MIB
SUPER = sku.SUPER_FIRST + 2 * SLOT
BOOT = 64 * MIB
VBMETA = 64 * 1024
# QEMU's virt machine: two 64 MiB pflash devices, of which U-Boot sees
# the first 32 MiB each; the store record 256 KiB below the end of what
# it sees of the second (U-Boot's CONFIG_CMD_KARIO_BOOT_STORE_ADDR,
# 0x05fc0000, less the device's base 0x04000000).
PFLASH = 64 * MIB
STORE_AT = 0x01fc0000
STORE_SIZE = 44
LOCATIONS = 4
# misc: AOSP's bootloader_message (its command at 0), bootloader_control
# at 2 KiB (bootloader_message_ab's slot_suffix), Kario's record at 4 KiB
# (boot/policy's KBP_RECORD_OFFSET).
ABC_AT = 2048
RECORD_AT = 4096
BOOT_CTRL_MAGIC = 0x42414342
PAGE = 4096
# The selftest's first case (qemu-super.sh's): the standby screen.
ONLY = "5ee5be85e69cba"
# U-Boot's CONFIG_UDP_FUNCTION_FASTBOOT_PORT; the misc command that sends
# kario_boot to fastboot (AOSP's reboot bootloader); boot/policy's
# KBP_SHIP_COMMAND.
FASTBOOT_PORT = 5554
BOOTLOADER = b"bootonce-bootloader"
SHIP = "oem kario-ship"
LOCKED = "the device is locked"
MARK = (b"KARIO-USERDATA-" * (PAGE // 15 + 1))[:PAGE]


def board():
    b = {"id": "qemu-uboot", "name": "QEMU U-Boot disk", "machine": "qemuarm64", "boot": {"avb": "bootloader"},
         "partitions": {"layout": "ab", "slots": "state", "part": [
             {"name": "boot", "ab": True, "role": "boot", "size": BOOT},
             {"name": "vbmeta", "ab": True, "role": "vbmeta", "size": VBMETA},
             {"name": "misc", "role": "misc", "size": MIB},
             {"name": "frp", "role": "android", "size": MIB},
             {"name": "super", "role": "super", "size": SUPER},
             {"name": "system", "ab": True, "role": "root", "super": True, "size": SLOT},
             {"name": "state", "role": "state"},
             {"name": "userdata", "role": "data"}]}}
    sku.check_boot(b["id"], b)
    sku.check_partitions(b["id"], b)
    return b


def crc32(b):
    return zlib.crc32(b) & 0xffffffff


def abc(slots, suffix="_a"):
    """AOSP's bootloader_control: slots are (priority, tries remaining,
    successful) of a and b."""
    b = bytearray(32)
    b[0:4] = suffix.encode().ljust(4, b"\0")
    struct.pack_into("<IB", b, 4, BOOT_CTRL_MAGIC, 1)
    b[9] = len(slots)
    for i, (prio, tries, ok) in enumerate(slots):
        b[12 + 2 * i] = prio | tries << 4 | (1 << 7 if ok else 0)
    struct.pack_into("<I", b, 28, crc32(b[:28]))
    return bytes(b)


def abc_read(b):
    """[(priority, tries remaining, successful, verity corrupted)] of a and
    b, or None for no valid bootloader_control."""
    if len(b) < 32 or struct.unpack_from("<I", b, 4)[0] != BOOT_CTRL_MAGIC or struct.unpack_from("<I", b, 28)[0] != crc32(b[:28]):
        return None
    return [(b[12 + 2 * i] & 15, b[12 + 2 * i] >> 4 & 7, b[12 + 2 * i] >> 7, b[13 + 2 * i] & 1) for i in range(b[9] & 7)]


def shipped_record():
    """boot/policy's misc record saying shipped (kbp_record_ship)."""
    head = b"KRBP" + bytes([1, 1, 0, 0]) + bytes(4)
    return head + struct.pack("<I", crc32(head))


def store(unlocked=False, rollback=()):
    """boot/policy's store record (kbp_store_write)."""
    idx = list(rollback) + [0] * (LOCATIONS - len(rollback))
    head = b"KRBS" + bytes([1, 1 if unlocked else 0, 0, 0]) + struct.pack(f"<{LOCATIONS}Q", *idx)
    return head + struct.pack("<I", crc32(head))


def store_read(b):
    """(unlocked, [indexes]) of a whole record, else None (kbp_store_read)."""
    if len(b) < STORE_SIZE or b[:4] != b"KRBS" or b[4] != 1 or struct.unpack_from("<I", b, 40)[0] != crc32(b[:40]):
        return None
    return bool(b[5] & 1), list(struct.unpack_from(f"<{LOCATIONS}Q", b, 8))


def pflash(path, record):
    with open(path, "wb") as f:
        f.write(b"\xff" * PFLASH)
        f.seek(STORE_AT)
        f.write(record)


def pflash_read(path):
    with open(path, "rb") as f:
        f.seek(STORE_AT)
        return store_read(f.read(STORE_SIZE))


def slurp(path, mode="rb"):
    with open(path, mode) as f:
        return f.read()


def pad(b, to):
    return b + b"\0" * (-len(b) % to)


def bootimg(kernel, ramdisk, cmdline):
    """An Android boot image of header version 0, as mkbootimg makes the
    6T's (phone-abboot.bbclass) with its default addresses."""
    cmd = cmdline.encode()
    if len(cmd) > 512 + 1023:
        raise SystemExit("the boot image's command line is too long")
    sha = hashlib.sha1()
    for part in (kernel, ramdisk, b""):
        sha.update(part)
        sha.update(struct.pack("<I", len(part)))
    base = 0x10000000
    head = struct.pack("<8s10I16s512s32s1024s", b"ANDROID!", len(kernel), base + 0x8000, len(ramdisk), base + 0x1000000,
                       0, base + 0xf00000, base + 0x100, PAGE, 0, 0, b"", cmd[:512], sha.digest(), cmd[512:])
    return pad(head, PAGE) + pad(kernel, PAGE) + pad(ramdisk, PAGE)


def arm64_image(size=64 * 1024):
    """A stand-in kernel booti takes (the arm64 Image header of Linux's
    booting.rst: text offset 0, the size, anywhere in memory, the magic),
    for a boot that is ended at Starting kernel."""
    head = struct.pack("<IIQQQQQQII", 0, 0, 0, size, 1 << 3, 0, 0, 0, 0x644d5241, 0)
    return head + bytes(size - len(head))


def ramdisk(initramfs):
    """The board's partitions.conf in a small cpio archive before
    phone-initramfs (qemu-super.py's): the emulator's initramfs has none.
    Without initramfs: the archive alone, no /init (a system that never
    starts)."""
    conf = sku.partitions_conf(board()).encode()
    head = cpio([("etc", 0o40755, b""), ("etc/phone", 0o40755, b""), ("etc/phone/partitions.conf", 0o100644, conf)])
    if not initramfs:
        return head
    with open(initramfs, "rb") as f:
        return head + f.read()


class Avb:
    """avbtool from the build's native sysroot; openssl and debugfs the
    system's where it has them, else the sysroot's (whose openssl is a
    wrapper wanting the system's readlink and dirname)."""

    def __init__(self, sysroot, work):
        dirs = [os.path.join(sysroot, d) for d in ("usr/bin", "usr/sbin", "sbin", "bin")]
        self.env = dict(os.environ, PATH=os.pathsep.join([os.environ.get("PATH", "")] + dirs))
        self.tool = [sys.executable, os.path.join(sysroot, "usr/bin/avbtool")]
        self.openssl = shutil.which("openssl", path=self.env["PATH"]) or "openssl"
        self.debugfs = shutil.which("debugfs", path=self.env["PATH"]) or "debugfs"
        self.work = work

    def run(self, *args):
        r = subprocess.run(self.tool + list(args), env=self.env, capture_output=True, text=True)
        if r.returncode:
            raise SystemExit(f"avbtool {args[0]}: {r.stderr.strip()}")
        return r.stdout

    def root(self, slot):
        """The root slot's hashtree descriptor as partition "system", from
        its data and verity descriptor (phone-avb.py's); its root digest
        must be the descriptor's root hash."""
        desc = dict(re.findall(r"^(\w+)=(\S*)$", slurp(slot + ".desc", "r"), re.M))
        data = os.path.join(self.work, "root.img")
        subprocess.run(["cp", "--sparse=always", "--reflink=auto", slot, data], check=True)
        os.truncate(data, int(desc["hash_offset"]))
        out = os.path.join(self.work, "root.vbmeta")
        self.run("add_hashtree_footer", "--image", data, "--partition_name", "system", "--hash_algorithm", "sha256",
                 "--block_size", "4096", "--salt", desc["salt"], "--do_not_generate_fec", "--do_not_append_vbmeta_image",
                 "--output_vbmeta_image", out)
        os.remove(data)
        if desc["root_hash"] not in self.run("info_image", "--image", out):
            raise SystemExit("the system hashtree descriptor's root digest is not the verity descriptor's root hash")
        return out

    def vbmeta(self, name, boot, root, key, index):
        """vbmeta with boot's hash descriptor and the root's hashtree
        descriptor, signed by key with that rollback index; and its
        digest, as androidboot.vbmeta.digest gives it."""
        img = os.path.join(self.work, name + ".boot")
        shutil.copyfile(boot, img)
        self.run("add_hash_footer", "--image", img, "--partition_name", "boot", "--hash_algorithm", "sha256",
                 "--dynamic_partition_size")
        out = os.path.join(self.work, name + ".vbmeta")
        self.run("make_vbmeta_image", "--output", out, "--key", key, "--algorithm", "SHA256_RSA4096", "--rollback_index",
                 str(index), "--padding_size", "4096", "--include_descriptors_from_image", img,
                 "--include_descriptors_from_image", root)
        os.remove(img)
        digest = self.run("calculate_vbmeta_digest", "--image", out, "--hash_algorithm", "sha256").strip()
        return out, digest

    def key(self, name):
        out = os.path.join(self.work, name + ".pem")
        subprocess.run([self.openssl, "genrsa", "-out", out, "4096"], env=self.env, check=True, capture_output=True)
        return out


class Disk:
    def __init__(self, path, spans):
        self.path = path
        self.spans = spans

    def write(self, name, data, fill=False):
        at, size = self.spans[name]
        if len(data) > size:
            raise SystemExit(f"{name}: {len(data)} bytes, the partition {size}")
        with open(self.path, "r+b") as f:
            f.seek(at)
            f.write(data)
            if fill:
                f.write(bytes(size - len(data)))

    def read(self, name, at, n):
        with open(self.path, "rb") as f:
            f.seek(self.spans[name][0] + at)
            return f.read(n)

    def misc(self, slots, command=b"", shipped=True):
        record = shipped_record() if shipped else bytes(16)
        self.write("misc", command.ljust(ABC_AT, b"\0") + abc(slots) + bytes(RECORD_AT - ABC_AT - 32) + record, fill=True)

    def slots(self):
        return abc_read(self.read("misc", ABC_AT, 32))

    def command(self):
        """misc's bootloader message's command."""
        return self.read("misc", 0, 32).rstrip(b"\0")

    def fastboot_next(self):
        self.write("misc", BOOTLOADER.ljust(32, b"\0"))

    def frp(self, allow):
        """frp all zero but its last byte's lowest bit, the system's Allow
        OEM unlocking."""
        self.write("frp", bytes(self.spans["frp"][1] - 1) + bytes([1 if allow else 0]))

    def frp_bit(self):
        return self.read("frp", self.spans["frp"][1] - 1, 1)[0] & 1

    def marks(self):
        """Where the test leaves marks in userdata: its first, middle and
        last 4 KiB."""
        size = self.spans["userdata"][1]
        return (0, size // 2 // PAGE * PAGE, size - PAGE)


def make_disk(out, ab_disk, slot):
    """The disk, in the board's order: the boot, vbmeta, misc and frp
    partitions empty, super with the slot image in system_a and system_b
    (phone-lpmake.py), the A/B disk's state and data partitions."""
    have = qsuper.gpt_parts(ab_disk)
    src = {"state": "state", "userdata": "data"}
    sizes = []
    for name, role, _, _ in sku.plan(board()):
        if role == "root":
            continue
        part = next((p for p in board()["partitions"]["part"] if name.startswith(p["name"])), {})
        if name in src:
            sizes.append((name, have[src[name]][1]))
        else:
            sizes.append((name, part["size"]))
    spans = qsuper.gpt(out, sizes)
    tmp = out + ".super"
    lp.make(tmp, "super", SUPER, [("system_a", SLOT, slot), ("system_b", SLOT, slot)])
    with open(out, "r+b") as f, open(ab_disk, "rb") as ab, open(tmp, "rb") as s:
        qsuper.copy(s, 0, SUPER, f, spans["super"][0])
        for name, frm in src.items():
            qsuper.copy(ab, have[frm][0], have[frm][1], f, spans[name][0])
    os.remove(tmp)
    return Disk(out, spans)


def qemu_conf(deploy):
    cf = configparser.ConfigParser(interpolation=None)
    path = os.path.join(deploy, "phone-image-qemuarm64.rootfs.qemuboot.conf")
    cf.read(path)
    c = dict(cf.items("config_bsp"))
    base = os.path.dirname(os.path.realpath(path))
    for k, v in c.items():
        if v == "." or v.startswith("../"):
            c[k] = os.path.normpath(os.path.join(base, v))
    return c


def clean(raw):
    """A console line without its colours and carriage returns."""
    return re.sub(r"\x1b\[[0-9;]*[A-Za-z]", "", raw.decode(errors="replace")).replace("\r", "")


class Run:
    """One boot: QEMU until it exits (a reset, a power-off), a line of the
    console matches stop (then QEMU is ended), or the time is up."""

    def __init__(self, qemu, log, stop=None, timeout=300):
        self.lines = []
        self.how = "timeout"
        start = time.monotonic()
        with open(log, "wb") as out:
            p = subprocess.Popen(qemu, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
            os.set_blocking(p.stdout.fileno(), False)
            buf = b""
            while True:
                chunk = p.stdout.read()
                if chunk:
                    out.write(chunk)
                    buf += chunk
                    *done, buf = buf.split(b"\n")
                    for raw in done:
                        line = clean(raw)
                        self.lines.append(line)
                        if stop and re.search(stop, line):
                            self.how = "stopped"
                            break
                if self.how == "stopped" or p.poll() is not None:
                    if self.how != "stopped":
                        self.how = "exited"
                    break
                if time.monotonic() - start > timeout:
                    break
                time.sleep(0.05)
            if p.poll() is None:
                p.send_signal(signal.SIGTERM)
                try:
                    p.wait(20)
                except subprocess.TimeoutExpired:
                    p.kill()
                    p.wait()
            rest = p.stdout.read() or b""
            p.stdout.close()
            out.write(rest)
            self.lines += [line.replace("\r", "") for line in rest.decode(errors="replace").split("\n")]
        self.secs = time.monotonic() - start

    def has(self, pattern):
        return any(re.search(pattern, line) for line in self.lines)

    def find(self, pattern):
        for line in self.lines:
            m = re.search(pattern, line)
            if m:
                return m
        return None


class Console(Run):
    """A boot the test talks to while it runs: QEMU in the background, its
    console read into lines (and the log) by a thread; end() as Run."""

    def __init__(self, qemu, log):
        self.lines = []
        self.how = "running"
        self.start = time.monotonic()
        self.cond = threading.Condition()
        self.out = open(log, "wb")
        self.p = subprocess.Popen(qemu, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        self.reader = threading.Thread(target=self.read, daemon=True)
        self.reader.start()

    def read(self):
        buf = b""
        while True:
            chunk = self.p.stdout.read1(65536)
            if not chunk:
                break
            self.out.write(chunk)
            buf += chunk
            *done, buf = buf.split(b"\n")
            with self.cond:
                self.lines += [clean(raw) for raw in done]
                self.cond.notify_all()
        with self.cond:
            if buf:
                self.lines.append(clean(buf))
            self.cond.notify_all()

    def wait(self, pattern, timeout):
        """The first line matching pattern, waited for; None when QEMU
        ends or the time is up first."""
        deadline = time.monotonic() + timeout
        seen = 0
        with self.cond:
            while True:
                for line in self.lines[seen:]:
                    m = re.search(pattern, line)
                    if m:
                        return m
                seen = len(self.lines)
                left = deadline - time.monotonic()
                if left <= 0 or not self.reader.is_alive():
                    return None
                self.cond.wait(min(left, 1))

    def end(self, stop=None, timeout=120):
        deadline = time.monotonic() + timeout
        if stop and self.wait(stop, timeout):
            self.how = "stopped"
        else:
            try:
                self.p.wait(max(0, deadline - time.monotonic()))
                self.how = "exited"
            except subprocess.TimeoutExpired:
                self.how = "timeout"
        if self.p.poll() is None:
            self.p.send_signal(signal.SIGTERM)
            try:
                self.p.wait(20)
            except subprocess.TimeoutExpired:
                self.p.kill()
                self.p.wait()
        self.reader.join(10)
        self.p.stdout.close()
        self.out.close()
        self.secs = time.monotonic() - self.start
        return self


class FastbootError(Exception):
    pass


class Fastboot:
    """The host's side of fastboot over UDP (AOSP's fastboot/README.md, as
    U-Boot's net/fastboot_udp.c answers it): a query for the device's
    sequence number, an init, then each command in one packet and its
    answer read with an empty one. A packet whose answer does not come is
    sent again with the same number (the device sends its last answer
    again); answers to older packets are dropped."""
    ERROR, QUERY, INIT, FASTBOOT = 0, 1, 2, 3

    def __init__(self, port, host="127.0.0.1", wait=30, resend=0.5):
        self.addr = (host, port)
        self.wait = wait
        self.sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        self.sock.settimeout(resend)
        self.seq = 0
        try:
            self.seq = struct.unpack(">H", self.packet(self.QUERY, b"")[:2])[0]
            _, size = struct.unpack(">HH", self.packet(self.INIT, struct.pack(">HH", 1, 1024))[:4])
        except FastbootError:
            self.sock.close()
            raise
        self.chunk = size - 4

    def close(self):
        self.sock.close()

    def packet(self, kind, data, wait=None):
        seq = self.seq
        msg = struct.pack(">BBH", kind, 0, seq) + data
        wait = wait or self.wait
        deadline = time.monotonic() + wait
        while time.monotonic() < deadline:
            self.sock.sendto(msg, self.addr)
            try:
                got = self.sock.recv(65536)
                while len(got) < 4 or struct.unpack_from(">H", got, 2)[0] != seq:
                    got = self.sock.recv(65536)
            except (socket.timeout, ConnectionRefusedError):
                continue
            if kind != self.QUERY:
                self.seq = (seq + 1) & 0xffff
            if got[0] == self.ERROR:
                raise FastbootError(got[4:].decode(errors="replace"))
            return got[4:]
        raise FastbootError(f"no answer to packet {seq} in {wait} s")

    def command(self, cmd, wait=None):
        """(OKAY, FAIL or DATA, the rest of the answer)."""
        self.packet(self.FASTBOOT, cmd.encode(), wait)
        while True:
            ans = self.packet(self.FASTBOOT, b"", wait)
            tag = ans[:4].decode(errors="replace")
            if tag in ("OKAY", "FAIL", "DATA"):
                return tag, ans[4:].decode(errors="replace")
            if ans and tag != "INFO":
                raise FastbootError(f"{cmd}: answer {ans!r}")

    def download(self, data, wait=None):
        tag, text = self.command(f"download:{len(data):08x}", wait)
        if tag != "DATA":
            return tag, text
        for at in range(0, len(data), self.chunk):
            self.packet(self.FASTBOOT, data[at:at + self.chunk], wait)
        ans = self.packet(self.FASTBOOT, b"", wait)
        return ans[:4].decode(errors="replace"), ans[4:].decode(errors="replace")


def reboot(fb, cmd="reboot"):
    """A reboot's answer, None when the device reset before it came."""
    try:
        return fb.command(cmd, wait=10)
    except FastbootError:
        return None


def free_udp_port():
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


class Test:
    def __init__(self, deploy, slot, sysroot, keys, work):
        self.work = work
        self.deploy = deploy
        os.makedirs(work, exist_ok=True)
        conf = qemu_conf(deploy)
        self.avb = Avb(sysroot, work)
        self.key = os.path.join(keys, "avb.key.pem")
        self.uboot = os.path.realpath(os.path.join(deploy, "u-boot.bin"))
        qemu = os.path.join(conf["staging_bindir_native"], conf.get("qb_system_name", "qemu-system-aarch64"))
        self.flash = os.path.join(work, "pflash1.img")
        disk = os.path.join(work, "uboot.img")
        self.port = free_udp_port()
        self.qemu = [qemu] + conf["qb_machine"].split() + conf["qb_cpu"].split() + conf["qb_smp"].split() + \
            conf["qb_mem"].split() + ["-nographic", "-no-reboot", "-bios", self.uboot,
                                      "-drive", f"if=pflash,format=raw,unit=1,file={self.flash}",
                                      "-drive", f"id=disk0,file={disk},if=none,format=raw",
                                      "-device", "virtio-blk-pci,drive=disk0",
                                      "-netdev", f"user,id=net0,hostfwd=udp:127.0.0.1:{self.port}-:{FASTBOOT_PORT}",
                                      "-device", "virtio-net-pci,netdev=net0"] + \
            " ".join(conf.get(k, "") for k in ("qb_rng", "qb_graphics", "qb_serial_opt", "qb_opt_append")).split()
        cmdline = " ".join(["console=ttyAMA0,115200", conf.get("qb_kernel_cmdline_append", "").strip()]).strip()
        kernel = slurp(os.path.realpath(os.path.join(deploy, "Image-qemuarm64.bin")))
        initramfs = os.path.realpath(os.path.join(deploy, "phone-initramfs-qemuarm64.cpio.gz"))
        say(f"disk: {disk}")
        self.ab_disk = os.path.realpath(os.path.join(deploy, "phone-image-qemuarm64.rootfs.wic"))
        self.disk = make_disk(disk, self.ab_disk, slot)
        self.boot = {}
        for name, rd, extra in (("good", initramfs, f"phone.selftest=1 phone.selftest-only={ONLY}"),
                                ("failing", None, "panic=1")):
            path = os.path.join(work, name + ".bootimg")
            with open(path, "wb") as f:
                f.write(bootimg(kernel, ramdisk(rd), f"{cmdline} {extra}"))
            self.boot[name] = path
        root = self.avb.root(slot)
        self.state_vbmeta(root)
        other = self.avb.key("other")
        self.vb = {}
        for name, boot, key, index in (("good0", "good", self.key, 0), ("good2", "good", self.key, 2),
                                       ("good3", "good", self.key, 3), ("good5", "good", self.key, 5),
                                       ("good7", "good", self.key, 7), ("other", "good", other, 0),
                                       ("failing", "failing", self.key, 0)):
            self.vb[name] = self.avb.vbmeta(name, self.boot[boot], root, key, index)
        self.runs = 0
        self.failed = []

    def state_vbmeta(self, root):
        """phone-initramfs checks the root slot against vbmeta_<slot>.img
        in its state partition (slot-avb) by the board's root name: both
        slots' made anew for system, signed by Kario's key, index 0."""
        vb, _ = self.avb.vbmeta("state", self.boot_any(), root, self.key, 0)
        at, size = self.disk.spans["state"]
        img = os.path.join(self.work, "state.img")
        subprocess.run(["dd", f"if={self.disk.path}", f"of={img}", "bs=1M", "iflag=skip_bytes,count_bytes",
                        f"skip={at}", f"count={size}"], check=True, capture_output=True)
        for s in "ab":
            subprocess.run([self.avb.debugfs, "-w", "-R", f"rm vbmeta_{s}.img", img], capture_output=True)
            subprocess.run([self.avb.debugfs, "-w", "-R", f"write {vb} vbmeta_{s}.img", img], check=True,
                           capture_output=True)
        subprocess.run(["dd", f"if={img}", f"of={self.disk.path}", "bs=1M", "oflag=seek_bytes", f"seek={at}",
                        "conv=notrunc"], check=True, capture_output=True)
        os.remove(img)

    def boot_any(self):
        return self.boot["good"]

    def setup(self, slots, boot=("good", "good"), vbmeta=("good0", "good0"), unlocked=False, rollback=(),
              fastboot=False, frp=False, shipped=True):
        for s, b, v in zip("ab", boot, vbmeta):
            self.disk.write(f"boot_{s}", slurp(self.boot[b]), fill=True)
            self.disk.write(f"vbmeta_{s}", slurp(self.vb[v][0]), fill=True)
        self.disk.misc(slots, BOOTLOADER if fastboot else b"", shipped)
        self.disk.frp(frp)
        pflash(self.flash, store(unlocked, rollback))

    def run(self, case, stop=None, timeout=300):
        self.runs += 1
        log = os.path.join(self.work, f"{case}-{self.runs}.log")
        r = Run(self.qemu, log, stop, timeout)
        self.show(case, r, log)
        return r

    def show(self, case, r, log):
        say(f"  run {self.runs} ({case}): {r.how} after {r.secs:.0f} s, {log}")
        for line in r.lines:
            if line.startswith(("kario_boot:", "kario_fastboot:", "ANDROID:", "phone-initramfs: command line",
                                "Starting kernel")) or "Kernel panic" in line:
                say(f"    {line}")

    def fastboot(self, case, act, stop=None, timeout=180):
        """A boot into fastboot (misc says bootonce-bootloader): act(fb)
        talks to U-Boot once it listens, then the boot goes on until QEMU
        exits (a reboot) or a line matches stop. Returns the console and
        why the talk broke off (None when it did not)."""
        self.runs += 1
        log = os.path.join(self.work, f"{case}-{self.runs}.log")
        c = Console(self.qemu, log)
        err = "U-Boot did not listen for fastboot"
        m = c.wait(r"^kario_fastboot: listening|^kario_boot: slot ", 120)
        if m and m.group(0).startswith("kario_fastboot"):
            err = None
            fb = None
            try:
                fb = Fastboot(self.port)
                act(fb)
            except FastbootError as e:
                err = str(e)
            finally:
                if fb:
                    fb.close()
        c.end(stop, timeout if err is None else 5)
        self.show(case, c, log)
        if err:
            say(f"    fastboot: {err}")
        return c, err

    def ask(self, fb, answers, cmd, key=None, wait=None, data=None):
        """A command's answer kept under key (the command), and shown."""
        a = fb.download(data, wait) if data is not None else fb.command(cmd, wait)
        answers[key or cmd] = a
        say(f"    fastboot {cmd}: {a[0]} {a[1]}")
        return a

    def mark_userdata(self):
        with open(self.disk.path, "r+b") as f:
            for at in self.disk.marks():
                f.seek(self.disk.spans["userdata"][0] + at)
                f.write(MARK)

    def userdata(self):
        """'marked' or 'zero' where all the marks are, else 'other'."""
        got = {self.disk.read("userdata", at, PAGE) for at in self.disk.marks()}
        if got == {MARK}:
            return "marked"
        return "zero" if got == {bytes(PAGE)} else "other"

    def userdata_back(self):
        """userdata as the build's disk has it, after a case wiped it."""
        at, size = qsuper.gpt_parts(self.ab_disk)["data"]
        with open(self.ab_disk, "rb") as src, open(self.disk.path, "r+b") as dst:
            src.seek(at)
            dst.seek(self.disk.spans["userdata"][0])
            while size:
                chunk = src.read(min(size, 4 * MIB))
                dst.write(chunk)
                size -= len(chunk)

    def unchanged(self):
        """What the locked device's fastboot must not change, hashed."""
        h = hashlib.sha256()
        for name, n in (("boot_a", 2 * PAGE), ("boot_b", 2 * PAGE), ("vbmeta_a", VBMETA), ("vbmeta_b", VBMETA),
                        ("frp", MIB), ("state", MIB)):
            h.update(self.disk.read(name, 0, n))
        h.update(self.disk.read("misc", ABC_AT, RECORD_AT + 16 - ABC_AT))
        h.update(slurp(self.flash)[STORE_AT:STORE_AT + STORE_SIZE])
        return h.hexdigest()

    def check(self, case, conds):
        bad = [why for ok, why in conds if not ok]
        if bad:
            self.failed.append(case)
            say(f"PHONE-UBOOT: {case}: FAIL ({'; '.join(bad)})")
        else:
            say(f"PHONE-UBOOT: {case}: PASS")

    def words(self, r, slot, color, digest):
        return r.has(rf"phone-initramfs: command line:.* androidboot\.slot_suffix=_{slot} "
                     rf"androidboot\.verifiedbootstate={color} androidboot\.vbmeta\.digest={digest}(\s|$)")

    def good(self):
        self.setup([(15, 7, 1), (14, 7, 1)], vbmeta=("good2", "good2"))
        r = self.run("good", timeout=900)
        files = os.path.join(self.work, "good-files")
        subprocess.run([sys.executable, os.path.join(HERE, "qemu-console.py"), "files", os.path.join(self.work, f"good-{self.runs}.log"),
                        files], capture_output=True)
        result = ""
        try:
            result = next((ln for ln in slurp(os.path.join(files, "results.txt"), "r").splitlines()
                           if ln.startswith("PHONE-SELFTEST-RESULT: ")), "")
        except OSError:
            pass
        st = pflash_read(self.flash)
        self.check("good", [
            (r.has(r"^kario_boot: slot a \(successful\)"), "slot a not chosen as successful"),
            (r.has(r"^kario_boot: slot a: verified"), "slot a not verified"),
            (r.has(r"^kario_boot: boot state green"), "not green"),
            (r.has(r"^kario_boot: rollback index 0: 0 -> 2"), "the index was not raised to 2"),
            (st == (False, [2, 0, 0, 0]), f"the store holds {st}"),
            (self.words(r, "a", "green", self.vb["good2"][1]), "the kernel's command line lacks the words or the digest"),
            (not r.has(r"phone-initramfs: command line:.*kario\.factory=1"), "kario.factory=1 on a shipped device"),
            (r.has(r"phone-initramfs: slot a \(/dev/dm-[0-9]+, verified\)"), "the root slot did not open"),
            (result.startswith("PHONE-SELFTEST-RESULT: PASS"), f"selftest: {result.strip() or 'no result'}"),
        ])

    def boot_changed(self):
        self.setup([(15, 7, 1), (14, 7, 1)])
        self.disk.write("boot_a", self.flip(self.disk.read("boot_a", 0, 2 * PAGE), PAGE + 100))
        r1 = self.run("boot-changed")
        after = self.disk.slots()
        r2 = self.run("boot-changed", stop=r"^Starting kernel")
        self.check("boot-changed", [
            (r1.has(r"^kario_boot: slot a: ERROR_VERIFICATION"), "the changed boot image was not caught"),
            (r1.has(r"^kario_boot: slot a refused, marked unbootable: resetting into slot b"), "slot a was not refused"),
            (r1.how == "exited" and not r1.has(r"^Starting kernel"), "a kernel was started"),
            (after and after[0][:3] == (0, 0, 0), f"misc's slot a after the refusal: {after}"),
            (r2.has(r"^kario_boot: slot b \(successful\)") and r2.has(r"^kario_boot: boot state green"),
             "the next boot did not start slot b, green"),
        ])

    def flip(self, b, at):
        b = bytearray(b)
        b[at] ^= 0xff
        return bytes(b)

    def key_locked(self):
        self.setup([(15, 7, 1), (14, 7, 1)], vbmeta=("other", "good0"))
        r = self.run("key-locked")
        after = self.disk.slots()
        self.check("key-locked", [
            (r.has(r"^kario_boot: slot a: ERROR_PUBLIC_KEY_REJECTED"), "the other key was not rejected"),
            (r.has(r"^kario_boot: slot a refused, marked unbootable"), "slot a was not refused"),
            (not r.has(r"^Starting kernel"), "a kernel was started"),
            (after and after[0][:3] == (0, 0, 0), f"misc's slot a after the refusal: {after}"),
        ])

    def key_unlocked(self):
        self.setup([(15, 7, 1), (14, 7, 1)], vbmeta=("other", "good0"), unlocked=True)
        r = self.run("key-unlocked", stop=r"phone-initramfs: command line", timeout=600)
        after = self.disk.slots()
        self.check("key-unlocked", [
            (r.has(r"^kario_boot: store: unlocked"), "the store did not read unlocked"),
            (r.has(r"^kario_boot: slot a: ERROR_PUBLIC_KEY_REJECTED"), "libavb's verdict not shown"),
            (r.has(r"^kario_boot: boot state orange"), "not orange"),
            (r.has(r"^kario_boot: the bootloader is unlocked, the system cannot be trusted: booting in 10 s"),
             "no 10 s warning"),
            (r.has(r"^kario_boot: rollback indexes kept"), "an index changed while unlocked"),
            (self.words(r, "a", "orange", self.vb["other"][1]), "the kernel's command line lacks the words or the digest"),
            (after and after[0][:3] == (15, 7, 1), f"misc's slot a changed: {after}"),
        ])

    def tries(self):
        self.setup([(14, 7, 1), (15, 2, 0)], boot=("good", "failing"), vbmeta=("good0", "failing"))
        r1 = self.run("tries", timeout=600)
        s1 = self.disk.slots()
        r2 = self.run("tries", timeout=600)
        s2 = self.disk.slots()
        r3 = self.run("tries", stop=r"^Starting kernel")
        self.check("tries", [
            (r1.has(r"^kario_boot: slot b \(on trial\)") and r1.has(r"^Starting kernel"), "the first boot did not start slot b"),
            (r1.has(r"Kernel panic") and r1.how == "exited", "slot b's system did not fail"),
            (s1 and s1[1][1] == 1, f"misc after the first boot: {s1}"),
            (r2.has(r"^kario_boot: slot b \(on trial\)"), "the second boot did not try slot b"),
            (s2 and s2[1][1] == 0, f"misc after the second boot: {s2}"),
            (r3.has(r"^kario_boot: slot a \(successful\)") and r3.has(r"^kario_boot: boot state green"),
             "the third boot did not fall back to slot a"),
        ])

    def rollback(self):
        self.setup([(15, 7, 1), (14, 7, 1)], vbmeta=("good3", "good5"), rollback=(5,))
        r1 = self.run("rollback")
        r2 = self.run("rollback", stop=r"^Starting kernel")
        st = pflash_read(self.flash)
        self.check("rollback", [
            (r1.has(r"^kario_boot: store: locked, rollback indexes 5 0 0 0"), "the store's index 5 not read"),
            (r1.has(r"^kario_boot: slot a: ERROR_ROLLBACK_INDEX"), "index 3 below 5 was not caught"),
            (r1.has(r"^kario_boot: slot a refused, marked unbootable") and not r1.has(r"^Starting kernel"),
             "slot a was not refused"),
            (r2.has(r"^kario_boot: slot b: verified") and r2.has(r"^kario_boot: rollback indexes kept"),
             "slot b with index 5 did not boot, the index kept"),
            (st == (False, [5, 0, 0, 0]), f"the store holds {st}"),
        ])

    def trial(self):
        self.setup([(14, 7, 1), (15, 3, 0)], vbmeta=("good0", "good7"))
        r1 = self.run("trial", stop=r"^Starting kernel")
        st1 = pflash_read(self.flash)
        s = self.disk.slots()
        if s:
            self.disk.misc([s[0][:3], (s[1][0], s[1][1], 1)])
        r2 = self.run("trial", stop=r"^Starting kernel")
        st2 = pflash_read(self.flash)
        self.check("trial", [
            (r1.has(r"^kario_boot: slot b \(on trial\)") and r1.has(r"^kario_boot: boot state green"),
             "slot b on trial did not boot green"),
            (r1.has(r"^kario_boot: rollback indexes kept"), "the trial boot changed an index"),
            (st1 == (False, [0, 0, 0, 0]), f"the store after the trial boot holds {st1}"),
            (r2.has(r"^kario_boot: slot b \(successful\)"), "slot b marked successful not taken as such"),
            (r2.has(r"^kario_boot: rollback index 0: 0 -> 7"), "the successful boot did not raise the index"),
            (st2 == (False, [7, 0, 0, 0]), f"the store after the successful boot holds {st2}"),
        ])

    def fb_locked(self):
        self.setup([(15, 7, 1), (14, 7, 1)], fastboot=True)
        self.mark_userdata()
        before = self.unchanged()
        a = {}
        state = {"getvar:unlocked": ("OKAY", "no"), "getvar:secure": ("OKAY", "yes"),
                 "getvar:current-slot": ("OKAY", "a"), "getvar:slot-count": ("OKAY", "2"),
                 "getvar:slot-successful:a": ("OKAY", "yes"), "getvar:slot-retry-count:b": ("OKAY", "7"),
                 "getvar:kario-shipped": ("OKAY", "yes"), "flashing get_unlock_ability": ("OKAY", "0")}
        refused = ("download:00001000", "flash:boot_a", "erase:userdata", "boot", "set_active:b", "continue",
                   "oem format", "oem run:reset", "getvar:all", "getvar:partition-size:userdata",
                   "getvar:max-download-size", "reboot-recovery", "flashing unlock_critical")

        def act(fb):
            for cmd in list(state) + list(refused):
                self.ask(fb, a, cmd, wait=10)
            a["reboot-bootloader"] = reboot(fb, "reboot-bootloader")

        c1, e1 = self.fastboot("fb-locked", act)
        after = self.unchanged()
        bcb = self.disk.command()
        c2, e2 = self.fastboot("fb-locked", lambda fb: reboot(fb))
        r3 = self.run("fb-locked", stop=r"^Starting kernel")
        self.check("fb-locked", [
            (e1 is None and e2 is None, f"fastboot broke off: {e1 or e2}"),
            (c1.has(r"^kario_fastboot: fastboot, locked"), "fastboot did not start locked"),
            *[(a.get(cmd) == want, f"{cmd}: {a.get(cmd)}") for cmd, want in state.items()],
            *[(a.get(cmd) == ("FAIL", LOCKED), f"{cmd} not refused: {a.get(cmd)}") for cmd in refused],
            (after == before, "the disk or the store changed"),
            (self.userdata() == "marked", "userdata changed"),
            (bcb == BOOTLOADER, f"reboot-bootloader left misc's command {bcb!r}"),
            (c2.has(r"^kario_fastboot: listening"), "the next boot did not come back to fastboot"),
            (r3.has(r"^kario_boot: slot a \(successful\)") and r3.has(r"^kario_boot: boot state green"),
             "the boot after fastboot was not slot a, green"),
            (self.disk.command() == b"", f"misc's command after: {self.disk.command()!r}"),
        ])

    def fb_unlock(self):
        self.setup([(15, 7, 1), (14, 7, 1)], fastboot=True)
        self.mark_userdata()
        a, b = {}, {}

        def refused(fb):
            for cmd in ("flashing get_unlock_ability", "flashing unlock", "getvar:unlocked"):
                self.ask(fb, a, cmd)
            reboot(fb)

        def unlock(fb):
            self.ask(fb, b, "flashing get_unlock_ability")
            self.ask(fb, b, "flashing unlock", wait=300)
            self.ask(fb, b, "getvar:unlocked")
            reboot(fb)

        c1, e1 = self.fastboot("fb-unlock", refused)
        st1, data1 = pflash_read(self.flash), self.userdata()
        self.disk.frp(True)
        self.disk.fastboot_next()
        state = hashlib.sha256(self.disk.read("state", 0, MIB)).digest()
        c2, e2 = self.fastboot("fb-unlock", unlock, timeout=300)
        st2, data2 = pflash_read(self.flash), self.userdata()
        state2 = hashlib.sha256(self.disk.read("state", 0, MIB)).digest()
        r3 = self.run("fb-unlock", stop=r"^Starting kernel")
        self.userdata_back()
        self.check("fb-unlock", [
            (e1 is None and e2 is None, f"fastboot broke off: {e1 or e2}"),
            (a.get("flashing get_unlock_ability") == ("OKAY", "0"), f"frp clear: {a.get('flashing get_unlock_ability')}"),
            (a.get("flashing unlock", ("",))[0] == "FAIL" and "not allowed" in a["flashing unlock"][1],
             f"unlock with frp's bit clear: {a.get('flashing unlock')}"),
            (a.get("getvar:unlocked") == ("OKAY", "no") and st1 == (False, [0, 0, 0, 0]),
             f"unlocked without frp's bit: {a.get('getvar:unlocked')}, store {st1}"),
            (data1 == "marked", f"userdata {data1} after the refused unlock"),
            (b.get("flashing get_unlock_ability") == ("OKAY", "1"), f"frp set: {b.get('flashing get_unlock_ability')}"),
            (b.get("flashing unlock") == ("OKAY", ""), f"unlock: {b.get('flashing unlock')}"),
            (c2.has(r"^kario_fastboot: wiping userdata"), "no wipe"),
            (data2 == "zero", f"userdata {data2} after the unlock"),
            (b.get("getvar:unlocked") == ("OKAY", "yes") and st2 == (True, [0, 0, 0, 0]),
             f"not unlocked: {b.get('getvar:unlocked')}, store {st2}"),
            (self.disk.frp_bit() == 1 and state2 == state, "frp or the state partition changed"),
            (r3.has(r"^kario_boot: store: unlocked") and r3.has(r"^kario_boot: boot state orange"),
             "the next boot not orange"),
            (r3.has(r"^kario_boot: the bootloader is unlocked, the system cannot be trusted: booting in 10 s"),
             "no 10 s warning"),
            (r3.has(r"^kario_boot: command line:.* androidboot\.verifiedbootstate=orange( |$)"),
             "the kernel's words not orange"),
        ])

    def fb_lock(self):
        self.setup([(15, 7, 1), (14, 7, 1)], fastboot=True, unlocked=True, frp=True)
        self.mark_userdata()
        vb = slurp(self.vb["good0"][0])
        # The disk's partition: the board's size up to a whole MiB (qemu-super.py's gpt).
        size = self.disk.spans["vbmeta_b"][1]
        a, seen = {}, {}

        def act(fb):
            self.ask(fb, a, "getvar:unlocked", "unlocked")
            self.ask(fb, a, "getvar:partition-size:vbmeta_b")
            self.ask(fb, a, "erase:vbmeta_b")
            seen["erased"] = self.disk.read("vbmeta_b", 0, size)
            self.ask(fb, a, f"download:{len(vb):08x}", "download", data=vb)
            self.ask(fb, a, "flash:vbmeta_b")
            seen["flashed"] = self.disk.read("vbmeta_b", 0, len(vb))
            self.ask(fb, a, "set_active:b")
            seen["b"] = self.disk.slots()
            self.ask(fb, a, "set_active:_a")
            seen["a"] = self.disk.slots()
            self.ask(fb, a, "oem format")
            self.ask(fb, a, "flashing lock", wait=300)
            self.ask(fb, a, "getvar:unlocked", "locked")
            reboot(fb)

        c1, e1 = self.fastboot("fb-lock", act, timeout=300)
        st, data = pflash_read(self.flash), self.userdata()
        r2 = self.run("fb-lock", stop=r"^Starting kernel")
        self.userdata_back()
        self.check("fb-lock", [
            (e1 is None, f"fastboot broke off: {e1}"),
            (a.get("unlocked") == ("OKAY", "yes"), f"getvar:unlocked: {a.get('unlocked')}"),
            (a.get("getvar:partition-size:vbmeta_b") == ("OKAY", f"0x{size:016x}"),
             f"partition-size: {a.get('getvar:partition-size:vbmeta_b')}, the disk's {size:#x}"),
            (a.get("erase:vbmeta_b") == ("OKAY", "") and seen.get("erased") == bytes(size), "erase did not zero it"),
            (a.get("download") == ("OKAY", "") and a.get("flash:vbmeta_b") == ("OKAY", "") and seen.get("flashed") == vb,
             f"download and flash: {a.get('download')} {a.get('flash:vbmeta_b')}"),
            (a.get("set_active:b") == ("OKAY", "") and seen.get("b") == [(14, 7, 1, 0), (15, 6, 1, 0)],
             f"set_active:b: {a.get('set_active:b')}, misc {seen.get('b')}"),
            (a.get("set_active:_a") == ("OKAY", "") and seen.get("a") == [(15, 6, 1, 0), (14, 6, 1, 0)],
             f"set_active:_a: {a.get('set_active:_a')}, misc {seen.get('a')}"),
            (a.get("oem format", ("",))[0] == "FAIL", f"a vendor oem command unlocked: {a.get('oem format')}"),
            (a.get("flashing lock") == ("OKAY", "") and c1.has(r"^kario_fastboot: wiping userdata") and data == "zero",
             f"lock: {a.get('flashing lock')}, userdata {data}"),
            (a.get("locked") == ("OKAY", "no") and st == (False, [0, 0, 0, 0]), f"not locked: {a.get('locked')}, store {st}"),
            (r2.has(r"^kario_boot: store: locked") and r2.has(r"^kario_boot: slot a \(successful\)") and
             r2.has(r"^kario_boot: boot state green"), "the next boot not slot a, locked, green"),
        ])

    def fb_ship(self):
        self.setup([(15, 7, 1), (14, 7, 1)], shipped=False)
        r1 = self.run("fb-ship", stop=r"^Starting kernel")
        self.disk.fastboot_next()
        a = {}

        def act(fb):
            self.ask(fb, a, "getvar:kario-shipped", "before")
            self.ask(fb, a, SHIP, "ship")
            self.ask(fb, a, "getvar:kario-shipped", "after")
            self.ask(fb, a, SHIP, "again")
            self.ask(fb, a, "oem kario-unship", "unship")
            self.ask(fb, a, "getvar:unlocked", "unlocked")
            reboot(fb)

        c2, e2 = self.fastboot("fb-ship", act)
        rec = self.disk.read("misc", RECORD_AT, 16)
        r3 = self.run("fb-ship", stop=r"^Starting kernel")
        self.check("fb-ship", [
            (r1.has(r"^kario_boot: command line:.* kario\.factory=1"), "not shipped, but no kario.factory=1"),
            (e2 is None, f"fastboot broke off: {e2}"),
            (a.get("unlocked") == ("OKAY", "no"), f"not locked: {a.get('unlocked')}"),
            (a.get("before") == ("OKAY", "no"), f"shipped before: {a.get('before')}"),
            (a.get("ship") == ("OKAY", "") and a.get("after") == ("OKAY", "yes"),
             f"{SHIP}: {a.get('ship')}, then {a.get('after')}"),
            (rec == shipped_record(), f"misc's record {rec.hex()}"),
            (a.get("again") == ("OKAY", ""), f"{SHIP} again: {a.get('again')}"),
            (a.get("unship") == ("FAIL", LOCKED), f"oem kario-unship: {a.get('unship')}"),
            (r3.has(r"^kario_boot: command line:") and not r3.has(r"kario\.factory=1"),
             "kario.factory=1 after the shipped flag"),
        ])

    def fb_boot(self):
        self.setup([(15, 7, 1), (14, 7, 1)], fastboot=True, unlocked=True)
        img = bootimg(arm64_image(), ramdisk(None), "console=ttyAMA0,115200")
        a = {}

        def act(fb):
            self.ask(fb, a, f"download:{len(img):08x}", "download", data=img)
            self.ask(fb, a, "boot")

        c, err = self.fastboot("fb-boot", act, stop=r"^Starting kernel")
        self.check("fb-boot", [
            (err is None, f"fastboot broke off: {err}"),
            (a.get("download") == ("OKAY", "") and a.get("boot") == ("OKAY", ""),
             f"download and boot: {a.get('download')} {a.get('boot')}"),
            (c.has(r"^kario_fastboot: booting the downloaded image, boot state orange"), "not orange"),
            (c.has(r"^kario_fastboot: the bootloader is unlocked, the system cannot be trusted: booting in 10 s"),
             "no 10 s warning"),
            (c.has(r"^kario_boot: command line: console=ttyAMA0,115200 androidboot\.slot_suffix=_a "
                   r"androidboot\.verifiedbootstate=orange$"), "the kernel's command line lacks the words"),
            (c.how == "stopped", f"no kernel started ({c.how})"),
        ])


CASES = ("good", "boot-changed", "key-locked", "key-unlocked", "tries", "rollback", "trial",
         "fb-locked", "fb-unlock", "fb-lock", "fb-ship", "fb-boot")


def say(msg):
    print(msg, flush=True)


def main(argv):
    if argv == ["board"]:
        sys.stdout.write(sku.partitions_conf(board()))
    elif len(argv) >= 6 and argv[0] == "test":
        cases = argv[6:] or CASES
        unknown = [c for c in cases if c not in CASES]
        if unknown:
            sys.exit(f"no case {' '.join(unknown)}; the cases: {' '.join(CASES)}")
        t = Test(*argv[1:6])
        for c in cases:
            say(f"=== {c}")
            getattr(t, c.replace("-", "_"))()
        say(f"PHONE-UBOOT-RESULT: {'FAIL (' + ' '.join(t.failed) + ')' if t.failed else 'PASS'}")
        sys.exit(1 if t.failed else 0)
    else:
        sys.exit(__doc__)


if __name__ == "__main__":
    main(sys.argv[1:])
