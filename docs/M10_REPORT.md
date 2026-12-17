# M10 report: built-in IRC client and API freeze

**Date:** 2026-12-16
**Authorization:** owner go-ahead for M3 to M12, 2026-12-15, with design decisions delegated. API approval is the owner's (`DEVELOPMENT_PLAN.md`, M10 "Done").

**Status: done.** The owner approved the public API as it stands on main at
`acfc077` (2026-12-16), and the maintainer tagged `v0.1.0-rc.1` there at the
owner's request. Later changes follow `VERSIONING.md`. The items under "Open"
below were written before the approval; the API approval and the tag are
settled, the baseline for `link/ircclient` is committed, and P6 and P8 stay
deferred.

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
exported types, constants, variables, struct fields), after the decisions
below:

| Package | Types | Functions | Methods | Constants | Variables | Fields | Total |
|---|---|---|---|---|---|---|---|
| `xdcc` (root) | 48 | 8 | 52 | 129 | 3 | 120 | 360 |
| `link` | 14 | 2 | 12 | 16 | 2 | 15 | 61 |
| `policy` | 23 | 9 | 42 | 63 | 2 | 29 | 168 |
| `proto` | 50 | 19 | 75 | 91 | 3 | 53 | 291 |
| **All** | 135 | 38 | 181 | 299 | 10 | 217 | **880** |

The first review counted 866. The root gained the `String` methods of its
own enums, the `PublicationStage` constants and `RetryPolicy`'s fields
(P4, P5); `link` lost the six library-side methods (P1); `policy` lost the
fingerprint hook (P7).

Per package, as first reviewed:

- **`xdcc`.** The shape is sound and idiomatic: one `Client` per link and
  directory, `Request(ctx, PackRequest) (*Transfer, error)` returning at once,
  `Wait`, `Outcome`, `Status`, `WatchStatus` and `Events` (an
  `iter.Seq[EventItem]`) that never block the library, synchronous
  `Cancel`. Options are value types with `With` methods that return copies
  (`PackRequest`) or plain structs whose zero value is the default (`Config`,
  `Timeouts`, `SecurityPolicy`, `AckPolicy`, `MinRate`). Enum zero values are
  the weakest claim (`ARCHITECTURE.md` §8). Errors are a `*TransferError`
  with a `Kind`, plus three sentinels. The weak points were an internal type
  leaking through `RecoveryReport`, aliases of internal types, mixed
  initialisms, one unused context, and two names for one M9 flag.
- **`link`.** The two-channel contract is right, and its doc states the
  concurrency rules. Type names repeated the package name
  (`link.LinkEvent`), and the library-side methods of the library end were
  exported only because the root package calls them.
- **`policy`.** Well documented already (one gap). Its unforgeable types follow
  GD-2. The rate limiter's test hook was public.
- **`proto`.** Well documented already (seven gaps). It spelled initialisms in
  mixed case throughout, consistently, but not as Go spells them. Much of it
  exists for the built-in client and the tests (P8, deferred).

The M9 additions fit the rest: `AckPolicy` and `MinRate` are zero-value-default
structs like `Timeouts`, `OfferRate` reuses `policy.RateConfig`, `BotBudget`
sits in `RetryPolicy`, and `EndedUnverified` has its constant, state, sentinel
error and outcome field in the same pattern as the other outcomes. The one
inconsistency, `PartialInfo.Unsized` beside `Event.SizeUnknown`, is fixed.

### Changes made in the review

| Old | New | Why |
|---|---|---|
| `link.LinkConfig`, `link.LinkEvent`, `link.LinkEventKind`, `link.LinkEpoch`, `link.LinkDownReason` | `link.Config`, `link.Event`, `link.EventKind`, `link.Epoch`, `link.DownReason` | The package name already says "link" (Effective Go, "Package names"; Code Review Comments, "Package Names"). |
| `link.ErrLinkClosed` | `link.ErrClosed` | Same, and as `net.ErrClosed`. |
| `RecoveryReport = store.RecoveryReport` (alias), entries `[]store.RecoveryEntry` with `Row store.Row` | `RecoveryReport{Entries []RecoveryEntry; ScanErr error}`, `RecoveryEntry{ID PartialID; FinalName string; Held; Published; CleanupPending; Err}` | The alias exposed an internal type whose `Row` field has a type no host can name, and the recovery table's row number, an implementation detail. Names follow `PartialInfo.ID` and `UnresolvedTransfer.FinalName`. |
| `IntegrityCrc32Filename`, `IntegrityMd5BotSupplied`, `IntegritySha256HostSupplied` | `IntegrityCRC32Filename`, `IntegrityMD5BotSupplied`, `IntegritySHA256HostSupplied` | Initialisms in one case (Code Review Comments, "Initialisms"), as `WithExpectedSHA256` in the same package already was. |
| `PartialInfo.Unsized` | `PartialInfo.SizeUnknown` | The same fact had two names in M9's additions; `Event.SizeUnknown` and `SecurityPolicy.AllowUnknownSize` already used this one. |
| `proto.ErrUnsupportedCaseMapping` of unexported type `errUnsupportedCaseMapping` | type `error`, from `errors.New` | An exported variable of an unexported type; changing that type later would be an incompatible change. Text and comparisons unchanged. |
| `NewClient(ctx, cfg)` ignored `ctx` | An ended `ctx` returns its error before anything is opened | A parameter must do what the API implies. Now as `Request` and `Partials`: `ctx` bounds the call only. Test `TestNewClientCancelled`. |
| `Config` doc: "The built-in IRC client is M10; until then Link is required" | States the required fields and the field-name literal rule | The built-in client drives a link too, so `Link` stays required. |
| `Config.MaxConcurrentTransfers` doc described a `Limits` field | Says what it caps, its default and its maximum | Comment above the wrong thing. |
| 137 missing doc comments | All present | See "Doc coverage". Two existing comments were wrong: `Event.Refused` named `SourceRequireMatch` (it is `SourceCheckRequireMatch`), and `WithExpectedSize` did not say a mismatch fails with `KindSizeChanged`. |
| Package `xdcc` doc: "The API is a draft until M10" | Overview of the flow, concurrency, errors and compatibility | The package comment is the first thing `go doc` shows. |

