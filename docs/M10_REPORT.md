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
