# XDCC Core Project Memory

Current project state for contributors and agents. Keep this short and update it at each milestone.

**Last updated:** 2027-01-01

## Current state

- **Application (owner decision, 2027-01-01, ADR 0003):** the repository also holds the standalone download app, Packwright, in `cmd/packwright`. XDCC Core stays the name of the library, the repository and the module. First version on branch `app`: queue, networks, categories, history, HTTP API (`api/openapi.yaml`), web UI (`web/`), Docker image. Code: `internal/downloads` (queue and sessions), `internal/database`, `internal/api`, `internal/command`, `internal/webui`. Tested against `internal/sim` only. Not there yet: NickServ, per-transfer speed limits, schedules, directory browser, backup from the UI, scoped keys, metrics, the log in the UI, automated browser tests.
- **Release:** `v0.1.0` of the library is tagged at `cb95ec9`.
- **Language (owner decision, 2026-12-15):** Go 1.27, module `github.com/KRDucky/xdcc-core`, `CGO_ENABLED=0`, so that Curator can import it. The Rust implementation was ported (G0, `GO_PORT.md`, `G0_REPORT.md`) and removed; it remains in git history. Licence GPL-3.0-or-later.
- **Platform scope (owner decision, 2026-11-03):** Linux only. Windows and macOS CI and support commitments are removed. Historical M0 to M2 results remain evidence for their revisions. Conservative filename sanitization is unchanged.
- **Phase:** Phase 0 (research and design, revised after independent review of nine findings in three rounds, plus one clarification) led to the implementation milestones below; its unresolved questions remain in `COMPATIBILITY.md` §5, with the Tier 1 answers M11 gave.
- **Implementation:** everything authorised is merged into `main`. M0, M1 and M2 (Rust) through PRs #1 to #3. G0, the port to Go, through PR #6 at `63d7b01`. M3 (`internal/machine`) PR #7; M4 (`internal/sim`) PR #8; M5 (`internal/store`) PR #9; M6 (engine in the root package `xdcc`, host boundary in `link`) PR #10; M7 (resume, first functional objective) PR #11; M8 (passive DCC, IPv6) PR #12; E1 PR #13; third-round review fixes PRs #14 to #16; M9 (L3 replay, large files and ACK modes, hardening and soak) PRs #17 to #19 and #21; M10 (API review, `link/ircclient`) PRs #22 and #20, then #23; M11 Tier 1 PRs #24 to #26; soak and fuzz-measurement fixes PRs #27 and #28; M12 PR #29 at `514aaeb`; repository review fixes PRs #30 to #34 at `fa42b61`; pre-v1 API cleanup PR #36 and F15 PR #37, tagged `v0.1.0-rc.2` at `df918c4`. Each milestone's report is in `docs/`.
- **API and version:** the owner approved the public API at `acfc077`, and `v0.1.0-rc.1` is tagged there (annotated tag). v0.1.0 is released only after the owner approves it; publication needs separate authorization.
- **Interoperability:** M11 Tier 1 done (`M11_REPORT.md`, `COMPATIBILITY.md` §1.1): iroffer-dinoex 3.34 and 3.35-dev, and WeeChat, irssi, HexChat, KVIrc and mIRC 7.86 under Wine as senders, through the library on a private Docker network. Tier 2 is approved by the owner (2026-12-16) only with the project's own bot, no survey of third-party bots, identified by a neutral nick, the text "xdcc-core interoperability test" and the repository URL; it waits for Libera.Chat staff permission (`DEVELOPMENT_PLAN.md` §5).
- **Acceptance:** all milestone criteria are met. The M9 soak criterion was met by owner decision on 2026-12-18, on a clean 21-hour run of `v0.1.0-rc.2` (611,136 transfers, `M9_REPORT.md`, "Soak").
- **Gate:** on 2026-12-15 the owner authorised M3 to M12 and E1, and delegated design decisions. Merging when CI passes is also authorised. Tests against public IRC networks (Tier 2, in the approved form only) or third-party bots, the v0.1.0 release, and publication still need the owner.
- **Repository:** `docs/research/` is research evidence, never built or shipped; `tools/` holds the M9 and M11 harnesses, outside the library. Local agent files (`.claude/`, `AGENTS.md`, `CLAUDE.md`) are ignored and never committed.
- **Local machine:** use Go 1.27.5, the CI version, not an older Go that may come first on `PATH`. Rust tools are no longer needed.
- **Security contact:** D8 resolved by owner on 2026-10-31: `sec.krd.hub@proton.me`, documented in root `SECURITY.md`.
- **Missing inputs:** the brief refers to "Project Instructions" and "Project Context". Neither was in the repository or supplied. If they exist, reconcile this package with them.

