# SPDX-License-Identifier: GPL-3.0-or-later
"""Prints a Markdown verification table from one or more run_check.py results.csv files.

  python3 -I summarise.py results.csv [more.csv ...]

One row per cell: runs, outcome counts, hash checks passed, median MB/s,
sender exit codes, the end of the (last) data connection, how long after the
last byte the sender closed (median ms) and the offer form.
"""
import collections
import csv
import statistics
import sys


def main():
    rows = []
    for p in sys.argv[1:]:
        with open(p, newline="") as f:
            rows += list(csv.DictReader(f))
    cells = collections.OrderedDict()
    for r in rows:
        cells.setdefault(r["cell"], []).append(r)
    print("| Cell | Runs | Outcome | Hash OK | Median MB/s | Sender exit | Data end | Close after last byte (ms) "
          "| Offer (ip form/port/token) |")
    print("|---|---|---|---|---|---|---|---|---|")
    for cell, rs in cells.items():
        outs = collections.Counter(r["outcome"] for r in rs)
        out = "; ".join(f"{k} x{v}" if v > 1 else k for k, v in outs.items())
        ok = sum(r["sha256_ok"] == "True" for r in rs)
        hashes = "n/a" if all(r["outcome"] == "unsupported" for r in rs) else f"{ok}/{len(rs)}"
        closes = [float(r["close_after_full_ms"]) for r in rs
                  if r["close_after_full_ms"] not in ("", "None")]
        close = f"{statistics.median(closes):.0f}" if closes else "-"
        speeds = [float(r["mbytes_per_s"]) for r in rs if r["mbytes_per_s"] not in ("", "None")]
        med = f"{statistics.median(speeds):.0f}" if speeds else "-"
        exits = ",".join(sorted({r["sender_exit"] for r in rs}))
        ends = ",".join(sorted({r["end_kind"].split(" / ")[-1] or "-" for r in rs}))
        tokens = sorted({r["token"] for r in rs if r["token"] not in ("", "None")})
        forms = sorted({f"{r['ip_form'] or '-'}/{r['port'] or '-'}" for r in rs})
        offer = ", ".join(forms) + (f"/token {','.join(tokens)}" if tokens else "")
        if offer == "-/-":
            offer = "-"
        print(f"| {cell} | {len(rs)} | {out} | {hashes} | {med} | {exits} | {ends} | {close} | {offer} |")


if __name__ == "__main__":
    main()
