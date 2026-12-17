# l3replay: durability level L3

Power-loss replay of `internal/store` with
[dm-log-writes](https://docs.kernel.org/admin-guide/device-mapper/log-writes.html),
for acceptance A23 in `docs/DEVELOPMENT_PLAN.md` §4: "recovery converges at
every replay point, and `durable_offset` never exceeds valid data". Results
are in `docs/M9_REPORT.md`, "L3 power-loss replay".

It needs root, loop devices and the `dm-log-writes` target, so it runs only
in a disposable privileged VM, never in CI. `go test ./...` runs only the
unprivileged tests in `l3replay_test.go`, which check the workload and show
the checker catching each kind of broken state.

## Parts

| File | Role |
|---|---|
| `workload.go` | Six transfers through the real store: `a.bin` whole with checkpoints and the rename path; `b.bin` half, worker closed, a restart with a new `Store`, a resume over the overlap, and the hard-link path (F2 `linkat`, F4); `c.bin` left unfinished with data beyond `D`; `d.bin`, whose name another file holds, published as `d (1).bin` after a second F1; `e.bin` and `f.bin`, killed by failpoint after F2 (before F3) and after the hard link (before F4), then finished by a new `Store`'s recovery (rows 2 and 3), so recovery's own writes are logged too. A dm-log-writes mark follows every step whose effect it claims. |
| `verify.go` | The checker, for a replica replayed to one log entry. |
| `run-l3.sh` | The driver: devices, mkfs, workload, replay points, and a replay, mount, verify, unmount and `fsck -n` at each point. |

## What the checker asserts at each replay point

Before recovery, on the state exactly as replayed:

- For every readable sidecar, `durable_offset` is within the size and the
  partial's length, and every byte below it is the expected byte. Content is
  derived from the file name, so stale or zeroed blocks are caught.
- A file at a final name is complete and correct.
- For every mark at or before the point (the call had returned before the
  log entry): `X.ckpt.T` means `D >= T` or the transfer is published or
  finalizing; `pre.synced` means `keep.bin` and `d.bin` are intact.

Recovery and convergence:

- `Recover` twice; the second pass changes no name, length, link count,
  mode or digest.
- `X.published` and `X.recovered` mean the final name exists and no
  partial or sidecar is left. `X.begun` means `X` is published or
  resumable, not an orphan.
- Held states left after recovery must be ones §7.9 and §7.10 allow for
  the point: `Orphan` before `X.begun` (creation interrupted), and
  `FinalConflict` for `d.bin` between its two F1 records (row 4: recovery
  has no conflict policy). Any other held state fails.
- Every transfer not held is resumed from `D` (an orphan is restarted, as a
  host would), finalised, and must publish the expected bytes. A last
  recovery pass must leave only expected names.
- `keep.bin` and `d.bin` never change.

## Running it

Build both binaries on any Linux host, from the repository root (`/bin/`
and `/xfstests-dev/` are in `.gitignore`, so they do not mark later builds
as modified):

```sh
CGO_ENABLED=0 go build -trimpath -o bin/l3replay ./tools/l3replay
# replay-log from xfstests (GPL-2.0), src/log-writes; not vendored here.
git clone https://git.kernel.org/pub/scm/fs/xfs/xfstests-dev.git
gcc -O2 -static -o bin/replay-log xfstests-dev/src/log-writes/{replay-log,log-writes}.c
```

Copy `bin/` and `run-l3.sh` into a disposable VM that has `dm-log-writes`,
`dmsetup`, `losetup`, `blkdiscard`, `e2fsprogs` and `xfsprogs` (the stock
Ubuntu 24.04 cloud image has all of them), then as root:

```sh
./run-l3.sh -f ext4 -b bin/l3replay -r bin/replay-log -w /var/tmp/l3 -o /var/tmp/l3/out-ext4
./run-l3.sh -f xfs  -b bin/l3replay -r bin/replay-log -w /var/tmp/l3 -o /var/tmp/l3/out-xfs
```

A tmpfs `WORKDIR` makes it far faster and changes nothing that is logged or
replayed, since dm-log-writes records the bios above the loop devices. With
it, `-e 1` on ext4 (about 770 points) took under a minute in a 2-vCPU VM;
on a disk-backed file it took several seconds a point.

`-e N` adds every N-th log entry as a replay point (`-e 1` replays every
entry). The output directory holds `summary.txt`, `env.txt` (kernel, mkfs
and mount options, entry and point counts), `points.tsv`, `results.jsonl`
and `marks.txt`, plus the directory listing and fsck output of any failing
point. `points.tsv` has the point, the verify exit status (3: the replica
did not mount, 4: `replay-log` failed, 5: it did not unmount) and the fsck
exit status. A failing replay, mount or unmount is recorded for its point
and the run goes on; a discard or unmount failure, which leaves the devices
in an unknown state, ends the loop, and `summary.txt` is still written with
an `aborted=` line. Exit status 0 means every point passed verify and fsck.

## Limits

A replay is a prefix of the writes in completion order, cut at a chosen
entry. It does not model a device that reorders or tears writes inside its
cache, or one that ignores flushes. Results hold for the kernel, filesystem
and mkfs and mount options recorded, nothing else.