## Project rules from the brief

- Do not assume undocumented XDCC behaviour is universal.
- Separate documented behaviour, conventions, and implementation-specific extensions.
- Legacy implementations are behavioural references, never code dependencies.
- Do not claim real-world compatibility until interoperability testing has occurred.
- Keep workspace complexity low.
- Milestones are small and independently reviewable.
- Do not claim universal compatibility from vendor documentation or simulated results.
- The ACK default above `math.MaxUint32` is 8 bytes, decided as D9 from E1. Compatibility beyond E1's tested versions is not claimed.

## Document map

| Topic | File |
|---|---|
| Wire behaviour, evidence, references | `PROTOCOL_SPEC.md` |
| Failure risks, matrix, open questions | `COMPATIBILITY.md` |
| Threat model, defaults | `SECURITY.md` |
| Modules, concurrency, state machines, API | `ARCHITECTURE.md` |
| Milestones, tests, acceptance | `DEVELOPMENT_PLAN.md` |
| Rust and Tokio decision (superseded) | `adr/0001-language-and-runtime.md` |
| Go decision | `adr/0002-go.md` |
| Versioning and API compatibility | `VERSIONING.md` |
| Pinned evidence, models, reproduction steps | `research/README.md` |
| M0 bootstrap scope, validation, outstanding work | `M0_REPORT.md` |
| M1 codec scope, corrections, validation, fuzz counts | `M1_REPORT.md` |
| M2 policy behaviour, corrections, review findings, validation | `M2_REPORT.md` |
| G0 port from Rust to Go | `GO_PORT.md`, `G0_REPORT.md` |
| M3 state machines, tests, mutation results, choices for review | `M3_REPORT.md` |
| M4 simulated IRC server and bot, profiles, faults | `M4_REPORT.md` |
| M5 storage, recovery, platform table, L1 and L2 results | `M5_REPORT.md` |
| M6 engine, link, observation tests, API draft | `M6_REPORT.md` |
| M7 resume, acceptance A1 to A16, recorded run | `M7_REPORT.md` |
| M8 passive DCC, IPv6, NAT guide | `M8_REPORT.md` |
| E1 ACK experiment above 4 GiB, D9 | `E1_REPORT.md` |
| M9 L3 replay, large files and ACK modes, hardening, soak | `M9_REPORT.md` |
| M10 built-in IRC client, API review | `M10_REPORT.md` |
| M11 Tier 1 interoperability, harness, sender contract | `M11_REPORT.md`, `research/m11/README.md` |
| M12 extension evidence (TSEND, SSEND: none), late ACCEPT under lag | `M12_REPORT.md` |

## Key findings

