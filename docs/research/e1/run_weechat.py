# SPDX-License-Identifier: GPL-3.0-or-later
"""Optional E1 sender matrix: WeeChat (headless) as the DCC sender.

Research artifact, standard library only. Uses the images, network, data, and
probe of run_matrix.py. Per run, a fresh WeeChat container joins the local ircd
and offers the generated file to the probe with /dcc send; the probe accepts,
optionally resumes, and ACKs with the chosen width.

  python3 -I run_weechat.py --data DIR --evidence DIR [--rounds 3]
"""
import argparse
import csv
import datetime
import json
import os
import random
import re
import sys
import time

sys.dont_write_bytecode = True

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import pcaptrim  # noqa: E402
import run_matrix as rm  # noqa: E402

SENDER = "xdcc-e1-weechat"
SENDER_NICK = "wsend"
CELLS = [("fresh", 0, 4), ("fresh", 0, 8), ("resume5G", 5 * rm.GIB, 4), ("resume5G", 5 * rm.GIB, 8)]
FIELDS = ["date_utc", "sender", "cell", "start", "ack_width", "run", "nick", "bytes_received",
          "expected_bytes", "tail_missing", "sha256_ok", "probe_end", "bot_close", "close_order",
          "bot_stream_missing_on_wire", "probe_ack_bytes_written", "sender_tcp_acked_probe_bytes",
          "sender_messages", "seconds", "result"]


def start_sender(nick):
    if rm.exists("container", SENDER):
        rm.docker("rm", "-f", SENDER)
    cmds = ";".join([
        "/set xfer.file.auto_accept_files off",
        f"/server add e1 {rm.IRCD}/6667 -notls",
        f"/set irc.server.e1.nicks {SENDER_NICK}",
        "/set irc.server.e1.autojoin #e1",
        "/connect e1",
        f"/wait 15s /command -buffer irc.server.e1 irc /dcc send {nick} /data/{rm.FILE_NAME}",
    ])
    rm.docker("run", "-d", "--name", SENDER, "--network", rm.NET,
              "-v", f"{os.path.join(ARGS.data, 'files')}:/data:ro", "xdcc-e1-weechat", "-r", cmds)


def run_one(cell, run_no, nick, hashes, evid_runs):
    label, start, width = cell
    raw = os.path.join(ARGS.data, "raw")
    os.makedirs(raw, exist_ok=True)
    for p in os.listdir(raw):
        os.remove(os.path.join(raw, p))
    start_sender(nick)
    probe_args = ["--nick", nick, "--bot", SENDER_NICK, "--offer-only", "--offer-timeout", "90",
                  "--ack-width", str(width), "--expect-size", str(rm.SIZE),
                  "--expect-sha256", hashes["sha256_from"][str(start)],
                  "--capture", f"/out/{nick}.pcap", "--out", f"/out/{nick}.json",
                  "--grace", "200", "--chown", f"{os.getuid()}:{os.getgid()}"]
    if start:
        probe_args += ["--resume", str(start)]
    if rm.exists("container", rm.PROBE):
        rm.docker("rm", "-f", rm.PROBE)
    out = rm.docker("run", "--rm", "--name", rm.PROBE, "--network", rm.NET, "-v", f"{raw}:/out",
                    "xdcc-e1-probe", *probe_args, check=False)
    with open(os.path.join(evid_runs, f"{nick}.probe.log"), "w") as f:
        f.write(out + "\n")
    time.sleep(5)
    slog = rm.docker("logs", SENDER, check=False)
    with open(os.path.join(evid_runs, f"{nick}.weechat.log"), "w") as f:
        f.write(slog + "\n")
    rm.docker("stop", "-t", "10", SENDER, check=False)
    rm.docker("rm", "-f", SENDER, check=False)
    rec_path = os.path.join(raw, f"{nick}.json")
    with open(rec_path) as f:
        rec = json.load(f)
    pcap = os.path.join(raw, f"{nick}.pcap")
    summary = {}
    if "offer" in rec and os.path.exists(pcap):
        summary = pcaptrim.summarise(pcap, rec, os.path.join(evid_runs, f"{nick}.end.pcap"))
    if os.path.exists(pcap):
        os.remove(pcap)
    xfer = [l for l in slog.splitlines() if re.search(r"xfer|dcc|DCC", l)]
    rec.update(pcap_summary=summary, sender_log_lines=xfer, cell=label, run=run_no, sender="weechat")
    with open(os.path.join(evid_runs, f"{nick}.json"), "w") as f:
        json.dump(rec, f, indent=1)
    os.remove(rec_path)
    ok = bool(rec.get("sha256_ok"))
    if "error" in rec:
        result = "ERROR: " + rec["error"]
    elif ok:
        result = "complete"
    elif rec.get("tail_missing"):
        result = f"tail lost ({rec['tail_missing']} bytes)"
    else:
        result = "corrupt"
    msgs = [re.sub(r"^.*?(xfer|DCC)", r"\1", l).strip() for l in xfer
            if re.search(r"(sent|failed|completed|aborted|resum|accept)", l, re.I)]
    return dict(
        date_utc=datetime.datetime.fromtimestamp(rec.get("started", 0), datetime.timezone.utc)
        .strftime("%Y-%m-%dT%H:%M:%SZ"),
        sender="weechat-headless 4.6.3-1 (Debian trixie)", cell=f"{label}/w{width}", start=start,
        ack_width=width, run=run_no, nick=nick, bytes_received=rec.get("bytes_received"),
        expected_bytes=rec.get("expected_bytes"), tail_missing=rec.get("tail_missing"),
        sha256_ok=int(ok), probe_end=rec.get("end_kind"), bot_close=summary.get("bot_close"),
        close_order=summary.get("close_order"),
        bot_stream_missing_on_wire=summary.get("bot_stream_missing_on_wire"),
        probe_ack_bytes_written=rec.get("ack_bytes_written"),
        sender_tcp_acked_probe_bytes=summary.get("bot_tcp_acked_probe_bytes"),
        sender_messages=" | ".join(msgs)[:400], seconds=rec.get("seconds_total"), result=result)


