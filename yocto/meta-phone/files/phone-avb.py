#!/usr/bin/env python3
"""The slots' vbmeta image (Android Verified Boot 2.0, 43-phone-partitions.md
§7.1), for phone-avb.bbclass.

avbtool makes the root slot's hashtree descriptor from a copy of the slot's
data, with the salt of its verity descriptor (phone-verity.bbclass), and
the boot image's hash descriptor from a copy with a hash footer; the
vbmeta image includes both and is signed with Kario's AVB key. avbtool
verify_image then checks the image against the slot image itself (the
data and veritysetup's tree) and the boot image, and the root digest must
be the verity descriptor's root hash: phone-initramfs takes a slot only
when the two agree.

    phone-avb.py rollback-index VERSION
    phone-avb.py vbmeta --avbtool AVBTOOL --key avb.key.pem --rollback-index N \\
        --slot IMAGE.ext4.verity [--root-name rootfs] [--boot IMAGE.abboot [--boot-name boot]] \\
        --work DIR --out IMAGE.vbmeta
"""
import argparse
import os
import re
import shutil
import subprocess
import sys

BLOCK = 4096
# A release's version (make release, PHONE_VERSION; shell/update.go's
# releaseVersion): dot-separated numbers, maybe a pre-release after "-".
RELEASE = re.compile(r"^(\d+)((?:\.\d+)*)(-[0-9A-Za-z.]+)?$")


class Fail(Exception):
    pass


def rollback_index(version):
    """A release's rollback index: major·10⁶ + minor·10³ + patch (each below
    1000), so every release's is above the one before; a pre-release has
    its release's, and further numbers do not count. A development build
    (no version) has 0, which every stored minimum of a development phone
    is."""
    if not version:
        return 0
    m = RELEASE.match(version)
    if not m:
        raise Fail(f"{version!r} is not a release's version (1.2.3, 1.2.3-rc1)")
    parts = [int(m.group(1))] + [int(p) for p in m.group(2).split(".")[1:]]
    parts = (parts + [0, 0])[:3]
    if any(p > 999 for p in parts):
        raise Fail(f"{version}: a number above 999 has no rollback index")
    return parts[0] * 1000000 + parts[1] * 1000 + parts[2]


def descriptor(path):
    """The slot's verity descriptor (phone-verity.bbclass)."""
    want = {"data_blocks": r"[0-9]{1,12}", "hash_offset": r"[0-9]{1,15}", "salt": r"[0-9a-f]{2,128}",
            "root_hash": r"[0-9a-f]{64}"}
    d = {}
    with open(path) as f:
        for line in f:
            k, _, v = line.rstrip("\n").partition("=")
            if k in want and re.fullmatch(want[k], v):
                d[k] = v
    if set(d) != set(want):
        raise Fail(f"{path}: not a verity descriptor")
    if int(d["hash_offset"]) != int(d["data_blocks"]) * BLOCK:
        raise Fail(f"{path}: the hash tree is not right after the data")
    return d


def run(cmd):
    r = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    if r.returncode != 0:
        raise Fail(f"{' '.join(cmd)}:\n{r.stdout}")
    return r.stdout


def hashtree_info(info, name):
    """The hashtree descriptor of the partition name in avbtool info_image's
    output."""
    for block in info.split("Hashtree descriptor:")[1:]:
        fields = {k: re.sub(r" bytes$", "", v) for k, v in
                  re.findall(r"^\s+([A-Za-z -]+?):\s+(.*?)\s*$", block.split("descriptor:")[0], re.M)}
        if fields.get("Partition Name") == name:
            return fields
    raise Fail(f"the vbmeta image has no hashtree descriptor for {name}")


def vbmeta(a):
    avbtool = [sys.executable, shutil.which(a.avbtool) or a.avbtool]
    desc = descriptor(a.slot + ".desc")
    shutil.rmtree(a.work, ignore_errors=True)
    os.makedirs(os.path.join(a.work, "check"))
    # The slot's data alone: avbtool appends its own tree to the copy.
    data = os.path.join(a.work, "root.img")
    run(["cp", "--sparse=always", "--reflink=auto", a.slot, data])
    os.truncate(data, int(desc["hash_offset"]))
    root_vbmeta = os.path.join(a.work, "root.vbmeta")
    run(avbtool + ["add_hashtree_footer", "--image", data, "--partition_name", a.root_name, "--hash_algorithm", "sha256",
                   "--block_size", str(BLOCK), "--salt", desc["salt"], "--do_not_generate_fec",
                   "--do_not_append_vbmeta_image", "--output_vbmeta_image", root_vbmeta])
    os.remove(data)
    include = []
    if a.boot:
        boot = os.path.join(a.work, "boot.img")
        shutil.copyfile(a.boot, boot)
        run(avbtool + ["add_hash_footer", "--image", boot, "--partition_name", a.boot_name, "--hash_algorithm", "sha256",
                       "--dynamic_partition_size"])
        include += ["--include_descriptors_from_image", boot]
    include += ["--include_descriptors_from_image", root_vbmeta]
    run(avbtool + ["make_vbmeta_image", "--output", a.out, "--key", a.key, "--algorithm", "SHA256_RSA4096",
                   "--rollback_index", str(a.rollback_index), "--padding_size", str(BLOCK)] + include)
    # verify_image finds each partition's image beside the vbmeta image.
    check = os.path.join(a.work, "check")
    os.symlink(os.path.abspath(a.out), os.path.join(check, "vbmeta.img"))
    os.symlink(os.path.abspath(a.slot), os.path.join(check, a.root_name + ".img"))
    if a.boot:
        os.symlink(os.path.abspath(a.boot), os.path.join(check, a.boot_name + ".img"))
    run(avbtool + ["verify_image", "--image", os.path.join(check, "vbmeta.img"), "--key", a.key])
    tree = hashtree_info(run(avbtool + ["info_image", "--image", a.out]), a.root_name)
    if (tree.get("Root Digest"), tree.get("Salt")) != (desc["root_hash"], desc["salt"]):
        raise Fail(f"the vbmeta image's root digest {tree.get('Root Digest')} is not the verity descriptor's {desc['root_hash']}")
    if tree.get("Image Size") != desc["hash_offset"] or tree.get("Tree Offset") != desc["hash_offset"]:
        raise Fail("the vbmeta image's hashtree descriptor has another layout than the verity descriptor")
    shutil.rmtree(a.work)


def main():
    p = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    sub = p.add_subparsers(dest="cmd", required=True)
    r = sub.add_parser("rollback-index")
    r.add_argument("version")
    v = sub.add_parser("vbmeta")
    v.add_argument("--avbtool", default="avbtool")
    v.add_argument("--key", required=True)
    v.add_argument("--rollback-index", type=int, required=True)
    v.add_argument("--slot", required=True, help="the slot image (ext4.verity), its verity descriptor beside it (.desc)")
    v.add_argument("--root-name", default="rootfs", help="the root pair's partition name without its slot suffix")
    v.add_argument("--boot", help="the boot image, where the slot has one")
    v.add_argument("--boot-name", default="boot")
    v.add_argument("--work", required=True)
    v.add_argument("--out", required=True)
    a = p.parse_args()
    try:
        if a.cmd == "rollback-index":
            print(rollback_index(a.version))
        else:
            if not os.path.exists(a.key):
                raise Fail(f"no AVB key {a.key} (yocto/ota-keys.sh makes the development one)")
            vbmeta(a)
    except Fail as e:
        print(f"phone-avb: {e}", file=sys.stderr)
        sys.exit(1)


if __name__ == "__main__":
    main()