### Decisions on the proposals

The first review left ten proposals for the owner. **The maintainer decided
them under the owner's delegation** (2026-12-16); the owner's approval of the
API as a whole remains the M10 gate. One line of reasoning each:

| # | Proposal | Decision | Reasoning |
|---|---|---|---|
| P1 | Hide the link's library side | Applied | A host that read `Events()` or called `Close()` would break its client; hosts, the built-in client included, need only `link.Host`. |
| P2 | Go initialisms everywhere | Applied | Go spells initialisms in one case, and after v1 a rename needs `/v2`: now or never. |
| P3 | `link.Link`, `link.Host`, `Event*` constants | Applied, with P1 | The package name says "link" already, and the constants should carry their type's name as the root's do; one change to `link` instead of two. |
| P4 | Root types instead of aliases of internal types | Applied, to every alias | `go doc` of an alias shows neither the fields, the constants under the type, nor `String`, so one rule for all of them beats keeping some aliases. |
| P5 | `PublicationStage` constants | Applied | A host can compare a stage, not only print it, at the cost of seven constants. |
| P6 | `errors.Is` by kind | Deferred | Additive, so it can come in a minor release once a host asks. |
| P7 | `policy` test hooks out of the API | Applied | A fingerprint function a remote party can predict defeats the limiter, so only tests may choose one. |
| P8 | Trim `proto` to what hosts use | Deferred until `link/ircclient` lands | What the built-in client needs from `proto` decides what can move to `internal/proto`. |
| P9 | `WithFileName(string)` | Applied | Hosts hold names as strings, and the request copied the bytes anyway. `Event.Name` stays a `policy.SafeName`, so the sanitisation shows in the type. |
| P10 | Two promises in `VERSIONING.md` | Accepted as written | Partials and sidecars stay readable within a major version, and `Error` and `String` texts are not API. |

What each applied decision changed:

- **P1 and P3, package `link`.** The library end's channels and close signals
  are now `internal/linkside.Core`, generic over the event and item types so
  that it does not import `link`. `link.Link` holds an unexported `*Core`,
  registers an accessor with `linkside` at init, and has no methods; the root
  package reaches the `Core` with `linkside.Of`, a type assertion (no
  `reflect`). `NewClient` refuses a nil or zero `Link`. Tests:
  `TestLibrarySideOf`, `TestNewClientZeroLink`.
