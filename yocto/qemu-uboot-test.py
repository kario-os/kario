#!/usr/bin/env python3
"""Host tests of qemu-uboot.py, the driver of make yocto-uboot-test: its
board passes tools/sku.py's checks; the store and misc records it writes
for U-Boot are byte for byte the ones of Kario's bootloader rules
(boot/policy, compiled here); AOSP's bootloader_control, the version 0
boot image and the cpio before phone-initramfs are laid out as their
readers take them; a boot run ends when its console matches, when QEMU
exits, and when its time is up; the fastboot client speaks U-Boot's UDP
fastboot (a stand-in answering as net/fastboot_udp.c does, answers lost
on the way), and the driver's fastboot words are the rules' and the
U-Boot configuration's."""
import importlib.util
import os
import re
import shutil
import socket
import struct
import subprocess
import sys
import tempfile
import threading
import time
import unittest
import zlib

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(HERE)
spec = importlib.util.spec_from_file_location("qemu_uboot", os.path.join(HERE, "qemu-uboot.py"))
q = importlib.util.module_from_spec(spec)
spec.loader.exec_module(q)

HELPER = r"""
#include "kario_bootpolicy.h"
#include <stdio.h>
#include <string.h>
int main(int argc, char **argv)
{
	struct kbp_store s = {1, {3, 0x0102030405060708ull, 0, 0xffffffffffffffffull}}, t;
	uint8_t b[KBP_STORE_SIZE], r[KBP_RECORD_SIZE], in[KBP_STORE_SIZE];
	size_t i;
	kbp_store_write(b, sizeof b, &s);
	kbp_record_ship(r, sizeof r);
	for (i = 0; i < sizeof b; i++)
		printf("%02x", b[i]);
	printf("\n");
	for (i = 0; i < sizeof r; i++)
		printf("%02x", r[i]);
	printf("\n");
	for (i = 0; argc > 1 && i < sizeof in; i++)
		sscanf(argv[1] + 2 * i, "%2hhx", &in[i]);
	if (argc > 1) {
		int whole = kbp_store_read(in, sizeof in, &t);
		printf("%d %d %llu %llu\n", whole, t.unlocked, (unsigned long long)t.rollback[0],
		       (unsigned long long)t.rollback[3]);
	}
	return 0;
}
"""


def compiler():
    for cc in (os.environ.get("CC14"), os.environ.get("CC"), "cc", "gcc"):
        if cc and shutil.which(cc.split()[0]):
            return cc.split()
    return None


class Records(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = tempfile.mkdtemp()
        cc = compiler()
        cls.helper = None
        if not cc:
            return
        src = os.path.join(cls.tmp, "helper.c")
        with open(src, "w") as f:
            f.write(HELPER)
        exe = os.path.join(cls.tmp, "helper")
        policy = os.path.join(ROOT, "boot", "policy")
        subprocess.run(cc + ["-std=c99", "-I", policy, "-o", exe, src, os.path.join(policy, "kario_bootpolicy.c")],
                       check=True)
        cls.helper = exe

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp)

    def c(self, *args):
        if not self.helper:
            self.skipTest("no C compiler")
        return subprocess.run([self.helper, *args], check=True, capture_output=True, text=True).stdout.split("\n")

    def test_store_is_the_rules_record(self):
        out = self.c()
        py = q.store(True, [3, 0x0102030405060708, 0, 0xffffffffffffffff])
        self.assertEqual(len(py), q.STORE_SIZE)
        self.assertEqual(py.hex(), out[0])
        self.assertEqual(q.store_read(py), (True, [3, 0x0102030405060708, 0, 0xffffffffffffffff]))

    def test_the_rules_read_the_store_written_here(self):
        self.assertEqual(self.c(q.store(False, [5]).hex())[2], "1 0 5 0")
        bad = bytearray(q.store(True, [5]))
        bad[8] ^= 1
        self.assertEqual(self.c(bytes(bad).hex())[2], "0 0 0 0")
        self.assertIsNone(q.store_read(bytes(bad)))

    def test_misc_record_is_the_rules_shipped_record(self):
        self.assertEqual(q.shipped_record().hex(), self.c()[1])

    def test_pflash(self):
        path = os.path.join(self.tmp, "pflash.img")
        q.pflash(path, q.store(False, [7]))
        self.assertEqual(os.path.getsize(path), 64 << 20)
        self.assertEqual(q.pflash_read(path), (False, [7, 0, 0, 0]))
        with open(path, "rb") as f:
            self.assertEqual(f.read(16), b"\xff" * 16)
        # U-Boot's CONFIG_CMD_KARIO_BOOT_STORE_ADDR, in QEMU virt's second flash at 0x04000000.
        with open(os.path.join(HERE, "meta-phone", "recipes-bsp", "u-boot", "files",
                               "0001-cmd-kario_boot-Kario-s-verified-A-B-boot.patch")) as f:
            self.assertIn(f"default {0x04000000 + q.STORE_AT:#010x}", f.read())


