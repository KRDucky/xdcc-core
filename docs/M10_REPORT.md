# M10 report: built-in IRC client and API freeze

**Date:** 2026-12-16
**Authorization:** owner go-ahead for M3 to M12, 2026-12-15, with design decisions delegated. API approval is the owner's (`DEVELOPMENT_PLAN.md`, M10 "Done").

M10 was split into parts on separate branches. Each part has its own section.

## API review

**Branch:** `m10-api`, on `main` at `31f4648`.
**Scope:** the API review, doc comments for every exported identifier,
examples, the `apidiff` baseline and the versioning policy. Acceptance:
"`apidiff` report reviewed. 100% of exported identifiers documented.
Versioning policy for the Go module written." Done when the owner approves
the API.

### Method

Every exported identifier of the four public packages was read in
`go doc -all` and in the source, and judged against
[Effective Go](https://go.dev/doc/effective_go), the Go Code Review
Comments, and the standard library's own style: naming (stutter,
initialisms), consistency within and across packages, zero values, error
types and `errors.Is`/`errors.As`, option style, context use, concurrency
contracts, and what should not be exported. Changes that are clearly right
and cheap now were made. Anything that is a matter of taste, touches a
decision already recorded, or would clash with the built-in client being
written in parallel, is a proposal below.

### The surface

Exported identifiers, counted with `go/ast` (types, functions, methods on
exported types, constants, variables, struct fields):

| Package | Types | Functions | Methods | Constants | Variables | Fields | Total |
|---|---|---|---|---|---|---|---|
| `xdcc` (root) | 48 | 8 | 43 | 122 | 3 | 113 | 337 |
| `link` | 14 | 2 | 18 | 16 | 2 | 15 | 67 |
| `policy` | 24 | 10 | 42 | 63 | 3 | 29 | 171 |
| `proto` | 50 | 19 | 75 | 91 | 3 | 53 | 291 |
| **All** | 136 | 39 | 178 | 292 | 11 | 210 | **866** |

Per package:

- **`xdcc`.** The shape is sound and idiomatic: one `Client` per link and
  directory, `Request(ctx, PackRequest) (*Transfer, error)` returning at once,
  `Wait`, `Outcome`, `Status`, `WatchStatus` and `Events` (an
  `iter.Seq[EventItem]`) that never block the library, synchronous
  `Cancel`. Options are value types with `With` methods that return copies
  (`PackRequest`) or plain structs whose zero value is the default (`Config`,
  `Timeouts`, `SecurityPolicy`, `AckPolicy`, `MinRate`). Enum zero values are
  the weakest claim (`ARCHITECTURE.md` §8). Errors are a `*TransferError`
  with a `Kind`, plus three sentinels. The weak points were an internal type
  leaking through `RecoveryReport`, mixed initialisms, one unused context,
  two names for one M9 flag, and documentation of the re-exported constants,
  which lived only in `internal/`.
- **`link`.** The two-channel contract is right, and its doc states the
  concurrency rules. Type names repeated the package name
  (`link.LinkEvent`). The library-side methods of `IrcLink` are exported only
  because the root package calls them (proposal P1).
- **`policy`.** Well documented already (one gap). Its unforgeable types follow
  GD-2. The rate limiter's test hook and the limiter itself are public, though
  only the root package uses them (proposal P7).
- **`proto`.** Well documented already (seven gaps). It uses mixed-case
  initialisms throughout (`IRCMessage`, `CTCP`, `DCCOffer`, `XDCCStyle`),
  consistently, but not as Go spells them (proposal P2). Much of it exists for
  the built-in client and the tests (proposal P8).

The M9 additions fit the rest: `AckPolicy` and `MinRate` are zero-value-default
structs like `Timeouts`, `OfferRate` reuses `policy.RateConfig`, `BotBudget`
sits in `RetryPolicy`, and `EndedUnverified` has its constant, state, sentinel
error and outcome field in the same pattern as the other outcomes. The one
inconsistency, `PartialInfo.Unsized` beside `Event.SizeUnknown`, is fixed.

### Changes made

