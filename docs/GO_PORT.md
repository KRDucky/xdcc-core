# Go port: plan and conventions

**Decision (owner, 2026-12-15):** xdcc-core switches from Rust to Go, so that
Curator (Go, `CGO_ENABLED=0`, single binary) can import it as an ordinary Go
module. Curator was relicensed to GPL-3.0 the same day, and the owner moved
xdcc-core from GPL-3.0-only to **GPL-3.0-or-later**, so the two are compatible
and no process boundary is needed. Every Go file starts with
`// SPDX-License-Identifier: GPL-3.0-or-later`. The owner
also authorised M3 in the same message. E1, M4 and later
milestones, and publication remain gated.

This document is the plan for the port and the conventions every Go file
follows. When the port is merged, the Rust tree is removed; git history keeps it.

## 1. Scope of the port (milestone G0)

G0 reproduces M0 to M2 in Go with the same behaviour, then deletes the Rust code.
It adds no protocol behaviour. M3 starts after G0, in Go.

| Rust | Go |
|---|---|
| crate `xdcc-core` | module `github.com/KRDucky/xdcc-core`, `go 1.27` |
| `src/proto/` | package `proto` (`proto/`) |
| `src/policy/` | package `policy` (`policy/`) |
| `crates/xdcc-sim` (empty stub) | dropped; M4 creates `internal/sim` when authorised (`ARCHITECTURE.md` §3) |
| `tests/*.rs` | `*_test.go` in the package they test (external `_test` package where the Rust test was an integration test) |
| `fuzz/fuzz_targets/*.rs` | native `FuzzXxx` functions; Rust seeds moved to `testdata/fuzz/<FuzzName>/` in Go corpus format |
| `proptest` | `pgregory.net/rapid` |
| `stats_alloc` | `testing.AllocsPerRun` plus `runtime.ReadMemStats` byte deltas, measured without `t.Parallel` |
| `unicode-normalization` (Unicode 18) | `golang.org/x/text/unicode/norm` (Unicode 17); see §4 |
| `cargo deny` | `govulncheck`, plus a licence check of `go.mod` dependencies in CI |
| `clippy -D warnings` | `go vet`, `staticcheck`, `gofmt -l` must be empty |

## 2. Equivalence evidence

Ported tests alone could share the porter's misreading of the Rust code. So the
port is also checked **differentially**:

1. Rust tests, `tests/golden_export_{proto,policy}.rs`, ignored unless
   `GOLDEN_OUT` is set, run the Rust API over every unit-test input, every fuzz
   seed, table sweeps (every Unicode scalar, every built-in address range's
   edges), and a fixed-seed random sample, and write JSON Lines. Bytes are
   hex-encoded. Each line holds the input and the full observable result: the
   value's fields, or the error kind. Random-sample lines start with
   `{"k":"s",`.
2. Go tests (`golden_test.go` per package) replay every line through
   `internal/golden` and require an identical result.
3. The vectors stay after the Rust tree is deleted, as a regression suite.

Any difference is either fixed in Go or listed in §4 with the reason.

### Distilled vectors

The full export is 94,843 lines (27 MB, 3.3 MB gzipped), mostly random sample.
The repository keeps a distilled set, gzipped: `testdata/golden/*.jsonl.gz`,
640 KB in all (41,560 lines). `testdata` is never compiled into a binary, but it is part of the
module download, so size matters to Curator.

- **Always kept:** every curated and table-sweep line (35,943). Statement
  coverage cannot see a wrong entry in a lookup table, so these are not
  thinned.
- **Sample lines kept** (5,617 of 58,900) if any of:
  - running the line covered a statement no earlier line in that file covered
    (`testing.Coverage`, one process per golden test);
  - its *shape* is new: the line with hex bytes, long strings and numbers
    abstracted, and repeated operations collapsed (`golden.Shape`), so each kind
    of outcome is kept at least once;
  - it is every 20th sample line (`golden.SpotEvery`), a fixed share kept as a
    check on data-dependent behaviour that coverage cannot see, such as mark
    ordering in names or operation order in rate streams.

**Evidence that nothing was lost** (2026-12-15, Go 1.27.5): for each of the 11
golden tests, the statement-coverage profile with the distilled set is
identical to the one with the full set; every test passes on the distilled set;
and altering a distilled vector (a rate decision, a network approval) fails the
replay. Mutation testing with a third-party tool was not run.

**Regenerating** (only possible while the Rust tree exists; it is in git
history at `e3eef9c`):

