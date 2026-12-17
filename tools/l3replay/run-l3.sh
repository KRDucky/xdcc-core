#!/bin/bash
# SPDX-License-Identifier: GPL-3.0-or-later
#
# run-l3.sh: durability level L3 (power-loss replay) of internal/store on one
# filesystem. See README.md. Needs root, dm-log-writes and loop devices, so
# run it only inside a disposable VM: it creates and removes loop devices and
# a device-mapper target, and formats files it creates under WORKDIR.
#
#   run-l3.sh -f ext4|xfs -b L3REPLAY -r REPLAY_LOG -w WORKDIR [-o OUTDIR]
#             [-e EVERY] [-s SIZE_MB] [-m MOUNT_OPTIONS]
#
# 1. A data device (loop file) behind a dm-log-writes target, which logs
#    every write, flush and FUA in completion order to a log device.
# 2. mkfs and mount through the target, then `l3replay workload`, which
#    marks the log after each step whose effect it claims; then unmount.
# 3. Replay points: every flush entry, every FUA entry, every mark, the last
#    entry, and with -e every EVERY-th entry, all from the "mkfs" mark on.
# 4. For each point: discard a replica device, replay entries 0..point onto
#    it with replay-log (xfstests src/log-writes), mount it (journal
#    recovery), run `l3replay verify` with the marks at or before the
#    point, unmount, and run a read-only fsck.
#
# Outputs in OUTDIR: points.tsv (point, verify exit, fsck exit), results.jsonl
# (one verify report per point), marks.txt, env.txt and summary.txt. The
# summary is written even when a point fails to replay, mount or unmount.
# Exit 0 only if every point passed verify and fsck.
set -euo pipefail

usage() {
	echo "usage: run-l3.sh -f ext4|xfs -b L3REPLAY -r REPLAY_LOG -w WORKDIR [-o OUTDIR] [-e EVERY] [-s SIZE_MB] [-m MOUNT_OPTIONS]" >&2
	exit 2
}

FS="" BIN="" RL="" WORK="" OUT="" EVERY=0 SIZE_MB=512 MOPTS=defaults
while getopts f:b:r:w:o:e:s:m: opt; do
	case $opt in
	f) FS=$OPTARG ;;
	b) BIN=$(realpath "$OPTARG") ;;
	r) RL=$(realpath "$OPTARG") ;;
	w) WORK=$OPTARG ;;
	o) OUT=$OPTARG ;;
	e) EVERY=$OPTARG ;;
	s) SIZE_MB=$OPTARG ;;
	m) MOPTS=$OPTARG ;;
	*) usage ;;
	esac
done
[ -n "$FS" ] && [ -x "$BIN" ] && [ -x "$RL" ] && [ -n "$WORK" ] || usage
[ "$(id -u)" = 0 ] || { echo "run-l3.sh: must run as root" >&2; exit 2; }
case $FS in
ext4) MKFS=(mkfs.ext4 -F -q) FSCK=(e2fsck -fn) ;;
xfs) MKFS=(mkfs.xfs -f -q) FSCK=(xfs_repair -n) ;;
*) usage ;;
esac
OUT=${OUT:-$WORK/out-$FS}
mkdir -p "$WORK" "$OUT"
WORK=$(realpath "$WORK")
NAME=l3lw-$FS-$$
MNT=$WORK/mnt-$FS
RMNT=$WORK/rmnt-$FS
mkdir -p "$MNT" "$RMNT"

LOOPS=()
cleanup() {
	umount "$MNT" 2>/dev/null || true
	umount "$RMNT" 2>/dev/null || true
	dmsetup remove "$NAME" 2>/dev/null || true
	for l in "${LOOPS[@]}"; do losetup -d "$l" 2>/dev/null || true; done
	rm -f "$WORK/$FS-data.img" "$WORK/$FS-log.img" "$WORK/$FS-replica.img"
}
trap cleanup EXIT

# Fresh sparse backing files, so every device starts all zeros.
newloop() {
	rm -f "$1"
	truncate -s "$2" "$1"
	LOOP=$(losetup -f --show "$1")
	LOOPS+=("$LOOP")
}

modprobe dm-log-writes
newloop "$WORK/$FS-data.img" "${SIZE_MB}M"
DATA=$LOOP
newloop "$WORK/$FS-log.img" "$((SIZE_MB * 4))M"
LOGDEV=$LOOP
newloop "$WORK/$FS-replica.img" "${SIZE_MB}M"
REPLICA=$LOOP

dmsetup create "$NAME" --table "0 $(blockdev --getsz "$DATA") log-writes $DATA $LOGDEV"
DEV=/dev/mapper/$NAME
"${MKFS[@]}" "$DEV"
dmsetup message "$NAME" 0 mark mkfs
mount -t "$FS" -o "$MOPTS" "$DEV" "$MNT"
MOUNTOPTS=$(findmnt -no OPTIONS "$MNT")
if ! "$BIN" workload -dir "$MNT" -dm "$NAME" >"$OUT/workload.out" 2>"$OUT/workload.err"; then
	echo "run-l3.sh: workload failed:" >&2
	cat "$OUT/workload.err" >&2
	exit 1
fi
umount "$MNT"
dmsetup message "$NAME" 0 mark unmounted
dmsetup remove "$NAME"

RLOG=("$RL" --log "$LOGDEV")
ENTRIES=$("${RLOG[@]}" --num-entries)
entry_of() { "${RLOG[@]}" --find --end-mark "$1" | cut -d@ -f1; }
START=$(entry_of mkfs)

# marks.txt: "<entry> <label>", in log order.
: >"$OUT/marks.txt"
for m in mkfs $(sed -n 's/^MARK //p' "$OUT/workload.out") unmounted; do
	echo "$(entry_of "$m") $m" >>"$OUT/marks.txt"
