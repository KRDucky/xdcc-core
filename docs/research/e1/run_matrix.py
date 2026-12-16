# SPDX-License-Identifier: GPL-3.0-or-later
"""Reproduces the whole E1 iroffer matrix in local Docker containers.

Research artifact, standard library only. Needs Docker and about 7 GiB free in
the data directory. Everything runs on a Docker network created with
--internal, so nothing in a run can reach the internet. Building the images
needs the default network once (distribution packages, the pinned git source).

  python3 -I run_matrix.py --data DIR --evidence DIR [--rounds 3]

Data directory: holds the generated 6 GiB file, its region hashes, and raw
captures while a run is in progress (each raw capture is deleted after trimming).
Evidence directory: run records (CSV and JSONL), trimmed captures, bot logs.
All Docker objects are named xdcc-e1-*. They are removed at the end unless
--keep is given; images are kept unless --remove-images is given.
"""
import argparse
import csv
import datetime
import hashlib
import json
import os
import random
import re
import subprocess
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
GIB = 1 << 30
SIZE = 6 * GIB
FILE_NAME = "e1-6GiB.bin"
IROFFER_COMMIT = "c4dbbeeeedcd53dadeb058255d0e85accdad7d82"
NET = "xdcc-e1-net"
IRCD = "xdcc-e1-ircd"
BOT = "xdcc-e1-bot"
PROBE = "xdcc-e1-probe"
IMAGES = {"xdcc-e1-iroffer": "iroffer", "xdcc-e1-ircd": "ircd", "xdcc-e1-probe": "probe"}
RESUMES = [("fresh", 0), ("resume1G", GIB), ("resume5G", 5 * GIB)]
WIDTHS = [4, 8]
INITIALS = [False, True]
MIRCS = [0, 1]
FIELDS = [
    "date_utc", "iroffer_commit", "cell", "mirc_dcc64", "start", "ack_width", "initial_ack", "pace_mbps",
    "run", "nick", "bytes_received", "expected_bytes", "tail_missing", "sha256_ok",
    "probe_end", "bot_close", "close_order", "bot_closed_before_final_ack",
    "bot_stream_missing_on_wire", "probe_ack_bytes_written", "bot_tcp_acked_probe_bytes",
    "bot_read_ack_kb", "forcing_64bit_logged", "bot_outcome", "end_after_last_data_ms",
    "seconds", "result",
]


def docker(*args, check=True, capture=True, stderr=False):
    """Runs docker; returns stdout, followed by stderr if stderr is set."""
    cmd = ["docker", "--context", "default", *args]
    p = subprocess.run(cmd, capture_output=capture, text=True)
    if check and p.returncode != 0:
        raise SystemExit(f"failed: {' '.join(cmd)}\n{p.stderr}")
    if not capture:
        return ""
    return (p.stdout + p.stderr).strip() if stderr else p.stdout.strip()


def load_record(rec_path, nick, start):
    """Reads the probe's record, or makes an error record if it wrote none."""
    if not os.path.exists(rec_path):
        return dict(nick=nick, resume=start, error="probe wrote no result record")
    try:
        with open(rec_path) as f:
            rec = json.load(f)
    except (OSError, ValueError) as e:  # unreadable, truncated, not JSON
        return dict(nick=nick, resume=start, error=f"probe result record unreadable: {e}")
    if not isinstance(rec, dict):
        return dict(nick=nick, resume=start, error="probe result record is not a JSON object")
    os.remove(rec_path)
    return rec


def trim_capture(pcap, rec, out_pcap):
    """Summarises a capture; a capture that cannot be read gives an error summary."""
    sys.dont_write_bytecode = True
    if HERE not in sys.path:
        sys.path.insert(0, HERE)
    import pcaptrim
    try:
        return pcaptrim.summarise(pcap, rec, out_pcap)
    except (OSError, ValueError, SystemExit) as e:
        return dict(error=f"capture unreadable: {e}")


def exists(kind, name):
    return subprocess.run(["docker", "--context", "default", kind, "inspect", name],
                          capture_output=True).returncode == 0