- **P2.** 98 identifiers, mechanically, at word boundaries, in code and in
  `docs/`. String literals are untouched, so no wire text, `String()` text
  (the Rust variant names), error text or golden key changes. Test and fuzz
  function names are not API and keep theirs, so fuzz seed directories stay.
  No `Id`, `Ip`, `Tls` or `Url` occurred. The public ones are
  `Config.XdccStyle` → `Config.XDCCStyle` at the root, and in `proto`:
  `Ctcp` → `CTCP`, `CtcpCarrier` → `CTCPCarrier`, `CtcpCarrierNotice` → `CTCPCarrierNotice`, `CtcpCarrierPrivmsg` → `CTCPCarrierPrivmsg`, `CtcpEmptyTag` → `CTCPEmptyTag`, `CtcpEncodeBadTag` → `CTCPEncodeBadTag`, `CtcpEncodeError` → `CTCPEncodeError`, `CtcpEncodeErrorKind` → `CTCPEncodeErrorKind`, `CtcpEncodeForbiddenByte` → `CTCPEncodeForbiddenByte`, `CtcpEncodeTooLong` → `CTCPEncodeTooLong`, `CtcpError` → `CTCPError`, `CtcpErrorKind` → `CTCPErrorKind`, `CtcpForbiddenByte` → `CTCPForbiddenByte`, `CtcpNotCtcp` → `CTCPNotCTCP`, `CtcpPrivmsg` → `CTCPPrivmsg`, `CtcpTooLong` → `CTCPTooLong`, `DccAccept` → `DCCAccept`, `DccChat` → `DCCChat`, `DccEncodeError` → `DCCEncodeError`, `DccEncodeErrorKind` → `DCCEncodeErrorKind`, `DccEncodeInvalidValue` → `DCCEncodeInvalidValue`, `DccEncodeLegacyNameNeedsQuotes` → `DCCEncodeLegacyNameNeedsQuotes`, `DccEncodePassiveNeedsSize` → `DCCEncodePassiveNeedsSize`, `DccEncodeTooLong` → `DCCEncodeTooLong`, `DccEncodeUnrepresentableAddress` → `DCCEncodeUnrepresentableAddress`, `DccEncodeUnsupported` → `DCCEncodeUnsupported`, `DccKind` → `DCCKind`, `DccMessage` → `DCCMessage`, `DccMessageAccept` → `DCCMessageAccept`, `DccMessageKind` → `DCCMessageKind`, `DccMessageOther` → `DCCMessageOther`, `DccMessageResume` → `DCCMessageResume`, `DccMessageSend` → `DCCMessageSend`, `DccOffer` → `DCCOffer`, `DccParseBadAddress` → `DCCParseBadAddress`, `DccParseBadFieldCount` → `DCCParseBadFieldCount`, `DccParseBadName` → `DCCParseBadName`, `DccParseBadPort` → `DCCParseBadPort`, `DccParseBadPosition` → `DCCParseBadPosition`, `DccParseBadSize` → `DCCParseBadSize`, `DccParseBadToken` → `DCCParseBadToken`, `DccParseEmptyName` → `DCCParseEmptyName`, `DccParseError` → `DCCParseError`, `DccParseErrorKind` → `DCCParseErrorKind`, `DccParseImplausibleAddress` → `DCCParseImplausibleAddress`, `DccParseMissingType` → `DCCParseMissingType`, `DccParseNotDcc` → `DCCParseNotDCC`, `DccParsePortZeroWithoutToken` → `DCCParsePortZeroWithoutToken`, `DccParseSuspectedTruncation` → `DCCParseSuspectedTruncation`, `DccParseTooFewFields` → `DCCParseTooFewFields`, `DccParseUnexpectedToken` → `DCCParseUnexpectedToken`, `DccParseUnsolicited` → `DCCParseUnsolicited`, `DccParseUnterminatedQuote` → `DCCParseUnterminatedQuote`, `DccResume` → `DCCResume`, `DccSecureChat` → `DCCSecureChat`, `DccSecureSend` → `DCCSecureSend`, `DccTurbo` → `DCCTurbo`, `DccUnknown` → `DCCUnknown`, `EncodeCtcp` → `EncodeCTCP`, `ErrInvalidXdccCommand` → `ErrInvalidXDCCCommand`, `ExtractCtcp` → `ExtractCTCP`, `InboundCtcp` → `InboundCTCP`, `IrcBadCommand` → `IRCBadCommand`, `IrcEmptyPrefix` → `IRCEmptyPrefix`, `IrcError` → `IRCError`, `IrcErrorKind` → `IRCErrorKind`, `IrcForbiddenByte` → `IRCForbiddenByte`, `IrcMessage` → `IRCMessage`, `IrcMessageTooLong` → `IRCMessageTooLong`, `IrcMissingCommand` → `IRCMissingCommand`, `IrcTagsTooLong` → `IRCTagsTooLong`, `MayCarryDccOffer` → `MayCarryDCCOffer`, `PackCrc32` → `PackCRC32`, `ParseCtcp` → `ParseCTCP`, `ParseDcc` → `ParseDCC`, `ParseIrcMessage` → `ParseIRCMessage`, `XdccCancel` → `XDCCCancel`, `XdccCase` → `XDCCCase`, `XdccCommand` → `XDCCCommand`, `XdccCommandKind` → `XDCCCommandKind`, `XdccInfo` → `XDCCInfo`, `XdccList` → `XDCCList`, `XdccLower` → `XDCCLower`, `XdccMeta` → `XDCCMeta`, `XdccPackBare` → `XDCCPackBare`, `XdccPackForm` → `XDCCPackForm`, `XdccPackHash` → `XDCCPackHash`, `XdccQueue` → `XDCCQueue`, `XdccRemove` → `XDCCRemove`, `XdccSend` → `XDCCSend`, `XdccStyle` → `XDCCStyle`, `XdccUpper` → `XDCCUpper`, `XdccVerb` → `XDCCVerb`, `XdccVerbGet` → `XDCCVerbGet`, `XdccVerbSend` → `XDCCVerbSend`.
  Three internal names (`machine.IntegrityCrc32Filename` and its two
  siblings) followed, so each name means one thing.
- **P4.** `RetryPolicy` is a root struct with the same fields, now
  documented, converted to `machine.RetryPolicy` where the engine uses it.
  `ErrorKind`, `RetryClass`, `IntegrityLevel`, `Publication`,
  `TerminalKind`, `HeldReason`, `CancelDisposition`, `ConflictPolicy` and
  `PublicationStage` are root `uint8` types with `iota` constants and a
  `String` that delegates, so their text is unchanged; values are converted
  where an outcome, partial or event leaves the engine. Each constant's value
  is the internal one (`TestEnumsMatchInternal`, 75 constants), and no
  internal value lacks a root constant (`TestEnumsComplete`).