class Misc(unittest.TestCase):
    def test_bootloader_control(self):
        b = q.abc([(15, 7, 1), (14, 2, 0)])
        self.assertEqual(len(b), 32)
        self.assertEqual(b[:4], b"_a\0\0")
        self.assertEqual(struct.unpack_from("<IB", b, 4), (0x42414342, 1))
        self.assertEqual(b[9] & 7, 2)
        # slot_metadata's bit fields, the first in the lowest bits: priority 4, tries 3, successful 1.
        self.assertEqual(b[12:16], bytes([0xff, 0, 0x2e, 0]))
        self.assertEqual(struct.unpack_from("<I", b, 28)[0], zlib.crc32(b[:28]))
        self.assertEqual(q.abc_read(b), [(15, 7, 1, 0), (14, 2, 0, 0)])
        for at in (5, 12, 28):
            bad = bytearray(b)
            bad[at] ^= 1
            self.assertIsNone(q.abc_read(bytes(bad)))

    def test_disk_misc(self):
        with tempfile.TemporaryDirectory() as t:
            path = os.path.join(t, "disk")
            with open(path, "wb") as f:
                f.truncate(4 << 20)
            d = q.Disk(path, {"misc": (1 << 20, 1 << 20)})
            d.misc([(15, 7, 1), (14, 7, 1)])
            self.assertEqual(d.slots(), [(15, 7, 1, 0), (14, 7, 1, 0)])
            self.assertEqual(d.read("misc", q.RECORD_AT, 16), q.shipped_record())
            self.assertEqual(d.read("misc", 0, 32), bytes(32))


class Images(unittest.TestCase):
    def test_boot_image(self):
        kernel, rd = b"K" * 5000, b"R" * 100
        cmd = "x" * 600
        img = q.bootimg(kernel, rd, cmd)
        magic, ksize, _, rsize, _, ssize, _, _, page, version = struct.unpack_from("<8s9I", img)
        self.assertEqual((magic, ksize, rsize, ssize, page, version), (b"ANDROID!", 5000, 100, 0, 4096, 0))
        self.assertEqual(img[64:576], b"x" * 512)
        self.assertEqual(img[608:608 + 88], b"x" * 88)
        self.assertEqual(img[608 + 88], 0)
        self.assertEqual(img[4096:4096 + 5000], kernel)
        self.assertEqual(img[3 * 4096:3 * 4096 + 100], rd)
        self.assertEqual(len(img), 4 * 4096)
        with self.assertRaises(SystemExit):
            q.bootimg(kernel, rd, "y" * 1536)

    def test_ramdisk(self):
        head = q.ramdisk(None)
        self.assertTrue(head.startswith(b"070701"))
        self.assertIn(b"etc/phone/partitions.conf", head)
        self.assertIn(b"slots=state\n", head)
        self.assertNotIn(b"init", head.replace(b"initramfs", b""))
        with tempfile.NamedTemporaryFile() as f:
            f.write(b"\x1f\x8bINITRAMFS")
            f.flush()
            self.assertEqual(q.ramdisk(f.name), head + b"\x1f\x8bINITRAMFS")

    def test_board(self):
        conf = q.sku.partitions_conf(q.board())
        for line in ("slots=state", "root=system", "data=userdata", "state=state", "super=super", "avb=bootloader",
                     "vbmeta=vbmeta"):
            self.assertIn(line + "\n", conf)
        names = [n for n, _, _, _ in q.sku.plan(q.board())]
        for n in ("boot_a", "boot_b", "vbmeta_a", "vbmeta_b", "misc", "frp", "super", "system_a", "system_b", "state",
                  "userdata"):
            self.assertIn(n, names)


