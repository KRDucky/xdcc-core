# G0 Go port report

Typeset copy: [G0_REPORT.pdf](G0_REPORT.pdf), from [G0_REPORT.tex](G0_REPORT.tex).

**Date:** 2026-12-15. **Authorization:** the owner decided on 2026-12-15 to move
the library to Go if it works under Go, relicensed it GPL-3.0-or-later, and
authorised commits to branch `go-port`. The owner merged it as PR #6
(`63d7b01`) on 2026-12-15. M4 and later milestones, E1 and publication remain unauthorized.

## Outcome

M1 (protocol codecs) and M2 (safety policies) now exist in Go as packages
`proto` and `policy` of module `github.com/KRDucky/xdcc-core`. Every Rust test was
ported. The Rust implementation's own results, recorded as golden vectors, are
replayed by the Go tests and match, apart from ten documented differences
(`GO_PORT.md` §4): the owner accepted GD-1, GD-2 is mitigated, and GD-3 to
GD-10 await review. The Rust tree is removed; it remains in git history at
commit `e3eef9c`.

As before, nothing here touches a network, a file or a live bot, so no
compatibility is claimed.

## What was built

| Item | Content |
|---|---|
| `proto` | IRC line parsing and framing, CTCP, DCC offers and RESUME/ACCEPT, XDCC commands, outbound line building, casemapping, `WireName` |
| `policy` | Filename sanitising (`SafeName`), destination policy (`NetPolicy`, `ApprovedAddr`), offer rate limiting, `Limits` |
| `internal/golden` | Loader for gzipped golden vectors, and the distiller that chose which vectors to keep |
| Tests | 128 test and fuzz functions in `proto`, 129 in `policy`, 3 in `internal/golden`: unit, property (`rapid`), allocation, unforgeable-type and golden tests |
| Fuzz | Six native targets with all 216 Rust seeds converted to Go corpus files |
| CI | `.github/workflows/ci.yml`: gofmt, `go mod tidy -diff`, `go mod verify`, vet, staticcheck, ban on `unsafe`/`reflect`/cgo, tests with `CGO_ENABLED=0`, tests under `-race`, govulncheck, licence check, 60 s fuzz per target, research model checks |
| Docs | `GO_PORT.md`, ADR 0002, and README, CONTRIBUTING, SECURITY, ARCHITECTURE, DEVELOPMENT_PLAN, PROTOCOL_SPEC and PROJECT_MEMORY updated to Go |

Dependencies: `golang.org/x/text` v0.44.0 (Unicode tables) and, for tests only,
`pgregory.net/rapid` v1.3.0.

## How equivalence was established

Porting tests alongside the code can repeat a misreading in both, so the Go code
was also checked against what the Rust code actually did.

1. Two Rust test files, run only on request, called the Rust API on every
   unit-test input, every fuzz seed, table sweeps (every Unicode scalar, every
   reserved name, every special address range), and fixed-seed random samples,
   and wrote input and result as JSON lines: 94,843 lines, 27 MB.
2. Go golden tests replay each line through the Go API and require the same
   result, error kind included.
3. The set was distilled to 41,560 lines, 640 KB gzipped. All 35,943 curated and
   table-sweep lines are kept. Of 58,900 random-sample lines, 5,617 are kept: those
   that reached new code, produced a new result shape, or fell on every 20th
   sample. Each golden test's coverage profile is identical on the full and the
   distilled set.
4. Sensitivity checks: a changed port number in a DCC vector, an approval turned
   into a `Private` refusal, and a changed rate decision each made the replay
   fail, as did a missing or empty golden file.

Results on the distilled set, Go 1.27.5:

| File | Vectors | Result |
|---|---|---|
| `proto_irc` | 740 | all match |
| `proto_framer` | 486 | all match |
| `proto_ctcp` | 813 | all match |
| `proto_dcc` | 3,212 | all match |
| `proto_number` | 171 | all match |
| `proto_outbound` | 729 | all match |
| `proto_xdcc` | 611 | all match |
| `policy_name` | 23,716 | 23,671 match; 45 skipped under GD-1, 11 of them near the 200-byte cut |
| `policy_net` | 7,202 | all match (6,983 checks, 214 prefixes, 5 policies) |
| `policy_rate` | 370 | all match (15 configurations, 355 streams, 19,874 decisions) |
| `policy_limits` | 430 | all match |
| `policy_unicode` | 3,080 | differs only at the 34 GD-1 scalars, which a test pins |

