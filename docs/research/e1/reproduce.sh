#!/bin/sh
# SPDX-License-Identifier: GPL-3.0-or-later
# Reproduces every E1 run set in docs/E1_REPORT.md, in order.
#   sh reproduce.sh DATA_DIR EVIDENCE_DIR
# Set E1_SKIP_WEECHAT=1 to skip the optional WeeChat set W.
# DATA_DIR needs about 7 GiB free plus room for one raw capture (up to ~250 MB).
# Needs Docker ("docker --context default") and Python 3. The images are built
# on the default network; every run happens on an --internal network.
set -eu
data=$1
evid=$2
here=$(cd "$(dirname "$0")" && pwd)
mkdir -p "$evid/a-unpaced" "$evid/d-debug" "$evid/b-unpaced" "$evid/c-paced200" "$evid/w-weechat"
# A and B: the iroffer matrix, receiver at full speed, 3 rounds each.
# (The recorded A used an earlier probe that stopped reading after a failed
# ACK write; B and later use the probe in this directory.)
python3 -I "$here/run_matrix.py" --data "$data" --evidence "$evid/a-unpaced" --rounds 3 --seed 20261215
# D: one round with iroffer debug level 55, to log the bot's ACK values.
python3 -I "$here/run_matrix.py" --data "$data" --evidence "$evid/d-debug" --rounds 1 --bot-debug 55
python3 -I "$here/run_matrix.py" --data "$data" --evidence "$evid/b-unpaced" --rounds 3 --seed 20261216
# C: the iroffer matrix with the receiver reading at 200 MB/s.
python3 -I "$here/run_matrix.py" --data "$data" --evidence "$evid/c-paced200" --rounds 3 --seed 20261217 \
    --pace-mbps 200 --skip-build
# W: optional sender matrix, WeeChat headless. A failure here is reported, and
# the script exits non-zero, but only after the summaries of A, B and C.
w_status=0
if [ "${E1_SKIP_WEECHAT:-0}" = 1 ]; then
    echo "skipping the optional WeeChat set W (E1_SKIP_WEECHAT=1)"
elif ! python3 -I "$here/run_weechat.py" --data "$data" --evidence "$evid/w-weechat" --rounds 3; then
    w_status=1
    echo "warning: the optional WeeChat set W failed; see the output above" >&2
fi
python3 -I "$here/summarise.py" "$evid/a-unpaced/runs.csv" "$evid/b-unpaced/runs.csv"
python3 -I "$here/summarise.py" "$evid/c-paced200/runs.csv"
exit "$w_status"
