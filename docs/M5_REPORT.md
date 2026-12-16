# M5 report: storage

**Date:** 2026-12-15
**Branch:** `m5-store`
**Package:** `internal/store`
**Authorization:** owner go-ahead for M3 to M11, 2026-12-15, with design decisions delegated.

## What was built

| Part | File | Behaviour |
|---|---|---|
| Confined filesystem | `fs.go` | One directory descriptor per `Store`, opened by `Open`, the only lookup by absolute path. Every other lookup goes through `openat2` with `RESOLVE_BENEATH`, `RESOLVE_NO_SYMLINKS`, `RESOLVE_NO_MAGICLINKS` and `O_NOFOLLOW`. Lookups use `statx` with `AT_SYMLINK_NOFOLLOW`. Publication uses `renameat2(RENAME_NOREPLACE)`, falling back to `linkat` on `EINVAL`. Also `flock(LOCK_EX\|LOCK_NB)`, `fdatasync`, `fsync`, and directory `fsync` (`EINVAL` reported as unsupported). |
| Failpoints | `fs.go` | 23 named steps, among them every CP and F step, the lookups of N and P, and sidecar reads. Each step can fail before acting, fail after acting, crash (stop as a killed process would), or block until released. |
| Sidecar | `sidecar.go` | Version 1 JSON with CRC-32 over the other fields. Unknown fields and versions are refused, and a record with an unknown version is never overwritten. Reads are capped at 64 KiB. A symlink in the sidecar's place counts as corrupt. |
| Worker | `worker.go` | One goroutine per transfer, running jobs strictly in order: `Chunk` (overlap compare at P+V, write at E+W, tail cut at the first new write, overrun refused), `Checkpoint` (rule CE from `machine.PlanCheckpoint`, then CP2 to CP7), `Verify` (SHA-256, MD5, CRC-32), `Finalize` (F0, gate claim, F1 to F6) and `Discard`. When the job channel closes, the worker runs `Checkpoint(Failure)` and releases the lock. The poison flag is set on any sync failure and never cleared. Queued chunks are dropped after the attempt ends. |
| Probe and record | `store.go`, `worker.go` | The §6 probe classification. `Record` keeps the descriptor and lock when publication is unknown. `Record.Probe` only inspects and commits. |
| Recovery | `recover.go` | The seven §7.10 rows, with row 1's repeated F2 classified by the probe. `Recover` scans every finalizing sidecar, and `Begin` runs recovery for its own partial first. `Partials` lists held states without changing anything. |
| L2 model | `durability_model_test.go` | A port of `docs/research/durability_model.py`. The 11 tests assert the same counts the Python prints, including the old designs staying unsafe. |

## Acceptance

| Criterion | Evidence |
|---|---|
| All `SECURITY.md` §6 cases pass on Linux | `TestAttacks`: a symlinked partial, sidecar or final name, a directory as the partial, an extra hard link, and a partial swapped before F2. The swap found a bug, fixed below. |
| Existing target files are never overwritten | `TestConflictPolicies`, `TestAttacks/symlink final`, and recovery row 4 and the repeated-F2 conflict, each checking the existing content. `TestCrashAtEveryStep` checks an unrelated file after every crash. |
| Recovery converges from every failpoint and is idempotent | `TestCrashAtEveryStep` (level L1): a crash at every hit of every step on both publication paths, over 100 crash points. Each is followed by recovery run twice (the directory listing must not change) and a resume to the correct SHA-256. The only allowed hold is `Orphan` for a crash before the first sidecar is durable, which §7.9 specifies. |
| Every row of the §7.9 and §7.10 tables | `TestHeldReasons`, `TestRecoveryRows` (rows 1 to 7, busy, replaced partial, unreadable sidecar), `TestRecoveryCleanupFailures`, `TestPartialsListing` |
| Every F2 result, including an error after the operation acted | `TestF2Results`: success; `EINVAL` (link path); `EEXIST` probed; `EIO` after the rename acted gives `Same`; `Indeterminate` with hand-off, and without a reconciler, startup recovery takes over. Also `TestNoPublicationPath`. |
| Every probe result, with lookups failed by failpoint, and its action | `TestProbeResults` and `TestRepeatedF2InRecovery` |
| Every post-publication failure | `TestPostPublicationFailures`: F3 failed, F3 unsupported, F4 failed, F5 failed, each with the next recovery pass finishing |
| Sync failure followed by every checkpoint trigger | `TestSyncFailureThenEveryTrigger`: failures at CP2, CP4 and CP6, each followed by all five triggers |
| A blocked job, showing task abort does not stop it | `TestBlockedJob` |
| Disk full | `TestDiskFull` (`ENOSPC` by failpoint, then resume from the failure checkpoint) |
| A19: L2 with zero unsafe states | `TestDM*`, numbers identical to the Python model |
| A25: checkpoint eligibility | `TestCheckpointEligibility`: 10,000 random runs. `D` never decreases and never covers unverified bytes. |
| Platform table | `TestPlatformBehaviour` and the full suite on ext4, xfs, btrfs, tmpfs and ZFS; the table is in ARCHITECTURE §7.10 |

**Validation:**
- Local: vet, staticcheck, `go test` and `go test -race` all pass.
- Coverage of `internal/store` is 92.4%.
- The suite takes about 30 s on ZFS, where `TestCrashAtEveryStep` makes real syncs, and under 1 s on tmpfs.

## Bugs found and fixed during M5

1. **A swapped partial name could be published as ours.** F2 acts on names, so an attacker who renames the partial away and puts another file at its name would have had that file published and reported `Completed`. F2 now refuses to run unless P still holds this file's identity. After a successful rename or link, it confirms by lookup that N holds this file; anything else goes through the probe.
2. **Inode reuse on ext4.** ext4 gives a freed inode number to the next file at once. After a crash, a replaced partial can therefore have the inode recorded in the sidecar's `file_id`, and recovery would treat it as ours. The sidecar now records `file_birth`, the `statx` birth time, and identity requires equal birth times; a missing birth time matches only a missing one, never any birth time (second review of PR #9). Where the filesystem gives no birth time at all, row 1's SHA-256 check is the remaining defence when a digest was recorded.

## Choices made

1. **`golang.org/x/sys/unix`** for `openat2`, `renameat2`, `linkat`, `statx` and `flock`. `os.Root` does not offer `RENAME_NOREPLACE` or `RESOLVE_NO_SYMLINKS`.
2. **Jobs carry their own reply channel.** M6 decides how the transfer task consumes results. Tests use `Worker.Do`.
3. **Recovery locks the inode through whichever name holds it.** This is P, or N once P is gone, so two passes cannot overlap even after publication.
4. **`Begin` runs recovery for its partial first**, as §7.10 "New request" requires.
5. **A held partial that §7.9 does not name** gets an explicit reason. `NotRegular` covers a directory, device or symlink at the partial's name, and `ForeignOwner` a partial owned by another user. Neither is resumed or deleted.

## Not done here

- **The reconciler goroutine, its schedule and its budget** belong to M6. M5 supplies `Record`, `Record.Probe` and the hand-off channel.
- **L3 power-loss replay** is M9.
- **Network filesystems and FUSE** are untested, so no claim is made for them.