class Runs(unittest.TestCase):
    def fake(self, body):
        return [sys.executable, "-c", "import sys, time\n" + body]

    def test_stops_on_the_line(self):
        with tempfile.TemporaryDirectory() as t:
            r = q.Run(self.fake("print('a\\r'); print('kario_boot: slot a: verified', flush=True); time.sleep(60)"),
                      os.path.join(t, "log"), stop=r"^kario_boot: slot a: verified$", timeout=30)
            self.assertEqual(r.how, "stopped")
            self.assertLess(r.secs, 20)
            self.assertTrue(r.has(r"^a$"))
            with open(os.path.join(t, "log"), "rb") as f:
                self.assertIn(b"verified", f.read())

    def test_exits(self):
        with tempfile.TemporaryDirectory() as t:
            r = q.Run(self.fake("print('\\x1b[0mStarting kernel ...')"), os.path.join(t, "log"), stop=r"^never", timeout=30)
            self.assertEqual(r.how, "exited")
            self.assertTrue(r.has(r"^Starting kernel"))

    def test_times_out(self):
        with tempfile.TemporaryDirectory() as t:
            r = q.Run(self.fake("print('x', flush=True); time.sleep(60)"), os.path.join(t, "log"), timeout=1)
            self.assertEqual(r.how, "timeout")
            self.assertLess(r.secs, 20)

    def test_console_waits_then_stops(self):
        with tempfile.TemporaryDirectory() as t:
            c = q.Console(self.fake("print('a', flush=True); time.sleep(1); print('\\x1b[0mkario_fastboot: listening at x', "
                                    "flush=True); time.sleep(1); print('Starting kernel ...', flush=True); time.sleep(60)"),
                          os.path.join(t, "log"))
            self.assertIsNone(c.wait(r"^never", 0.5))
            self.assertTrue(c.wait(r"^kario_fastboot: listening", 20))
            c.end(stop=r"^Starting kernel", timeout=20)
            self.assertEqual(c.how, "stopped")
            self.assertLess(c.secs, 30)
            with open(os.path.join(t, "log"), "rb") as f:
                self.assertIn(b"Starting kernel", f.read())

    def test_console_exits_and_times_out(self):
        with tempfile.TemporaryDirectory() as t:
            c = q.Console(self.fake("print('x')"), os.path.join(t, "log"))
            self.assertIsNone(c.wait(r"^never", 20))
            self.assertEqual(c.end(timeout=20).how, "exited")
            c = q.Console(self.fake("time.sleep(60)"), os.path.join(t, "log2"))
            self.assertEqual(c.end(timeout=1).how, "timeout")


class FakeUBoot:
    """U-Boot's net/fastboot_udp.c as the client sees it: its sequence
    numbers from 1, a command's packet answered empty and the command
    handled at the next packet, a download's data answered empty and its
    end with OKAY, its last answer sent again for a packet carrying the
    number before. The first answer to a packet number in drop is lost."""

    def __init__(self, handle, drop=()):
        self.sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        self.sock.bind(("127.0.0.1", 0))
        self.port = self.sock.getsockname()[1]
        self.handle = handle
        self.drop = set(drop)
        self.seq, self.last, self.pending, self.size, self.data = 1, b"", None, 0, b""
        self.handled = []
        threading.Thread(target=self.serve, daemon=True).start()

    def serve(self):
        try:
            self.loop()
        except OSError:
            pass

    def loop(self):
        while True:
            pkt, addr = self.sock.recvfrom(2048)
            kind, _, seq = struct.unpack(">BBH", pkt[:4])
            data = pkt[4:]
            if kind == q.Fastboot.QUERY:
                self.sock.sendto(pkt[:4] + struct.pack(">H", self.seq), addr)
                continue
            if seq == self.seq - 1:
                self.sock.sendto(self.last, addr)
                continue
            if seq != self.seq:
                continue
            if kind == q.Fastboot.INIT:
                ans = struct.pack(">HH", 1, 1024)
            elif self.size:
                if data:
                    self.data += data
                    ans = b""
                else:
                    ans, self.size = b"OKAY", 0
            elif self.pending is None:
                self.pending, ans = data.decode(), b""
            else:
                ans = self.handle(self.pending).encode()
                self.handled.append(self.pending)
                self.pending = None
                if ans.startswith(b"DATA"):
                    self.size, self.data = int(ans[4:], 16), b""
            self.last = pkt[:4] + ans
            self.seq += 1
            if seq in self.drop:
                self.drop.discard(seq)
                continue
            self.sock.sendto(self.last, addr)

    def close(self):
        self.sock.close()


