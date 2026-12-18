# M9 report: large files, hostile peers and power loss

**Date:** 2026-12-16
**Authorization:** owner go-ahead for M3 to M12, 2026-12-15, with design decisions delegated.

M9 was split into parts on separate branches. Each part has its own section.

## Large files and ACK modes

**Branch:** `m9-large`, on `main` at `1402921`.
**Scope:** ACK policies, acceptance A20 to A22 (`DEVELOPMENT_PLAN.md` §4).

### What was built

| Part | File | Behaviour |
|---|---|---|
| ACK policy | `ack.go`, `config.go`, `request.go`, `client.go` | `AckPolicy{Width, Initial}`, with `AckWidth` `AckWidthAuto` (rule D9: 4 bytes up to `0xFFFFFFFF`, 8 above), `AckWidth4` and `AckWidth8`. `Initial` sends one ACK of the request position before any data, never for a zero-length file. The zero value is the default (`DefaultAckPolicy`). Set on `Config.Ack`, overridden per request by `PackRequest.WithAckPolicy`. An unknown width fails `NewClient`, and `Request` with `PolicyRefused`. |
| ACK writer | `dcc.go`, `task.go` | Takes the width from the policy and the size, and starts its cell at the request position `P`, so nothing at or below `P` is ever sent (§10 rule 2) unless the policy asks for the initial ACK. 4-byte frames above 4 GiB carry the low word. |
| Simulator | `internal/sim` | `Bot.AckReports` returns, per ended transfer, the sender's view in §11.3's terms: `GuessedWide` (forced 8-byte), `FinalCorrect` (`lastack == size`), and `Early` (`lastack >= size` too early). `Early` is decided the first time the high-water mark reaches the size: an honest receiver never acknowledges more than the size, nor more than was handed to the socket. The model replay (`TestAckModelReplay`) checks that this agrees with the model's own test in all twelve rows. The iroffer MD5 of seeded content is computed once per pack. |

ACKs remain advisory. No policy can make a transfer complete falsely, because completion is decided locally (`ARCHITECTURE.md` §7.5).

### How to run

The large tests generate their packs (`sim.Seeded`), so only the receiving side writes to disk, one file at a time, deleted when each test ends. They need up to 18 GiB free in `TMPDIR` and run only with `XDCC_LARGE=1`; a test without room skips itself and says how much it needs. Default `go test ./...` is unaffected.

```sh
export TMPDIR=<a directory on a disk with 18 GiB free>
XDCC_LARGE=1 go test -count=1 -timeout 90m -v \
  -run '^(TestAckModesIroffer|TestLargeTransfer|TestResumeAcross4GiB)$' .
```

The default-run tests for this part are `TestAckPolicyFrames`, `TestAckPolicyValidation` and `TestAckPolicyOnTheWire` (root package), and `TestAckModelReplay` (`internal/sim`).

Runs below were on Linux 7.3, an AMD Ryzen 9 9900X, with `TMPDIR` on ZFS (zstd), Go 1.27.5, without `-race`. The receiver is the library, the sender the `iroffer-like` simulator, over loopback.

### A22: the §11.3 table against `iroffer-like`

`TestAckModesIroffer`, 6 GiB file. Each resume row first downloads to `resume + 64 KiB` with the default policy and a sender that closes there, so the row's transfer requests from exactly `resume` (checked). Every row ran twice: with the receiver at full speed, and with a receiver that reads the last 32 MiB at about 50 MB/s, as E1's 200 MB/s receiver did. `NoRetry` is set, so each row's own outcome is seen; a resumable failure is then finished by a transfer with the default policy.

Sender's view: the three columns as the simulated sender reported them. All 26 runs matched the table.