| Old | New | Why |
|---|---|---|
| `link.LinkConfig`, `link.LinkEvent`, `link.LinkEventKind`, `link.LinkEpoch`, `link.LinkDownReason` | `link.Config`, `link.Event`, `link.EventKind`, `link.Epoch`, `link.DownReason` | The package name already says "link" (Effective Go, "Package names"; Code Review Comments, "Package Names"). |
| `link.ErrLinkClosed` | `link.ErrClosed` | Same, and as `net.ErrClosed`. |
| `RecoveryReport = store.RecoveryReport` (alias), entries `[]store.RecoveryEntry` with `Row store.Row` | `RecoveryReport{Entries []RecoveryEntry; ScanErr error}`, `RecoveryEntry{ID PartialID; FinalName string; Held; Published; CleanupPending; Err}` | The alias exposed an internal type whose `Row` field has a type no host can name, and the recovery table's row number, an implementation detail. Names follow `PartialInfo.ID` and `UnresolvedTransfer.FinalName`. |
| `IntegrityCRC32Filename`, `IntegrityMD5BotSupplied`, `IntegritySHA256HostSupplied` | `IntegrityCRC32Filename`, `IntegrityMD5BotSupplied`, `IntegritySHA256HostSupplied` | Initialisms in one case (Code Review Comments, "Initialisms"), as `WithExpectedSHA256` in the same package already was. Only the root names change. |
| `PartialInfo.Unsized` | `PartialInfo.SizeUnknown` | The same fact had two names in M9's additions; `Event.SizeUnknown` and `SecurityPolicy.AllowUnknownSize` already used this one. |
| `proto.ErrUnsupportedCaseMapping` of unexported type `errUnsupportedCaseMapping` | type `error`, from `errors.New` | An exported variable of an unexported type; changing that type later would be an incompatible change. Text and comparisons unchanged. |
| `NewClient(ctx, cfg)` ignored `ctx` | An ended `ctx` returns its error before anything is opened | A parameter must do what the API implies. Now as `Request` and `Partials`: `ctx` bounds the call only. Test `TestNewClientCancelled`. |
| `Config` doc: "The built-in IRC client is M10; until then Link is required" | States the required fields and the field-name literal rule | The built-in client drives a link too, so `Link` stays required. The error text lost "until the built-in client (M10)". |
| `Config.MaxConcurrentTransfers` doc described a `Limits` field | Says what it caps, its default and its maximum | Comment above the wrong thing. |
| 137 missing doc comments | All present | See "Doc coverage". Two existing comments were wrong: `Event.Refused` named `SourceRequireMatch` (it is `SourceCheckRequireMatch`), and `WithExpectedSize` did not say a mismatch fails with `KindSizeChanged`. |
| Package `xdcc` doc: "The API is a draft until M10" | Overview of the flow, concurrency, errors and compatibility | The package comment is the first thing `go doc` shows. |

**Rename the built-in client must follow.** `link/ircclient` imports `link`, so
it needs `LinkEvent` → `Event`, `LinkEventKind` → `EventKind`, `LinkEpoch` →
`Epoch`, `LinkDownReason` → `DownReason`, `LinkConfig` → `Config` and
`ErrLinkClosed` → `ErrClosed`. The constants `LinkReady`, `LinkLine`,
`LinkNickChanged`, `LinkDown`, `DownConnectionLost`, `DownServerClosed`,
`DownHostRequest`, and the types `IrcLink`, `HostLink`, `InboundTx`,
`OutboundRx`, `InboundLine`, `OutboundItem` and `LineClass` are unchanged. A
mechanical replacement with word boundaries is enough.

### `apidiff` report

There is no release, so the baseline is new: `docs/api/root.export`,
`link.export`, `policy.export` and `proto.export`, written by `apidiff` at
`golang.org/x/exp` `v0.0.0-20261214193729-c46b427933ef`. For review, this is
the report of this branch against `main` at `31f4648`, which is the whole of
the API change M10 makes so far:

```text
xdcc
Incompatible changes:
- (*Client).RecoveryReport: changed from func() RecoveryReport to func() RecoveryReport
- IntegrityCRC32Filename: removed
- IntegrityMD5BotSupplied: removed
- IntegritySHA256HostSupplied: removed
- PartialInfo.Unsized: removed
- RecoveryReport: changed from .../internal/store.RecoveryReport to RecoveryReport
Compatible changes:
- IntegrityCRC32Filename: added
- IntegrityMD5BotSupplied: added
- IntegritySHA256HostSupplied: added
- PartialInfo.SizeUnknown: added
- RecoveryEntry: added

link
Incompatible changes:
- (*InboundTx).Deliver: changed from func(context.Context, LinkEvent) error to func(context.Context, Event) error
- (*InboundTx).TryDeliver: changed from func(LinkEvent) error to func(Event) error
- (*IrcLink).Events: changed from func() <-chan LinkEvent to func() <-chan Event
- DownConnectionLost, DownHostRequest, DownServerClosed: changed from LinkDownReason to DownReason
- ErrLinkClosed, LinkConfig, LinkDownReason, LinkEpoch, LinkEvent, LinkEventKind: removed
- LinkDown, LinkLine, LinkNickChanged, LinkReady: changed from LinkEventKind to EventKind
- New: changed from func(LinkConfig) (*IrcLink, HostLink) to func(Config) (*IrcLink, HostLink)
- OutboundItem.Epoch: changed from LinkEpoch to Epoch
Compatible changes:
- Config, DownReason, Epoch, ErrClosed, Event, EventKind: added

policy
(no changes)

proto
Incompatible changes:
- ErrUnsupportedCaseMapping: changed from errUnsupportedCaseMapping to error
```