On the full 27 MB set before distillation, 795 name lines were skipped under
GD-1, 161 near the cut. A skip applies only when the input holds a GD-1 scalar, both sides accept
the name, and either their outputs decompose to the same characters or the name
is near the cut; a difference in acceptance always fails.

Mutation testing with a third-party tool was not run.

## Allocation bounds

Measured with `runtime.MemStats`, which counts the whole process, so repeatable
calls take the least of three runs and fuzzing runs single-worker.

| Measure | Rust | Go | Bound |
|---|---|---|---|
| `LineFramer` | 8,702 B | 9,520 B | 16 KiB with the worst line |
| Worst line decode | — | 1,440 B | (framer + line: 10,960 B) |
| `Privmsg` refused as too long, any body size up to 64 MiB | 0 B | 24 B | constant |
| Worst sanitised name | — | 1,744 B | 16 KiB |
| Rate limiter, 4,096 slots, at construction | — | 98,944 B | no growth after construction |

The differences come from Go size classes and interface boxing (GD-6). Every
bound holds.

## Checks run

All on Linux, Go 1.27.5, at the tree of this report:

| Check | Result |
|---|---|
| `gofmt -l .` | no files |
| `go mod tidy -diff`, `go mod verify` | clean, all modules verified |
| `go vet ./...`, staticcheck v0.8.2 | clean |
| `unsafe`/`reflect`/cgo ban | no matches |
| `CGO_ENABLED=0 go test ./...` | pass; statement coverage `proto` 86.9 %, `policy` 90.7 % |
| `go test -race ./...` | pass |
| Repeated full suite | 30 of 30 runs pass (at `e3eef9c`; since then only comments and docs changed) |
| govulncheck v1.11.0 | no vulnerabilities found |
| go-licenses v2.0.1 | only BSD-3-Clause and GPL-3.0 |
| Fuzz, 60 s per target, `-parallel=1` | all six pass, no new crash inputs |

Hosted CI on PR #6 passed all four jobs (Go build and tests, dependency policy,
fuzz smoke, research checks), on both the push and the pull-request run.

## Known differences

See `GO_PORT.md` §4 for the full table. In short:

- **GD-1** Unicode 17 instead of 18. Accepted by the owner.
- **GD-2** Checked types have a zero value, which consumers must refuse (`IsZero`).
- **GD-3** Hand-built zero values of other types get defined errors or behaviour.
- **GD-4** IPv6 zones: refused when encoding, ignored by policy.
- **GD-5** Negative integers clamped or refused.
- **GD-6** Allocation figures differ; bounds hold.
- **GD-7** Go-only error kinds for invalid addresses and limiter set-up; the zero `IPPrefix` is `0.0.0.0/0`.
- **GD-8** Address text parsed by a port of the Rust grammar, not `netip.ParseAddr`.
- **GD-9** Own NFC composition over `x/text` tables.
- **GD-10** Caller-supplied hash seed for the rate limiter; `LineFramer` must not be copied.

## Problems met

- `x/text`'s NFC inserts U+034F after 30 combining marks, so sanitised names would
  not be stable under a second pass. Fixed with the library's own composition
  (GD-9).
- The allocation test failed about once in ten runs, because other goroutines
  allocate during a measurement. Fixed by taking the least of three runs for calls
  that can be repeated. The framer is stateful, so it is still measured once.
- The first golden shape abstraction, a regular expression, matched across JSON
  string boundaries. It was replaced by a small scanner with a regression test.
- An unpinned mutation-testing tool was blocked by the session's safety checks and
  was not used.

## Open items for the owner

1. Review GD-3 to GD-10.
2. ~~Push `go-port` and open a pull request.~~ Done: PR #6, merged.
3. Curator's `docs/DESIGN.md` still names a third-party IRC library for XDCC; it
   should point at this module. That is a change in the Curator repository.

## Next

M3, the pure state machines (`ARCHITECTURE.md` §7), in a new package `internal/machine`,
checked against `docs/research/accounting_check.py`.