```sh
GOLDEN_OUT=<dir> cargo test --locked --test golden_export_proto --test golden_export_policy -- --ignored
gzip -9 -n <dir>/*.jsonl            # then copy into proto/ and policy/testdata/golden/
for t in $(go test -list '^TestGolden' ./proto | grep ^TestGolden); do
  go test -count=1 -cover -covermode=set -run "^$t\$" ./proto -golden.distill
done                                # likewise for ./policy
# each <name>.jsonl.gz.distilled then replaces <name>.jsonl.gz
```

## 3. Go conventions

- **No panics on any input.** Every exported function returns an error for bad
  input. Fuzz targets fail on a panic.
- **No `unsafe`, no `reflect`, no cgo.** `CGO_ENABLED=0` builds and tests pass.
- **Enums:** `type X uint8` with constants and a `String()` method. The zero value
  is the Rust `#[default]` variant where one exists (so `proto.CaseMappingRFC1459`
  is 0). Switches over enums are exhaustive; `staticcheck` runs in CI, and a
  `default:` branch that returns an error is written where the compiler can't help.
- **Errors:** each Rust error enum becomes a Go type `XxxError` with a `Kind`
  field (an enum as above) and an `Error()` string that matches the Rust
  `Display` text. Callers use `errors.As`. Sentinel `var`s are used only for
  errors that carry no data. Since `v0.1.0-rc.2` the `proto` and `policy`
  error types are values with value receivers, and `proto`'s have an `Is`
  method matching by kind (`VERSIONING.md`, pre-v1 API cleanup).
- **Borrowed values:** where Rust returns a value borrowing the input (`&[u8]`
  fields), Go returns subslices of the input without copying. The doc comment says
  so, and that the caller must not modify the input while the value is in use.
  Owned Rust values (`Vec<u8>`) are copied in Go.
- **Unforgeable types** (`policy.SafeName`, `policy.ApprovedAddr`,
  `proto.WireName`): a struct with unexported fields, so other packages can only
  get a valid one from the constructor. Go allows a zero value of any type, which
  Rust's compile-fail tests ruled out. So each such type has `IsZero()`, its
  methods treat the zero value as invalid, and every later API that accepts one
  refuses the zero value. This is a weaker guarantee than Rust's and is recorded
  in `docs/SECURITY.md`.
- **Docs:** every exported identifier has a doc comment. The Rust docs' limits
  ("does not authenticate", "does not establish containment") carry over word for
  word where they still apply. `go doc` output is the API reference.
- **Allocation bounds:** M1's bound (no input makes the library allocate over
  16 KiB) and M2's bounds are re-measured in Go and the Go numbers recorded.
  Go counts heap allocation only; escape analysis may keep some values on the
  stack, so Go numbers can be lower than Rust's and are not compared.
- **Determinism:** pure packages read no clock and no randomness. Where Rust used
  a randomly keyed hasher, Go takes the key as an argument or uses
  `hash/maphash` with a seed supplied by the caller, and the golden vectors avoid
  outputs that depend on it.

### Cross-package contract

`policy` uses these from `proto`, so they are fixed before the two are ported in
parallel:

| Rust | Go |
|---|---|
| `proto::MAX_LINE_LEN` | `proto.MaxLineLen` (untyped const) |
| `proto::MAX_MESSAGE_LEN` | `proto.MaxMessageLen` |
| `proto::CaseMapping` (`Ascii`, `Rfc1459` default, `Rfc1459Strict`) | `proto.CaseMapping`: `CaseMappingRFC1459` (0), `CaseMappingASCII`, `CaseMappingRFC1459Strict` |
| `CaseMapping::fold(u8)` (crate-private) | `func (CaseMapping) Fold(b byte) byte` (exported, since Go has no crate visibility) |
| `proto::WireName`, `::new`, `::as_bytes`, `::name` | `proto.WireName`, `proto.NewWireName([]byte) (WireName, error)`, `.Bytes()`, `.Name()` |

## 4. Known differences from the Rust implementation

Each entry: what differs, why, and who decides. GD-1 to GD-10 are the complete list found during G0. GD-11 onwards are deliberate departures from the Rust behaviour made after the port, each fixing a review finding (2026-12-17); the golden replay skips exactly the lines each one explains and checks the explanation.

