# SPDX-License-Identifier: GPL-3.0-or-later
"""Summarises E1 run records per cell. Standard library only.

  python3 -I summarise.py runs.csv [more.csv ...]
Prints one Markdown table row per cell, with the outcome over all runs given.
"""
import collections
import csv
import sys


def main():
    rows = []
    for path in sys.argv[1:]:
        with open(path, newline="") as f:
            rows.extend(csv.DictReader(f))
    cells = collections.OrderedDict()
    order = {"fresh": 0, "resume1G": 1, "resume5G": 2}
    for r in sorted(rows, key=lambda r: (int(r["mirc_dcc64"]), order[r["cell"].split("/")[0]],
                                         int(r["ack_width"]), int(r["initial_ack"]), int(r["run"]))):
        cells.setdefault(r["cell"], []).append(r)
    print("| Start | ACK | Initial ACK | `mirc_dcc64` | Runs | Hash OK | Bot forced 64-bit | "
          "Bot close | Closed before final ACK | Tail lost (bytes) | Bot log outcome |")
    print("|---|---|---|---|---|---|---|---|---|---|---|")
    for cell, rs in cells.items():
        start = rs[0]["cell"].split("/")[0]
        n = len(rs)
        ok = sum(int(r["sha256_ok"]) for r in rs)
        forced = sum(int(r["forcing_64bit_logged"]) for r in rs)
        closes = collections.Counter(r["bot_close"] for r in rs)
        # Empty when the bot logged no ACK count for the run (no transfer).
        known = [int(r["bot_closed_before_final_ack"]) for r in rs if r["bot_closed_before_final_ack"] != ""]
        before = f"{sum(known)}/{n}" + (f" ({n - len(known)} unknown)" if len(known) < n else "")
        lost = [int(r["tail_missing"]) for r in rs if int(r["tail_missing"] or 0) > 0]
        tails = f"{len(lost)}/{n}" + (f" ({min(lost):,} to {max(lost):,})" if lost else "")
        outcomes = collections.Counter(r["bot_outcome"] for r in rs)
        print(f"| {start} | {rs[0]['ack_width']} | {'on' if rs[0]['initial_ack'] == '1' else 'off'} | "
              f"{'on' if rs[0]['mirc_dcc64'] == '1' else 'off'} | {n} | {ok}/{n} | {forced}/{n} | "
              f"{', '.join(f'{k} x{v}' for k, v in closes.items())} | {before} | {tails} | "
              f"{'; '.join(f'{k} x{v}' for k, v in outcomes.items())} |")


if __name__ == "__main__":
    main()