Every line is one of the changes in the table above; nothing else moved.
CI's new `api` job runs the comparison against `docs/api/` on every push. It
warns before v1 and fails once a `v1.0.0` or later tag exists; `apidiff`
itself exits 0 either way, so the job tests whether `apidiff -incompatible`
printed anything. `CONTRIBUTING.md` has the same loop to run by hand. When
`link/ircclient` lands, the job lists it as "new package: no baseline" until
its baseline is written, which should happen when the owner approves its API.

### Doc coverage

`doc_test.go` (`TestExportedIdentifiersDocumented`) now finds the public
packages itself: every directory with Go files outside `internal/`,
`testdata/`, `tools/` and `docs/`, skipping `package main` and nested
modules. `link/ircclient` will be checked without editing the test. It
requires a package comment, a doc comment naming each exported function,
method and type, a doc, line or documented-group comment on each exported
constant and variable, and a comment on each exported struct field and
interface method. `String` and `Error` methods are no longer exempt.

It found 137 gaps: 81 in `types.go`, 18 in `link`, 16 in `events.go`, 7 in
`status.go`, 15 elsewhere. All are filled, from the code that raises each value
rather than from the names. **Result: 866 of 866 exported identifiers
documented, in all four packages.**

### Examples

`example_test.go` (package `xdcc_test`) has six examples. All have an `Output`
line and run under `go test`, against `internal/sim`, which an external test
package of this module may import:

| Example | Shows |
|---|---|
| `Example` | `link.New`, `NewClient` with a host-owned link, the host's pump, `Request`, `Wait`, `errors.As` on the outcome |
| `ExampleTransfer_Events` | One subscription: snapshot, events, lag, `EventFinished` last |
| `ExampleTransfer_Cancel` | `Cancel`, the cancelled outcome, `errors.Is(…, ErrCancelled)` |
| `ExampleClient_Partials` | Resume after a restart: a stopped first client, `Partials` from a second, `ResumeAsk`, `WatchStatus`, `DecideResume` |
| `ExampleConfig` | `NetPolicy`, `MaxFileSize`, `Timeouts`, `MinRate`, `Resume`, `Retry.BotBudget`, `MaxConcurrentTransfers` |
| `ExamplePackRequest` | The `With` options and `IsZero` |

The simulator and a minimal host pump are helpers at the end of the file.
With several examples in one file, `go doc` shows only each example's body.
Printed output is limited to what is deterministic. The integrity level, for
one, depends on whether the bot's MD5 notice arrives before verification, so
it is not printed.

### Versioning

`docs/VERSIONING.md` covers semantic import versioning, what the API is, what
counts as breaking before and after v1, deprecation, the supported Go versions
and platform, the `apidiff` check, and tagging (`vX.Y.Z`, `vX.Y.Z-rc.N`,
annotated, made only by the owner). `ARCHITECTURE.md` §8.1 points to it.

### Proposals for the owner

Not applied. Each would change the API before the freeze; the cost of each
grows after `v0.1.0-rc.1`.

1. **P1. Hide `IrcLink`'s library side.** `Claim`, `Events`, `HostClosed`,
   `ReaderClosed`, `Outbound` and `Close` are exported only because the root
   package calls them, and the doc says a host has no reason to. A host that
   reads `Events()` or calls `Close()` breaks its client. They could move to a
   type in `link/internal/…` reached through an unexported field, leaving
   `IrcLink` opaque. Not done now because the built-in client's tests may
   drive that side while it is being written. **Recommended before the rc.**
