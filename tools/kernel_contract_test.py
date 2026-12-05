"""Tests of tools/kernel-contract.py on the sample configurations in
tools/testdata/kernel-contract/: a mainline kernel as Kario configures it,
an Android common kernel 5.10 as a vendor's layer would build it (no
Landlock), and a 4.14 vendor kernel below the floor.

    python3 -m unittest tools/kernel_contract_test.py
"""
import contextlib
import importlib.util
import io
import os
import re
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(HERE)
DATA = os.path.join(HERE, "testdata", "kernel-contract")
_spec = importlib.util.spec_from_file_location("kernel_contract", os.path.join(HERE, "kernel-contract.py"))
kc = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(kc)


def sample(name):
    with open(os.path.join(DATA, name + ".config"), encoding="utf-8") as f:
        return f.read()


def without(text, *opts):
    """text with the options named gone (as "is not set")."""
    out = []
    for line in text.splitlines():
        m = re.match(r"^(CONFIG_\w+)=", line)
        out.append(f"# {m.group(1)} is not set" if m and m.group(1)[7:] in opts else line)
    return "\n".join(out) + "\n"


def setting(text, opt, value):
    lines = [line for line in text.splitlines() if not re.match(rf"^(# )?CONFIG_{opt}[= ]", line)]
    return "\n".join(lines + [f"CONFIG_{opt}={value}"]) + "\n"


def at(text, version):
    return re.sub(r"^# Linux/arm64 \S+ Kernel Configuration$", f"# Linux/arm64 {version} Kernel Configuration",
                  text, count=1, flags=re.M)


def check(text, tier=1):
    return kc.check(kc.Config(text), tier)


def names(lines):
    """The warnings' or errors' kind and name: "missing landlock", or the
    required part ("systemd")."""
    out = []
    for line in lines:
        head = line.split(":", 1)[0]
        out.append(head)
    return out


class Samples(unittest.TestCase):
    def test_a_mainline_kernel_holds_on_tier_1_with_nothing_lost(self):
        self.assertEqual(check(sample("mainline")), ([], []))
        self.assertEqual(check(sample("mainline"), tier=2), ([], []))

    def test_gki_5_10_holds_on_tier_2_and_says_what_kario_loses(self):
        errors, warnings = check(sample("gki-5.10"), tier=2)
        self.assertEqual(errors, [])
        self.assertEqual(names(warnings), ["missing landlock", "missing cgroup-pids", "fallback cgroup-kill",
                                           "missing traffic", "missing hotspot", "missing debugfs",
                                           "missing rescue-screen"])
        self.assertIn("missing landlock: Linux 5.10.198 < 5.13; CONFIG_SECURITY_LANDLOCK is not set: files are "
                      "guarded by the apps' uids alone", warnings)
        self.assertTrue(any("neither is the VPN's kill switch" in w for w in warnings), warnings)

    def test_gki_5_10_is_not_tier_1(self):
        errors, warnings = check(sample("gki-5.10"), tier=1)
        self.assertEqual(names(errors), ["missing landlock", "missing cgroup-pids", "missing rescue-screen"])
        self.assertTrue(all(e.endswith("(required on tier 1)") for e in errors), errors)
        self.assertEqual(names(warnings), ["fallback cgroup-kill", "missing traffic", "missing hotspot",
                                           "missing debugfs"])

    def test_gki_defconfig_lacks_what_systemd_and_the_sandbox_need(self):
        # android12-5.10 to android16-6.12's gki_defconfig turn these off;
        # no fragment of Kario's sets them yet.
        errors, _ = check(without(sample("gki-5.10"), "FHANDLE", "DEVTMPFS", "PID_NS"), tier=2)
        self.assertEqual(errors, [
            "systemd: CONFIG_DEVTMPFS is not set; CONFIG_FHANDLE is not set: systemd 259 needs it (its README's "
            "kernel options)",
            "sandbox: CONFIG_PID_NS is not set: the apps' namespaces: without them no app starts "
            "(kernel: missing namespaces)",
        ])

    def test_4_14_is_below_the_floor(self):
        errors, warnings = check(sample("4.14"), tier=2)
        self.assertEqual(errors[0], "version: Linux 4.14.193 is below 5.4, systemd 259's floor: not supported "
                                    "(24-sku-framework.md §8.10)")
        self.assertIn("lockdown", names(errors))
        self.assertIn("fallback old-kernel", names(warnings))

    def test_5_4_to_5_9_is_case_by_case_on_tier_2(self):
        text = at(without(sample("mainline"), "SECURITY_LANDLOCK"), "5.4.200")
        errors, warnings = check(text, tier=2)
        self.assertEqual(errors, [])
        self.assertEqual(warnings[0], "tier 2: Linux 5.4.200: vendor kernels 5.4 to 5.9 are case by case, "
                                      "supported from 5.10 (Android's GKI kernels)")
        self.assertEqual(names(warnings[1:]), ["missing landlock", "fallback clone-into-cgroup",
                                               "fallback cgroup-kill", "fallback old-kernel"])
        _, warnings = check(at(text, "5.10.0"), tier=2)
        self.assertNotIn("tier 2", names(warnings))
        # Tier 1 has no such band: Landlock (5.13) is what it holds 5.4 to.
        errors, warnings = check(text, tier=1)
        self.assertEqual(names(errors), ["missing landlock"])
        self.assertNotIn("tier 2", names(warnings))

    def test_landlock_versions(self):
        _, warnings = check(at(sample("mainline"), "6.6.60"))
        self.assertEqual(names(warnings), ["missing landlock-tcp", "missing landlock-scope"])
        _, warnings = check(at(sample("mainline"), "6.7.0"))
        self.assertEqual(names(warnings), ["missing landlock-scope"])
        _, warnings = check(at(sample("mainline"), "6.12.0"))
        self.assertEqual(warnings, [])