1. **No authoritative specification exists** for XDCC, RESUME, or >4 GiB ACKs. The best sources are mIRC's own docs and changelog, and source code.
2. **ACK width above 4 GiB:** mIRC 6.33 defined 8-byte ACKs when size exceeds 32 bits. Most open-source clients still send 4 bytes. iroffer-dinoex guesses from the first ACK.
3. **The iroffer guess can misfire:** a 4-byte client resuming past 4 GiB, or any 4-byte client that sends an ACK before data on a >4 GiB file, is treated as 8-byte. The heuristic is source-derived, and its misfires are modelled, not observed live. That this explains real-world connection resets is a separate, unverified hypothesis.
4. **Rule:** never ACK before data arrives.
5. **Completion must be local.** Notices, EOF, and ACKs prove nothing.
6. **Keep `wire_name` and `safe_name` separate,** since RESUME must echo what the bot sent.
7. **Offers can be retransmitted,** and transfers can depend on staying in a channel.
8. **Notices are translated and customisable,** so they are hints only.
9. **Path traversal in DCC remains a live bug class,** including a 2026 CVE in a Rust client.
10. **Offer parsing is deterministic.** The shape is chosen first, then values are validated, with no fallback.
11. **Reporting cannot block work.** The outcome cell is separate from events. Observers lag, transfers do not wait.
12. **`link.Link` is a channel pair with epochs,** so reads and writes cannot block each other, and lines cannot cross reconnects.
13. **Overlap bytes are received but not written.** Use the `ARCHITECTURE.md` §7.6 counters, never a single received or written count.
14. **Atomic rename is not durability.** Use the ordered CP and F protocols. Process-crash tests do not prove power-loss durability.
15. **`Completed` is structural.** Content integrity exists only against a trusted digest. Same-length corruption under `SizeOnly` is undetectable by design.
16. **iroffer-dinoex is GPL-2.0-only,** which is incompatible with this repository's GPL-3.0. Models and simulators must be independent of its code.
17. **Aborting a task does not stop a filesystem operation.** Tokio documents this. One storage worker thread per transfer owns all file operations, and it cannot be aborted.
18. **A compare-and-swap gate decides cancellation.** After the worker claims it, only the worker commits. An outcome is never inferred from an aborted task.
19. **Shutdown never guesses.** If publication is unknown at the deadline, nothing is committed, and the transfer is reported as unresolved.
20. **Every checkpoint uses rule CE.** `D` never decreases, overlap cannot move it, and a failed sync poisons further checkpoints.
21. **A failed inspection is not evidence.** A publication probe returns `Same`, `Absent` or `Different`, or `Indeterminate`. Only `ENOENT` means absent. `Indeterminate` commits nothing and changes no file.
22. **An unknown publication always has one owner:** the worker, then the client's single reconciler, then startup recovery. Retries are bounded, and `wait()` stays pending meanwhile. This can happen after an operation returned an error, not only when one hangs.
23. **The job type sets permissions, not the thread.** On the reconciler thread, a probe job only inspects and commits. A recovery job may act, but only under the lock, on lookups made in that job, as §7.10 rows 1 to 3 direct.
24. **Truncation evidence must travel with the bytes.** `parse_ctcp` needs a `LineContext`, and tags never count toward the threshold. A cut ACCEPT is refused rather than read as a position mismatch.
25. **Fragments of oversized lines are never parsed,** since a cut line can look like a shorter valid one. The framer reports once, then discards through the next LF.
26. **`cargo deny` skips dev-dependencies' licences by default** (Rust era, historical). `include-dev = true` was required for it to review them. In Go, `go-licenses check ./...` in CI covers the module's dependencies.
27. **A size limit must be checked before the work it limits.** Independent review of M1 found builders copying a body before refusing it. Allocation checks must include refused inputs and outbound paths, not only the parsers.
28. **`Vec::clone` does not keep spare capacity.** A fixed-buffer guarantee does not survive a derived `Clone`, so `LineFramer` is not `Clone`.
29. **Translation prefixes are denied whole, and decoding only adds refusals.** `64:ff9b:1::/48` is never decoded, because RFC 8215 fixes no layout. Deployment-specific NAT64 prefixes cannot be detected from an address.
30. **An allow rule clears a built-in range only if it is at least as long as that range,** so `0.0.0.0/0` clears nothing, and a metadata host needs an exact-host rule.
31. **NFC comes first and runs again.** It can create ASCII, and removal can create composable pairs, so a pass repeats until stable and a separate predicate accepts the result.
32. **A rate-limiter slot is reclaimed only once fully refilled.** A new key inherits the shared bucket, so a flood delays new nicks by up to one window. Consult the limiter only after request matching.
33. **Re-normalising after a removal can lengthen text.** An allocation bound must rest on checked facts. `tests/policy_unicode_tables.rs` checks them for every scalar value.