- **P5.** `StageNone`, `StageClaimed`, `StageIntentDurable`,
  `StagePublishInFlight`, `StagePublishUnknown`, `StagePublished`,
  `StageCleaned`, in ledger order. `PublicationStage` is `uint8` like the
  other enums; the ledger keeps its `uint32` for atomic storage.
- **P7.** `Fingerprinter`, `NewOfferRateLimiterWithFingerprinter` and
  `ErrNilFingerprinter` are unexported and re-exported to the tests by
  `policy/export_test.go` under their old names. `GO_PORT.md` GD-7 and GD-10
  say so. The API now has no exported interface (`VERSIONING.md` updated).
- **P9.** `PackRequest.WithFileName(name string)`. Validation is unchanged:
  `Request` sanitises with `policy.SafeNameFromBytes` and refuses an unsafe
  name with `KindPolicyRefused`, wrapping the `policy.NameRefusal`
  (`TestWithFileNameRefused`).

### Renames the built-in client must apply

`link/ircclient` is a host of the link and imports `link` and `proto`. Against
`main` at `31f4648`, package `link` renames are:

| `main` | Now |
|---|---|
| `link.IrcLink` | `link.Link` (no methods; the host only passes it to `xdcc.Config.Link`) |
| `link.HostLink` | `link.Host` |
| `link.LinkConfig` | `link.Config` |
| `link.LinkEvent` | `link.Event` |
| `link.LinkEventKind` | `link.EventKind` |
| `link.LinkEpoch` | `link.Epoch` |
| `link.LinkDownReason` | `link.DownReason` |
| `link.ErrLinkClosed` | `link.ErrClosed` |
| `link.LinkReady` | `link.EventReady` |
| `link.LinkLine` | `link.EventLine` |
| `link.LinkNickChanged` | `link.EventNickChanged` |
| `link.LinkDown` | `link.EventDown` |
| `(*IrcLink).Claim`, `Events`, `HostClosed`, `ReaderClosed`, `Outbound`, `Close` | removed from the API (`internal/linkside`); a host never needs them |

Unchanged: `New`, `InboundTx` (`Deliver`, `TryDeliver`, `Close`),
`OutboundRx` (`C`, `Close`), `InboundLine`, `NewInboundLine`,
`OutboundItem`, `LineClass` and its constants, `DownConnectionLost`,
`DownServerClosed`, `DownHostRequest`, `ErrFull` and the capacity constants.
The `proto` renames are the P2 list above; `xdcc.Config.XdccStyle` becomes
`XDCCStyle`. Every rename is a word-boundary replacement of whole
identifiers, in that order for `link` (the longer `LinkEventKind` before
`LinkEvent`), and none touches a string literal.

### `apidiff` report

The baseline is `docs/api/root.export`, `link.export`, `policy.export` and
`proto.export`, written by `apidiff` at `golang.org/x/exp`
`v0.0.0-20261214193729-c46b427933ef`, regenerated after the decisions. For
review, the report of this branch against `main` at `31f4648`, which is the
whole API change M10 makes so far (the P2 renames, which appear as removed
and added pairs, are summarised):

```text
xdcc
Incompatible changes:
- (*Client).RecoveryReport: changed from func() RecoveryReport to func() RecoveryReport
- (*Transfer).Cancel, (*Transfer).CancelAndDiscard: CancelDisposition is now a root type
- Completed.Integrity, Completed.Publication, Event.Cause, PartialInfo.Held,
  TransferError.Kind, TransferError.Retry: changed from internal/machine or
  internal/store types to root types
- Config.Link: changed from *link.IrcLink to *link.Link
- Config.Retry, DefaultRetryPolicy: RetryPolicy changed from internal/machine.RetryPolicy to a root struct
- Config.XdccStyle: removed (Config.XDCCStyle added)
- ErrorKind, RetryClass, IntegrityLevel, Publication, TerminalKind, HeldReason,
  CancelDisposition, ConflictPolicy: changed from aliases to root types, with
  every constant changing type accordingly
- PackRequest.WithConflictPolicy: ConflictPolicy is now a root type
- PackRequest.WithFileName: changed from func([]byte) PackRequest to func(string) PackRequest
- PartialInfo.Unsized: removed (PartialInfo.SizeUnknown added)
- RecoveryReport: changed from internal/store.RecoveryReport to RecoveryReport
- UnresolvedTransfer.Stage: changed from internal/machine.LedgerStage to PublicationStage
Compatible changes:
- Config.XDCCStyle, PartialInfo.SizeUnknown, RecoveryEntry: added
- StageNone, StageClaimed, StageIntentDurable, StagePublishInFlight,
  StagePublishUnknown, StagePublished, StageCleaned: added

link
Incompatible changes:
- (*InboundTx).Deliver: changed from func(context.Context, LinkEvent) error to func(context.Context, Event) error
- (*InboundTx).TryDeliver: changed from func(LinkEvent) error to func(Event) error
- DownConnectionLost, DownHostRequest, DownServerClosed: changed from LinkDownReason to DownReason
- ErrLinkClosed, HostLink, IrcLink, LinkConfig, LinkDown, LinkDownReason, LinkEpoch,
  LinkEvent, LinkEventKind, LinkLine, LinkNickChanged, LinkReady: removed
- New: changed from func(LinkConfig) (*IrcLink, HostLink) to func(Config) (*Link, Host)
- OutboundItem.Epoch: changed from LinkEpoch to Epoch
Compatible changes:
- Config, DownReason, Epoch, ErrClosed, Event, EventDown, EventKind, EventLine,
  EventNickChanged, EventReady, Host, Link: added

policy
Incompatible changes:
- ErrNilFingerprinter, Fingerprinter, NewOfferRateLimiterWithFingerprinter: removed

proto
Incompatible changes:
- the 95 P2 identifiers: removed, each with its replacement added
- ErrUnsupportedCaseMapping: changed from errUnsupportedCaseMapping to error
- LineContextOf: changed from func(*IrcMessage) LineContext to func(*IRCMessage) LineContext
```