2. **P2. Go initialisms across `proto`, `link` and the root.** `IRC`, `CTCP`,
   `DCC`, `XDCC`, `CRC32` in one case: `ParseIRCMessage` → `ParseIRCMessage`,
   `DCCOffer` → `DCCOffer`, `XDCCStyle` → `XDCCStyle` (and `Config.XDCCStyle`),
   `PackCRC32` → `PackCRC32`, `IrcLink` → `IRCLink`, about 100 identifiers in
   all. The current spelling is consistent, comes from the Rust port, and is
   named in many documents. Now or never: after v1 it needs `/v2`.
3. **P3. `link` naming, the rest.** Make the event constants match the type,
   as the root package does: `LinkReady` → `EventReady` and so on. Consider
   `IrcLink` → `link.Link` and `HostLink` → `link.Host` (as `list.List`);
   `ARCHITECTURE.md` §8.1 names the current two.
4. **P4. Root types instead of aliases of internal ones.** `ErrorKind`,
   `RetryClass`, `IntegrityLevel`, `Publication`, `TerminalKind`,
   `CancelDisposition`, `ConflictPolicy`, `HeldReason`, `PublicationStage` and
   `RetryPolicy` are aliases (M6 report, point 3). `go doc` of the root shows
   neither their methods nor, for `RetryPolicy`, their fields: `Base`, `Cap`,
   `MaxAttempts`, `ProgressReset`, `AfterDelayBase`, `BotBudget`, `BotWindow`
   are documented only in `internal/machine`. The constants are now documented
   at the root; `RetryPolicy`'s fields are not. Defining the types in the root
   and converting at the boundary fixes that, at the cost of conversion code.
5. **P5. `PublicationStage` values.** `UnresolvedTransfer.Stage` has a type
   whose constants are not re-exported, so a host can only print it. Either
   re-export them (`StageClaimed`, `StageIntentDurable`, …) or keep it
   documented as diagnostic, as now.
6. **P6. `errors.Is` by kind.** `errors.As` and `Kind` work. An `Is` method on
   `*TransferError` that matches on `Kind` would allow
   `errors.Is(err, &xdcc.TransferError{Kind: xdcc.KindStalled})`. Additive, so
   it can wait.
7. **P7. `policy` test hooks.** `NewOfferRateLimiterWithFingerprinter`,
   `Fingerprinter` and `ErrNilFingerprinter` exist for deterministic tests and
   could move to `export_test.go`. `GO_PORT.md` GD-10 records them as a design
   decision, so this is the owner's call. More broadly, `OfferRateLimiter` and
   `Limits` are used only inside the module.
8. **P8. Trim `proto`.** Curator needs `BotNick`, `PackRef`, `CaseMapping`,
   `XDCCStyle` and `OutboundLine`. The parsers, framer and encoders serve the
   engine, the built-in client and the tests, all inside the module. After
   `link/ircclient` lands, what only the module uses could move to
   `internal/proto`, taking most of its 291 identifiers out of the frozen
   surface.
   `ARCHITECTURE.md` §8.1 lists the parse functions as stable, so this reverses
   an earlier plan.
9. **P9. Names as `string`.** `PackRequest.WithFileName` takes `[]byte` while
   every name the API returns is a `string`, except `Event.Name`, a
   `policy.SafeName`. `WithFileName(string)` would match Go hosts. `Event.Name`
   could stay a `SafeName` to keep the sanitisation visible in the type.
10. **P10. Two new promises in `VERSIONING.md`.** Partials and sidecars stay
    readable within a major version, and `Error` and `String` texts are not
    API. Both are written as policy; the owner may strike either.

### Checks

`gofmt -l .` empty; `go vet ./...`, `staticcheck ./...` (v0.8.2),
`go test -count=1 ./...` and `CGO_ENABLED=1 go test -race -short -count=1 ./...`
clean on the final commit, Go 1.27.5, Linux.

### Open

- **The owner's approval of the API**, and decisions on P1 to P10.
- `link/ircclient` needs its baseline in `docs/api/` once its API is approved,
  and must follow the `link` renames above.
- `v0.1.0-rc.1` is the owner's to tag, after both M10 parts merge.
- `PROJECT_MEMORY.md` is left to the merge of both parts, to avoid conflicts
  between the two branches.
- One run of the examples, among about 150, took 39 s and printed an
  unexpected line from `ExampleTransfer_Events` while other work loaded the
  host. It did not recur in later runs. The examples now use a short retry
  delay and print retries to the log, not to the checked output, so a retried
  transfer cannot fail them; the cause, likely a retry after a timing failure
  under load, is not established.
