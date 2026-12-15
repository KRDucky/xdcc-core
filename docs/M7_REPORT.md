# M7 report: resume

**Date:** 2026-12-15
**Branch:** `m7-resume`
**Packages:** `xdcc` (root); additions to `internal/store`, `proto` tests
**Authorization:** owner go-ahead for M3 to M11, 2026-12-15, with design decisions delegated.
**Done criterion:** "§4 fully passes. Demonstrated by a recorded test run." The recorded run is below. Every result is from the **simulated** bots (`spec-1994` and `iroffer-like`) and supports no real-world compatibility claim (§4).

## What was built

| Part | File | Behaviour |
|---|---|---|
| Resume policy | `resume.go`, `config.go`, `request.go` | `ResumeAuto(overlap)`, `ResumeNever()`, `ResumeAsk()` on `Config.Resume`, overridden per request by `WithResumePolicy`. The policy governs a partial that existed before the transfer; a transfer always resumes its own. The zero value is `ResumeAuto(64 KiB)`, and an overlap of 0 turns the comparison off. |
| Host decision | `resume.go`, `status.go`, `events.go`, `task.go` | Under `ResumeAsk`, `EventResumeDecisionRequired` and `StateAwaitingDecision`, with the partial in `Status.Decision`. `Transfer.DecideResume` takes resume, restart from zero, or abort; a decision given early is kept. `Timeouts.Decision` (300 s) ends a silent wait with `ResumeDecisionTimeout`, partial kept. No subscriber is needed (OE-13). The machine's timers wait while the host decides. |
| Held partials | `resume.go`, `types.go` | Under `ResumeAsk` a held partial that is safe to restart (orphan, corrupt sidecar, shorter than its checkpoint, longer than the size, identity mismatch, sidecar alone) goes to the host, which may restart or abort it, never resume it. Other holds, and every hold under the other policies, stay held (§7.9). The hold reasons are exported. |
| Restart | `internal/store/store.go` | `Store.Restart` deletes the partial, its sidecar and a leftover temporary sidecar, refusing busy, foreign, non-regular, multiply linked, unknown-version and publishing partials. |
| Senders without RESUME | `task.go` | After a missed ACCEPT the transfer stops asking: this and every later attempt deletes its own partial and starts from zero. The 1994 DCC has no RESUME. |
| Retry progress | `task.go` | The retry budget counts only new ground: how far an attempt passes the furthest position reached before. |
| Shutdown | `client.go` | Waits for transfers still draining up to the deadline, and lists those whose storage job is still running as `StorageBusy`. |

## Bugs found by the M7 tests

| Bug | Found by | Fix |
|---|---|---|
| Retry loop: a sender with no RESUME that reset at the same offset every attempt was retried for ever. Each attempt restarted from zero and moved the same bytes, which the budget counted as progress. | `TestFaultSweep` (3 of 200 runs reached 134 to 205 attempts) | Progress is new ground only; a missed ACCEPT is remembered for the transfer. `TestNoRetryLoopWithoutResume` reproduces it (110 attempts in 30 s without the fix). |
| A spec-1994 resume failed every time: the bot never answers RESUME, and the next attempt asked again | `TestResumeAtSeededOffsets` | Restart from zero after a missed ACCEPT |
| Shutdown could wait for ever: its deadline timer fires once, and a second wait on it never returned | Review while adding the draining wait | An `expired` flag |
| `StorageBusy` was always empty: a hard shutdown closes `taskDone`, which the report used to mean "storage done" | `TestShutdownReportsStorageBusy` | Uses the worker's busy flag |
| A kill during creation left `Held(Orphan)` with no way out but deleting files by hand | `TestProcessKills` | Host decision for held partials (above) |
| `ConflictPolicy` had no `String` method, against the enum convention | `TestNoOverwrite` | Added |
| The public `HeldReason` had no exported values, so a host could not name one | `TestProcessKills` | Exported |

## Acceptance (DEVELOPMENT_PLAN §4)

Counts are the plan's with `XDCC_ACCEPTANCE=1`. A plain `go test` runs a tenth of them, and `-short` fewer still. CI runs the full counts on `main` and on demand (job "Acceptance (full counts)").

