# SPDX-License-Identifier: GPL-3.0-or-later
"""Checks the mIRC sender image on its own, before the M11 harness exists.

Research artifact, not production code. Python 3 standard library only; run
with `python3 -I`. Needs the images xdcc-m11-mirc (this directory's parent),
xdcc-e1-ircd and xdcc-e1-probe (docs/research/e1/), and `docker` with the
context given by --context.

Everything runs on one private Docker network created here with --internal
(no route out), IPv4 and IPv6, with ngircd from E1. Each cell starts a fresh
sender container and a fresh receiver container (rx.py in the E1 probe
image), and every received file is hash-checked. Containers and the network
are removed at the end. Test files are generated here from a seeded PRNG.

  python3 -I run_check.py --work DIR [--cells A1,P1,...] [--big]

--work must be a directory outside /tmp; outputs go to DIR/out/<cell>-<run>/
and a summary to DIR/results.csv and DIR/results.json.
"""
import argparse
import csv
import hashlib
import json
import os
import random
import re
import subprocess
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
NET = "xdcc-m11-mirc-chk"
V4 = "172.31.212."
V6 = "fd11:6d69:7264::"
IRCD, TX, RX = "10", "20", "30"
MIB = 1048576
GIB = 1024 * MIB

# cell: (description, runs, file, sender env, receiver args)
CELLS = {
    "A1": ("active, full", 3, "f32m.bin", {}, ["--scenario", "full"]),
    "P1": ("passive, full", 3, "f32m.bin", {"MODE": "passive"}, ["--scenario", "full"]),
    "A2": ("active, cancel at 12 MiB, resume at 12 MiB", 3, "f32m.bin", {},
           ["--scenario", "resume", "--cut", str(12 * MIB)]),
    "P2": ("passive, cancel at 12 MiB, resume at 12 MiB", 3, "f32m.bin", {"MODE": "passive"},
           ["--scenario", "resume", "--cut", str(12 * MIB)]),
    "A3": ("active, overlap resume: hold 12 MiB, resume 8192 lower (Q7)", 2, "f32m.bin", {},
           ["--scenario", "resume", "--cut", str(12 * MIB), "--resume-at", str(12 * MIB - 8192)]),
    "A3b": ("active, overlap resume: hold 12 MiB, resume 4 MiB lower (Q7)", 1, "f32m.bin", {},
            ["--scenario", "resume", "--cut", str(12 * MIB), "--resume-at", str(8 * MIB)]),
    "P3": ("passive, overlap resume 8192 lower (Q7)", 1, "f32m.bin", {"MODE": "passive"},
           ["--scenario", "resume", "--cut", str(12 * MIB), "--resume-at", str(12 * MIB - 8192)]),
    "A4": ("active, RESUME names file.ext, not the offered name (Q8)", 2, "f32m.bin", {},
           ["--scenario", "resume", "--cut", str(12 * MIB), "--resume-name", "file.ext"]),
    "P4": ("passive, RESUME names file.ext (Q8)", 1, "f32m.bin", {"MODE": "passive"},
           ["--scenario", "resume", "--cut", str(12 * MIB), "--resume-name", "file.ext"]),
    "E1": ("active, RESUME at exactly the size (Q12)", 1, "f32m.bin", {},
           ["--scenario", "resume-only", "--resume-at", str(32 * MIB)]),
    "E2": ("active, RESUME past the size (Q12)", 1, "f32m.bin", {},
           ["--scenario", "resume-only", "--resume-at", str(32 * MIB + 1)]),
    "E3": ("active, receiver sends no ACKs (Q12)", 1, "f32m.bin", {}, ["--scenario", "full", "--ack", "none"]),
    "E4": ("active, receiver sends an initial ACK of 0 (Q12)", 3, "f32m.bin", {},
           ["--scenario", "full", "--initial-ack"]),
    "E5": ("active, file name with spaces", 1, "a b.bin", {}, ["--scenario", "full"]),
    "E6": ("active, resume at 0 (whole file as a resume)", 1, "f32m.bin", {},
           ["--scenario", "resume-only", "--resume-at", "0"]),
    "T1": ("contract: TIMEOUT_S ends the run with exit 0", 1, "f3m.bin", {"TIMEOUT_S": "25"},
           ["--scenario", "ignore", "--no-quit"]),
    "V1": ("IPv6 active, IRC over IPv6", 3, "f32m.bin", {"DCC_IP": "v6", "IRC_IPV6": "1"},
           ["--scenario", "full", "--ipv6-irc"]),
    "V2": ("IPv6 active, IRC over IPv4", 1, "f32m.bin", {"DCC_IP": "v6"}, ["--scenario", "full"]),
    "V3": ("IPv6 passive, IRC over IPv6", 1, "f32m.bin", {"MODE": "passive", "DCC_IP": "v6", "IRC_IPV6": "1"},
           ["--scenario", "full", "--ipv6-irc", "--listen-ip", "v6"]),
    "V4": ("IPv6 active resume, IRC over IPv6", 1, "f32m.bin", {"DCC_IP": "v6", "IRC_IPV6": "1"},
           ["--scenario", "resume", "--cut", str(12 * MIB), "--ipv6-irc"]),
    # Large files: 5 GiB, mIRC packet size 65536 (default 4096 runs at about
    # 2.8 MiB/s under Wine, see README).
    "G1": ("5 GiB active, 8-byte ACKs (auto)", 1, "f5g.bin", {"MIRC_PACKETSIZE": "65536", "TIMEOUT_S": "1500"},
           ["--scenario", "full", "--ack", "auto", "--stall", "300"]),
    "G2": ("5 GiB active, 4-byte ACKs", 1, "f5g.bin", {"MIRC_PACKETSIZE": "65536", "TIMEOUT_S": "1500"},
           ["--scenario", "full", "--ack", "4", "--stall", "300"]),
    "G3": ("5 GiB active, cancel at 4.5 GiB, resume above 4 GiB, 8-byte ACKs", 1, "f5g.bin",
           {"MIRC_PACKETSIZE": "65536", "TIMEOUT_S": "1500"},
           ["--scenario", "resume", "--cut", str(4 * GIB + 512 * MIB), "--ack", "auto", "--stall", "300"]),
    "G4": ("5 GiB passive, 8-byte ACKs (auto)", 1, "f5g.bin",
           {"MODE": "passive", "MIRC_PACKETSIZE": "65536", "TIMEOUT_S": "1500"},
           ["--scenario", "full", "--ack", "auto", "--stall", "300"]),
}
DEFAULT_CELLS = [c for c in CELLS if not c.startswith("G")]
BIG_CELLS = ["G1", "G2", "G3", "G4"]
FILES = {"f3m.bin": 3_000_000, "f32m.bin": 32 * MIB, "a b.bin": 5 * MIB, "f5g.bin": 5 * GIB}


