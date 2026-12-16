# SPDX-License-Identifier: GPL-3.0-or-later
"""M11 sender check: verifies one sender container against recv.py.

Research artifact, standard library only. Builds the sender image and the
check receiver, creates a private dual-stack Docker network with the E1 ngircd
image, and runs the chosen cells. Every received file is hash-checked.

  python3 -I run_check.py --client weechat --work DIR --evidence DIR \
      [--cells active,passive,...] [--runs 3] [--big-gib 5]

DIR must not be under /tmp (large files). The work directory holds the
generated files; the 5 GiB file is removed when the run ends.
"""
import argparse
import csv
import hashlib
import json
import os
import subprocess
import sys
import time

sys.dont_write_bytecode = True
HERE = os.path.dirname(os.path.abspath(__file__))
SENDERS = os.path.dirname(HERE)
CTX = ["docker", "--context", "default"]
# One private network per client so the checks can run side by side.
CLIENT_NO = {"weechat": 1, "irssi": 2, "hexchat": 3, "kvirc": 4}


def addresses(client):
    n = CLIENT_NO.get(client, 9)
    p4, p6 = f"10.231.{16 + n}", f"fd42:d0cc:1{n}:"
    g = globals()
    g.update(NET=f"xdcc-m11s-{client}-net", IRCD=f"xdcc-m11s-{client}-ircd",
             SUB4=f"{p4}.0/24", SUB6=f"{p6}:/64", IRCD_IP=f"{p4}.2",
             SEND_IP=f"{p4}.10", SEND_IP6=f"{p6}:10", RECV_IP=f"{p4}.20", RECV_IP6=f"{p6}:20")


CHANNEL = "#m11"
MIB = 1 << 20
SMALL = 64 * MIB
CUT = 24 * MIB
# cell -> (file, mode, dcc_ip ("v4"|"v6"), recv extra args, receiver ack width)
CELLS = {
    "active": ("small", "active", "v4", [], 4),
    "active-w8": ("small", "active", "v4", [], 8),
    "passive": ("small", "passive", "v4", [], 4),
    "resume": ("small", "active", "v4", ["--cut", str(CUT)], 4),
    "resume-overlap": ("small", "active", "v4", ["--cut", str(CUT), "--resume-at", str(16 * MIB)], 4),
    "passive-resume": ("small", "passive", "v4", ["--cut", str(CUT)], 4),
    "ipv6": ("small", "active", "v6", [], 4),
    "passive-ipv6": ("small", "passive", "v6", ["--v6"], 4),
    "big-w4": ("big", "active", "v4", [], 4),
    "big-w8": ("big", "active", "v4", [], 8),
    # Q1 with the client's fast send (send-ahead) switched off, so it must read ACKs.
    "big-w4-nofast": ("big", "active", "v4", [], 4, {"M11_FAST_SEND": "0"}),
    "big-w8-nofast": ("big", "active", "v4", [], 8, {"M11_FAST_SEND": "0"}),
}
FIELDS = ["client", "cell", "run", "outcome", "sha256_ok", "bytes", "mbytes_per_s", "ack_width",
          "sender_exit", "end_kind", "close_after_full_ms", "offer_via", "offer_to", "ip_form",
          "port", "token", "accept", "note"]


def docker(*args, check=True, timeout=None):
    p = subprocess.run(CTX + list(args), capture_output=True, text=True, timeout=timeout)
    if check and p.returncode != 0:
        raise RuntimeError(f"docker {' '.join(args[:3])}: {p.stderr.strip()}")
    return p.stdout.strip()


def exists(kind, name):
    return subprocess.run(CTX + [kind, "inspect", name], capture_output=True).returncode == 0


def rm_container(name):
    if exists("container", name):
        docker("rm", "-f", name, check=False)


def make_file(path, size):
    if os.path.exists(path) and os.path.getsize(path) == size:
        pass
    else:
        with open(path, "wb") as f:
            left = size
            while left:
                n = min(left, 16 * MIB)
                f.write(os.urandom(n))
                left -= n
    h = hashlib.sha256()
    with open(path, "rb") as f:
        while True:
            b = f.read(16 * MIB)
            if not b:
                break
            h.update(b)
    return h.hexdigest()


def state(name):
    out = docker("inspect", "-f", "{{.State.Running}} {{.State.ExitCode}}", name, check=False)
    if not out:
        return None, None
    run, code = out.split()
    return run == "true", int(code)