Every line is one of the changes above; nothing else moved. CI's `api` job
runs the comparison against `docs/api/` on every push. It warns before v1
and fails once a `v1.0.0` or later tag exists; `apidiff` itself exits 0
either way, so the job tests whether `apidiff -incompatible` printed
anything. `CONTRIBUTING.md` has the same loop to run by hand. When
`link/ircclient` lands, the job lists it as "new package: no baseline" until
its baseline is written, which should happen when the owner approves its API.

### Doc coverage

`doc_test.go` (`TestExportedIdentifiersDocumented`) finds the public
packages itself: every directory with Go files outside `internal/`,
`testdata/`, `tools/` and `docs/`, skipping `package main` and nested
modules. `link/ircclient` will be checked without editing the test. It
requires a package comment, a doc comment naming each exported function,
method and type, a doc, line or documented-group comment on each exported
constant and variable, and a comment on each exported struct field and
interface method. `String` and `Error` methods are not exempt.

The first pass found 137 gaps: 81 in `types.go`, 18 in `link`, 16 in
`events.go`, 7 in `status.go`, 15 elsewhere. All were filled, from the code
that raises each value rather than from the names, and everything the
decisions added is documented. **Result: 880 of 880 exported identifiers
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

### The `ExampleTransfer_Events` failure

**What happened.** One run of the examples, among about 150, failed: the
output had a line the example did not expect, and `go test` took 39 s
instead of about 1 s, while other work ran on the host.

**Not reproduced by load.** The same flow, instrumented to fail on any retry,
rejection, lag or non-completed outcome, ran 1,550 times without one:
500 with `GOMAXPROCS=2` and 24 busy loops, 150 of all examples under the
same load, 150 under `fsync`-heavy disk load, and 400 while the race suite
ran in a loop. Scheduling and disk latency do not cause it.

**Root cause.** The simulated bot, like iroffer, listens for one DCC
connection and takes the first that arrives, so any process on the host that
dials that port number first takes the transfer. The mechanism is
reproduced below; which process dialled is inferred, not captured. The
built-in client's tests were running in parallel at the time, and they
reconnect every 10 to 50 ms to loopback ports taken from a listener that was
then closed (`freePort`); the kernel hands such port numbers out again, here
to the bot. The example's own connect then fails with
`KindConnectFailed`, which is retryable, and the transfer retries after up
to 30 s of jittered delay (the 39 s), then completes. The extra line was the
example's retry line. The library behaved as specified; the example's
checked output depended on the rest of the host.

**Fix.** `TestStrayConnectionRetries` reproduces the cause on demand: a
`Config.Dial` sends one stray connection to the bot's port before the real
one, and the test checks the retry (`KindConnectFailed`) and the completion.
The example now logs retries to stderr, outside its checked output, with a
comment saying why, so its output depends only on the library. Its helper's
shorter retry delay is kept only so that such a run stays quick; it is not
the fix.

### Versioning

`docs/VERSIONING.md` covers semantic import versioning, what the API is, what
counts as breaking before and after v1, deprecation, the supported Go versions
and platform, the `apidiff` check, and tagging (`vX.Y.Z`, `vX.Y.Z-rc.N`,
annotated, made only by the owner). `ARCHITECTURE.md` §8.1 points to it.

### Checks

`gofmt -l .` empty; `go vet ./...`, `staticcheck ./...` (v0.8.2),
`go test -count=1 ./...` and `CGO_ENABLED=1 go test -race -short -count=1 ./...`
clean on the final commit, Go 1.27.5, Linux.

### Open

- **The owner's approval of the API as a whole**, the remaining M10 gate.
- P6 (`errors.Is` by kind) is deferred, additive. P8 (trim `proto`) waits
  for `link/ircclient`.
- `link/ircclient` must apply the renames above, needs only `link.Host`, and
  needs its baseline in `docs/api/` once its API is approved.
- `v0.1.0-rc.1` is the owner's to tag, after both M10 parts merge.
- `PROJECT_MEMORY.md` is left to the merge of both parts, to avoid conflicts
  between the two branches.