class FastbootUdp(unittest.TestCase):
    def answers(self, cmd):
        return {"getvar:unlocked": "OKAYno", "flashing unlock": "FAILunlocking is not allowed"}.get(
            cmd, "DATA%s" % cmd[9:] if cmd.startswith("download:") else "FAILunknown")

    def test_commands(self):
        dev = FakeUBoot(self.answers)
        fb = q.Fastboot(dev.port, wait=5, resend=0.2)
        try:
            self.assertEqual(fb.chunk, 1020)
            self.assertEqual(fb.command("getvar:unlocked"), ("OKAY", "no"))
            self.assertEqual(fb.command("flashing unlock"), ("FAIL", "unlocking is not allowed"))
            data = bytes(range(256)) * 12
            self.assertEqual(fb.download(data), ("OKAY", ""))
            self.assertEqual(dev.data, data)
            self.assertEqual(fb.command("getvar:unlocked"), ("OKAY", "no"))
            self.assertEqual(dev.handled, ["getvar:unlocked", "flashing unlock", "download:00000c00", "getvar:unlocked"])
        finally:
            fb.close()
            dev.close()

    def test_lost_answers_are_asked_again(self):
        # 1 is the init; 2 and 3 a command's packet and the one reading its answer.
        dev = FakeUBoot(self.answers, drop={2, 3})
        fb = q.Fastboot(dev.port, wait=5, resend=0.2)
        try:
            self.assertEqual(fb.command("getvar:unlocked"), ("OKAY", "no"))
            self.assertEqual(fb.command("flashing unlock"), ("FAIL", "unlocking is not allowed"))
            self.assertEqual(dev.handled, ["getvar:unlocked", "flashing unlock"])
        finally:
            fb.close()
            dev.close()

    def test_no_device(self):
        start = time.monotonic()
        with self.assertRaises(q.FastbootError):
            q.Fastboot(q.free_udp_port(), wait=1, resend=0.2)
        self.assertLess(time.monotonic() - start, 10)

    def test_reboot_without_answer(self):
        dev = FakeUBoot(lambda cmd: "OKAY")
        fb = q.Fastboot(dev.port, wait=5, resend=0.2)
        dev.close()
        try:
            self.assertIsNone(q.reboot(fb))
        finally:
            fb.close()


class FastbootBoot(unittest.TestCase):
    """Test.fastboot against a stand-in QEMU (its console) and U-Boot (its
    UDP fastboot)."""

    def test_talks_then_the_reboot_ends_it(self):
        with tempfile.TemporaryDirectory() as tmp:
            reset = os.path.join(tmp, "reset")

            def handle(cmd):
                if cmd == "reboot":
                    open(reset, "w").close()
                return {"getvar:unlocked": "OKAYno"}.get(cmd, "OKAY")

            dev = FakeUBoot(handle)
            t = object.__new__(q.Test)
            t.work, t.port, t.runs = tmp, dev.port, 0
            t.qemu = [sys.executable, "-c", "import os, time\n"
                      "print('kario_fastboot: listening at 10.0.2.15, UDP port 5554', flush=True)\n"
                      f"while not os.path.exists({reset!r}):\n    time.sleep(0.1)\n"
                      "print('resetting ...')"]
            a = {}
            try:
                c, err = t.fastboot("x", lambda fb: (t.ask(fb, a, "getvar:unlocked"), q.reboot(fb)))
            finally:
                dev.close()
            self.assertIsNone(err)
            self.assertEqual(c.how, "exited")
            self.assertEqual(a, {"getvar:unlocked": ("OKAY", "no")})
            self.assertTrue(c.has(r"^resetting"))

    def test_a_boot_without_fastboot_ends_soon(self):
        with tempfile.TemporaryDirectory() as tmp:
            t = object.__new__(q.Test)
            t.work, t.port, t.runs = tmp, q.free_udp_port(), 0
            t.qemu = [sys.executable, "-c", "import time\nprint('kario_boot: slot a (successful)', flush=True)\n"
                      "time.sleep(60)"]
            start = time.monotonic()
            c, err = t.fastboot("y", lambda fb: self.fail("no fastboot to talk to"))
            self.assertEqual(err, "U-Boot did not listen for fastboot")
            self.assertLess(time.monotonic() - start, 40)