## Proposed decisions, pending approval

M0 authorization adopts D1 (retain the existing GPL v3 licence, recorded as
`GPL-3.0-only`; changed by the owner to `GPL-3.0-or-later` on 2026-12-15), D2 (ADR 0001), D3 (one library and unpublished harness), and D11
(`xdcc-core` locally). D8 is resolved: the owner supplied `sec.krd.hub@proton.me`.
The registry returned HTTP 404 for
`xdcc-core` on 2026-10-31; this is a point-in-time observation, not a reservation.
The Rust crates had `publish = false`. The Go module's only tag is the release candidate `v0.1.0-rc.1` (2026-12-16); no release is tagged. Decisions marked decided or superseded below are settled; the others remain proposals.

| ID | Decision | Recommendation | Why it needs the owner |
|---|---|---|---|
| D1 | Licence | Keep GPL-3.0 unless wider library adoption is a goal, in which case choose before any outside contribution. | GPL binds applications that link the library. Relicensing gets harder with each contributor. |
| D2 | Language and runtime | Accept ADR 0001. **Superseded by owner decision 2026-12-15:** Go (`GO_PORT.md`). | Foundational |
| D3 | Crate structure | One published crate, plus unpublished `xdcc-sim` and `fuzz/`. **Superseded 2026-12-15:** one Go module with packages, see `ARCHITECTURE.md` §3. | Sets repository shape |
| D4 | IRC integration | Own byte-exact parser and small client, with the `link.Link` channel pair as the embedding boundary. Do not depend on `irc`. | Adds code to own, in exchange for byte-exact behaviour. Hosts must run a small pump. |
| D5 | Public-network testing | **Decided 2026-12-16 by the owner: Tier 1, then Tier 2.** Tier 1 self-hosted first (done, M11); Tier 2 public networks after it, only under written rules (`DEVELOPMENT_PLAN.md` §5): the project's own bot only, no survey of third-party bots, identified by a neutral nick, "xdcc-core interoperability test" and the repository URL, after Libera.Chat staff permission (awaited). Does not cover E1, which is D13. | Legal, reputational, and network-policy exposure |
| D6 | mIRC testing | **Decided 2026-12-16 by the owner: test under Wine**, with the evaluation version and no purchase. Results are labelled Wine, not Windows. | Cost |
| D7 | Passive source check | `WarnOnly` default | Trades passive interop for inbound safety |
| D8 | Security contact | **Resolved:** owner supplied `sec.krd.hub@proton.me` on 2026-10-31 | Recorded in root SECURITY.md |
| D9 | Default ACK width above 4 GiB | **Decided 2026-12-15:** 8 bytes, from E1. Against iroffer-dinoex 3.35, 8-byte ACKs completed in every run, and 4-byte ACKs lost tail data silently on resume above 4 GiB, with an initial ACK, or with `mirc_dcc64` set. WeeChat 4.6.3 as sender tolerated 8-byte ACKs. Decided under the owner's delegation of design decisions. | Unproven on other senders (Q1, M11). No value is universally safe. |
| D10 | Default overlap on resume | 64 KiB verify | Slight re-download in exchange for detection |
| D11 | Crate name | Confirm `xdcc-core`, and check crates.io availability at M0 | Publishing is effectively permanent |
| D12 | Project scope | Receiver only for v0.1 | Excludes bot features |
| D13 | E1 authorisation | **Approved by the owner 2026-12-15; E1 ran the same day.** Approve a self-hosted, isolated ACK experiment with a research probe and generated data | Installs third-party software, needs test infrastructure, and adds a research tool |
| D14 | Research artifact licensing | Keep `docs/research/` in the repository as independent models. Have counsel review if D1 changes the licence or a release ships these files. | iroffer-dinoex is GPL-2.0-only. The models were written after reading its source. This is a risk call, not legal advice. |
| D15 | Durability claims | Linux-only power-loss claims, for L3-tested filesystems. Process-crash wording elsewhere. No physical power-cut testing. | Sets what users may be promised, and needs a privileged test runner |
| D16 | Parser strictness | Refuse legacy multi-word unquoted names, signed numbers, and nonzero-port-plus-token offers | Unknown interop cost until Q9 and Q18 have evidence |
| D17 | Storage worker threads | One dedicated OS thread per active transfer (in Go: one goroutine, which a blocking syscall pins to a thread), with no `tokio::fs` for partials, plus one reconciler thread per client while it has reconciliation or recovery work | Adds a thread per transfer, and affects hosts with strict thread limits |
| D18 | Recovery after a failed finalisation | Allow recovery to publish a verified file whose intent reached disk, reported in `RecoveryReport`, even though the transfer committed `Failed` | The alternative holds the file for a host decision. Either is defensible. |
| D19 | Unresolved transfer semantics | Report unresolved transfers and commit nothing, accepting that `wait()` can stay pending while a kernel operation has not returned or publication cannot be established, and that an unresolved transfer keeps its slot | Changes what hosts must handle at shutdown and during storage outages |

