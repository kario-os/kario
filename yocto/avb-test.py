#!/usr/bin/env python3
"""Test files/phone-avb.py (phone-avb.bbclass's vbmeta image) without
bitbake, with the vendored avbtool (recipes-devtools/avbtool) and the
development AVB key yocto/ota-keys.sh makes.

A slot image is made as phone-verity makes one: the data, then its
dm-verity hash tree (veritysetup format 1, salted SHA-256, 4 KiB blocks,
the top level first), and its verity descriptor beside it; a boot image is
any bytes. The vbmeta image must pass avbtool verify_image against both,
carry the release's rollback index and the verity descriptor's root hash,
signed with the AVB key; a slot whose tree was changed, a descriptor of
another build or with another salt, and a missing key must fail the build.

    avb-test.py
"""
import hashlib
import os
import re
import shutil
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
SCRIPT = os.path.join(HERE, "meta-phone", "files", "phone-avb.py")
AVBTOOL = os.path.join(HERE, "meta-phone", "recipes-devtools", "avbtool", "files", "avbtool.py")
BLOCK = 4096
HASHES = BLOCK // 32


def tree(data, salt):
    """The hash tree after the data and the root hash."""
    level = [hashlib.sha256(salt + data[i:i + BLOCK]).digest() for i in range(0, len(data), BLOCK)]
    out = []
    while True:
        blocks = [b"".join(level[i:i + HASHES]).ljust(BLOCK, b"\0") for i in range(0, len(level), HASHES)]
        out.insert(0, b"".join(blocks))
        if len(blocks) == 1:
            return b"".join(out), hashlib.sha256(salt + blocks[0]).digest()
        level = [hashlib.sha256(salt + b).digest() for b in blocks]


class Vbmeta(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.keys = tempfile.mkdtemp()
        subprocess.run(["sh", os.path.join(HERE, "ota-keys.sh"), cls.keys], check=True, stdout=subprocess.DEVNULL)

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.keys)

    def setUp(self):
        self.dir = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.dir)
        self.slot = self.at("phone-image.ext4.verity")
        # Past one level of the tree: 300 blocks, some of them empty.
        data = os.urandom(200 * BLOCK) + bytes(100 * BLOCK)
        self.salt = os.urandom(32)
        t, self.root = tree(data, self.salt)
        with open(self.slot, "wb") as f:
            f.write(data + t)
        self.desc(self.salt, self.root)
        self.boot = self.at("phone-image.abboot")
        with open(self.boot, "wb") as f:
            f.write(os.urandom(3 * BLOCK + 123))

    def at(self, name):
        return os.path.join(self.dir, name)

    def desc(self, salt, root):
        with open(self.slot + ".desc", "w") as f:
            f.write(f"data_blocks=300\nhash_offset={300 * BLOCK}\nsalt={salt.hex()}\nroot_hash={root.hex()}\n")

    def vbmeta(self, *extra, key=None, index=7002):
        return subprocess.run([sys.executable, SCRIPT, "vbmeta", "--avbtool", AVBTOOL, "--key", key or os.path.join(self.keys, "avb.key.pem"),
                               "--rollback-index", str(index), "--slot", self.slot, "--work", self.at("work"),
                               "--out", self.at("phone-image.vbmeta"), *extra], capture_output=True, text=True)

    def avbtool(self, *args):
        return subprocess.run([sys.executable, AVBTOOL, *args], capture_output=True, text=True)

    def test_vbmeta(self):
        r = self.vbmeta("--boot", self.boot)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertFalse(os.path.exists(self.at("work")))
        info = self.avbtool("info_image", "--image", self.at("phone-image.vbmeta")).stdout
        self.assertIn("Algorithm:                SHA256_RSA4096", info)
        self.assertIn("Rollback Index:           7002", info)
        self.assertRegex(info, rf"Partition Name:\s+rootfs\n\s+Salt:\s+{self.salt.hex()}\n\s+Root Digest:\s+{self.root.hex()}")
        self.assertRegex(info, r"Hash descriptor:\n\s+Image Size:\s+12411 bytes\n\s+Hash Algorithm:\s+sha256\n\s+Partition Name:\s+boot")
        self.assertEqual(os.path.getsize(self.at("phone-image.vbmeta")) % BLOCK, 0)
        # avbtool verify_image, as a bootloader would: the images beside the
        # vbmeta, the key's public half.
        check = self.at("check")
        os.makedirs(check)
        shutil.copy(self.at("phone-image.vbmeta"), os.path.join(check, "vbmeta.img"))
        shutil.copy(self.slot, os.path.join(check, "rootfs.img"))
        shutil.copy(self.boot, os.path.join(check, "boot.img"))
        r = self.avbtool("verify_image", "--image", os.path.join(check, "vbmeta.img"), "--key", os.path.join(self.keys, "avb.pub.pem"))
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn("rootfs: Successfully verified sha256 hashtree", r.stdout)
        self.assertIn("boot: Successfully verified sha256 hash", r.stdout)
        with open(os.path.join(check, "boot.img"), "r+b") as f:
            f.seek(100)
            f.write(b"X")
        r = self.avbtool("verify_image", "--image", os.path.join(check, "vbmeta.img"), "--key", os.path.join(self.keys, "avb.pub.pem"))
        self.assertNotEqual(r.returncode, 0)

    def test_the_board_root_name_and_no_boot_image(self):
        r = self.vbmeta("--root-name", "system")
        self.assertEqual(r.returncode, 0, r.stderr)
        info = self.avbtool("info_image", "--image", self.at("phone-image.vbmeta")).stdout
        self.assertIn("Partition Name:        system", info)
        self.assertNotIn("Hash descriptor:", info)

    def test_a_changed_tree_fails_the_build(self):
        with open(self.slot, "r+b") as f:
            f.seek(300 * BLOCK + 10)
            f.write(b"\xff")
        r = self.vbmeta()
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("hashtree of", r.stderr)

    def test_a_descriptor_of_another_build_fails_the_build(self):
        self.desc(self.salt, hashlib.sha256(b"another build").digest())
        r = self.vbmeta()
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("is not the verity descriptor's", r.stderr)
        self.desc(os.urandom(32), self.root)
        r = self.vbmeta()
        self.assertNotEqual(r.returncode, 0)

    def test_no_key(self):
        r = self.vbmeta(key=self.at("none.pem"))
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("yocto/ota-keys.sh makes the development one", r.stderr)

    def test_rollback_index(self):
        def index(v):
            r = subprocess.run([sys.executable, SCRIPT, "rollback-index", v], capture_output=True, text=True)
            return int(r.stdout) if r.returncode == 0 else None

        self.assertEqual(index(""), 0)
        self.assertEqual(index("0.7.2"), 7002)
        self.assertEqual(index("0.10.0"), 10000)
        self.assertEqual(index("1"), 1000000)
        self.assertEqual(index("1.2.3-rc1"), index("1.2.3"))
        self.assertEqual(index("1.2.3.4"), 1002003)
        self.assertLess(index("0.9.999"), index("0.10"))
        for bad in ("0.6 (prototype)", "v1.2", "1.1000.0", "1..2"):
            self.assertIsNone(index(bad), bad)
        self.assertTrue(re.fullmatch(r"\d+", str(index("999.999.999"))))


if __name__ == "__main__":
    unittest.main()