def main():
    global ARGS
    ap = argparse.ArgumentParser()
    ap.add_argument("--data", required=True)
    ap.add_argument("--evidence", required=True)
    ap.add_argument("--rounds", type=int, default=3)
    ap.add_argument("--seed", type=int, default=20261218)
    ap.add_argument("--keep", action="store_true")
    ARGS = ap.parse_args()
    ARGS.data = os.path.abspath(ARGS.data)
    ARGS.evidence = os.path.abspath(ARGS.evidence)
    os.makedirs(ARGS.evidence, exist_ok=True)
    hashes = rm.ensure_data(ARGS.data)
    rm.docker("build", "-q", "-t", "xdcc-e1-weechat", os.path.join(HERE, "weechat"))
    for tag, sub in [("xdcc-e1-ircd", "ircd"), ("xdcc-e1-probe", "probe")]:
        rm.docker("build", "-q", "-t", tag, os.path.join(HERE, sub))
    ids = {t: rm.docker("image", "inspect", "--format", "{{.Id}}", t)
           for t in ("xdcc-e1-weechat", "xdcc-e1-ircd", "xdcc-e1-probe")}
    with open(os.path.join(ARGS.evidence, "setup.json"), "w") as f:
        json.dump(dict(started=datetime.datetime.now(datetime.timezone.utc).isoformat(), images=ids,
                       data=hashes, rounds=ARGS.rounds, seed=ARGS.seed), f, indent=1)
    rm.setup_network()
    evid_runs = os.path.join(ARGS.evidence, "runs")
    os.makedirs(evid_runs, exist_ok=True)
    rng = random.Random(ARGS.seed)
    try:
        with open(os.path.join(ARGS.evidence, "runs.csv"), "w", newline="") as fcsv:
            wr = csv.DictWriter(fcsv, fieldnames=FIELDS)
            wr.writeheader()
            for rnd in range(1, ARGS.rounds + 1):
                order = CELLS[:]
                rng.shuffle(order)
                for cell in order:
                    nick = f"w{rnd}c{CELLS.index(cell)}"
                    row = run_one(cell, rnd, nick, hashes, evid_runs)
                    wr.writerow(row)
                    fcsv.flush()
                    print(f"{row['cell']:16} run {rnd}: {row['result']} (probe {row['probe_end']}, "
                          f"sender {row['bot_close']}) {row['sender_messages'][:160]}", flush=True)
    finally:
        if not ARGS.keep:
            for c in (rm.PROBE, SENDER, rm.IRCD):
                if rm.exists("container", c):
                    rm.docker("rm", "-f", c, check=False)
            if rm.exists("network", rm.NET):
                rm.docker("network", "rm", rm.NET, check=False)


if __name__ == "__main__":
    main()