def run_one(a, cell, run_no, files):
    fname, mode, fam, extra, width = CELLS[cell][:5]
    xenv = CELLS[cell][5] if len(CELLS[cell]) > 5 else {}
    dcc_ip = SEND_IP6 if fam == "v6" else SEND_IP
    size, sha = files[fname]
    tag = f"{a.client[:3]}{cell.replace('-', '')[:8]}{run_no}"
    snick, rnick = f"s{tag}"[:28], f"r{tag}"[:28]
    sname, rname = f"xdcc-m11s-{a.client}-send", f"xdcc-m11s-{a.client}-recv"
    out = os.path.join(a.evidence, "runs", f"{cell}-{run_no}")
    os.makedirs(out, exist_ok=True)
    recv_dir = os.path.join(a.work, "recv")
    os.makedirs(recv_dir, exist_ok=True)
    for p in os.listdir(recv_dir):
        os.remove(os.path.join(recv_dir, p))
    for c in (sname, rname):
        rm_container(c)
    ug = f"{os.getuid()}:{os.getgid()}"
    env = dict(IRC_HOST=IRCD_IP, IRC_PORT="6667", NICK=snick, CHANNEL=CHANNEL, TARGET=rnick,
               FILE=f"/data/{fname}.bin", MODE=mode, DCC_IP=dcc_ip, DCC_PORTS="40000-40100",
               TIMEOUT_S=str(a.sender_timeout), **xenv)
    eargs = sum((["-e", f"{k}={v}"] for k, v in env.items()), [])
    docker("run", "-d", "--name", sname, "--network", NET, "--ip", SEND_IP, "--ip6", SEND_IP6,
           "--user", ug, "-v", f"{os.path.join(a.work, 'data')}:/data:ro", "-v", f"{out}:/out",
           *eargs, a.image)
    time.sleep(2)
    v6 = "--v6" in extra
    extra = [x for x in extra if x != "--v6"]
    rargs = ["--server", IRCD_IP, "--nick", rnick, "--sender", snick, "--channel", CHANNEL,
             "--ack-width", str(width), "--expect-size", str(size), "--expect-sha256", sha,
             "--listen-ip", RECV_IP6 if v6 else RECV_IP, "--out", "/recv/rec.json",
             "--offer-timeout", "90"] + extra
    if fname == "small":
        rargs += ["--save", "/recv/file.bin"]
    docker("run", "-d", "--name", rname, "--network", NET, "--ip", RECV_IP, "--ip6", RECV_IP6,
           "--user", ug, "-v", f"{recv_dir}:/recv", "xdcc-m11-check", *rargs)
    deadline = time.monotonic() + (1800 if fname == "big" else 300)
    sender_exit = None
    while time.monotonic() < deadline:
        rrun, _ = state(rname)
        srun, scode = state(sname)
        if srun is False and sender_exit is None:
            sender_exit = scode
            if scode != 0 and rrun:
                docker("stop", "-t", "2", rname, check=False)
        if not rrun:
            break
        time.sleep(1)
    else:
        docker("stop", "-t", "2", rname, check=False)
    # The receiver tells the sender to quit; give it time to leave cleanly.
    end = time.monotonic() + 30
    while sender_exit is None and time.monotonic() < end:
        srun, scode = state(sname)
        if srun is False:
            sender_exit = scode
        time.sleep(1)
    if sender_exit is None:
        docker("stop", "-t", "10", sname, check=False)
        sender_exit = f"still running (stopped), {state(sname)[1]}"
    with open(os.path.join(out, "container-sender.log"), "w") as f:
        f.write(docker("logs", sname, check=False) + "\n")
    with open(os.path.join(out, "container-recv.log"), "w") as f:
        f.write(docker("logs", rname, check=False) + "\n")
    for c in (sname, rname):
        rm_container(c)
    rec = {}
    rp = os.path.join(recv_dir, "rec.json")
    if os.path.exists(rp):
        with open(rp) as f:
            rec = json.load(f)
        with open(os.path.join(out, "recv.json"), "w") as f:
            json.dump(rec, f, indent=1)
    offers = rec.get("offers") or [{}]
    o = offers[0]
    last = (rec.get("attempts") or [{}])[-1]
    unsupported = os.path.exists(os.path.join(out, "unsupported.txt"))
    if rec.get("sha256_ok") and sender_exit == 0:
        outcome = "ok"
    elif sender_exit == 3 and unsupported:
        outcome = "unsupported"
    elif rec.get("sha256_ok"):
        outcome = f"received ok, sender exit {sender_exit}"
    elif not rec:
        outcome = f"FAIL: no receiver record (sender exit {sender_exit})"
    elif rec.get("error"):
        outcome = f"FAIL: {rec['error']}"
    elif (rec.get("received_size") or 0) < size:
        outcome = f"FAIL: short transfer, {rec.get('received_size')} of {size} bytes"
    else:
        outcome = "FAIL: hash mismatch"
    note = ""
    if unsupported:
        with open(os.path.join(out, "unsupported.txt")) as f:
            note = f.read().strip().splitlines()[0][:200]
    return dict(client=a.client, cell=cell, run=run_no, outcome=outcome,
                sha256_ok=rec.get("sha256_ok"), bytes=rec.get("received_size"),
                mbytes_per_s=last.get("mbytes_per_s"), ack_width=width, sender_exit=sender_exit,
                end_kind=" / ".join(str(x.get("end_kind")) for x in rec.get("attempts", [])),
                close_after_full_ms=last.get("close_after_full_ms"), offer_via=o.get("via"),
                offer_to="channel" if o.get("to_channel") else ("nick" if o else None),
                ip_form=o.get("ip_form"), port=o.get("port_raw"), token=o.get("token"),
                accept=" ".join(rec.get("accept", [])) or None, note=note)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--client", required=True)
    ap.add_argument("--work", required=True)
    ap.add_argument("--evidence", required=True)
    ap.add_argument("--cells", default="active,active-w8,passive,resume,resume-overlap,passive-resume,ipv6")
    ap.add_argument("--runs", type=int, default=3)
    ap.add_argument("--big-gib", type=float, default=5)
    ap.add_argument("--sender-timeout", type=int, default=600)
    ap.add_argument("--no-build", action="store_true")
    ap.add_argument("--keep-big", action="store_true")
    a = ap.parse_args()
    a.work, a.evidence = os.path.abspath(a.work), os.path.abspath(a.evidence)
    if a.work.startswith("/tmp") or a.evidence.startswith("/tmp"):
        sys.exit("refusing /tmp")
    a.image = f"xdcc-m11-{a.client}"
    addresses(a.client)
    cells = a.cells.split(",")
    os.makedirs(os.path.join(a.work, "data"), exist_ok=True)
    os.makedirs(a.evidence, exist_ok=True)
    if not a.no_build:
        docker("build", "-q", "-t", a.image, os.path.join(SENDERS, a.client))
        docker("build", "-q", "-t", "xdcc-m11-check", HERE)
    files = {"small": (SMALL, make_file(os.path.join(a.work, "data", "small.bin"), SMALL))}
    big = os.path.join(a.work, "data", "big.bin")
    if any(CELLS[c][0] == "big" for c in cells):
        files["big"] = (int(a.big_gib * (1 << 30)), make_file(big, int(a.big_gib * (1 << 30))))
    rm_container(IRCD)
    if exists("network", NET):
        docker("network", "rm", NET)
    docker("network", "create", "--internal", "--ipv6", "--subnet", SUB4, "--subnet", SUB6, NET)
    rows = []
    try:
        docker("run", "-d", "--name", IRCD, "--network", NET, "--ip", IRCD_IP,
               "xdcc-e1-ircd")
        time.sleep(2)
        ids = {t: docker("image", "inspect", "--format", "{{.Id}}", t)
               for t in (a.image, "xdcc-m11-check", "xdcc-e1-ircd")}
        with open(os.path.join(a.evidence, "setup.json"), "w") as f:
            json.dump(dict(started=time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), images=ids,
                           files={k: dict(size=v[0], sha256=v[1]) for k, v in files.items()},
                           cells=cells, runs=a.runs), f, indent=1)
        with open(os.path.join(a.evidence, "results.csv"), "w", newline="") as fc:
            wr = csv.DictWriter(fc, fieldnames=FIELDS)
            wr.writeheader()
            for cell in cells:
                n = 1 if CELLS[cell][0] == "big" else a.runs
                for r in range(1, n + 1):
                    row = run_one(a, cell, r, files)
                    rows.append(row)
                    wr.writerow(row)
                    fc.flush()
                    print(f"{a.client:8} {cell:15} {r}: {row['outcome']} exit={row['sender_exit']} "
                          f"{row['mbytes_per_s']} MB/s end={row['end_kind']} "
                          f"offer={row['offer_via']}/{row['ip_form']}/{row['port']}/{row['token']}",
                          flush=True)
    finally:
        rm_container(IRCD)
        for c in ("send", "recv"):
            rm_container(f"xdcc-m11s-{a.client}-{c}")
        if exists("network", NET):
            docker("network", "rm", NET, check=False)
        if os.path.exists(big) and not a.keep_big:
            os.remove(big)
    return 0


if __name__ == "__main__":
    sys.exit(main())