def ensure_data(data):
    path = os.path.join(data, "files", FILE_NAME)
    hashes = os.path.join(data, "hashes.json")
    os.makedirs(os.path.join(data, "files"), exist_ok=True)
    if os.path.exists(hashes):
        # The hashes are only valid for the file they were computed from.
        with open(hashes) as f:
            old = json.load(f)
        st = os.stat(path) if os.path.exists(path) else None
        if st is None or old.get("mtime_ns") != st.st_mtime_ns or old.get("size") != st.st_size:
            os.remove(hashes)
    if not os.path.exists(path) or os.path.getsize(path) != SIZE:
        print("generating 6 GiB of random data", flush=True)
        with open("/dev/urandom", "rb") as src, open(path, "wb") as dst:
            left = SIZE
            while left:
                b = src.read(min(left, 1 << 24))
                dst.write(b)
                left -= len(b)
        if os.path.exists(hashes):
            os.remove(hashes)
    if not os.path.exists(hashes):
        hs = {o: hashlib.sha256() for _, o in RESUMES}
        with open(path, "rb") as f:
            pos = 0
            while True:
                b = f.read(1 << 24)
                if not b:
                    break
                for o, h in hs.items():
                    if pos >= o:
                        h.update(b)
                pos += len(b)
        with open(hashes, "w") as f:
            json.dump({"file": FILE_NAME, "size": pos, "mtime_ns": os.stat(path).st_mtime_ns,
                       "sha256_from": {str(o): h.hexdigest() for o, h in hs.items()}}, f, indent=1)
    with open(hashes) as f:
        return json.load(f)


def build():
    ids = {}
    for tag, sub in IMAGES.items():
        print(f"building {tag}", flush=True)
        docker("build", "-q", "-t", tag, os.path.join(HERE, sub))
        ids[tag] = docker("image", "inspect", "--format", "{{.Id}}", tag)
    return ids


def setup_network():
    if not exists("network", NET):
        docker("network", "create", "--internal", NET)
    if docker("network", "inspect", "--format", "{{.Internal}}", NET) != "true":
        raise SystemExit(f"{NET} exists but is not internal; refusing to run")
    if exists("container", IRCD):
        docker("rm", "-f", IRCD)
    docker("run", "-d", "--name", IRCD, "--network", NET, "xdcc-e1-ircd")


def start_bot(data, logdir, mirc, debug=0):
    if exists("container", BOT):
        docker("rm", "-f", BOT)
    os.makedirs(logdir, exist_ok=True)
    uid = f"{os.getuid()}:{os.getgid()}"
    docker("run", "-d", "-i", "--name", BOT, "--network", NET, "--user", uid,
           "-e", f"MIRC_DCC64={mirc}", "-e", f"BOT_DEBUG={debug}",
           "-v", f"{os.path.join(data, 'files')}:/data:ro", "-v", f"{logdir}:/logs", "xdcc-e1-iroffer")
    log = os.path.join(logdir, "bot.log")
    end = time.monotonic() + 240
    while time.monotonic() < end:
        if os.path.exists(log):
            with open(log, errors="replace") as f:
                text = f.read()
            if "Added: [Pack 1]" in text and "Joined #E1" in text:
                return
        time.sleep(2)
    raise SystemExit("bot did not join and add the pack within 240 s")


def stop_bot(logdir, data, debug=0):
    out = docker("logs", BOT, check=False)
    if debug:
        # Debug output has a hexdump of every read and one line per ACK frame
        # while finishing. Keep it in the data directory, and keep in the
        # evidence only the transfer lines, with the first and last 8
        # "Acknowleged" lines of each transfer.
        with open(os.path.join(data, os.path.basename(logdir) + "-stdout.log"), "w") as f:
            f.write(out)
        keep, acks = [], {}
        for line in out.splitlines():
            m = re.search(r"XDCC \[(\d+):", line)
            if not m:
                continue
            if re.search(r"Acknowleged \d+ Bytes$", line):
                acks.setdefault(m.group(1), []).append(len(keep))
            keep.append(line)
        drop = set()
        for idxs in acks.values():
            drop.update(idxs[8:-8])
        out = "\n".join(l for i, l in enumerate(keep) if i not in drop) + "\n"
        out += "".join(f"# transfer {k}: {len(v)} 'Acknowleged' lines in total\n" for k, v in acks.items())
    with open(os.path.join(logdir, "docker-stdout.log"), "w") as f:
        f.write(out)
    docker("stop", "-t", "15", BOT, check=False)
    docker("rm", "-f", BOT, check=False)


def bot_lines_for(logdir, nick):
    with open(os.path.join(logdir, "bot.log"), errors="replace") as f:
        return [l.rstrip("\n") for l in f if re.search(rf"\b{re.escape(nick)}\b", l, re.I)]


def classify(lines):
    text = "\n".join(lines)
    outcome = []
    for key in ("Transfer Completed", "DCC Timeout", "Connection Lost", "Bytes after",
                "forcing 64bit", "Resume attempted"):
        if key in text:
            outcome.append(key)
    m = re.search(r"Recv (\d+) kB", text)
    return outcome, (int(m.group(1)) if m else None)