done

# Replay points.
next_of() { "${RLOG[@]}" --find "--next-$1" --start-entry "$2" 2>/dev/null | cut -d@ -f1; }
: >"$OUT/flush.txt"
: >"$OUT/fua.txt"
for kind in flush fua; do
	e=$START
	while n=$(next_of "$kind" "$e") && [ -n "$n" ]; do
		echo "$n" >>"$OUT/$kind.txt"
		e=$((n + 1))
	done
done
{
	cat "$OUT/flush.txt" "$OUT/fua.txt"
	cut -d' ' -f1 "$OUT/marks.txt"
	echo $((ENTRIES - 1))
	if [ "$EVERY" -gt 0 ]; then seq "$START" "$EVERY" $((ENTRIES - 1)); fi
} | awk -v s="$START" '$1 >= s' | sort -n -u >"$OUT/points.txt"

{
	echo "date=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
	echo "kernel=$(uname -r)"
	echo "os=$(. /etc/os-release && echo "$PRETTY_NAME")"
	echo "fs=$FS"
	echo "mkfs=${MKFS[*]}"
	echo "mkfs_version=$("${MKFS[0]}" -V 2>&1 | head -1)"
	echo "mount_options_given=$MOPTS"
	echo "mount_options=$MOUNTOPTS"
	echo "device_mb=$SIZE_MB"
	echo "log_entries=$ENTRIES"
	echo "mkfs_mark_entry=$START"
	echo "flush_entries=$(wc -l <"$OUT/flush.txt")"
	echo "fua_entries=$(wc -l <"$OUT/fua.txt")"
	echo "marks=$(wc -l <"$OUT/marks.txt")"
	echo "every=$EVERY"
	echo "points=$(wc -l <"$OUT/points.txt")"
	echo "l3replay_sha256=$(sha256sum "$BIN" | cut -d' ' -f1)"
	echo "replay_log_sha256=$(sha256sum "$RL" | cut -d' ' -f1)"
} >"$OUT/env.txt"

: >"$OUT/points.tsv"
: >"$OUT/results.jsonl"

# json_text: stdin as the body of a JSON string. Control characters (tabs,
# newlines, escape sequences in a kernel message) become spaces; backslash
# and quote are escaped.
json_text() { tr '[:cntrl:]' ' ' | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g'; }
# fail_point P WHAT ERRFILE: one failed-point line in results.jsonl.
fail_point() {
	printf '{"point":%d,"ok":false,"violations":["%s: %s"]}\n' "$1" "$2" "$(json_text <"$3")" >>"$OUT/results.jsonl"
}

# The verify column of points.tsv is the verify exit status, or 3 when the
# replica did not mount, 4 when replay-log failed, 5 when it did not
# unmount. A step that leaves the devices in an unknown state (discard,
# unmount) ends the loop; the summary is still written and says so.
pass=0 fail=0 fsckfail=0 aborted=""
while read -r p; do
	if ! blkdiscard "$REPLICA" 2>"$OUT/step.err"; then
		fail_point "$p" "discard failed" "$OUT/step.err"
		fail=$((fail + 1)) aborted="discard failed at point $p"
		break
	fi
	vrc=0 frc=0
	if ! "$RL" --log "$LOGDEV" --replay "$REPLICA" --limit $((p + 1)) >/dev/null 2>"$OUT/step.err"; then
		cat "$OUT/step.err" >>"$OUT/replay.err"
		vrc=4
		fail_point "$p" "replay failed" "$OUT/step.err"
	else
		marks=$(awk -v p="$p" '$1 <= p { print $2 }' "$OUT/marks.txt" | paste -sd, -)
		if ! mount -t "$FS" -o "$MOPTS" "$REPLICA" "$RMNT" 2>"$OUT/step.err"; then
			vrc=3
			fail_point "$p" "mount failed" "$OUT/step.err"
		else
			ls -la --time-style=+ "$RMNT" >"$OUT/pre.ls" 2>&1 || true
			"$BIN" verify -dir "$RMNT" -marks "$marks" -point "$p" >>"$OUT/results.jsonl" 2>>"$OUT/verify.err" || vrc=$?
			[ "$vrc" = 0 ] || cp "$OUT/pre.ls" "$OUT/fail-$p.ls"
			if ! umount "$RMNT" 2>"$OUT/step.err"; then
				fail_point "$p" "unmount failed" "$OUT/step.err"
				fail=$((fail + 1)) aborted="unmount failed at point $p"
				printf '%s\t%s\t%s\n' "$p" 5 - >>"$OUT/points.tsv"
				break
			fi
		fi
	fi
	"${FSCK[@]}" "$REPLICA" >"$OUT/fsck.out" 2>&1 || frc=$?
	[ "$frc" = 0 ] || { fsckfail=$((fsckfail + 1)); cp "$OUT/fsck.out" "$OUT/fsck-$p.out"; }
	if [ "$vrc" = 0 ]; then pass=$((pass + 1)); else fail=$((fail + 1)); fi
	printf '%s\t%s\t%s\n' "$p" "$vrc" "$frc" >>"$OUT/points.tsv"
done <"$OUT/points.txt"
rm -f "$OUT/pre.ls" "$OUT/fsck.out" "$OUT/step.err"

{
	cat "$OUT/env.txt"
	echo "verify_pass=$pass"
	echo "verify_fail=$fail"
	echo "fsck_fail=$fsckfail"
	if [ -n "$aborted" ]; then echo "aborted=$aborted"; fi
} | tee "$OUT/summary.txt"
[ "$fail" = 0 ] && [ "$fsckfail" = 0 ] && [ -z "$aborted" ]