| # | Difference | Reason | Status |
|---|---|---|---|
| GD-1 | Unicode 17 tables instead of 18 for NFC and combining classes. 34 scalars differ, all only in combining class: U+05C8–05C9, U+1ADE–1ADF, U+1AEC–1AF0, U+10ECB–10ECF, U+10EF0–10EF9, U+1D127–1D128, U+1D250–1D252, U+1D25B–1D25C, U+1D25F, U+1D280–1D281. Next to other marks they can change mark order and which compositions happen, and so where a name is cut at 200 bytes; never whether it is accepted. | Go's `x/text` v0.44 and stdlib ship 17.0.0 | **Accepted by the owner, 2026-12-15.** `policy/golden_test.go` skips exactly these and fails if the set changes. Revisit when Go ships Unicode 18. |
| GD-2 | Unforgeable types have a zero value. Go also has no read-only slices, so until 2026-12-17 the validated `proto` types (`OutboundLine`, `BotNick`, `WireName`, `Token`) handed out their backing bytes, and a caller could change a validated line after the fact (review finding F2). They now keep their bytes in a string or a fixed array, and `Bytes` and `Name` return copies. | Go language | Mitigated as in §3; recorded in `SECURITY.md` |
| GD-3 | Hand-built zero values get explicit handling. `DCCMessage.Encode` returns the new kind `DCCEncodeInvalidValue` for a zero `WireName`, `Token` or port, or an invalid address. `XDCCCommand.Encode` returns `ErrInvalidXDCCCommand` for pack 0 or an unknown kind (Rust's was infallible). A zero `BotNick` is refused as `OutboundEmpty`. A zero `LineContext` always reports "near limit". A zero `LineFramer` works and allocates its buffer on the first `Push`. Parsers never produce these values. | Go zero values (§3) | For review in G0. Valid inputs behave as in Rust, per the golden vectors. |
| GD-4 | IPv6 zones. `proto` refuses a zoned address when encoding (`UnrepresentableAddress`), and `policy` judges a zoned address by the address alone. Rust's address types could not hold a zone. | `netip.Addr` carries an optional zone | For review in G0. Link-local addresses, the only ones with zones in practice, are refused unless an allow rule names them. |
| GD-5 | Negative integers. Go uses `int` where Rust used `usize`. `NewLineContext` and the unexported `withThreshold` and `lineBudgetReserving` clamp negatives to 0, and reservations saturate at `math.MaxInt`. Negative limit or rate configuration is refused (`LimitsNegative`, `RateNegative*`). Negative times count as 0. | Go has no unsigned `int` convention | For review in G0 |
| GD-6 | Allocation figures. The framer allocates 9,520 bytes, against Rust's 8,702, because Go rounds to size classes. A `TooLong` `OutboundError` allocates 24 bytes and a refused `LimitsError` 32 bytes, where Rust allocated none. Every bound still holds: the worst framer plus line is 10,960 of 16,384 bytes. | Go heap and interface boxing | For review in G0 |
| GD-7 | Policy-only error kinds: `RefusedInvalidAddr` and `PrefixInvalidAddr` for an invalid `netip.Addr`, and `ErrZeroSeed` and `ErrZeroLimiter` for the rate limiter (`ErrNilFingerprinter` went with GD-10's test hook at the M10 freeze). The zero `IPPrefix` is `0.0.0.0/0`, which denies all IPv4 in a deny list and clears nothing in an allow list. | Go zero values (§3) | For review in G0 |
| GD-8 | Address text is parsed by a port of Rust's address grammar, not `netip.ParseAddr`, whose grammar differs and accepts zones. Values are stored as `netip.Addr`, and IPv6 is formatted by `netip`. | Keep Rust's accepted set exactly | Decided in the port |
| GD-9 | NFC is the library's own composition code over `x/text`'s per-character tables (`policy/nfc.go`), because `x/text`'s NFC inserts U+034F after 30 combining marks (Stream-Safe Text Format), which would make names unstable. The primary composites are a static table generated from `x/text` (`policy/compose_table.go`; a test fails if it goes stale), so the first name does not pay to build it. Tested against `x/text` and the Rust vectors. | `x/text` behaviour | Decided in the port |
| GD-10 | The offer rate limiter takes its hash key from the caller: a `maphash.Seed` (the zero seed is refused). Until the M10 API freeze it also took a `Fingerprinter` through `NewOfferRateLimiterWithFingerprinter`; that hook, with `ErrNilFingerprinter`, existed only for deterministic tests and invited hosts to pass a predictable function, so at the freeze it moved to `policy/export_test.go`, where the tests still use it. `SetCaseMapping` returns an error. `LineFramer` must not be copied, which Go cannot enforce; the doc comment says so. | No hidden randomness in pure packages (§3); Go has no `!Clone` | Decided in the port |
| GD-11 | `SafeName` removes every format character (Cf), Default_Ignorable_Code_Point and variation selector, from the standard library's Unicode 17 tables, on top of Rust's fixed list. That adds, among others, U+206A–206F, U+1D173–1D17A, U+1BCA0–1BCA3, the Hangul fillers U+115F, U+1160, U+3164 and U+FFA0, U+17B4–17B5, U+180B–180F, U+FE00–FE0F, U+E0100–E01EF, the Arabic and Egyptian format controls, and reserved ignorable code points. A result with no character other than white space (U+3000 or U+00A0 alone) is refused as `EmptyAfterSanitizing`. Rust kept these, so a name could hold invisible characters or render as nothing, against the `SafeName` doc. | Review finding F1 (T20: spoofed or blank names in the download directory) | Fixed 2026-12-17. `policy/golden_test.go` skips a name line only if its input holds such a character or Rust's result is all white space, and only if Go's result equals Go's sanitising of Rust's result with those characters deleted (108 lines). Rust refusals must still match. |
| GD-12 | `SafeName` truncation backs the cut up so it splits no combining sequence (a base and up to 30 marks after it go together) and no regional-indicator pair. Rust cut on any character boundary, so ế could become é and a flag could lose half. A longer run of marks, or one reaching the start of the name, is still cut on a character boundary. | Review finding F6 (a silent change of meaning in kept names) | Fixed 2026-12-17. `policy/golden_test.go` skips a line only if both accept, Rust's result is at the length cut, and Go's is Rust's minus one trailing base with at most 30 marks, or one regional indicator, before the same extension (6 lines). |
| GD-13 | An IPv4-mapped IPv6 address (`::ffff:a.b.c.d`) is IPv4 in `proto`. `ParseDCC` returns it as the IPv4 address, so `ImplausibleAddress` and the passive 0.0.0.0/8 rule apply to it (Rust accepted `SEND f ::ffff:0.0.19.136 5000 100` as active and kept `::ffff:0.0.0.199` as a passive claim). The encoders write a mapped address as the IPv4 decimal and refuse a mapped 0.0.0.0/8 address as `UnrepresentableAddress`; Rust wrote `::ffff:1.2.3.4`, which IPv4-only senders cannot read. | Review finding F4. Not exploitable before, since `policy` unmaps and the engine refuses a mapped advertise address, but `netip.AddrFromSlice(net.IP)` makes mapped addresses easily. | Fixed 2026-12-17. `proto/golden_test.go` skips a DCC line only if it holds a mapped address and Go's output is Rust's with each mapped address rewritten as IPv4 (4 lines). |
| GD-14 | `ParseBotNick` follows the RFC 2812 nickname grammar without its length limit: a letter or one of ``[ ] \ ` _ ^ { \| }`` first, then also digits and `-`; bytes above 0x7F anywhere. Rust refused only a fixed set, so `%#chan` and `~#chan` (STATUSMSG to a channel's ops), `nick%host`, `a:b`, `-x` and `1abc` were accepted as targets. `Privmsg` refuses empty text as `OutboundEmpty`, where Rust built `PRIVMSG bot :`, which servers answer with ERR_NOTEXTTOSEND. Real bot nicks seen in M11 (`Bot`, `[XDCC]Bot`, `Bot\|01` forms) are unaffected. `link/ircclient`'s own extra nick checks (`config.go`) are now redundant; that package is left as it is. | Review findings F5 and F11 | Fixed 2026-12-17. `proto/golden_test.go` skips an outbound or CTCP line only if the difference is a nick outside the grammar refused as `BadNick` (and so no `nick_line`), or empty text refused as `Empty`, with every other field equal (45 outbound, 14 CTCP lines). |

## 5. Order of work

All done on 2026-12-15; see `G0_REPORT.md`.

1. `go.mod`, packages `proto` and `policy` ported, with their tests and fuzz targets.
2. Rust golden exporters, vectors generated and distilled, Go replay tests pass.
3. CI rewritten for Go; docs updated (README, CONTRIBUTING, ARCHITECTURE,
   DEVELOPMENT_PLAN, PROJECT_MEMORY, SECURITY, PROTOCOL_SPEC).
4. Rust tree deleted (`Cargo.*`, `src/`, `tests/`, `fuzz/`, `crates/`,
   `rust-toolchain.toml`, `deny.toml`). It remains in git history.
5. G0 report (`docs/G0_REPORT.md`), then review and merge, then M3.