def dk(ctx, *args, check=True, timeout=None):
    r = subprocess.run(["docker", "--context", ctx, *args], capture_output=True, text=True, timeout=timeout)
    if check and r.returncode != 0:
        raise RuntimeError(f"docker {' '.join(args[:3])}: {r.stderr.strip()}")
    return r


def make_file(path, size, seed):
    """Seeded pseudo-random content, written in 4 MiB blocks; returns SHA-256."""
    h = hashlib.sha256()
    rng = random.Random(seed)
    with open(path, "wb") as f:
        left = size
        while left:
            n = min(left, 4 * MIB)
            b = rng.randbytes(n)
            f.write(b)
            h.update(b)
            left -= n
    return h.hexdigest()


def sender_dcc_lines(debug_log, target):
    """Outgoing CTCP DCC lines to the target, from mIRC's debug log."""
    out = []
    if not os.path.exists(debug_log):
        return out
    pat = re.compile(r"-> \S+ PRIVMSG " + re.escape(target) + r" :\x01(DCC [^\x01]*)\x01?")
    with open(debug_log, errors="replace") as f:
        for line in f:
            m = pat.search(line)
            if m:
                out.append(m.group(1))
    return out


def events_summary(path):
    keep = ("filesent", "sendfail", "finish", "ctcp-in", "offer", "passive")
    out = []
    if os.path.exists(path):
        with open(path, errors="replace") as f:
            for line in f:
                parts = line.split(" ", 2)
                if len(parts) == 3 and parts[2].split(" ", 1)[0] in keep:
                    out.append(parts[2].strip())
    return out