def run_one(args, hashes, logdir, mirc, cell, run_no, nick, evid_runs):
    label, start, width, initial = cell
    raw = os.path.join(args.data, "raw")
    os.makedirs(raw, exist_ok=True)
    for p in os.listdir(raw):
        os.remove(os.path.join(raw, p))
    probe_args = ["--nick", nick, "--ack-width", str(width), "--expect-size", str(SIZE),
                  "--expect-sha256", hashes["sha256_from"][str(start)],
                  "--capture", f"/out/{nick}.pcap", "--out", f"/out/{nick}.json",
                  "--grace", "200", "--chown", f"{os.getuid()}:{os.getgid()}"]
    if start:
        probe_args += ["--resume", str(start)]
    if args.pace_mbps:
        probe_args += ["--pace-mbps", str(args.pace_mbps)]
    if initial:
        probe_args.append("--initial-ack")
    if exists("container", PROBE):
        docker("rm", "-f", PROBE)
    t0 = time.time()
    out = docker("run", "--rm", "--name", PROBE, "--network", NET, "-v", f"{raw}:/out",
                 "xdcc-e1-probe", *probe_args, check=False, stderr=True)
    with open(os.path.join(evid_runs, f"{nick}.probe.log"), "w") as f:
        f.write(out + "\n")
    time.sleep(3)  # let the bot log its close and drop the transfer
    rec = load_record(os.path.join(raw, f"{nick}.json"), nick, start)
    summary = {}
    pcap = os.path.join(raw, f"{nick}.pcap")
    if "offer" in rec and os.path.exists(pcap):
        summary = trim_capture(pcap, rec, os.path.join(evid_runs, f"{nick}.end.pcap"))
    if os.path.exists(pcap):
        os.remove(pcap)
    lines = bot_lines_for(logdir, nick)
    rec["pcap_summary"] = summary
    rec["bot_log_lines"] = lines
    rec.update(cell=label, mirc_dcc64=mirc, run=run_no, ack_width=width, initial_ack=initial,
               cell_start=start)
    with open(os.path.join(evid_runs, f"{nick}.json"), "w") as f:
        json.dump(rec, f, indent=1)
    return make_row(rec)


