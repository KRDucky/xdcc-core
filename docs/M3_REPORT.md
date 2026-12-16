# M3 state machines report

**Date:** 2026-12-15. **Authorization:** the owner authorized M3. M4 and later milestones, E1 and publication are not authorized.

**State:** implemented in Go on `m3-state-machines`, branched from `main` at `63d7b01`, and committed for review. It has not been pushed. Local checks passed on Linux with Go 1.27.5.

This milestone delivers the transfer state machines alone, as pure values and functions in `internal/machine`. **It does not download anything.** There are no sockets, files, goroutines or clock reads, and no engine calls these functions yet. The evidence is table, simulation, property and mutation testing against a simulated world. Nothing ran against a live bot or network.

## Implemented behaviour

| Area | Go | Specification |
|---|---|---|
| Negotiation machine | `Step` for Preflight to Listening | ARCHITECTURE.md §7.2 |
| Data machine | `Step` for VerifyingOverlap to Finalizing | §7.3 |
| Terminal states | Completed, Failed and Cancelled, each with an `Outcome` committed by an `ActCommit` action | §7.4 |
| Completion preconditions | `completionChecks`, checks 1 to 9 in Verifying; check 10 (publication) in Finalizing | §7.5 |
| Accounting | `Accounting`, `NewAccounting`, `Split`, `Position`, `Check` | §7.6 |
| Checkpoint rule CE | `PlanCheckpoint` | §7.9 |
| Timers | Inputs and actions with generation numbers, so a stale timer is ignored | §7.7 |
| Retry | `Classify`, and `RetryPolicy.NextRetry` with jitter passed in | §7.8 |
| Gate, ledger and outcome | `Gate`, `Ledger` and `OutcomeCell`, all compare-and-swap | §6 |
| Supervisor decisions | `AfterTaskExit`, `AfterWorkerExit`, `AtShutdownDeadline`, `Probe` and `ProbeCommit` | §6 |

The signature is the one §7.1 proposed:

```go
func Step(s State, in Input, now time.Duration, p *Params) (State, []Action)
```

`State` is a struct value with unexported fields, so only `Step` and `NewState` build one. It holds no pointers, so a copy is independent. The engine carries out the actions in order and reports their results back as inputs. `Step` never panics, and an input that is invalid in a state changes nothing but the state's ignored count.

The package has 2,053 lines, including comments, and its tests have 2,279.

## Tests

| Requirement (DEVELOPMENT_PLAN M3) | Test | Result |
|---|---|---|
| Exhaustive state × input table | `TestTransitionTable`: 16 states, plus 2 sub-states, × 38 inputs; every state kind has a row | Pass |
| Rapid sequences asserting INV-1 to INV-23 | `TestStepProperties` (forged inputs of every kind, worker reports included) and `TestInvariantSequences`, both through `checkStep` after every step | Pass |
| Every row of the §7.6 edge table | `TestEdgeTable`: all 9 rows, as full transfers, checking P, Vt, W, RESUME, network use and the bytes | Pass |
| Chunks straddling the overlap boundary | `TestStraddle`: `Split` at every offset 0 to 70 for chunks of 1 to 70 bytes, and one straddling chunk through `Step` | Pass |
| Every trigger at each §7.9 eligibility point | `TestCheckpointTriggers` (5 triggers × 7 points) and `TestCheckpointExample` (the §7.9 table) | Pass |
| Invariants across 100,000 sequences | `TestInvariantSequences`: 100,000 transfers of up to 8 attempts. `TestStepProperties` with `-rapid.checks=100000` also passed. | Pass |
| Completed only by the full §7.5 path | `checkStep` on every step; `TestNoEvidenceFromNotices` | Pass |
| Mutating any §7.5 check fails a test | `TestCompletionChecks` and `TestCompletionMutation` | Pass |

**The simulated world** (`harness_test.go`) holds a source file, a partial file of bytes with a durable position D, a FIFO storage worker, and timers. It runs `Step` the way the engine will, and it checks after every step:

- the overlap bytes are compared with the file;
- writes are contiguous (AC-5);
- the tail is truncated once, never below D;
- every recorded checkpoint advances D;
- every recorded checkpoint stays within the file's length (INV-9);
- every recorded checkpoint covers only bytes equal to the source's, unless the sender lied;
- no checkpoint is recorded after a sync failure (INV-19);
- a Completed transfer has exactly the source's bytes, unless the sender lied and no digest was available.

Worker reports are trusted and come only from the world. IRC and DCC inputs are untrusted, and the world forges them.

**`TestRandomisedMultiAttempt`** ports the randomised runs of `docs/research/accounting_check.py` through `Step`:

- 4,000 transfers with Z from 0 to 4,000 bytes and O from {0, 1, 16, 64, 5000};
- a sender that stops at a random point;
- random checkpoint timers;
- the tail beyond D garbled between attempts.

All 4,000 completed with the source's bytes, in 7,868 attempts.

**`TestInvariantSequences`** adds every fault the world can inject:

- forged notices, offers, ACCEPTs, timers, socket events and stray bytes;
- a sender that sends bytes not in the source;
- disk-full, short-write and storage errors;
- failed checkpoint syncs;
- a failed F0;
- unknown publication, resolved by probes;
- host cancellation;
- corruption inside the durable prefix.