class Options(unittest.TestCase):
    def test_each_required_option_is_an_error(self):
        for opt, part in [("FHANDLE", "systemd"), ("DEVTMPFS", "systemd"), ("CGROUPS", "cgroups"),
                          ("NET_NS", "systemd sandbox"), ("BLK_DEV_INITRD", "initramfs"), ("SECCOMP_FILTER", "sandbox"),
                          ("PID_NS", "sandbox"), ("UTS_NS", "sandbox"), ("DRM", "display"), ("SND_PCM", "sound"),
                          ("POWER_SUPPLY", "battery"), ("SUSPEND", "sleep"), ("RTC_CLASS", "sleep"),
                          ("DM_VERITY", "updates"), ("BLK_DEV_NBD", "updates"), ("SQUASHFS_ZSTD", "updates"),
                          ("USB_CONFIGFS_NCM", "usb"), ("SECURITY_LOCKDOWN_LSM", "lockdown"),
                          ("WIREGUARD", "vpn"), ("MMC_BLOCK", "rescue"), ("PSTORE_RAM", "pstore"),
                          ("FRAMEBUFFER_CONSOLE_DEFERRED_TAKEOVER", "console")]:
            with self.subTest(opt=opt):
                errors, _ = check(without(sample("mainline"), opt), tier=2)
                self.assertEqual(names(errors), part.split())
                self.assertTrue(all(f"CONFIG_{opt} is not set" in e for e in errors), errors)

    def test_memfd_needs_one_of_its_two_options(self):
        self.assertEqual(check(without(sample("mainline"), "MEMFD_CREATE"), tier=2), ([], []))
        errors, _ = check(without(sample("mainline"), "MEMFD_CREATE", "TMPFS"), tier=2)
        self.assertEqual(names(errors), ["memfd"])

    def test_a_module_where_it_must_be_built_in(self):
        errors, _ = check(setting(sample("mainline"), "INPUT_EVDEV", "m"), tier=2)
        self.assertEqual(errors, ["rescue: CONFIG_INPUT_EVDEV is a module, not built in: rescue mode reads its keys "
                                  "and finds USB storage and SD cards before any module loads (phone-kernel.inc)"])
        self.assertEqual(check(setting(sample("mainline"), "DRM", "m")), ([], []))

    def test_values_and_options_that_must_be_off(self):
        errors, _ = check(setting(sample("mainline"), "MODULE_SIG_KEY", '"certs/signing_key.pem"'))
        self.assertEqual(names(errors), ["lockdown"])
        self.assertIn('CONFIG_MODULE_SIG_KEY="certs/signing_key.pem", not "certs/kario-modules.pem"', errors[0])
        errors, _ = check(setting(sample("mainline"), "PANIC_TIMEOUT", "0"))
        self.assertIn("CONFIG_PANIC_TIMEOUT=0, not 5", errors[0])
        errors, _ = check(setting(sample("mainline"), "SYSFS_DEPRECATED", "y"))
        self.assertEqual(errors[0].split(": ")[:2], ["systemd", "CONFIG_SYSFS_DEPRECATED=y"])

    def test_the_console_matters_only_with_fbcon(self):
        text = without(sample("mainline"), "FRAMEBUFFER_CONSOLE", "FRAMEBUFFER_CONSOLE_DEFERRED_TAKEOVER")
        errors, warnings = check(text, tier=2)
        self.assertEqual(errors, [])
        self.assertEqual(names(warnings), ["missing rescue-screen"])

    def test_landlock_built_but_not_started(self):
        text = setting(sample("mainline"), "LSM", '"lockdown,yama,bpf"')
        errors, warnings = check(text, tier=1)
        self.assertEqual(errors, [])
        self.assertEqual(warnings, ['missing landlock: CONFIG_LSM="lockdown,yama,bpf" lacks landlock (unless the '
                                    "command line's lsm= names it): Landlock is built but not enabled at boot: "
                                    "files are guarded by the apps' uids alone"])

    def test_psi(self):
        errors, _ = check(without(sample("mainline"), "PSI"), tier=1)
        self.assertEqual(names(errors), ["fallback psi"])
        _, warnings = check(without(sample("mainline"), "PSI"), tier=2)
        self.assertEqual(names(warnings), ["fallback psi"])
        _, warnings = check(setting(sample("mainline"), "PSI_DEFAULT_DISABLED", "y"), tier=1)
        self.assertEqual(names(warnings), ["fallback psi"])
        self.assertIn("psi=1", warnings[0])

    def test_hardware_classes_are_warnings_on_either_tier(self):
        text = without(sample("mainline"), "GNSS", "IIO", "UCLAMP_TASK_GROUP", "CFG80211")
        errors, warnings = check(text, tier=1)
        self.assertEqual(errors, [])
        self.assertEqual(names(warnings), ["missing boost", "missing wifi", "missing gnss", "missing light-sensor"])