def run_cell(a, cell, run, files):
    desc, _, fname, senv, rargs = CELLS[cell]
    tag = f"{cell}-{run}"
    out = os.path.join(a.work, "out", tag)
    os.makedirs(out, exist_ok=True)
    os.chmod(out, 0o777)  # the sender runs as uid 10003 and writes here
    env = {"IRC_HOST": "ircd", "IRC_PORT": "6667", "NICK": "mircsend", "CHANNEL": "#m11",
           "TARGET": "rx", "FILE": "/data/" + fname, "MODE": "active", "DCC_IP": V4 + TX,
           "DCC_PORTS": "40000-40100", "TIMEOUT_S": "300"}
    env.update(senv)
    if env["DCC_IP"] == "v6":
        env["DCC_IP"] = V6 + TX
    rargs = [V6 + RX if x == "v6" else x for x in rargs]
    if "--listen-ip" not in rargs:
        rargs += ["--listen-ip", V4 + RX]
    tx = f"{NET}-tx"
    rx = f"{NET}-rx"
    dk(a.context, "rm", "-f", tx, rx, check=False)
    cmd = ["run", "-d", "--name", tx, "--network", NET, "--ip", V4 + TX, "--ip6", V6 + TX,
           "-v", f"{out}:/out", "-v", f"{a.work}/data:/data:ro"]
    for k, v in env.items():
        cmd += ["-e", f"{k}={v}"]
    dk(a.context, *cmd, a.image)
    t0 = time.monotonic()
    rec_name = f"rx-{tag}.json"
    rcmd = ["run", "--rm", "--name", rx, "--network", NET, "--ip", V4 + RX, "--ip6", V6 + RX,
            "-v", f"{HERE}:/check:ro", "-v", f"{a.work}/data:/data:ro", "-v", f"{a.work}/rx:/w",
            "--entrypoint", "python3", a.probe_image, "-I", "/check/rx.py",
            "--irc-host", "ircd", "--nick", "rx", "--channel", "#m11", "--sender", "mircsend",
            "--out", f"/w/{tag}.part", "--record", f"/w/{rec_name}",
            "--expect-sha256", files[fname], "--source", "/data/" + fname] + rargs
    big = fname == "f5g.bin"
    r = dk(a.context, *rcmd, check=False, timeout=3600 if big else 900)
    with open(os.path.join(out, "rx.log"), "w") as f:
        f.write(r.stdout + r.stderr)
    w = dk(a.context, "wait", tx, check=False, timeout=int(env["TIMEOUT_S"]) + 200)
    tx_exit = int(w.stdout.strip() or -1)
    dk(a.context, "rm", "-f", tx, check=False)
    secs = round(time.monotonic() - t0, 1)
    rec = {}
    rp = os.path.join(a.work, "rx", rec_name)
    if os.path.exists(rp):
        with open(rp) as f:
            rec = json.load(f)
        os.replace(rp, os.path.join(out, "rx.json"))
    res = ""
    if os.path.exists(os.path.join(out, "result.txt")):
        res = open(os.path.join(out, "result.txt"), errors="replace").read().strip()
    row = dict(cell=cell, run=run, desc=desc, file=fname, size=FILES[fname],
               mode=env["MODE"], rx_result=rec.get("result"), hash_ok=rec.get("hash_ok"),
               sha256=rec.get("sha256", ""), tx_exit=tx_exit, tx_result=res,
               transfers=rec.get("transfers"), resume_sent=rec.get("resume_sent"),
               accept=rec.get("accept"), rx_error=rec.get("error"),
               sender_dcc=sender_dcc_lines(os.path.join(out, "debug.log"), "rx"),
               sender_events=events_summary(os.path.join(out, "events.log")), seconds=secs)
    print(f"{tag:6} rx={row['rx_result']} hash_ok={row['hash_ok']} tx_exit={tx_exit} "
          f"tx_result={res} {secs}s", flush=True)
    return row


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--work", required=True)
    ap.add_argument("--cells", default=",".join(DEFAULT_CELLS))
    ap.add_argument("--big", action="store_true", help="also run the 5 GiB cells")
    ap.add_argument("--context", default="default")
    ap.add_argument("--image", default="xdcc-m11-mirc")
    ap.add_argument("--ircd-image", default="xdcc-e1-ircd")
    ap.add_argument("--probe-image", default="xdcc-e1-probe")
    ap.add_argument("--keep-big", action="store_true", help="keep the 5 GiB file afterwards")
    a = ap.parse_args()
    a.work = os.path.abspath(a.work)
    if a.work == "/tmp" or a.work.startswith("/tmp/"):
        sys.exit("--work must not be under /tmp")
    cells = [c for c in a.cells.split(",") if c]
    if a.big:
        cells += [c for c in BIG_CELLS if c not in cells]
    for c in cells:
        if c not in CELLS:
            sys.exit(f"unknown cell {c}")
    for d in ("data", "rx", "out"):
        os.makedirs(os.path.join(a.work, d), exist_ok=True)
    os.chmod(os.path.join(a.work, "rx"), 0o777)  # the probe image runs as root; harmless
    files = {}
    for name in sorted({CELLS[c][2] for c in cells}):
        p = os.path.join(a.work, "data", name)
        print(f"generating {name} ({FILES[name]} bytes)", flush=True)
        files[name] = make_file(p, FILES[name], seed=name)
    rows = []
    try:
        dk(a.context, "network", "rm", NET, check=False)
        dk(a.context, "network", "create", "--internal", "--ipv6", "--subnet", V4 + "0/24",
           "--subnet", V6 + "/64", NET)
        dk(a.context, "rm", "-f", f"{NET}-ircd", check=False)
        dk(a.context, "run", "-d", "--name", f"{NET}-ircd", "--network", NET, "--ip", V4 + IRCD,
           "--ip6", V6 + IRCD, "--network-alias", "ircd", a.ircd_image)
        time.sleep(2)
        for c in cells:
            for i in range(1, CELLS[c][1] + 1):
                rows.append(run_cell(a, c, i, files))
                with open(os.path.join(a.work, "results.json"), "w") as f:
                    json.dump(rows, f, indent=1)
    finally:
        for n in (f"{NET}-tx", f"{NET}-rx", f"{NET}-ircd"):
            dk(a.context, "rm", "-f", n, check=False)
        dk(a.context, "network", "rm", NET, check=False)
        big = os.path.join(a.work, "data", "f5g.bin")
        if os.path.exists(big) and not a.keep_big:
            os.unlink(big)
    with open(os.path.join(a.work, "results.csv"), "w", newline="") as f:
        w = csv.writer(f)
        w.writerow(["cell", "run", "desc", "mode", "size", "rx_result", "hash_ok", "sha256",
                    "tx_exit", "tx_result", "seconds"])
        for r in rows:
            w.writerow([r[k] for k in ("cell", "run", "desc", "mode", "size", "rx_result",
                                       "hash_ok", "sha256", "tx_exit", "tx_result", "seconds")])
    bad = [r for r in rows if not (r["tx_exit"] == 0 and (r["hash_ok"] or r["cell"] in ("T1",)))]
    print(f"{len(rows)} runs, {len(rows) - len(bad)} as expected without review")
    return 0


if __name__ == "__main__":
    sys.exit(main())