def make_row(rec):
    """Builds one CSV row from a saved run record."""
    summary = rec.get("pcap_summary") or {}
    lines = rec.get("bot_log_lines") or []
    outcome, recv_kb = classify(lines)
    width, initial, mirc = rec["ack_width"], rec["initial_ack"], rec["mirc_dcc64"]
    start = rec.get("cell_start", rec["resume"])
    written = rec.get("ack_bytes_written") or 0
    # The bot logs ACK bytes read as floor(bytes / 1024) kB. If even the largest
    # count that rounds to it is below what the probe wrote, the bot closed
    # without reading the final ACK frame.
    if recv_kb is None:
        before = None
    else:
        before = int(recv_kb * 1024 + 1023 < written or not rec.get("final_ack_written"))
    ok = bool(rec.get("sha256_ok"))
    if "error" in rec:
        result = "ERROR: " + rec["error"]
    elif ok:
        result = "complete" if not before else "complete, bot closed before reading final ACK"
    elif rec.get("tail_missing"):
        result = f"tail lost ({rec['tail_missing']} bytes)"
    else:
        result = "corrupt"
    t0 = rec.get("started", 0)
    return dict(
        date_utc=datetime.datetime.fromtimestamp(t0, datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        iroffer_commit=IROFFER_COMMIT,
        cell=f"{rec['cell']}/w{width}/init{'on' if initial else 'off'}/dcc64{'on' if mirc else 'off'}",
        mirc_dcc64=mirc, start=start, ack_width=width, initial_ack=int(initial),
        pace_mbps=rec.get("pace_mbps", 0), run=rec["run"],
        nick=rec["nick"], bytes_received=rec.get("bytes_received"), expected_bytes=rec.get("expected_bytes"),
        tail_missing=rec.get("tail_missing"), sha256_ok=int(ok), probe_end=rec.get("end_kind"),
        bot_close=summary.get("bot_close"), close_order=summary.get("close_order", ""),
        bot_closed_before_final_ack=before,
        bot_stream_missing_on_wire=summary.get("bot_stream_missing_on_wire"),
        probe_ack_bytes_written=written,
        bot_tcp_acked_probe_bytes=summary.get("bot_tcp_acked_probe_bytes"),
        bot_read_ack_kb=recv_kb, forcing_64bit_logged=int("forcing 64bit" in outcome),
        bot_outcome=";".join(o.replace("Bytes after", "ACK went backwards warning")
                            for o in outcome if o != "forcing 64bit"),
        end_after_last_data_ms=rec.get("end_after_last_data_ms"), seconds=rec.get("seconds_total"),
        result=result,
    )


def rebuild_csv(evidence):
    runs = os.path.join(evidence, "runs")
    recs = [json.load(open(os.path.join(runs, n))) for n in sorted(os.listdir(runs)) if n.endswith(".json")]
    recs.sort(key=lambda r: r.get("started", 0))
    with open(os.path.join(evidence, "runs.csv"), "w", newline="") as f:
        wr = csv.DictWriter(f, fieldnames=FIELDS)
        wr.writeheader()
        for r in recs:
            wr.writerow(make_row(r))
    print(f"{len(recs)} records")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--data", required=True)
    ap.add_argument("--evidence", required=True)
    ap.add_argument("--rounds", type=int, default=3)
    ap.add_argument("--seed", type=int, default=20261215)
    ap.add_argument("--skip-build", action="store_true")
    ap.add_argument("--keep", action="store_true")
    ap.add_argument("--remove-images", action="store_true")
    ap.add_argument("--pace-mbps", type=float, default=0,
                    help="receiver read rate limit in MB/s for every run; 0 = none")
    ap.add_argument("--bot-debug", type=int, default=0, help="iroffer debug level")
    ap.add_argument("--cells", type=lambda v: [int(x) for x in v.split(",")],
                    help="only these cell indices (0-11, see CELLS in the report)")
    ap.add_argument("--mircs", type=lambda v: [int(x) for x in v.split(",")], default=MIRCS)
    ap.add_argument("--rebuild-csv", action="store_true",
                    help="only rewrite runs.csv from the saved run records")
    a = ap.parse_args()
    if a.rebuild_csv:
        return rebuild_csv(os.path.abspath(a.evidence))
    a.data = os.path.abspath(a.data)
    a.evidence = os.path.abspath(a.evidence)
    os.makedirs(a.evidence, exist_ok=True)
    hashes = ensure_data(a.data)
    ids = {t: docker("image", "inspect", "--format", "{{.Id}}", t) for t in IMAGES} if a.skip_build else build()
    meta = dict(started=datetime.datetime.now(datetime.timezone.utc).isoformat(), images=ids,
                iroffer_commit=IROFFER_COMMIT, data=hashes, seed=a.seed, rounds=a.rounds, pace_mbps=a.pace_mbps,
                bot_debug=a.bot_debug, cells=a.cells, mircs=a.mircs,
                docker=docker("version", "--format", "{{.Server.Version}}"),
                kernel=os.uname().release)
    with open(os.path.join(a.evidence, "setup.json"), "w") as f:
        json.dump(meta, f, indent=1)
    setup_network()
    cells = [(label, start, w, i) for label, start in RESUMES for w in WIDTHS for i in INITIALS]
    rng = random.Random(a.seed)
    csv_path = os.path.join(a.evidence, "runs.csv")
    new = not os.path.exists(csv_path)
    evid_runs = os.path.join(a.evidence, "runs")
    os.makedirs(evid_runs, exist_ok=True)
    try:
        with open(csv_path, "a", newline="") as fcsv:
            wr = csv.DictWriter(fcsv, fieldnames=FIELDS)
            if new:
                wr.writeheader()
            for rnd in range(1, a.rounds + 1):
                for mirc in a.mircs:
                    logdir = os.path.join(a.evidence, "bot", f"round{rnd}-dcc64{'on' if mirc else 'off'}")
                    start_bot(a.data, logdir, mirc, a.bot_debug)
                    order = [c for c in cells if a.cells is None or cells.index(c) in a.cells]
                    rng.shuffle(order)
                    for idx, cell in enumerate(order):
                        nick = f"p{rnd}m{mirc}c{cells.index(cell):02d}"
                        row = run_one(a, hashes, logdir, mirc, cell, rnd, nick, evid_runs)
                        wr.writerow(row)
                        fcsv.flush()
                        print(f"{row['cell']:40} run {rnd}: {row['result']} "
                              f"(probe {row['probe_end']}, bot {row['bot_close']}, {row['bot_outcome']})",
                              flush=True)
                    stop_bot(logdir, a.data, a.bot_debug)
    finally:
        if not a.keep:
            for c in (PROBE, BOT, IRCD):
                if exists("container", c):
                    docker("rm", "-f", c, check=False)
            if exists("network", NET):
                docker("network", "rm", NET, check=False)
            if a.remove_images:
                for t in IMAGES:
                    docker("rmi", t, check=False)


if __name__ == "__main__":
    main()