class Command(unittest.TestCase):
    def run_main(self, text, *args):
        with tempfile.NamedTemporaryFile("w", suffix=".config", delete=False) as f:
            f.write(text)
        self.addCleanup(os.unlink, f.name)
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            try:
                code = kc.main(["check", f.name, *args])
            except SystemExit as e:
                code = e.code
        return code, out.getvalue().replace(f.name, "CONFIG"), err.getvalue().replace(f.name, "CONFIG")

    def test_exit_status_and_lines(self):
        code, out, _ = self.run_main(sample("mainline"))
        self.assertEqual((code, out), (0, "CONFIG: Linux 6.18.0, tier 1\n"
                                          "0 errors, 0 warnings: the contract holds (24-sku-framework.md §8.10)\n"))
        code, out, _ = self.run_main(sample("gki-5.10"), "--tier", "2")
        self.assertEqual(code, 0)
        self.assertEqual(len([line for line in out.splitlines() if line.startswith("warning: ")]), 7)
        code, out, _ = self.run_main(sample("gki-5.10"))
        self.assertEqual(code, 1)
        self.assertTrue(out.splitlines()[-1].startswith("3 errors, 4 warnings: the contract does not hold"), out)
        code, out, _ = self.run_main(sample("4.14"), "--tier", "2")
        self.assertEqual(code, 1)
        self.assertIn("error: version: Linux 4.14.193 is below 5.4", out)

    def test_the_version(self):
        headless = "\n".join(line for line in sample("mainline").splitlines() if "Kernel Configuration" not in line)
        code, _, err = self.run_main(headless)
        self.assertEqual(code, 2)
        self.assertIn("no version", err)
        code, out, _ = self.run_main(headless, "--version", "6.12")
        self.assertEqual((code, out.splitlines()[0]), (0, "CONFIG: Linux 6.12.0, tier 1"))
        # --version wins over the header (a kernel whose header was not regenerated).
        code, out, _ = self.run_main(sample("mainline"), "--version", "5.3.18")
        self.assertEqual(code, 1)
        self.assertIn("error: version: Linux 5.3.18 is below 5.4", out)
        code, _, err = self.run_main(sample("mainline"), "--version", "six")
        self.assertEqual(code, 2)
        self.assertEqual(kc.Config("# Linux/arm64 7.1.0-rc1 Kernel Configuration\nCONFIG_X=y\n").version, (7, 1, 0))

    def test_not_a_config(self):
        code, _, err = self.run_main("# Linux/arm64 6.18.0 Kernel Configuration\nhello\n")
        self.assertEqual(code, 2)
        self.assertIn("no CONFIG_ options", err)
        code, _, err = self.run_main(sample("mainline"), "--tier", "3")
        self.assertEqual(code, 2)