## Built-in IRC client

**Branch:** `m10-ircclient`, from `main` at `31f4648`, rebased onto `m10-api` at `f108e82` with its renames applied.
**Scope:** `DEVELOPMENT_PLAN.md` M10: TLS, SASL, registration, nick collision, PING, join, rejoin, STS, reconnect. Required tests: a fake server for each registration path, link loss during a transfer, certificate failure, and the §3.6 link tests against the built-in client.

### What was built

Package `link/ircclient`, standard library only. It is a host of package `link`: it drives a `link.Host` exactly as an embedding host does, with a new epoch per connection, `EventReady` once registered and joined, every later line as `EventLine`, `EventNickChanged`, `EventDown` with a reason, and outbound items of an old epoch discarded. `ARCHITECTURE.md` §6, "Built-in IRC client", has the behaviour table.

| File | Contents |
|---|---|
| `config.go` | `Config`, `TLSConfig`, `Channel`, `Timeouts`, `Backoff`, `FloodControl`, defaults, validation; `Secret`, which prints as `[redacted]` through fmt and slog |
| `client.go` | `Client`, `New`, `Run` (connect, backoff with jitter, STS target), `Stats`, TLS configuration with pinned keys |
| `conn.go` | One connection: the reader (framing with `proto.LineFramer`, parsing with `proto.ParseIRCMessage`, registration, CAP, SASL, nicks, joins, liveness, STS) and the writer (QUIT, control lines, library items, token bucket) |
| `sasl.go` | PLAIN, EXTERNAL, SCRAM-SHA-256, `AUTHENTICATE` chunking |
| `sts.go` | `STSPolicy`, `STSStore`, `MemorySTSStore`, the `sts` value parser |
| `flood.go` | The token bucket |
| `errors.go` | `ClientError{Kind, Detail, Err}`, `ErrorKind` with `Fatal()` |

Exported API:

| Identifier | One line |
|---|---|
| `New(Config, link.Host) (*Client, error)` | Validates the configuration and returns a client for the host end of a link |
| `(*Client).Run(ctx) error` | Connects and reconnects until ctx ends, the library shuts down, or a fatal error; closes both host halves on return |
| `(*Client).Stats() Stats` | Counters: connections, registrations, lines, stale, best-effort and control drops |
| `Config` | Server, `Plaintext` opt-in, TLS, password, nicks, user, SASL, channels, `RejoinOnKick`, STS store, flood control, timeouts, backoff, `Dial` hook, logger, quit message |
| `TLSConfig` | `RootCAs`, `ServerName`, client `Certificates`, `PinnedKeys`, `MinVersion` (default TLS 1.2) |
| `SASLConfig`, `SASLMechanism` | `SASLNone`, `SASLPlain`, `SASLExternal`, `SASLSCRAMSHA256` |
| `Channel` | Name and key |
| `Timeouts`, `Backoff`, `FloodControl` | Phase bounds, reconnect delays, the token bucket |
| `Default*` constants | The defaults of the zero values |
| `Secret`, `NewSecret` | A password or key that never prints |
| `STSPolicy`, `STSStore`, `MemorySTSStore`, `NewMemorySTSStore` | STS persistence, host-replaceable |
| `ClientError`, `ErrorKind` | Errors, with `Fatal()` saying whether Run stops |

The names follow the API review: initialisms in one case (`SASLSCRAMSHA256`, `STSPolicy`, `TLSConfig`), `uint8` enums with `String`, a `XxxError{Kind}` error, and a doc comment on every exported identifier and field, which `TestExportedIdentifiersDocumented` checks. The baseline is `docs/api/link_ircclient.export`, written with the pinned `apidiff` as `CONTRIBUTING.md` says; the CI `api` job finds packages itself, so it compares this one with no change to the workflow. All five baselines were regenerated with `GOFLAGS=-trimpath`, which keeps the checkout's path out of the export data; `apidiff` reports no change between the old and new files.

### Decisions