class FastbootDisk(unittest.TestCase):
    def test_misc_frp_marks(self):
        with tempfile.TemporaryDirectory() as t:
            path = os.path.join(t, "disk")
            with open(path, "wb") as f:
                f.truncate(8 << 20)
            d = q.Disk(path, {"misc": (1 << 20, 1 << 20), "frp": (2 << 20, 1 << 20), "userdata": (4 << 20, 4 << 20)})
            d.misc([(15, 7, 1), (14, 7, 1)], q.BOOTLOADER, shipped=False)
            self.assertEqual(d.command(), b"bootonce-bootloader")
            self.assertEqual(d.read("misc", q.RECORD_AT, 16), bytes(16))
            self.assertEqual(d.slots(), [(15, 7, 1, 0), (14, 7, 1, 0)])
            d.misc([(15, 7, 1), (14, 7, 1)])
            self.assertEqual(d.command(), b"")
            d.fastboot_next()
            self.assertEqual(d.command(), q.BOOTLOADER)
            self.assertEqual(d.read("misc", q.RECORD_AT, 16), q.shipped_record())
            d.frp(True)
            self.assertEqual(d.frp_bit(), 1)
            self.assertEqual(d.read("frp", 0, (1 << 20) - 1), bytes((1 << 20) - 1))
            d.frp(False)
            self.assertEqual(d.frp_bit(), 0)
            self.assertEqual(d.marks(), (0, 2 << 20, (4 << 20) - 4096))

    def test_arm64_image(self):
        img = q.arm64_image()
        self.assertEqual(len(img), 64 * 1024)
        self.assertEqual(img[56:60], b"ARM\x64")
        self.assertEqual(struct.unpack_from("<QQQ", img, 8), (0, 64 * 1024, 8))


class FastbootWords(unittest.TestCase):
    """The words the driver waits for are the ones the C sources write."""

    def src(self, *path):
        with open(os.path.join(ROOT, *path)) as f:
            return f.read()

    def test_rules(self):
        self.assertIn(f'#define KBP_SHIP_COMMAND "{q.SHIP}"', self.src("boot", "policy", "kario_bootpolicy.h"))
        self.assertIn(f'refuse(why, "{q.LOCKED}")', self.src("boot", "policy", "kario_bootpolicy.c"))

    def test_uboot(self):
        files = os.path.join(HERE, "meta-phone", "recipes-bsp", "u-boot", "files")
        cfg = self.src(files, "kario-boot.cfg").splitlines()
        for opt in ("CONFIG_UDP_FUNCTION_FASTBOOT=y", "CONFIG_CMD_DHCP=y", "CONFIG_CMD_KARIO_FASTBOOT=y",
                    "# CONFIG_FASTBOOT_UUU_SUPPORT is not set", "# CONFIG_FASTBOOT_OEM_RUN is not set"):
            self.assertIn(opt, cfg)
        self.assertFalse([ln for ln in cfg if ln.startswith("CONFIG_UDP_FUNCTION_FASTBOOT_PORT=")],
                         "the driver forwards U-Boot's default port")
        c = self.src(files, "kario_fastboot.c")
        self.assertIn(f'bootloader_cmd[] = "{q.BOOTLOADER.decode()}"', c)
        self.assertIn('"kario_fastboot: listening at %s', c)
        self.assertIn('"kario_fastboot: wiping %s', c)
        self.assertIn("config CMD_KARIO_FASTBOOT", self.src(files, "0002-fastboot-a-board-s-own-commands-and-rules.patch"))
        bbappend = self.src(HERE, "meta-phone", "recipes-bsp", "u-boot", "u-boot_%.bbappend")
        for name in ("0002-fastboot-a-board-s-own-commands-and-rules.patch", "kario_fastboot.c", "kario_boot.h",
                     "permissive_test.c"):
            self.assertIn(f"file://{name}", bbappend)
        self.assertTrue(re.search(r"PHONE_UBOOT_POLICY_STUB = \"1\"", self.src(HERE, "kas", "uboot-qemu-stub.yml")))


if __name__ == "__main__":
    unittest.main()