class AgreesWithTheCode(unittest.TestCase):
    """The contract says what the Shell and the build say."""

    def test_every_name_the_shell_logs_is_the_contracts(self):
        with open(os.path.join(ROOT, "shell", "kernel.go"), encoding="utf-8") as f:
            logged = set(re.findall(r'\b(?:miss|fall)\("([\w-]+)"', f.read()))
        self.assertGreater(len(logged), 15)
        known = {name for _, name, _, _, _ in kc.DEGRADABLE}
        # Required by the contract: the Shell's name is in the reason.
        required = {name for name in logged if any(f"kernel: missing {name})" in why for _, _, why in kc.REQUIRED)}
        # The developer machine's (no root), and no_new_privs: 3.5, no option.
        exempt = {"uid", "no-new-privs"}
        self.assertEqual(logged - known - required - exempt, set())
        self.assertEqual(required, {"seccomp", "namespaces", "memfd-seal", "cgroups"})
        kinds = {name: kind for kind, name, _, _, _ in kc.DEGRADABLE}
        with open(os.path.join(ROOT, "shell", "kernel.go"), encoding="utf-8") as f:
            for kind, name in re.findall(r'\b(miss|fall)\("([\w-]+)"', f.read()):
                if name in kinds:
                    self.assertEqual(kinds[name], {"miss": "missing", "fall": "fallback"}[kind], name)

    def test_what_phone_kernel_inc_stops_a_build_without_is_required(self):
        with open(os.path.join(ROOT, "yocto", "meta-phone", "recipes-kernel", "linux", "phone-kernel.inc"),
                  encoding="utf-8") as f:
            inc = f.read()
        needs = []
        for var, value in re.findall(r"^(PHONE_\w+_KCONFIG) = ['\"](.*)['\"]$", inc, flags=re.M):
            needs += re.findall(r'(CONFIG_\w+)=("[^"]*"|\S+)', value)
        self.assertGreater(len(needs), 15)
        for opt, value in needs:
            with self.subTest(opt=opt):
                errors, _ = check(without(sample("mainline"), opt[7:]), tier=2)
                self.assertTrue(errors, f"{opt} gone is no error")
                self.assertEqual(kc.Config(sample("mainline")).get(opt[7:]), value)
        self.assertIn("FRAMEBUFFER_CONSOLE_DEFERRED_TAKEOVER=y", inc)


if __name__ == "__main__":
    unittest.main()