| ID | Criterion | Test | Result |
|---|---|---|---|
| A1 | Clean download, 1,000 runs, 0 B to 256 MiB | `TestCleanDownloads`: 0, 1, 1,023 to 1,025 B, 64, 128 and 256 MiB, the rest log-uniform to 16 MiB, both profiles | Pass, 1,000 runs |
| A2 | 1,000 seeded disconnects | `TestResumeAtSeededOffsets`: reset and FIN at random offsets, both profiles | Pass, 1,000 runs |
| A3 | 200 process kills at random points and every failpoint | `TestProcessKills`: the test binary re-runs itself as the client and is killed with SIGKILL, at each of the 23 store steps (held there by a blocking failpoint) and at 200 random times; a new client recovers and finishes, settling an orphan by host decision | Pass, 223 kills |
| A4a | 10,000 fault runs, 0 bad `Completed` | `TestFaultSweep`: one or two of 23 faults at random offsets and attempts, with and without a digest | Pass, 10,000 runs: 0 bad `Completed`, 0 unspecific failures |
| A4b | 1,000 corruptions with a digest, 100% `HashMismatch` | `TestTrustedDigest`: same-length corruption and substitution; one in ten clean, reporting `Sha256HostSupplied` | Pass, 1,000 runs: 900 `HashMismatch`, 100 clean at `Sha256HostSupplied` |
| A4c | 100 corruptions with no digest, `SizeOnly` | `TestSizeOnlyBoundary` (spec-1994, which sends no MD5) | Pass, 100 runs, all `SizeOnly` |
| A5 | No overwrite | `TestNoOverwrite`: fail and rename policies, existing file unchanged | Pass |
| A6 | Containment | `TestContainment`: 8 traversal and device names; nothing written outside | Pass |
| A7 | SSRF, 0 connection attempts | `TestSSRFDestinations`: 22 destinations from SECURITY.md §4 under the default policy, counted at `Config.Dial` | Pass |
| A8 | Unsolicited | `TestUnsolicited`: a third-party offer and an unsolicited ACCEPT; exactly one connection and one file | Pass |
| A9 | Changed content on resume | `TestChangedContentOnResume`: inside the overlap `ResumeMismatch` with the partial byte-identical; outside with a digest `HashMismatch`; outside without, `Completed` at `SizeOnly` | Pass |
| A10 | Cancel | `TestCancelInEachState` (M6: link wait, awaiting offer, connecting, receiving) and `TestCancelInResumeStates` (queued, resume requested, verifying the overlap, awaiting decision, retry wait), with no consumer, within 2 s, no task left; `TooLate` after the claim in `TestCancelRacesGateClaim` | Pass |
| A11 | Robustness | `TestHostileServer`: an offer flood from the bot and 500 other nicks, malformed CTCP and DCC, NULs and binary noise, mid-transfer, and the 1 MB line refused at the link boundary; fuzzing as in M1 (CI fuzz job) | Pass |
| A12 | Under 64 MiB for 1 GiB | `TestMemoryBound`: peak RSS of a child process (`getrusage`) | Pass: peak RSS 17.0 MiB for 1 GiB (14.6 MiB in an earlier run) |
| A13 | Determinism, 100 repeats | `TestDeterminism` | Pass, 100 repeats |
| A14 | Specific `ErrorKind` per failure | `TestFailures` (M6) per scenario, and every failure of `TestFaultSweep` checked not to be `Internal` | Pass |
| A15 | 90% coverage in proto, policy, machine, store | `go test -cover` | proto 95.2%, policy 90.7%, machine 97.0%, store 90.1% |
| A16 | §7.6 edge-case table end to end | `TestAccountingEdgeTable`: all 9 rows, checking the RESUME position, `V` and `W`, and no connection for the complete partial with overlap off | Pass |

M7's required tests map as: seeded disconnects A2; process kill A3; changed content A9; wrong ACCEPT position and port, missing ACCEPT, and an ACCEPT naming `file.ext` in `TestAcceptFaults`; partials smaller than the overlap, as long as the file and longer than the size in `TestPartialSizes` and A16; zero-length file in A16 and `TestZeroLength`.

OT-12 (resume decision timeout), open after M6, is `TestResumeDecisionTimeout`. OT-17 now runs 10,000 races at the plan's counts.

## Recorded run

`XDCC_ACCEPTANCE=1 go test -count=1 -timeout 170m -v .` at commit `27ba94f`, Go 1.27.5, Linux 7.3.0, 24 CPUs, download directories on ZFS. Started 2026-12-15 16:48:27 UTC, ended 17:03:47; 919 s; exit 0. Every test in the root package passed, among them every acceptance test above at the plan's counts. OT-17 moved onto the acceptance counts after that commit, and was run on its own with 10,000 races: pass, 65 s.

The log (each test's result, the memory measurement, timings) is kept as `m7-acceptance-27ba94f.log` in the evidence store. The full counts can be re-run in CI with the "Acceptance (full counts)" job.

## Not done in M7

- OT-31 (shutdown with recovery jobs queued and running), open since M6.
- The owner's review of the public API draft (M6 "Done"). M7 adds `ResumePolicy`, `ResumeDecision`, `Transfer.DecideResume`, `StateAwaitingDecision`, `EventResumeDecisionRequired`, `Status.Decision`, `Timeouts.Decision` and the `Held*` values to that draft.
- Behaviour above 4 GiB, passive DCC and IPv6 are M8 and M9, as planned.
