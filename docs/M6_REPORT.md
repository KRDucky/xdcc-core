# M6 report: active download engine

**Date:** 2026-12-15
**Branch:** `m6-engine`
**Packages:** `xdcc` (root), `link`; additions to `internal/store` and `internal/machine`
**Authorization:** owner go-ahead for M3 to M11, 2026-12-15, with design decisions delegated.
**Still open:** the plan's M6 "Done" criterion is the owner's review of the public API draft. That review has not happened; the API below is a draft, not frozen.

## What was built

| Part | File | Behaviour |
|---|---|---|
| Link | `link/link.go` | `New` returns the library's `link.Link` and the host's `link.Host`: two independent bounded channels, inbound 256 and outbound 64, with epochs. `InboundLine` copies its input and refuses empty lines, lines over 8,703 bytes, and CR, LF or NUL. `Deliver` waits, `TryDeliver` returns `ErrFull`, and `Close` ends the inbound side. The library never waits on the host. |
| Session actor | `session.go` | One goroutine. Routes CTCP offers, `ACCEPT` and bot notices by bot nick, folded with the server's casemapping, and follows nick changes. Lines that need a ready link wait for `EventReady`; a stale epoch is discarded, and a new epoch ends the old one, so no `XDCC SEND` crosses a reconnect. Its sends to transfer mailboxes (capacity 64) never block: a full mailbox sets an overflow flag and the transfer fails with `MailboxOverflow`. |
| Transfer task | `task.go` | One goroutine per transfer. It runs `machine.Step` and carries out the actions: preflight, offer checks (size limit, `NetPolicy`, accounting against the partial), `XDCC SEND`, `DCC RESUME`, connect, timers, storage jobs and commit. Retries follow `RetryPolicy` with `EventRetrying`. At most 8 chunk jobs are in flight. |
| DCC net layer | `dcc.go` | A reader goroutine per connection with 64 KiB buffers, and an ACK writer that keeps only the newest position, finishes every frame it starts, uses 8-byte frames above 4 GiB, and sends a final ACK on close with a 1 s limit. |
| Gate and slots | `client.go` | One transfer per bot, keyed on the RFC 1459 fold, and a global limit. |
| Observation | `status.go`, `events.go`, `transfer.go` | A write-once outcome, a latest-value status cell with `WatchStatus`, and per-subscriber event channels (capacity 256) that drop and count on overflow. `Events` is an iterator: `Snapshot`, then events with `Lagged{Missed}` where needed, then `Finished` once. `Wait` needs no subscriber. |
| Reconciler | `reconciler.go` | One goroutine. Probe jobs for unknown publications, with a budget of 8 attempts at 5 s doubling to 5 min, then dormant until `ReconcileUnresolved`. Recovery jobs for rows the store reports as unknown or blocked. |
| Shutdown | `client.go` | §6 steps 1 to 7: cancel every transfer, wait to the deadline, stop the reconciler, stop waiting on storage, stop the session, then commit `Cancelled` for closed gates and apply `machine.AtShutdownDeadline` to claimed ones. The report lists unresolved transfers with their owner, and their event streams end with no `Finished`. |

**Changes to earlier packages.**

| Package | Change | Why |
|---|---|---|
| `internal/machine` | Input `InAbort`: fails a negotiation or a data phase before verifying | The engine needs to fail an attempt for a stalled or closed link, a refused destination, or a full mailbox |
| `internal/store` | `Shared.Committed` hook; `Store.Inspect`, `RecoverName`; `Record.Shared`, `Final`, `AfterPanic`; `Result.Length`; failpoint mode `FailPanic`; `Options.Failpoints` | Outcomes reach the public handle from whichever goroutine commits; preflight and the reconciler need a read-only view and one-name recovery; check 8 of §7.5 needs the verified length |

**Layout change.** The engine and the DCC net layer are unexported code in the root package, not `internal/engine` and `internal/dccnet`. ARCHITECTURE §3 gives the reason: the engine builds and updates the public types at every step. This does not change the stability boundary of §8.1.

## Bugs found by the M6 tests

| Bug | Found by | Fix |
|---|---|---|
| A worker panic during F2 dropped its record, so the transfer had no outcome and no owner | `TestFinalisationFailpoints`, `TestWorkerPanicAtLedgerStages` | The worker hands its record to the reconciler with the lock held (`WorkerExitHandOver`); a probe that finds nothing commits `Internal` |
| The attempt did not watch its worker, so a panic inside a job left the transfer waiting until shutdown | Same | The attempt loop selects on the worker's exit |
| Shutdown did not end the event streams of transfers it reported as unresolved (OT-26) | `TestShutdownWithF2Blocked` | Streams end; those live at that moment get no `Finished`, later subscribers see the outcome |
| Reads were never gated, so a run of reads could fill the job queue and the reply channel together, and the task and worker each waited on the other | A hang in `TestResumeAfterReset` under `-race` | At most 8 chunk jobs in flight, so every reply fits |
| SEC-2: connect used the approved address without refusing the zero value or checking again | Review against SECURITY.md | Both added in `attempt.connect` |

