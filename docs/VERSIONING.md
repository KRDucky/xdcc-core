# Versioning policy

This is the versioning policy of the Go module `github.com/KRDucky/xdcc-core`.
It replaces the "Versions" paragraph of `ARCHITECTURE.md` §8.1 as the
reference, and agrees with it.

## Module versions

The module follows [semantic import
versioning](https://go.dev/ref/mod#versions): versions are `vMAJOR.MINOR.PATCH`,
and a major version from 2 on is part of the module path
(`github.com/KRDucky/xdcc-core/v2`), so two majors can be used side by side.

| Version | Meaning |
|---|---|
| `v0.Y.Z` | The API may still change, under the rules for v0 below. |
| `v1.0.0` and later | Go's import compatibility rule applies: a later v1 release builds and behaves as documented for every program that built against an earlier v1 release. |
| `v2.0.0` and later | Needed for any incompatible change after v1, with the path ending in `/v2`. |

The module is at v0. `DEVELOPMENT_PLAN.md` gates the first releases:
`v0.1.0-rc.1` once the owner approves the M10 API, and `v0.1.0` only after
M11's real-world evidence.

## What the API is

The API is every exported identifier of every package outside `internal/`
and `tools/`, with its documented behaviour: the root package `xdcc`, `link`,
`policy`, `proto`, and `link/ircclient` once it exists. `docs/api/` holds its
baseline for `apidiff`.

Not part of the API, and free to change in any release:

- packages under `internal/`, and `tools/`;
- the text of `Error` and `String` methods. Programs compare errors with
  `errors.Is`, `errors.As` and the `Kind` field, never by their text;
- exact default values that are documented as defaults (timeouts, retry
  delays, capacities), within the limits their documentation states;
- unexported fields, and the order of struct fields;
- anything documented as diagnostic, such as `PublicationStage`.

## What counts as a breaking change

A change is **breaking** if a program that used the API as documented no
longer builds, or builds but behaves differently in a way the documentation
promised. This includes:

- removing or renaming an exported identifier, or changing its type or
  signature (everything `apidiff` lists as incompatible);
- changing the zero value's meaning of a type or a field;
- changing the numeric value of an enum constant;
- making a documented guarantee weaker: for example, publishing a file
  before it is durable, emitting `EventFinished` before another event, or
  waiting on the host where the documentation says the library never does;
- a new release that cannot read a partial and sidecar written by an earlier
  release of the same major version. An older release holds a sidecar of a
  newer version as `HeldUnknownVersion` and leaves it in place.

These are **not breaking**, and may come in any minor release, before or
after v1:

- a new package, function, method on a concrete type, or type;
- a new constant of an existing enum type. Host code gives every `switch`
  over a library enum a `default` case;
- a new field in a struct. Host code writes struct literals with field
  names. A new field's zero value keeps the earlier behaviour;
- a new `ErrorKind` for a failure that was reported under another kind;
- a stricter refusal of hostile input, where the earlier behaviour was a
  security defect. The release notes say so.

Adding a method to an exported interface is breaking, because it breaks
other implementations. The API has no exported interface, so no
implementation outside the module depends on one.

## Rules before v1

Go makes no compatibility promise for v0, and `go get -u` moves a program to
a newer v0 minor. The project promises this much:

- **Within a minor release** (for example from `v0.1.0` to `v0.1.3`) nothing
  in the API changes incompatibly. Patch releases fix defects and documentation.
- **A breaking change** waits for the next minor release (`v0.2.0`), is listed
  under "Breaking" in its release notes with the way to migrate, and is
  reported by the `apidiff` check of its pull request.
- The stable core of `ARCHITECTURE.md` §8.1 (`Client`, `Transfer`,
  `PackRequest`, `Config`, the outcome, status and event types, `link`'s host
  side) changes only for a defect or with the owner's approval, even across
  minor releases.

## Rules from v1

Go's import compatibility rule applies. An incompatible change needs a new
major version and module path. CI fails a pull request that changes the API
incompatibly once a v1 tag exists.

## Deprecation

An identifier that should no longer be used gets a paragraph in its doc
comment starting `Deprecated:` that names what to use instead, as Go tooling
recognises. It then:

- before v1, stays for at least one minor release after the one that
  deprecated it, and is removed only in a later minor release, listed as
  breaking;
- from v1, stays until the next major version.

A deprecated identifier keeps working as documented until it is removed.

## Supported Go versions and platforms

- The `go` directive in `go.mod` is the oldest Go release supported. CI tests
  that release with the toolchain version pinned in `.github/workflows/ci.yml`.
- Raising the `go` directive is allowed in a minor release, never in a patch
  release, and is listed in the release notes. The module follows Go's own
  support window: it does not require a Go release newer than the latest
  stable one, and it does not keep supporting one that Go itself no longer
  supports.
- The module builds with `CGO_ENABLED=0` and uses no `unsafe`, `reflect` or
  cgo. That will not change within a major version.
- Linux is the only supported platform (`README.md`).

## Checking compatibility

`docs/api/<package>.export` is export data written by
`golang.org/x/exp/cmd/apidiff`, pinned in `CONTRIBUTING.md` and
`.github/workflows/ci.yml`. CONTRIBUTING gives the command that compares a
branch with it. CI runs the same comparison on every push: before v1 it
reports incompatible changes as a warning, and once a `v1.0.0` or later tag
exists it fails. The baseline is regenerated and committed when a release is
tagged, or when the owner approves an API change. Updating the pinned
`apidiff` version also means regenerating the baseline, because the export
data format belongs to that version.

## Releases and tags

- Releases are annotated git tags on `main`: `vX.Y.Z` for a release, and
  `vX.Y.Z-rc.N` for a release candidate, which carries no compatibility
  promise beyond the release it precedes.
- **Only the owner creates tags and releases.** Contributors and automated
  agents prepare the release notes and the regenerated `docs/api/` baseline in
  a pull request, and never push a tag.
- A release needs CI green on the tagged commit, including the acceptance and
  large-file jobs, and release notes with sections for breaking changes,
  additions, fixes and security.
- A published tag is never moved or deleted. A bad release is followed by a
  new patch release, and Go's `retract` directive in `go.mod` where it must not
  be used.

## Release candidates

| Tag | Commit | What changed |
|---|---|---|
| `v0.1.0-rc.1` | `acfc077` (2026-12-16) | The M10 API, approved by the owner. |
| `v0.1.0-rc.2` | `df918c4` (2026-12-17) | The pre-v1 API cleanup below, approved by the owner on 2026-12-17, plus the repository review fixes (PRs #30 to #34) and review item F15 (PR #37). Breaking against rc.1; see "Breaking changes in v0.1.0-rc.2". |

A release candidate carries no compatibility promise beyond the release it
precedes, so rc.2 may break rc.1: the rule that a break waits for the next
minor release applies between releases, not candidates.

## Pre-v1 API cleanup (done)

Proposed on 2026-12-17 from the proto and policy review (findings F3, F8 and
F9), approved by the owner on 2026-12-17 ("apply all"), and applied for
`v0.1.0-rc.2`. Each item changed the frozen `v0.1.0-rc.1` API; after
`v1.0.0` each would have needed a `/v2` module, which is why it was done now.

### 1. Value error types with `Is` by kind (P6, F3)

`IRCError`, `CTCPError`, `CTCPEncodeError`, `DCCParseError`,
`DCCEncodeError`, `NameError` and `OutboundError` have value receivers and
are returned as values, as `policy`'s `NameRefusal`, `NetRefusal` and
`RateConfigError` are. Each has `Is(target error) bool`, true for a value of
the same type and `Kind`, so `errors.Is(err, proto.DCCParseError{Kind:
proto.DCCParseBadPort})` works. `OutboundError.Is` compares `Kind` only, not
`Len` and `Limit`: they describe one refusal, and a caller asking whether a
line was too long does not know them; `errors.As` reads them. The package
arrays of shared error values are gone.

Why: a refusal used to be a pointer into a package array, so a caller that
wrote through it changed the error every later caller saw (the review set
`Kind` on a `ForbiddenByte` error, and the next `ParseIRCMessage("x\ny")`
reported "invalid command"). One-byte values box without allocating, and
`OutboundError`'s fixed kinds are constant literals that Go places in
read-only data, so refusals still allocate nothing; only `OutboundTooLong`,
which carries `Len` and `Limit`, allocates its 24-byte value, as before
(`proto/alloc_test.go`, `proto/errors_test.go`).

### 2. `Token` methods on values (F8)

`Token.IsZero`, `Token.Bytes` and `Token.String` take `Token`, as
`WireName`, `BotNick` and `OutboundLine` do, so `%v` prints `Token(77)`
rather than the 65-byte struct, and `f().Token.Bytes()` compiles.

### 3. Trim the exported surface (P8, F9)

Removed from the API, because no library code outside the package used them.
Where the proposal offered "unexport, or keep", the owner's design delegate
chose to unexport: adding a name back later is compatible, removing one
after v1 is not.

| Package | Removed | Now |
|---|---|---|
| proto | `EncodeCTCP` | unexported; `DCCMessage.Encode` and `EncodePassiveReply` build every CTCP body the library sends |
| proto | `LineBudgetForSource`, `LineBudgetReserving`, `LineBudgetDefaultReserved` | unexported; `DefaultLineBudget` (109 bytes reserved) is the only budget |
| proto | `IRCMessage.Tags`, `Tags`, `Tag` (with `Tags.Next`, `Tags.All`) | unexported; nothing in the library reads tags |
| proto | `LineContext.WithThreshold`, `DefaultTruncationThreshold` | unexported; the threshold is 480 bytes |
| proto | `MaxParams`, `MaxTokenLen`, `BotNickMaxLen` | unexported; the limits (15, 64, 64) are stated in the doc comments of `IRCMessage.NumParams`, `NewToken` and `ParseBotNick` |
| proto | `NewOutboundLine` | unexported; this module's tests and `tools/interop` build raw lines through `internal/rawline` |
| policy | `FilenameInputLen`, `InboundLineLen` | dropped; use `policy.MaxInput` and `proto.MaxLineLen` |

`ParseCTCP`, `LineContext`, `LineFramer` and every `*ErrorKind` constant
stay exported: they are the parser's building blocks and what a host
matches on.

`internal/rawline` holds no copy of the validation: package `proto`
registers its own constructor there from `init`, and `rawline.New` is
generic over the line and budget types so that it does not import `proto`
(the pattern of `internal/linkside`). `internal/` keeps it out of other
modules' reach.

## Breaking changes in v0.1.0-rc.2

`apidiff` against the `v0.1.0-rc.1` baseline reports these incompatible
changes, and nothing in the root package, `link` or `link/ircclient`:

- proto: `(*IRCMessage).Tags`, `BotNickMaxLen`, `DefaultTruncationThreshold`,
  `EncodeCTCP`, `LineBudgetDefaultReserved`, `LineBudgetForSource`,
  `LineBudgetReserving`, `LineContext.WithThreshold`, `MaxParams`,
  `MaxTokenLen`, `NewOutboundLine`, `Tag`, `Tags`: removed.
- policy: `FilenameInputLen`, `InboundLineLen`: removed.

`apidiff` reports the receiver changes of items 1 and 2 as compatible
(methods added to the value type), but item 1 changes behaviour that it
cannot see. Migration:

- **`errors.As` targets become value types.** `var e *proto.DCCParseError`
  no longer matches, and `errors.As` reports false; write
  `var e proto.DCCParseError`. To test a kind, prefer
  `errors.Is(err, proto.DCCParseError{Kind: proto.DCCParseBadPort})`. The
  same holds for `IRCError`, `CTCPError`, `CTCPEncodeError`,
  `DCCEncodeError`, `NameError` and `OutboundError`. A type assertion
  `err.(*proto.X)` becomes `err.(proto.X)`.
- **Removed names:** use `DCCMessage.Encode` or `EncodePassiveReply` for
  `EncodeCTCP`; `DefaultLineBudget` for the other budgets; build lines with
  `Privmsg`, `CTCPPrivmsg` or `XDCCCommand.ToLine` instead of
  `NewOutboundLine`, or send through the client; `policy.MaxInput` for
  `FilenameInputLen` and `proto.MaxLineLen` for `InboundLineLen`. The
  numeric limits are documented where they apply.
- **`Token` values are now `fmt.Stringer`s**, so `%v` of a `Token`, or of a
  struct holding one such as `OfferEndpoint`, prints `Token(...)` instead of
  the raw struct. Every call, and method expressions such as
  `(*proto.Token).Bytes`, still compile.

Curator does not import xdcc-core yet, so it has nothing to migrate.