| Decision | Reason |
|---|---|
| Standard library only | `ARCHITECTURE.md` §5 rejects third-party IRC libraries: `proto` already frames and parses IRC byte-exactly, bounded and fuzzed. SCRAM needs only `crypto/pbkdf2` and `crypto/hmac`, plus, since the review, `golang.org/x/text/secure/precis` from the existing `x/text` dependency to prepare its credentials. No dependency was added. |
| Fatal errors end `Run` | A refused certificate, password, ban, erroneous nick sequence or SASL exchange would be refused again on retry. (Revised after review: nicks refused as in use or unavailable are retried, with random fallbacks, since a hostile user or the client's own ghosts can hold them.) The host must change something, so `Run` returns the error instead of reconnecting forever. Network failures, ERROR, ping and registration timeouts are retried with backoff. |
| SASL is required once configured | Registering without the account a host configured would silently change who downloads. Missing capability, missing mechanism, a server without CAP, and a wrong SCRAM server signature all fail closed. |
| PLAIN only over TLS | Otherwise the password crosses the network in the clear. SCRAM and EXTERNAL do not have that problem, though SCRAM over plaintext gives an eavesdropper enough for an offline dictionary attack; the client logs a warning (refusing it would need a new opt-in field). |
| Pinned keys, no "insecure" switch | `SECURITY.md` §9 offers pinning for self-signed networks; a switch that turns verification off would be the easy wrong choice. |
| Unsupported `CASEMAPPING` becomes `ascii` | `ascii` folds least, so a mapping the library cannot perform (such as `rfc7613`) can make it miss a match but never attribute a message to the wrong nick. |
| `EventReady` waits for the joins | `ARCHITECTURE.md` §6 makes channel membership the pump's job before `EventReady`. Each wait (end of MOTD, joins) is bounded by `Timeouts.Join`, so a server that never answers still gets a ready link. |
| Flood control keeps library order | The link contract forbids reordering by class. The class acts only on what happens without a token: a best-effort line (`XDCC CANCEL`, `XDCC REMOVE`) is dropped rather than delayed, as the session already does when its queue is full. The client's own control lines (PONG, JOIN) go first. Registration is not paced. |
| STS upgrade is sticky for the run | The specification requires a policy only from a TLS connection, but once a plaintext connection advertised an upgrade, going back to plaintext for the rest of the run would only help a downgrade attacker. |
| Liveness by read deadlines | The reader's deadline is the next timer (liveness, registration, MOTD, joins, rejoin, QUIT). A read timeout on `crypto/tls` connections is recoverable (`conn.go` in the standard library keeps temporary errors out of its sticky error). No extra goroutine or ticker. |

### Tests

All tests wait on conditions with deadlines; none sleeps a fixed time to stand in for one. Certificates are made at test time with `crypto/x509`; no private key is committed.

The client uses only the host half of the link (`Deliver`, `C`, `Close`). In its own tests that half is a small unexported interface over a fake library end, so they need nothing from the library side, which `internal/linkside` keeps from hosts; the real link is exercised by the root package's tests below, through `xdcc.Client`.

| Test | Covers |
|---|---|
| `TestRegisterPlain` | Plaintext path: `CAP LS 302` (multi-line, tagged), `PASS`, `NICK`, `USER`, `CAP END`, 001, 005 `CASEMAPPING`, 422, two joins (one with a key, one answered in a different case), `EventReady` with epoch, nick and mapping, PING answered with any 0x01 removed and not delivered, a tagged line delivered byte-exact, an outbound item written |
| `TestRegisterTLS` | TLS path verified against configured roots and the server name |
| `TestPlaintextIsOptIn` | Without `Plaintext`, the first byte on the wire is a TLS handshake record |
| `TestCertificateRefused` | Unknown authority, wrong name, expired, and an unpinned key: `KindCertificate`, nothing sent, no reconnect |
| `TestPinnedKey` | A pinned key accepts a certificate whose chain and name would fail |
| `TestSASLPlain`, `TestSASLPlainFailure` | PLAIN success (exact payload, 900, 903, `CAP END`); 904 ends Run with `KindSASLFailed`, no `CAP END`, no reconnect |
| `TestSASLPlainNeedsTLS` | PLAIN on plaintext: `KindSASLInsecure`, no `AUTHENTICATE` |
| `TestSASLUnavailable` | No `sasl` capability, mechanism not offered, server without CAP: `KindSASLUnavailable` |
| `TestSASLExternal` | EXTERNAL with a client certificate the server requires and verifies |
| `TestSASLScram`, `TestScramVector` | SCRAM-SHA-256 against a server that recomputes the proof; a forged server signature fails; the RFC 7677 §3 vector; malformed server-first messages refused |
| `TestAuthenticateChunks` | 400-byte chunks and the trailing `+` |
| `TestNickCollision`, `TestNickExhausted` | 433, 437, 436 walk `AltNicks` then `me_`, `me_2`; a later NICK gives `EventNickChanged`; 432 with no alternatives is fatal |
| `TestRegistrationErrors` | 464, 465, 463 are fatal; ERROR and a registration timeout are retried |
| `TestSTSUpgrade` | Plaintext `sts=port=` drops the connection before `CAP END` and upgrades; a plaintext duration is not stored; the TLS duration is; a new client with the same store goes straight to TLS; `duration=0` deletes |
| `TestSTSNoFallback` | With a policy and a refused certificate, no plaintext connection is made |
| `TestLivenessTimeout` | Client PING after silence; an answer keeps the connection; no answer gives `EventDown` and a new connection with epoch 2 |
| `TestFloodControlOrdering`, `TestBucket` | With the bucket empty: PONG before the waiting library line, library lines in order, the best-effort line dropped, about one line per interval |
| `TestJoinAndRejoin`, `TestJoinTimeout` | Ready only after every join is answered (a refusal counts); KICK delivered and rejoined; unanswered MOTD and joins bounded |
| `TestEpochsAndStaleItems` | ERROR gives `EventDown` `ServerClosed`; items of epoch 1 never reach the epoch 2 connection (LT-7) |
| `TestShutdown`, `TestShutdownQuitTimeout`, `TestLibraryCloses` | QUIT, `EventDown` `HostRequest`, both halves closed, Run returns nil; a server ignoring QUIT; the library shutting down first |
| `TestFIFOBothWays`, `TestInboundWhileWritesHeld` | LT-1 and LT-5 through the client; LT-2 with writes held in a connection wrapper (socket buffers are not shrunk) |
| `TestConfigErrors`, `TestSecretRedacted`, `TestRunOnce` | Validation; secrets never print through fmt verbs or slog |
| Added after the review of the IRC client | `TestPingFlood` (bounded control queue, library line not starved), `TestNickRandomFallback`, `TestRandomNick`, `TestNickAllBusyRetried` (busy nicks retried, not fatal), `TestBackoffAfterEarlyDrop`, `TestHealthyUp` (backoff not reset by a drop right after 001), `TestNickRegain`, `TestNickRegainMonitor`, `TestScramPRECIS`, `TestSASLScramPlaintextWarns`, `TestPasswordWaitsForSTS`, `TestCaseMappingChange`, `TestJoinForwarded`, `TestDownReasons`, zero host halves in `TestConfigErrors` and `link.TestZeroHostHalves` |

In the root package, the §3.6 link tests that need a host now run against both the test pump and the built-in client, as subtests `pump` and `builtin`: LT-4 (`TestLineSendCancelled`), LT-7 and LT-8 (`TestLinkDown`), LT-9 (`TestHostClosesLink`) and LT-10 (`TestCancelWithOutboundFull`). The rig's host is an interface with the pump's operations; the built-in client gets them through its `Dial` hook, with a connection wrapper that records writes and holds them. LT-3 and LT-6 test the channel pair itself and stay in `link`. Two more root tests use the built-in client against the simulator: `TestBuiltinDownload`, and `TestBuiltinLinkLossResume`, where the IRC connection drops while data flows, the DCC connection is then reset, and the retry waits for the next `EventReady` and resumes with one `DCC RESUME`, completing in two attempts.

### Against a real server

`TestErgo` (env-gated, `XDCC_ERGO=1`) starts Ergo 2.19.1 (`ghcr.io/ergochat/ergo`, pinned by digest) with `docker --context default`, bound to 127.0.0.1 only, with STS enabled through Ergo's environment overrides. It pins the container's self-signed key, registers an account over a connection with a client certificate, and checks the STS upgrade from the plaintext port (policy stored with Ergo's port and duration, two connections), SASL PLAIN, SCRAM-SHA-256 and EXTERNAL each logged in (NickServ STATUS names the account), a wrong password failing with `KindSASLFailed`, and a nick collision resolved to `dup_`. Docker chooses the host ports (`-p 127.0.0.1::6697`), which stay bound while the container runs; the client is configured with the container's ports, which are also what STS advertises, and its `Dial` hook maps them to the published ones and refuses any other address. It passed on 2026-12-16. It proves only that Ergo version and configuration; no public network was used.

```sh
XDCC_ERGO=1 go test -count=1 -run TestErgo -v ./link/ircclient
```

### References

Behaviour was taken from the specifications: IRCv3 capability negotiation (`CAP LS 302`, multi-line LS, `cap-notify`), SASL 3.1 (chunking, numerics 900 to 908), STS (upgrade, persistence, rescheduling, `duration=0`, no fallback), RFC 4616 (PLAIN), RFC 4422 appendix A (EXTERNAL), RFC 5802 and RFC 7677 (SCRAM, the test vector), and Modern IRC for numerics and `CASEMAPPING`. Ergo 2.19.1 served as the real server. The SASL numerics were compared with `ircevent/irc_sasl.go` of `github.com/ergochat/irc-go` (MIT), which also treats 907 as success and 902 as failure; no code was copied from it or from any other IRC library, and no dependency was added.

No test dials a port number it has let go. A test that reconnects every 10 to 50 ms to a freed port could land on a listener of a test running in parallel in another package, such as a simulated bot's DCC listener, and take its connection. Every fake server's listener is closed by a cleanup registered before the client's, so only after `Run` has returned, and the Ergo test lets Docker choose its ports instead of freeing a listener's port for Docker to bind.

### Checks

`gofmt -l .` empty, `go vet ./...`, `staticcheck ./...`, `go test -count=1 -timeout 30m ./...`, and `CGO_ENABLED=1 go test -race -short -count=1 ./...` clean. The new tests passed `-count=10`, with the race detector for `link/ircclient` and for the shared root link tests.

### Open

- **Owner review of the API** above, with the rest of M10's API review.
- ~~SASLprep~~: closed after review. SCRAM credentials are prepared with PRECIS (RFC 8265), the successor of SASLprep.
- ~~No nick regain~~: closed after review. The client retries its preferred nick every 90 s once ready, and at once through `MONITOR` when the server offers it.
- **Fatal errors stop `Run`.** A host that wants to retry them, for example after a transient certificate problem, calls `New` and `Run` again.
- **STS for IP-address servers** is stored like any host; the specification only says servers should not advertise a policy without SNI.
- The shared link tests use the built-in client as a second host; the other root tests still use the pump, which keeps their run time.