## Next step

The owner approves the v0.1.0 release (every milestone criterion is met). Tier 2 starts only when Libera.Chat staff permission arrives, in the form in `DEVELOPMENT_PLAN.md` §5. The v0.1.0 release waits for the owner's approval. Still open from earlier milestones: OT-31 (M6) and the mutation tool the plan expected at M3; the scheduled CI jobs of `DEVELOPMENT_PLAN.md` §3.5 are not yet set up.

## Change log

| Date | Change |
|---|---|
| 2026-12-18 | Owner decided to consider the soak completed: the fifth run (`df918c4`, `v0.1.0-rc.2`) was stopped clean after 21 h 07 min, 611,136 transfers, memory flat. M9 soak criterion met by owner decision. v0.1.0 waits only for the owner's release approval. |
| 2026-12-17 | `v0.1.0-rc.2` tagged at `df918c4` (owner-approved pre-v1 API cleanup PR #36; F15 PR #37). Fourth soak (`fa42b61`) stopped clean after 4 h 30 min; fifth started from `df918c4` at 11:47Z. |
| 2026-12-17 | Owner decided F15 ("End as a refusal"): a refusal notice (denied, locked, invalid pack, queue full, removed from the queue) while a RESUME waits ends the attempt with the failure it gives in the offer wait (`BotDenied`, `InvalidPack` not retried) instead of moving the accept deadline; other notices still move it (`ARCHITECTURE.md` §7.7). `sim.FaultResumeNotice`. No API change. |
| 2026-12-17 | Repository review fixes merged: PRs #30 (docs, CI, tools), #31 (`link/ircclient`), #32 (`proto`, `policy`; GD-11 to GD-14), #33 (tests, simulator), #34 (engine and store; storage work on the storage worker). No exported API change. Owner decisions pending: the pre-v1 API cleanup in `VERSIONING.md`, and whether a terminal bot notice during a resume ends the transfer (review item F15). |
| 2026-12-17 | Third 24-hour soak (`13f5bd5`) stopped by choice after 10 h 30 min, clean (367,541 transfers); fourth started from `fa42b61` at 07:09Z. |
| 2026-12-17 | Docs, CI and tools brought up to date after a repository review: status headers, this file, CI runs once per commit (push only on main), the fuzz job finds every package's targets, `DEVELOPMENT_PLAN.md` §3.5 shows which planned jobs exist, the interop harness redacts host paths and no longer appends to the committed results by default. |
| 2026-12-17 | M12 merged through PR #29 at `514aaeb` (`M12_REPORT.md`): no Tier 1 evidence of TSEND, SSEND or a needed profile, so none implemented (revisit with Tier 2, which awaits network staff permission). The accept wait follows the bot's lag (up to 4 × `Timeouts.Accept`), a late ACCEPT for an earlier RESUME is ignored and counts as RESUME support, and a stale repeat superseded by the real offer while a RESUME waits is dropped (staleness judged when the offer is taken); no API change. `sim.FaultLateAccept`. M11 long-name cell 5/5 with `ac90a2d` (`results/iroffer-3.34-long-name-m12.jsonl`). |
| 2026-12-16 | Third 24-hour soak started 2026-12-16T20:37:38Z from a test binary built at `13f5bd5` (main after PR #28); running. |
| 2026-12-16 | Second 24-hour soak (binary at `acfc077`) stopped after 3 h 16 min on a test fault: a storage stall on the shared host seen through a flood wait that counted only `Receiving` as progress; no library hang found. The wait now counts any state from `Receiving` on (`ec23c2c`, PR #28); one-hour run with the change passed (`M9_REPORT.md`, "Soak"). |
| 2026-12-16 | M11 Tier 1 merged (PRs #24 client senders, #25 mIRC under Wine, #26 harness and iroffer-dinoex; `M11_REPORT.md`): iroffer-dinoex 3.34 and 3.35-dev, WeeChat, irssi, HexChat, KVIrc and mIRC 7.86 through the library on a private Docker network; library bugs found there fixed; results in `COMPATIBILITY.md` §1.1. Owner decisions D5 (Tier 1, then Tier 2 with our own bot only, awaiting Libera.Chat staff permission) and D6 (mIRC under Wine). |
| 2026-12-16 | M9 large files and ACK modes on `m9-large` (`M9_REPORT.md`, "Large files and ACK modes"): `AckPolicy` (width auto/4/8, initial ACK; default D9 with none) on `Config.Ack` and `PackRequest.WithAckPolicy`; every §11.3 row reproduced against `iroffer-like` (A22); 5 and 17 GiB transfers and resume across 4 GiB (A20, A21), gated by `XDCC_LARGE=1`. |
| 2026-12-16 | PRs #9–#12 (M5–M8) merged after three Graphify review rounds; round-three findings go to a follow-up PR before M9. |
| 2026-12-16 | M9 merged (PRs #17–#19, soak fix #21). The first 24-hour soak failed on a test scenario that could not finish in its deadline; it is being rerun on main. |
| 2026-12-16 | M10 merged (PRs #22 API review, #20 `link/ircclient`). The owner approved the public API at `acfc077`; `v0.1.0-rc.1` tagged there at the owner's request. |
| 2026-12-15 | E1 merged through PR #13; third-round review fixes for E1, storage and engine through PRs #14 to #16. |
| 2026-12-15 | E1 run against iroffer-dinoex 3.35 and WeeChat 4.6.3 in isolated Docker, with `E1_REPORT.md` and its tools under `docs/research/e1/`. PROTOCOL_SPEC §11.3 confirmed [E], the RST hypothesis (Q2) supported on the tested bot, and D9 decided: 8-byte ACKs above 4 GiB. |
| 2026-12-15 | M8 implemented on `m8-passive`, with `M8_REPORT.md`: `PassivePolicy` (off by default), one listener per attempt that accepts once, source check, passive resume with the token, `ListenFailed` for port exhaustion, IPv6 active and passive, and the container and NAT guide (ARCHITECTURE §9.1). Graphify's fifth review of PR #8 fixed, and three simulator test flakes found by CI. |
| 2026-12-15 | M7 implemented on `m7-resume`, with `M7_REPORT.md`: resume policy (auto, never, ask), host decisions for held partials, restart after a missed ACCEPT, and the §4 acceptance tests at the plan's counts (`XDCC_ACCEPTANCE=1`, recorded run in the report). Bugs found and fixed: a retry loop against senders without RESUME, and Shutdown waiting for ever on a second wait. Graphify's third and fourth reviews of PR #8 fixed. |
| 2026-12-15 | M6 implemented in the root package and `link` on `m6-engine`, with `M6_REPORT.md`. The engine lives in the root package, not `internal/engine` (ARCHITECTURE §3). Five bugs found by the M6 tests and fixed, among them a worker/task deadlock and a dropped record after a panic during F2. Graphify's second review of PR #8 (15 findings, 10 visible) fixed, and a FIN/RST flake in the simulator. |
| 2026-12-15 | M5 implemented in `internal/store` on `m5-store`, with `M5_REPORT.md`. Platform table measured on ext4, xfs, btrfs, tmpfs and ZFS. Two bugs found and fixed: swapped-name publication and ext4 inode reuse (`file_birth`). Graphify's 15 findings on PR #8 reviewed; 10 visible ones fixed. |
| 2026-12-15 | M4 implemented in `internal/sim` on `m4-sim`, with `M4_REPORT.md`. PR #7 (M3) merged at `6a907f7`. CI actions moved to Node 24 releases. |
| 2026-12-15 | M3 implemented in `internal/machine` on `m3-state-machines`, with `M3_REPORT.md`. Not pushed. |
| 2026-12-15 | G0 merged through PR #6 at `63d7b01`; hosted CI passed. M3 started on `m3-state-machines`. |
| 2026-12-15 | G0 done on `go-port`: Rust tree removed, docs moved to Go, `G0_REPORT.md` written. GD-3 to GD-10 recorded in `GO_PORT.md` §4 for review. |
| 2026-12-15 | Owner accepted GD-1 (Unicode 17 vs 18, 34 combining marks; `GO_PORT.md` §4). Owner changed the licence from GPL-3.0-only to GPL-3.0-or-later, decided to port the library from Rust to Go for use in Curator (now GPL-3.0), and authorised M3. Plan in `GO_PORT.md`. |
| 2026-11-03 | Owner narrowed the platform target to Linux only. Windows and macOS CI jobs and `tests/windows_device_names.rs` removed. Active plans, architecture, and security docs now target Linux. Historical reports and filename rules unchanged. |
| 2026-11-03 | M2 merged through PR #3 at `f73fe1a`. Main CI run 41590039217 passed all seven jobs. See `M2_REPORT.md`. |
| 2026-11-02 | M2 implemented and committed for PR review: `src/policy/`, tests, three fuzz targets, first production dependency (`unicode-normalization`). `SECURITY.md` §4, §5, §10 corrected to match. Status of M1 corrected. See `M2_REPORT.md`. |
| 2026-11-01 | Independent review of M1: outbound builders check length before allocating, `LineFramer` is no longer `Clone`, `BotNick` refuses all ASCII controls. Regression tests and fuzz coverage added. See `M1_REPORT.md`. |
| 2026-10-31 | Owner authorized M1. Codecs, vectors, property tests, allocation check, and fuzz targets added on `codex/m1-protocol-codecs`. CASEMAPPING confirmed from S2. API sketch and `PROTOCOL_SPEC.md` §3, §4, §7.5 refined. |
| 2026-10-31 | Owner supplied private security contact; D8 resolved and root SECURITY.md updated. |
| 2026-10-31 | Owner approved M0; workspace, empty crates, pinned toolchain, lints, dependency policy, CI and contributor/security documentation added. Local checks recorded in M0_REPORT.md; hosted CI and merge pending. |
| 2026-10-31 | Phase 0 package drafted |
| 2026-10-31 | Revised after independent review: parser, events, link, accounting, durability, acceptance criteria, E1 added, research artifacts added |
| 2026-10-31 | Second review: storage worker, publication gate and ledger, shutdown report, checkpoint rule CE, models extended |
| 2026-10-31 | Third review: three-valued publication probe, reconciler, `Held(PublicationUnknown)`, recovery rows 6 and 7, sidecar `file_id`, FA-1 and FA-2, probe model added |
| 2026-10-31 | Clarification: reconciler probe jobs and recovery jobs separated, INV-23, `ShutdownReport::recovery_busy`, recovery's actions after a repeated F2, job model added |
