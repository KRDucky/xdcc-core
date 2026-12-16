# M9 report: large files, hostile peers and power loss

**Branch:** `m9-l3` (this section)
**Authorization:** owner go-ahead for M3 to M11, 2026-12-15, with design decisions delegated.

## L3 power-loss replay

**Date:** 2026-12-16
**Acceptance:** A23, "L3 on ext4 and xfs: recovery converges at every replay point, and `durable_offset` never exceeds valid data".
**Result:** met on ext4 and xfs, Linux 6.8, default mkfs and mount options, and on ext4 with `data=writeback`. Every log entry after mkfs was a replay point, and every point passed. No durability bug was found in `internal/store`.

### Method

The harness is `tools/l3replay` (workload and checker in Go, driver `run-l3.sh`, rerun instructions in its `README.md`). It follows the plan's L3 row (`DEVELOPMENT_PLAN.md` §3.7) and reuses the kernel's [dm-log-writes](https://docs.kernel.org/admin-guide/device-mapper/log-writes.html) target and the `replay-log` tool from xfstests `src/log-writes`, as xfstests' own `generic/482` does.

1. A data device behind a `log-writes` target, which records every write, flush and FUA in completion order on a log device. mkfs and mount go through the target.
2. The workload runs the real store (`Store.Begin`, chunk, checkpoint, verify and finalize jobs, `Recover`) and writes a mark into the log after every call whose effect it claims. It has six transfers:

   | Transfer | What it exercises |
   |---|---|
   | `a.bin` | Whole download, a checkpoint every 256 KiB, verify, publication by `RENAME_NOREPLACE` (F0 to F6) |
   | `b.bin` | Half a download, worker closed (its `Failure` checkpoint), a new `Store` as after a restart, resume over the 4 KiB overlap, publication by the hard-link path (F2 `linkat`, then F4), forced by failing `RENAME_NOREPLACE` with `EINVAL` |
   | `c.bin` | Started first and never finished: its last 100 KiB are written after its last checkpoint, and the process exits with the worker open |
   | `d.bin` | Its name is held by another file: F1 for `d.bin`, F2 conflict, a second F1 and publication as `d (1).bin` |
   | `e.bin` | Process killed by failpoint after F2, before F3; a new `Store`'s recovery finishes it (row 2) |
   | `f.bin` | Hard-link path, killed after the link, before F4; recovery finishes it (row 3) |

   `keep.bin` and the `d.bin` that blocks `d.bin`'s name are written and synced first. The process-kill failpoints are only there to make recovery's own writes part of the log: the power-loss points are the log entries.
3. Replay points: every log entry from the `mkfs` mark to the end (`-e 1`), which includes every flush, every FUA and every mark.
4. At each point: discard a replica device, replay entries 0 to the point onto it, mount it (journal recovery), run `l3replay verify` with the marks at or before the point, unmount, and run `e2fsck -fn` or `xfs_repair -n`.

The checker asserts, on the state exactly as replayed and before anything changes it:

- **`durable_offset` never exceeds valid data.** For every readable sidecar, `D` is within the size and the partial's length, and every byte below `D` is the expected byte. File content is derived from the file's name, so stale, zeroed or misplaced blocks are caught.
- A file at a final name is complete and correct.
- Every mark's claim holds: a checkpoint that returned with `D = T` before the point gives a sidecar with `D >= T` (or a transfer already finalizing or published); a sidecar exists once `Begin` returned; the synced outside files are intact.

Then, for **convergence**:

- `Recover` runs twice, and the second pass changes no name, length, link count, mode or digest.
- A transfer whose `Completed` (or post-crash recovery) returned before the point is published with nothing left behind.
- Held states must be ones §7.9 and §7.10 specify for the point; any other fails. Two occurred: `Orphan`, only before `Begin` returned (creation interrupted before the first sidecar was durable), and `FinalConflict` for `d.bin`, between its first and second F1 (row 4: recovery has no conflict policy and changes nothing).
- Every transfer not held is then resumed from `D` (an orphan is first restarted from zero, as a host would decide), finalised, and must publish the expected bytes; resuming also re-reads and compares the overlap below `D`. A last recovery pass must leave only expected names.
- `keep.bin` and the other `d.bin` never change.

`l3replay_test.go` runs the workload and checker on an ordinary directory under `go test ./...` and shows the checker catching each kind of broken state: a wrong byte below `D`, a partial shorter than `D`, a torn or lost published file, a checkpoint claim not met, a lost sidecar, a changed outside file, and a leftover. The replay itself needs root and runs only in a VM.

### Environment

| Item | Value |
|---|---|
| Runner | Disposable KVM guest (2 vCPU, 4 GiB), created and removed by the host's VM test runner |
| OS and kernel | Ubuntu 24.04.5 LTS, Linux `6.8.0-147-generic` |
| Devices | Loop devices on a tmpfs inside the guest: data and replica 512 MiB, log 2 GiB. dm-log-writes records the bios above the loop device, so the backing store affects speed only. |
| `replay-log` | xfstests `src/log-writes` at commit `71641219a506ac62bfa231592394265ca812670e`, built static |
| ext4 | `mkfs.ext4 -F -q` (e2fsprogs 1.47.0), mounted `rw,relatime` (default `data=ordered`), and a second run with `data=writeback` |
| xfs | `mkfs.xfs -f -q` (xfsprogs 6.6.0), mounted `rw,relatime,attr2,inode64,logbufs=8,logbsize=32k,noquota` |

### Results

| Filesystem | Log entries | Flush | FUA | Marks | Replay points | Verify pass | fsck clean |
|---|---|---|---|---|---|---|---|
| ext4 (`data=ordered`) | 876 | 97 | 175 | 32 | 769 | 769 | 769 |
| ext4 (`data=writeback`) | 876 | 97 | 175 | 32 | 769 | 769 | 769 |
| xfs | 411 | 96 | 174 | 32 | 270 | 270 | 270 |

What the points covered, per filesystem (ext4 `data=ordered` / xfs):

| Observation | ext4 | xfs |
|---|---|---|
| Sidecars with `D > 0` whose bytes below `D` were compared | 1157 | 392 |
| Partials longer than `D` (unsynced tail, cut on resume) | 297 | 91 |
| Recovery row 1 (republish) | 30 | 11 |
| Recovery row 2 (published, cleanup) | 50 | 10 |
| Recovery row 3 (two names) | 18 | 7 |
| Recovery row 4 (`FinalConflict` on `d.bin`, held) | 21 | 6 |
| `Orphan` before `Begin` returned, restarted | 35 | 12 |
| `c.bin` resumed from `D` and published | 738 | 257 |

No point had a sidecar with `D` beyond its partial's length or valid data, a torn published file, a lost checkpoint or publication that had been reported, a held state the spec does not allow, a second recovery pass that changed anything, or a transfer that failed to converge. Rows 5 to 7 did not occur: they need a lost name or a failed lookup, which a prefix of writes on these filesystems did not produce.

A trial run before the final one (flush, FUA and mark points only, 169 points on ext4) failed at 2 points. Both were the checker treating the temporary sidecar left by `d.bin`'s interrupted second F1 as garbage, while `d.bin` was held at row 4. Recovery holds such a partial unchanged by design, and resume or restart removes the temporary file, so the checker now allows it for held transfers. It was not a store bug.

**Evidence:** `l3replay` reports for every point, the marks with their log entries, and the environment, kept outside the repository with the run's logs.

### What this does and does not show

- It shows the store's ordering (CP2 before CP3 to CP6, F0 and F1 before F2, directory syncs) on these kernel and filesystem versions: at every prefix of the completed writes, the on-disk state is one the recovery table handles, and nothing synced and acknowledged is lost.
- A replay is a prefix of the writes in completion order. It does not model a device that reorders writes inside its cache between flushes, tears a write, or ignores flushes; the L2 model covers reordering at the logic level only. It says nothing about other filesystems, kernels or mkfs and mount options.
- Recovery's own writes are under replay only where the workload ran recovery (`e.bin`, `f.bin`); the recovery and resume the checker runs on each replica are not themselves logged.

### Left open

- **Permissions of a held partial after F0.** F0 sets the final mode before F1. If power is lost after F1 and recovery holds the partial (row 4, seen here for `d.bin`), the partial keeps the final mode, group-readable by default, until the host decides. The worker restores the private mode on a failed or cancelled finalisation, but recovery changes nothing in a held state. This is not a durability issue; whether recovery should restore the private mode for rows 4 to 6 is a design question for the owner.
- L3 runs nightly or before a release on a privileged runner (`DEVELOPMENT_PLAN.md` §3.5); there is no such runner in CI yet.