Of the 100,000 transfers, 67,192 completed, 3,454 were cancelled, and the rest failed with 15 different kinds.

**`TestPurity`** parses the package's non-test files and enforces the rules for pure packages:

- imports only from `errors`, `math/bits`, `net/netip`, `sync/atomic` and `time` (the last for `time.Duration` only);
- no `go` statement;
- no clock call;
- no `panic`;
- an SPDX header on every file.

## Mutation testing

The gremlins tool is not used (see `G0_REPORT.md`). Instead, a script applied 28 hand-written mutants to a scratch copy of the module, one at a time, and ran `go test -short`. One mutant's pattern did not match the code, so 27 ran. The mutants changed:

- the overlap target, and two of rule CE's skips;
- ACK eligibility, the overrun bound, truncation and early EOF;
- the §7.5 length check, ACCEPT matching, offer comparison and the nick filter;
- checkpoint validation, the machine's poison flag, and the drain-state overrun;
- the stall timer after EOF, the VerifyingOverlap entry condition, and Receiving → Verifying;
- the sidecar size check, the queue timer, and the CANCEL for a complete partial;
- cancel after the claim, the claim guard and INV-20;
- the retry reset, the ledger order and the shutdown owners;
- one equivalent change to the overlap counters.

The first run left 10 survivors. Eight were gaps in the tests, and each now has a test:

- an offer that changes only its port;
- a checkpoint report at T ≤ D;
- the stall timer after EOF;
- a 1-byte overlap;
- the sidecar size;
- the machine's poison flag after a failed sync;
- exact shutdown owners;
- a repeated queue notice.

A ninth gap, the overrun bound, was killed in the first run only by the random sequences. It survived the second run, and now has an exact test.

The last run killed every mutant except two equivalent ones:

- `A > P` written as `A >= P` (A > P always holds after a chunk);
- forcing V to Vt on a write (a write implies V == Vt already).

## Findings for the engine (M4 and later)

The simulation showed these requirements for the engine. They are not visible in §7 alone.

1. **The worker owns the poison flag.** A checkpoint sync can fail after the attempt is terminal, when the machine no longer takes reports. The worker's flag must therefore decide rule CE for the failure and cancel checkpoints that follow. The first version of the simulation passed the machine's flag instead, and recorded a checkpoint after a failed sync.
2. **Queued chunk jobs are dropped when an attempt ends.** After an overlap mismatch, a chunk already queued behind the failing one must not be written.
3. **The worker evaluates rule CE when the job runs,** with the accounting of the chunks it has processed, not the accounting at the time the job was queued.

## Choices made in M3

The owner delegated these decisions on 2026-12-15. All six are kept as built, and ARCHITECTURE.md §6, §7.2, §7.4 and §8.7 now say the same.

| # | Choice | Reason |
|---|---|---|
| M3-1 | In `OfferReceived`, a second offer that differs fails the attempt with `OfferChanged` at once. §7.2's table says it is "held". | §7.2 also says a changed size, address or port fails the attempt, so holding the offer until the policy verdict would end the same way, only later. |
| M3-2 | A re-offer that differs in any field, including the name or the passive token, counts as changed. §7.2 names size, address and port. | Stricter is safer. A bot that legitimately re-offers with a new name has not been seen. |
| M3-3 | `EndedUnverified` (§7.4, with `AllowUnknownSize`) is not modelled. Every offer has a size. | `AllowUnknownSize` is off by default and is a public-API option. It can be added with the client (M7) if the owner wants it. |
| M3-4 | Error kinds `QueueFull`, `QueueTimeout`, `QueueRemoved`, `AlreadyRequested`, `ClosingConnection`, `SizeChanged` and `Held` were added after the §8.7 list. | §7.8 classifies these causes, and the §8.7 sketch had no kinds for them. |
| M3-5 | `EventDown` is ignored in Data states. | §6, "IRC link contract": transfers in Data continue. |
| M3-6 | `PublishInFlight` may move back to `IntentDurable`. | When a probe finds another file and the conflict policy picks a new name, F1 runs again for that name. |

## Not covered

- INV-8, INV-13, INV-18, INV-22 and INV-23 concern locks, goroutines, observers, the reconciler and the store. Nothing in a pure package can break them, so they wait for M4 to M6.
- The world checks INV-9 against its model of the file. It does not check it against a real file system.
- `Step` has not been fuzzed with `go test -fuzz`. The rapid property test covers the same input space and shrinks failures.
- The plan expected a pinned Go mutation tool to be chosen and reviewed at M3. None was chosen: gremlins could not be run here, and the hand-written mutants above stand in for it. Choosing one is the owner's decision.
- No timing behaviour is tested beyond the order of events. Timers fire as inputs, and the risk the plan names, timer modelling, is reduced only to whether the engine delivers them.

## Checks run

With Go 1.27.5, `CGO_ENABLED=0`:

- `gofmt -l .` reported nothing.
- `go mod tidy -diff`, `go mod verify`, `go vet ./...` and staticcheck v0.8.2 all passed.
- The forbid grep for unsafe, reflect and cgo found nothing.
- `go test -count=1 ./...` passed. Coverage is 97.1% for `internal/machine`, 90.7% for `policy` and 86.9% for `proto`.
- `go test -race ./internal/machine` passed.
- govulncheck found no vulnerabilities.