| Row | Forced 8-byte | Final state correct | Too early | Local, full speed | Local, slow tail |
|---|---|---|---|---|---|
| Fresh, 4-byte wrapping | no | yes | no | completed | completed |
| Fresh, 8-byte | yes | yes | no | completed | completed |
| Fresh, 4-byte, initial ACK of 0 | yes | **no** | **yes** | completed | resumable, 3,414,119 B short, then completed |
| Resume 1 GiB, 4-byte | no | yes | no | completed | completed |
| Resume 1 GiB, 8-byte | yes | yes | no | completed | completed |
| Resume 1 GiB, 4-byte, initial ACK | yes | **no** | **yes** | completed | resumable, 3,557,212 B short, then completed |
| Resume 5 GiB, 4-byte wrapping | yes | **no** | **yes** | completed | resumable, 3,939,361 B short, then completed |
| Resume 5 GiB, 8-byte | yes | yes | no | completed | completed |
| Resume 5 GiB, 8-byte, initial ACK | yes | yes | no | completed | completed |
| `mirc_dcc64`, 4-byte | n/a (8-byte read) | **no** | **yes** | completed | resumable, 3,941,725 B short, then completed |
| `mirc_dcc64`, 8-byte | n/a (8-byte read) | yes | no | completed | completed |
| Resume 5 GiB, 4-byte, initial ACK (E1's extra row) | yes | **no** | **yes** | resumable, 1,662,976 B short, then completed | resumable, 4,099,932 B short, then completed |
| Resume 5 GiB, default policy | yes | yes | no | completed | completed |

"Completed" means `TerminalCompleted` and the published file's streamed SHA-256 equals the pack's, every time. "Resumable" means `TerminalFailed` with `EarlyEOF` ("connection closed early"), class `RetryResumable`, nothing published, and one unheld partial short of the size; the default-policy transfer then completed with a matching SHA-256.

**Findings.** A sender that waits for the final ACK never lost data, even with the slow receiver. A sender misled into an early close lost the tail whenever the receiver was behind (6 of 6 slow-tail rows) and sometimes at full speed (1 of 6), as E1 observed against iroffer-dinoex 3.35. The library reported every loss as a resumable failure and never as success. Timing: about 45 s a row; 11 min for the full-speed pass, 10 min for the slow-tail pass.

### A20 and A21: large transfers and resume across 4 GiB

| Test | What | Result |
|---|---|---|
| `TestLargeTransfer/5_GiB` | 5 GiB, fresh, in a child process (A12's method: `getrusage` `ru_maxrss`) | 34 s, 151 MiB/s, **peak RSS 18.4 MiB**, SHA-256 matches |
| `TestLargeTransfer/17_GiB` | 17 GiB, fresh, child process | 1 min 57 s, 149 MiB/s, peak RSS 35.6 MiB, SHA-256 matches |
| `TestResumeAcross4GiB` | 5 GiB; the sender closes at 3 GiB, then at 4.5 GiB; automatic retries | Three attempts, from 0, 3 GiB − 64 KiB (below 4 GiB, ending above it) and 4.5 GiB − 64 KiB (above 4 GiB). 8-byte ACKs in each, the sender's view right in each (never early, final `lastack == size`). 38 s, SHA-256 matches. |

A21's limit is 64 MiB for a 5 GiB transfer: 18.4 MiB. The 17 GiB peak is higher, still under the limit; why it grows with size was not investigated.

### CI

`.github/workflows/ci.yml` gains a `large` job on `main` pushes and manual runs, like the acceptance job: it frees disk by removing preinstalled toolchains (the runner has about 14 GB free; 17 GiB does not fit otherwise) and runs the three tests with `XDCC_LARGE=1`, limit 150 min. Locally they take 25 min together, so they should fit on a slower runner. **Not yet run on GitHub:** whether the disk step frees enough for 17 GiB is unverified; if not, that subtest skips with a message, and the rest still runs.

### Open

- `TransferError.Partial` is documented as the partial a failure left, but the engine never fills it in; the tests read `Client.Partials` instead. Not changed here.
- The 17 GiB transfer's peak RSS (35.6 MiB) is about twice the 5 GiB one.
- These results are against the model of iroffer-dinoex in the simulator, not against any real sender. E1 is the real-sender evidence; Q1 stays open for M11.


## Hardening and soak

Branch `m9-hardening`. Every hostile scenario of DEVELOPMENT_PLAN.md §3.3 has a
test that ends in a bounded, specific local outcome: no hang, bounded memory,
and the right terminal kind.

### Hostile scenarios

| Scenario | Test | Outcome |
|---|---|---|
| Traversal names | `TestContainment`, `policy.TestTraversalKeepsOnlyTheLastComponent` | Only the last component is kept; nothing is written outside the download directory |
| SSRF offers | `TestSSRFDestinations` | `PolicyRefused` before any connection, for private, loopback, multicast, low-port and mapped addresses |
| Offer flood from others | `TestHostileServer`, `TestOfferFloodFromTheBot` | Unrequested offers are dropped before any transfer (A8); the transfer completes |
| Offer flood from the requested bot | `TestOfferFloodFromTheBot` (new) | Completes in one attempt; repeat offers past the burst are dropped by the per-nick limiter. Before M9 the flood overflowed the mailbox and failed the attempt (`MailboxOverflow`). |
| Notice flood | `TestOfferFloodFromTheBot` (new) | Notices past the mailbox are dropped; the transfer completes in one attempt |
| Queue/slot notice toggling | `machine.TestQueueWaitSurvivesToggling` (new) | `QueueTimeout` at the first queue notice's deadline. Before M9 each queue notice restarted the full wait, so a bot could hold a transfer for ever. |
| Unsolicited offer | `TestUnsolicited` | Ignored; no connection |
| 1 MB line | `TestHostileServer` | Refused by `link.NewInboundLine`; the longest accepted line is harmless |
| Malformed CTCP, DCC, NULs, binary | `TestHostileServer`, `proto` fuzzers | No panic; the transfer completes or fails with a specific kind, and the client stays usable |
| Connection refused | `TestFailures/refused_connection`, `TestRetryBudgetPerBot` | `ConnectFailed` |
| Stall mid-stream | `TestSilentSenders/stall`, `TestFailures/stall` | `Stalled` (resumable) after the stall timer, partial kept at the stall offset |
| Half-open (host gone, no FIN or RST) | `TestSilentSenders/half-open` (new sim fault `FaultHalfOpen`) | `Stalled`, partial kept |
| Black hole | `TestSilentSenders/black-hole` | `Stalled` |
| Slowloris (trickling sender) | `TestTrickleSender` (new) | Without a minimum rate the stall timer never fires (shown); with `Config.MinRate`, `TooSlow` (resumable) within one window |
| ACK never read | `TestAckNeverRead` (new sim fault `FaultNoAckRead`) | The receiver's ACK writes are held back (the test's `ackGate` wrapper; the sim sender reads no ACKs until all data is out), the read path goes on, and the transfer completes in one attempt |
| Offer without a size | `TestUnknownSize` (new sim fault `FaultNoSize`) | Default: `PolicyRefused`, no connection. With `AllowUnknownSize`: `EndedUnverified` (see below) |
| Retry storm against one bot | `TestRetryBudgetPerBot` (new) | Budget 3: the first transfer makes 4 attempts, the second only 1 |

### Defences added

- **Minimum rate** (`Config.MinRate{BytesPerSec, Window}`, SECURITY.md T8).
  Off by default; window 60 s when unset. A machine timer (`TimerRate`) runs in
  `VerifyingOverlap` and `Receiving`; a window that brings fewer than
  `BytesPerSec × Window` bytes fails the attempt with the new `KindTooSlow`
  (resumable).
- **Per-bot retry budget** (`RetryPolicy.BotBudget`, `BotWindow`, ARCHITECTURE.md
  §7.8, SECURITY.md T19). Default 20 retries per bot per hour across transfers,
  bots folded under RFC 1459, fixed windows, at most 1,024 bots tracked. A
  retry the budget refuses ends the transfer with the failure that asked for it.
- **Offer rate limit wired** (`Config.OfferRate`, default
  `policy.DefaultRateConfig()`, SECURITY.md T9 and §10). The session consults
  `policy.OfferRateLimiter` only for offers that match a request and are not its
  first, so a flood cannot delay a retry or a later request.
- **Queue wait per attempt.** It runs from the first queue notice of the attempt.
- **ACK writer.** No change needed: the ACK writer runs in its own goroutine with
  a 30 s write timeout, and the read path never waits for it. The new test proves
  it with writes that really block.

### AllowUnknownSize

Implemented; `NewClient` no longer refuses it. Decisions (ARCHITECTURE.md §7.4):

- The machine takes `Z` as a limit (`MaxFileSize`, or the policy default of
  64 GiB); more is `Overrun`.
- Only a clean EOF ends it, after at least one byte of the attempt and the whole
  overlap. A reset, read error or stall resumes as usual.
- The partial is synced (the verify job checkpoints first) and checked: length
  equals `A`, an expected SHA-256 must match. It then ends with the new
  `TerminalEndedUnverified`, `Unverified{Path: "<name>.xdccpart", Bytes}`,
  `Err() == ErrEndedUnverified`, public state `StateEndedUnverified`. It is never
  `Completed` and never published.
- The sidecar records `size: 0, unsized: true`; a later unsized request resumes
  it, a sized offer for the same name is `Held(IdentityMismatch)`, and an
  expected size refuses an offer without one (`SizeChanged`).
- A reset met first by an ACK write leaves the next read a plain EOF on Linux.
  The engine sends the final ACK and waits for it before taking an EOF as clean,
  and an ACK write that met `ECONNRESET` or `EPIPE` makes it a reset.
  `TestUnknownSize/reset_resumes` failed 32 of 60 runs without this, 0 of 60 with.
- Limit, documented: a clean early close is indistinguishable from the end, so
  it ends `EndedUnverified` with fewer bytes (`TestUnknownSize/early_FIN`).

### Simulator

New faults, each with a source citation (`TestFaultCitations`):
`FaultNoSize` (offer without the size field), `FaultNoAckRead` (iroffer-like
sender that reads no ACKs until every data byte is out, then reads them so
the close stays a FIN; the earlier 1-byte receive buffer was dropped as
host-dependent), `FaultHalfOpen` (silence
at an offset with the connection kept, ended only by `XDCC CANCEL`).

### Soak

`TestSoak`, gated by `XDCC_SOAK=<duration>`. Workers (default 4) run transfers
continuously, each against a fresh simulated network, bot and client: clean
downloads, the A4a fault sweep plus the new faults, resumes, trickles under a
minimum rate, offer floods, and offers without a size. Every outcome is checked
as `TestFaultSweep` checks it. At each sample the workers pause, garbage is
collected and heap in use, goroutines and open file descriptors are read; the
first sample after the warm-up is the baseline, and growth past the slack
(heap 32 MiB or half the baseline, 16 goroutines, 16 descriptors) fails.

**One-hour run** (commit `9222fe7`, a fixed test binary, 4 workers, seed 1,
Go 1.27.5 linux/amd64, 2026-12-16, on a host shared with other test runs):
**PASS**, 32,906 transfers in 3,600 s, no broken invariant, no hang.

| | Baseline (6 min) | Peak | End |
|---|---|---|---|
| Heap in use after GC | 2.1 MiB | 2.2 MiB | 2.1 MiB |
| Runtime `Sys` | 37.8 MiB | 37.8 MiB | 37.8 MiB |
| Goroutines (sampler idle) | 6 | 6 | 2 |
| Open file descriptors | 7 | 7 | 7 |

| Scenario | Outcomes |
|---|---|
| clean | 6,506 completed |
| faults | 10,815 completed; failed: 806 stalled, 462 closed early, 452 overrun, 249 connect failed, 243 hash mismatch, 31 ACCEPT mismatch, 28 offer changed, 5 already requested, 3 overlap mismatch |
| flood | 3,462 completed |
| resume | 3,296 completed |
| trickle (minimum rate) | 3,193 `TooSlow` |
| unsized | 3,355 `EndedUnverified` |

Every failure named a specific kind; no `Completed` had the wrong length or
was unpublished, none for an unsized offer, and no `EndedUnverified` was
published. Heap, goroutines and descriptors were flat over the hour.

**24-hour run: failed, test fault, not met yet.** Started 2026-12-16T04:12:41Z
from the same binary. It stopped after 2 h 25 min and 78,178 runs because one
run had no outcome within its 2-minute deadline. Heap stayed at 2.1–2.4 MiB,
goroutines at 6 and descriptors at 7 throughout; nothing grew.

The run that failed was unfinishable by construction. Its file was 4 MiB, with
a same-length corruption and a trickle of 61 bytes per millisecond from byte
179,885. One trickled pass takes at least 66 s, and the corruption forces a
second full pass, so it could not end inside 2 minutes. The client was still
receiving on attempt 4, at 3.1 MB. The scenario generator now draws the
trickle's chunk size at least `size/5000+1`, so one pass takes about 5 s at most.

**Second 24-hour run: failed, test fault, not met yet.** Started
2026-12-16T08:25:48Z from a test binary built at `acfc077` (before the M11
fixes), 4 workers, seed 1. It stopped after 3 h 16 min and 57,767 runs. Heap
stayed at 2.1–2.4 MiB, goroutines at 6 and descriptors at 7 throughout; after
the stop every transfer ended and the process was back at 2 goroutines.

What stopped it: a flood run (4,177 bytes, `slowloris` with 8 KiB writes 1 ms
apart, which for a file this small is one write, the same as no fault) did
not show `Receiving` at any of the flood wait's 5 ms polls within 10 s. Its
status at the deadline was `Verifying` on attempt 2 with every byte written by
that attempt (`Position 4177, NewBytes 4177, OverlapVerified 0`). The flood
had not been injected yet; the soak treated only `Receiving` or a terminal
state as progress.

Cause: no library hang was found. A storage stall on the shared host, seen
through a harness check too narrow for it:

- `Verifying` covers the Verify job and the whole Finalize job (F0 fsync
  through F5, about eight fsyncs), because the task learns of the gate claim
  only from the job's result. On the soak's ZFS dataset a 4,177-byte flood
  transfer spent a median 460 ms in `Verifying` (p99 0.9 s, n = 1,781, with
  8 workers), with stalls that hit every worker at once. A probe on the
  same dataset (write 4 KiB, fsync, fsync the directory, every 50 ms) mostly
  took under 0.5 s, and once 31.7 s.
- Attempt 1 failing is itself the sign of the stall: in 5,952 flood runs
  with 8 workers no flood transfer retried. The first sidecar of a new
  partial is written and fsynced in `Begin`, before the connection; a stall
  there that outlasts the bot's 5 s connect wait fails attempt 1 with
  `ConnectFailed`, and attempt 2 starts from zero, as the status shows.
- `TestStorageStallDuringRetryIsNotAHang` replays exactly this with store
  failpoints: the first sidecar's fsync blocked until the bot gives up, then
  the finalize fsync blocked. The status is the soak's, field for field, and
  the transfer completes when the disk answers.
- Looking for a real hang: 5,825 flood runs whose first attempt failed
  through one of ten faults (4,666 retried), 2,648 flood runs with the
  process repeatedly stopped for 1–4 s (SIGSTOP), and runs with each storage
  step blocked for up to a second at its first, second or third hit all
  ended; none was stuck.
- Reproduced, with stacks: a soak of the unchanged code (`9604a11`, seed 2,
  with a goroutine dump added at the flood deadline) stopped after 28 min
  and 9,366 runs the same way, a 4,257-byte flood run in `Verifying` on
  attempt 1 at the 10 s deadline. Its transfer task was idle in its select
  loop, waiting for the storage result; its storage worker was in
  `unix.Fsync` of the download directory (`syncDir` in `writeSidecar`, from
  `recordIntent`, F1 of Finalize). Another worker's transfer task was in the
  same directory fsync inside `Begin` (`create`, the first sidecar), and in
  the same seconds a trickle run failed `ConnectFailed`, the failure the
  24-hour run's attempt 1 most likely had. The dump was taken at 17:17:29Z;
  the probe's 31.7 s fsync ran from 17:16:58Z to 17:17:30Z. Every goroutine
  ended afterwards, as in the 24-hour run. A soak of the same code with seed
  1, run at the same time, passed its 60 minutes (21,566 runs).

Fix, in the harness: the flood wait takes any state from `Receiving` to
`PublicationUnknown`, or a terminal one, as progress (`floodReady`; not
`RetryWait`, where the flood would race the next attempt's offer). A
transfer that really stops in one of those states is still caught, by the
2-minute `Wait` deadline. The soak now also logs every goroutine's stack at
its first stuck run, so a future stop shows where it waits without a
reproduction.

**One-hour run with the change** (commit `82a982a`, a fixed test binary, 4
workers, seed 1, 2026-12-16, on the same shared host): **PASS**, 36,343
transfers in 3,600 s, no broken invariant, no hang. Flood: 3,784 completed.
Heap in use 2.2 MiB at the baseline and 2.4 MiB at the peak and the end,
goroutines 6 (2 at the end), descriptors 7 throughout.

**Third 24-hour run: stopped early by choice, clean.** Test binary built at
`13f5bd5` (main after PR #28), 4 workers, seed 1, started
2026-12-16T20:37:38Z. Stopped deliberately with SIGINT at 2026-12-17T07:08:46Z,
after 10 h 30 min, because the repository review (PRs #30 to #34) had moved the
storage work onto the storage worker, so a 24-hour result for `13f5bd5` would
not cover the code to be released. Up to the stop: 367,541 transfers, no
broken invariant, no hang; heap in use 2.1 to 2.3 MiB, goroutines 6,
descriptors 7 throughout.

**Fourth 24-hour run: stopped early by choice, clean.** Test binary built at
`fa42b61` (main after the review), same settings, started
2026-12-17T07:09Z. Stopped with SIGINT at 11:47:02Z, after 4 h 30 min, when
`v0.1.0-rc.2` changed the code again (API cleanup, PR #36; F15, PR #37). Up to
the stop: 125,608 transfers, no broken invariant, no hang; heap 2.3 MiB,
goroutines 6, descriptors 7.

**Fifth run: PASS, accepted by the owner.** Test binary built at `df918c4`
(`v0.1.0-rc.2`), same settings, started 2026-12-17T11:47Z. On 2026-12-18 the
owner decided to consider the soak completed; it was stopped with SIGINT at
08:53:58Z after 21 h 07 min (last sample at 21 h 00 min). Up to the stop:
611,136 transfers, no broken invariant, no hang; heap in use 2.3 to 2.5 MiB,
goroutines 6, descriptors 7 throughout.

Counting the earlier clean runs on the code before rc.2 (10 h 30 min at
`13f5bd5`, 4 h 30 min at `fa42b61`), no run since PR #28 has found a library
fault. The M9 soak criterion is **met by owner decision**, on a 21-hour run
rather than the planned 24 hours.

Reproduce: `XDCC_SOAK=1h go test -run '^TestSoak$' -v -timeout 0 .`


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