Earlier in M6, before the first commit: a race on the task context, and an expectation in the changed re-offer test (a re-offer that arrives while connecting is ignored by design, §7.2).

## Acceptance

| Criterion | Evidence |
|---|---|
| SHA-256 equals the source for every run | `mustComplete` compares SHA-256 and length in every completing test: `TestActiveDownload`, the 13 cases of `TestStandardScenarios` (spec 1994, iroffer, quoted name, numeric-ending name, no notice, notice after offer, duplicate offer, lowercase tag, misleading completed notice, slow sender, close before final ACK, changed re-offer while connecting, RST after last byte), `TestZeroLength`, `TestPacksInSequence`, `TestResumeAfterReset` |
| Failures are truthful | `TestFailures` (invalid pack, extra bytes, refused connection, stall, early close, size limit, default policy refusing loopback), `TestHashMismatchNeverPublishes`, and `checkTruthful` in every finalisation test: `Completed` exactly when the file is published |
| Cancel at each state leaves a valid partial | `TestCancelInEachState`: waiting for the link, awaiting the offer, connecting, receiving; each within 2 s, partial kept |
| No goroutine, socket or file leak after 1,000 runs | `TestNoLeaks` (1,000 runs; 100 with `-short`) |
| Slow disk | `TestCheckpointInFlightHoldsName` blocks the checkpoint sync: cancel still answers within 2 s |
| A17: OT-1 to OT-14 | OT-1 `TestActiveDownload` (no subscriber); OT-2 `TestEventsWithoutSubscriber` (100,000 events, 0 allocations each); OT-3 `TestSubscriberThatNeverReads`; OT-4 to OT-6 `TestLaggingSubscribers`; OT-7 and OT-8 `TestLateSubscriber`; OT-9 `TestCancelInEachState`; OT-10 `TestShutdownWithStalledSubscribers`; OT-11 `TestTaskPanic`; OT-13 `TestConcurrentWait`; OT-14 `TestRegistryBounded`. **OT-12 is not tested**: `ResumePolicy` Ask belongs to M7. |
| A18: LT-1 to LT-10 | LT-1 to LT-3, LT-5 and LT-6 in `link/link_test.go`; LT-4 `TestLineSendCancelled` (2,000 abandoned sends: each sent once and reported, or never sent); LT-7 and LT-8 `TestLinkDown`; LT-9 `TestHostClosesLink`; LT-10 `TestCancelWithOutboundFull` (80 transfers, host not draining) |
| A24: OT-15 to OT-21 | OT-15 and OT-19 `TestFinalisationFailpoints` (8 steps × error before, error after, panic); OT-16 `TestShutdownWithF2Blocked`; OT-17 `TestCancelRacesGateClaim`; OT-18 `TestCancelAndDiscard`; OT-20 `TestCheckpointInFlightHoldsName`. **OT-17 runs 100 races, not 10,000.** OT-21 has no direct Go equivalent (there is no runtime to drop); the shutdown deadline with a blocked worker is OT-16. |
| A26: OT-22 to OT-31 | OT-22 `TestPublicationUnknownThenCompleted`; OT-23 `TestPublicationUnknownThenAbsent`; OT-25 `TestWorkerPanicAtLedgerStages`; OT-26 to OT-28 `TestPublicationNeverResolvable` and `TestShutdownWithF2Blocked`. OT-24, OT-29 and OT-30 are covered at the store level by `TestProbeResults`, `TestF2Results` and `TestRecoveryRows` (M5), not through the engine. **Not tested: OT-31** (shutdown with recovery jobs queued and running), and OT-28's "a hung probe adds no goroutine". |

**Validation.** Local, Go 1.27.5: `gofmt`, `go vet`, staticcheck, `go test ./...` (long mode, including the 1,000-run leak test) and `go test -race -short -count=3 ./...` all pass; the timing-sensitive tests also passed 10 to 20 runs each under `-race`. Coverage of the root package is 79.1% in short mode; `link` is 96.7%.

## Not done in M6

- Passive DCC: offers with a token are refused with a policy error until M8.
- The built-in IRC client (`link/ircclient`): tests drive the link with a small pump over the simulator.
- OT-12, OT-31, and the 10,000-iteration form of OT-17, as listed above.
- Owner review of the public API draft (the M6 "Done" criterion).

## Public API draft

`go doc` lists the surface. Points for the owner's review:

1. `Client.Request(ctx, PackRequest) (*Transfer, error)` returns at once; the transfer waits for the bot's gate and a global slot.
2. `Transfer.Wait`, `Outcome`, `Status`, `WatchStatus`, `Events`, `Unresolved`, `Cancel`, `CancelAndDiscard`. `Events` is an `iter.Seq[EventItem]`.
3. Several enums are aliases of internal types (`ErrorKind = machine.ErrorKind`, and so on), so their constants are re-exported. This keeps one definition, but means `go doc` shows the internal package name.
4. `Config.Dial` lets a host supply the DCC dialler (for a proxy or a test); the destination is still checked by `NetPolicy` before it is called.
