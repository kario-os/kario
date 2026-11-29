#!/usr/bin/env python3
"""Test the growth report of the image's soak run (soak-boot.sh report, under
busybox's awk where there is one, else a POSIX awk, as the image's is) on
made-up samples, a minute apart for two hours: the Shell's services and the
renderer flat or in a sawtooth pass; a service whose resident memory, open
descriptors or threads keep growing, or a Shell whose goroutines do, is a
leak and fails the run; a restarted service is a new series; a daemon of the
system's growing is reported, not judged. Each judged process has its trend
per hour and its curve.

    soak-boot-test.py
"""
import os
import shutil
import subprocess
import sys
import tempfile

HERE = os.path.dirname(os.path.abspath(__file__))
SOAK_BOOT = os.path.join(HERE, "meta-phone", "recipes-phone", "phone-fw", "files", "soak-boot.sh")
START = 100
HEADER = "seconds,group,name,pid,rss_kb,fds,threads,goroutines"


def samples(series, minutes=120):
    """The sampler's lines: series maps (group, name, pid) to a function of
    the minute giving (rss kB, fds, threads, goroutines or "-"), or None
    while that process is not there."""
    out = [HEADER]
    for m in range(minutes + 1):
        for (group, name, pid), f in series.items():
            v = f(m)
            if v is not None:
                out.append(f"{START + 60 * m},{group},{name},{pid},{v[0]},{v[1]},{v[2]},{v[3]}")
    return "\n".join(out) + "\n"


def flat(rss, fds=9, threads=8, gor="-"):
    return lambda m: (rss, fds, threads, gor)


class Run:
    def __init__(self, d):
        self.d = d
        self.env = dict(os.environ)
        self.awk = "awk"
        for path, run in ((shutil.which("busybox"), "busybox awk"), (shutil.which("gawk"), "gawk --posix")):
            if path:
                bin_dir = os.path.join(d, "bin")
                os.makedirs(bin_dir)
                with open(os.path.join(bin_dir, "awk"), "w") as f:
                    f.write(f'#!/bin/sh\nexec {path} {run.split(" ", 1)[1]} "$@"\n')
                os.chmod(os.path.join(bin_dir, "awk"), 0o755)
                self.env["PATH"] = bin_dir + os.pathsep + self.env["PATH"]
                self.awk = run
                break

    def report(self, text):
        path = os.path.join(self.d, "samples.csv")
        with open(path, "w") as f:
            f.write(text)
        p = subprocess.run(["sh", SOAK_BOOT, "report", path, str(START)], capture_output=True, text=True, env=self.env)
        assert p.returncode == 0, p.stderr
        assert p.stderr == "", p.stderr
        return p.stdout.splitlines()


def line(lines, key):
    return next((l for l in lines if l.startswith(key + ":")), "")


def main():
    failures = []

    def check(name, ok, detail=""):
        if not ok:
            failures.append(f"{name}\n{detail}")

    with tempfile.TemporaryDirectory() as d:
        r = Run(d)
        base = {
            ("shell", "phone-shell", "440"): lambda m: (48000 + (m % 7) * 900, 62, 14, 130 + m % 5),
            ("shell", "phone-smsd", "566"): flat(27888),
            ("shell", "renderer", "801"): lambda m: (44000 + (2000 if m % 10 < 5 else 0), 5, 6, "-"),
            ("system", "systemd-journal", "180"): lambda m: (9000 + 200 * m, 30, 1, "-"),
        }
        out = r.report(samples(base))
        text = "\n".join(out)
        check("flat and sawtooth series pass", "GROWTH: FAIL" not in out and
              line(out, "shell phone-smsd 566").endswith(" ok") and line(out, "shell renderer 801").endswith(" ok") and
              line(out, "shell phone-shell 440").endswith(" ok"), text)
        check("the Shell's goroutines reported", "goroutines 131 -> 130 (growth -4, limit 64) ok" in line(out, "shell phone-shell 440"), text)
        check("a flat series' trend is none", "trend +0 kB/h" in line(out, "shell phone-smsd 566"), text)
        journal = line(out, "system systemd-journal 180")
        check("a daemon of the system's growing: reported, not judged", journal.endswith(" not judged") and
              "trend +12000 kB/h" in journal, text)
        check("no curve of the system's daemons", not any(l.startswith("curve system ") for l in out), text)
        curve = next((l for l in out if l.startswith("curve shell phone-smsd 566:")), "")
        check("a judged process's curve: eleven points over the run",
              curve == "curve shell phone-smsd 566: rss kB at minute 1..120: " + " ".join(["27888"] * 11), text)

        leaks = {
            "rss": lambda m: (27000 + 450 * m, 9, 8, "-"),
            "fds": lambda m: (27000, 9 + m // 4, 8, "-"),
            "threads": lambda m: (27000, 9, 8 + m // 4, "-"),
        }
        for what, f in leaks.items():
            out = r.report(samples({**base, ("shell", "phone-pushd", "575"): f}))
            check(f"a service whose {what} keeps growing is a leak", "GROWTH: FAIL" in out and
                  line(out, "shell phone-pushd 575").endswith(" LEAK"), "\n".join(out))
        out = r.report(samples({**base, ("shell", "phone-pushd", "575"): leaks["rss"]}))
        check("a growing service's trend per hour", "trend +27000 kB/h" in line(out, "shell phone-pushd 575"), "\n".join(out))

        shell = {**base, ("shell", "phone-shell", "440"): lambda m: (48000, 62, 14, 130 + 2 * m)}
        out = r.report(samples(shell))
        check("a Shell whose goroutines keep growing is a leak", "GROWTH: FAIL" in out and
              line(out, "shell phone-shell 440").endswith(" LEAK") and
              "goroutines 132 -> 370 (growth +82, limit 64)" in line(out, "shell phone-shell 440"), "\n".join(out))

        restarted = {**base,
                     ("shell", "phone-mediad", "542"): lambda m: (31000, 9, 8, "-") if m < 60 else None,
                     ("shell", "phone-mediad", "990"): lambda m: (12000, 7, 6, "-") if m >= 60 else None}
        out = r.report(samples(restarted))
        check("a restarted service is a new series, neither a leak",
              "GROWTH: FAIL" not in out and line(out, "shell phone-mediad 542").endswith(" ok") and
              line(out, "shell phone-mediad 990").endswith(" ok"), "\n".join(out))

        out = r.report(samples(base, minutes=4))
        check("too few samples: said, not judged", "GROWTH: FAIL" not in out and
              "shell phone-smsd 566: 4 samples" in out, "\n".join(out))

    for f in failures:
        print("FAIL:", f)
    print(f"soak-boot-test: {'FAIL' if failures else 'PASS'} (under {r.awk})")
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())
