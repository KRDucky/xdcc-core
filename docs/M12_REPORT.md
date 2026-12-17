# M12 report: evidence-driven extensions

**Date:** 2026-12-17
**Authorization:** owner go-ahead for M3 to M12, 2026-12-15, with design
decisions delegated. Tier 1 only: a private Docker network with a local
ircd, no public network, no third-party server, software-generated content.
**Branch:** `m12`, on `main` at `13f5bd5`.

`DEVELOPMENT_PLAN.md` M12: "Candidates: TSEND, SSEND, profile additions.
Each needs evidence of real use." M12 has two parts: the evidence decision
on the listed candidates, and the one extension the M11 evidence did
justify, a late `DCC ACCEPT` under lag.

## Part 1: evidence for TSEND, SSEND and profile additions

### What was searched

- **Wire evidence.** Every IRC capture of M11 (237 `irc.pcap` and other
  non-DCC captures: iroffer-dinoex 3.34 and 3.35-dev, WeeChat, irssi,
  HexChat, KVIrc and mIRC through the library, and the senders' standalone
  checks), read with `tcpdump -A`. The CTCP and XDCC verbs sent by anyone
  in a PRIVMSG were counted.
- **Logs and text evidence**: every receiver, sender and bot log, result
  file and capture summary, grepped case-insensitively for `TSEND`,
  `SSEND`, `TGET`, `TDCC`, `SDCC`, `DCC CHAT`, `DCC SCHAT`, `DCC XMIT` and
  `turbo` as words.
- **Sender software, where cheap.** iroffer-dinoex 3.34 source (tag
  `mod3_34`, commit `daa26c6`); the strings of the client images' binaries
  (`xdcc-m11-weechat`, `-irssi`, `-hexchat`, `-kvirc`, `-mirc`).

### Findings

| Source | Result |
|---|---|
| IRC captures, all M11 runs | Verbs seen: `DCC SEND` 359, `XDCC SEND` 286, `XDCC CANCEL` 96, `DCC RESUME` 62, `DCC ACCEPT` 60, `XDCC GET` 3, `XDCC SEND` as CTCP 3. No `TSEND`, `SSEND`, `TGET`, `DCC CHAT` or any other DCC type. |
| Logs and text evidence | No match. (A plain substring search finds `restrictsend`, which contains `tsend`, and random bytes in DCC payload snapshots; neither is a protocol use.) |
| iroffer-dinoex 3.34 source | `command_dcc` handles `RESUME`, `SEND` (the passive reply and uploads), `ACCEPT` (uploads), and `CHAT`/`SCHAT`, which open the admin console, not a file transfer. No `TSEND` or `SSEND`. |
| WeeChat 4.6.3, irssi 1.4.5, HexChat 2.16.2 binaries | No `TSEND` or `SSEND` string. |
| KVIrc 5.2.6 | Its DCC module has `TSEND`/`SSEND` (and `TDCC`): a user can choose them. The M11 contract sender used `dcc.send`, KVIrc's default, which sends a plain `DCC SEND`. |
| mIRC 7.86 | `mirc.exe` contains the string `DCC TSEND` (UTF-16); it sent only `DCC SEND` in every M11 run. |

"Turbo" in the sense of not waiting for ACKs did occur, but under a plain
`DCC SEND`: WeeChat's `fast_send` and KVIrc's `UseFastDccSend` (both on by
default) and irssi send without waiting for ACKs. All of them accepted the
library's ACKs and completed (M11). This answers Q14 for Tier 1: no
unannounced turbo that refuses ACKs was seen.

**Profile additions.** M11 found one sender-specific need, mIRC's 8-byte
ACKs above 4 GiB, and the default (D9) already meets it; every other client
completed with either width. The other deviations M11 found are bot
behaviours the library now handles for every sender (echo window, stale
repeats), not profiles. No evidence calls for a profile.

### Decision

TSEND, SSEND and profile additions are **not implemented**. Two client
senders can send TSEND (KVIrc, and mIRC by its strings) and one SSEND
(KVIrc), but no sender used either in any Tier 1 run, and no bot tested
supports them. Revisit with Tier 2 evidence or a user report of a bot that
offers them. Tier 2 (our own bot on Libera.Chat, `DEVELOPMENT_PLAN.md` §5)
awaits the network staff's permission; until it is given no public network
is used.

## Part 2: late DCC ACCEPT under lag

### The evidence

In the M11 long-name cell (255-byte name, 32 MiB, cut and resumed) the
library passed 3 of 5 runs twice (`M11_REPORT.md`, "Left open"). In run 2
of the stale-fix rerun the receiver's IRC log and iroffer's log line up:

| Client time | Event |
|---|---|
| 42.9 s | `XDCC SEND #1` (iroffer logs the request the same second) |
| 63.0 s | offer arrives, 20 s late; RESUME sent; iroffer logs `Resumed at 4152404` at once |
| 73, 88 s | `DCC pending` reminder, `Sending you pack` notice |
| 93.0 s | 30 s accept timer fires: attempt fails, `XDCC CANCEL` closes the resumed transfer |
| 106 s | iroffer's repeat of the offer |
| 112.5 s | next attempt asks again, from zero (no RESUME answered yet) |
| 120.1 s | the ACCEPT for the 63 s RESUME arrives, 57 s late |

What followed was the M11 cascade: late repeats, `You already requested
that pack`, and the 300 s run limit. iroffer's source shows why: in
`t_find_resume` the transfer's start is set (`t_setresume`) before the
ACCEPT is queued with `privmsg_fast`, and a waiting transfer is closed only
180 s after its creation (`t_istimeout`; the RESUME does not refresh it).
The library's default `Timeouts.Accept` was 30 s, the same as the harness's.

### Options weighed

| Option | Verdict |
|---|---|
| (b) After the timer, connect anyway and download from zero | **Rejected.** iroffer has already moved the transfer to the RESUME position, so the data would start at `P` and be written at 0. Only the overlap comparison could catch it, and only if the bytes differ. |
| (a) After the timer, keep honouring a matching late ACCEPT until the retry asks again | **Rejected as the fix.** The failed attempt's `XDCC CANCEL` closes the transfer the ACCEPT is for; not cancelling leaves the bot holding it, and the retry then meets `already requested`. Its effective length is the retry jitter (0 to 30 s), so it is a longer timer with extra state. Kept as evidence only, below. |
| (d) A larger default | **Rejected.** Every fixed value is wrong for some lag, and it delays the fallback for a sender without RESUME, which is silent. |
| (c) Adapt the wait to the lag the bot shows | **Chosen**, with no API change. |

The Link exposes no IRC round-trip time (`link.Link` carries lines and
events only), and adding one would change the API. The lag is measured from
the bot's own lines instead.

### Design

`ARCHITECTURE.md` §7.7, "Late ACCEPT under lag". In `internal/machine`:

- The first accept deadline is `Timeouts.Accept` plus the bot's reply lag:
  the time from the request to the offer the attempt took. The offer
  answers the request through the same paced output as the ACCEPT. A
  queued request has no lag measured: it waited for a slot.
- In `ResumeRequested`, an identical re-offer or any notice other than a
  close notice moves the deadline to `Timeouts.Accept` after that line: a
  lagging bot's output keeps arriving (in M11 a line every 10 to 18 s), and
  the ACCEPT is behind it. A close notice does not, since it may end the
  transfer the ACCEPT is for.
- The deadline never moves earlier, and never past 4 × `Timeouts.Accept`
  after the RESUME (120 s by default), inside iroffer's 180 s.
- The ACCEPT is matched exactly as before (`PROTOCOL_SPEC.md` §9: position,
  port or token). A silent sender without RESUME still falls back after
  `Timeouts.Accept`.

For M11 run 2 this gives a first deadline of 63 + 30 + 20 = 113 s, moved
to 118 s by the 88 s notice and to 136 s by the 106 s repeat: the ACCEPT
at 120 s is taken.

Two changes in the engine came with it:

- **The offer's lag was hidden** on the common path: when the name is
  learnt from the offer, the attempt replays the request (`restart`), and
  it replayed it at the offer's time. It now uses the time the request was
  sent, as the stale-offer path already did.
- **A late ACCEPT for an earlier RESUME** (option (a)'s evidence). The
  session keeps each route's last 4 RESUMEs (tail and position). An ACCEPT
  that answers one exactly, and not the pending RESUME, is ignored
  (`PROTOCOL_SPEC.md` §9 rule 4) and recorded on the transfer. Before, it
  went to the pending RESUME and failed it as `AcceptMismatch`, terminal
  for automatic retry, which under lag could end a transfer. The record
  shows the sender answers RESUME, so a later attempt keeps the partial
  instead of restarting from zero (§7.8), if it arrives before that attempt
  starts.

The reruns (below) found a third: a **superseded stale offer**. Run 2
of the first rerun took iroffer's late repeat of the cancelled transfer's offer, sent
RESUME for its port (iroffer matched it by name to the new transfer), and
then, still waiting for the ACCEPT, received the new transfer's own offer,
which failed the attempt as `OfferChanged`, terminal. Before M12 the 30 s
timer had usually fired first. Now, while a RESUME waits, a new active
offer of the same name and size on another endpoint, when the taken offer
equals one an abandoned attempt took in the echo window, shows the taken
one was a late repeat: the attempt drops it as the M11 stale-repeat drop
does (no cancel, no attempt spent, at most 3 per attempt) and resumes on
the new offer; the first RESUME's ACCEPT is then late and ignored, also when the session routed it before it saw the second RESUME (the attempt remembers the dropped offer's RESUME; found by the 300-run stress of the test, 1 failure at `-cpu 1`). A
fixed-port sender (mIRC) never takes this path: its new offer equals the
old one.

Two refinements followed from the second rerun and the stress runs:

- **Staleness is judged when the offer is taken.** Run 2 of the second
  rerun failed exactly as before, because the drop did not fire: iroffer's
  real offer came 62 s after the cancel, past the 60 s echo window, though
  the repeat it superseded came 21 s after it. Whether the taken offer
  equals an abandoned one is now decided when it is taken
  (`TestM12StaleJudgedWhenTaken`, with a 1.2 s window and 1.5 s output lag,
  fails with `offer changed` without this, 3 of 3).
- **The other order.** The real offer can be taken first and the late
  repeat arrive after it; the repeat differed from the offer taken and
  failed the attempt as `OfferChanged`. Such a repeat (equal to an
  abandoned offer, while the offer taken is not) is now ignored with
  `EventOfferRejected` (`TestM12LateRepeatAfterRealOffer`). It was added
  while chasing a 1-in-300 failure of `TestM12StaleJudgedWhenTaken`; the
  trace showed that failure was the test's own timing instead (its
  shortened echo window was shorter than the bot's lag, so the bot's close
  notice for the cancel failed the new attempt, after which a repeat of a
  transfer no attempt had taken was offered: the M11 open case). The test
  now runs without close notices. The rule stays: the order is possible
  with iroffer's paced output, and it cannot fire for a fixed-port sender.

`echo.go`'s close-notice echo and stale-repeat drop are unchanged and
their M11 tests pass.

### Simulator

`sim.FaultLateAccept` (with `Delay`, per attempt): the bot applies a RESUME
at once and sends its ACCEPT `Delay` later, also if the transfer has ended
meanwhile, as iroffer does. `OutputLag` already delays every line alike,
ACCEPT included; with it the offer and the ACCEPT are equally late, which
is the lag-only case. `TestM12LateAccept` (sim) checks both cases of the
fault.

### Tests

| Test | Checks | Before the change |
|---|---|---|
| `TestM12LateAcceptWhileBotTalks` | ACCEPT 2 × `Timeouts.Accept` late, reminders every 100 ms: one attempt, one RESUME, resumed | Fails: 1 retry, `no ACCEPT in time` |
| `TestM12LateAcceptBehindOutputLag` | All output 2 × `Timeouts.Accept` late, no other line: the offer's lag carries it | Fails: 1 retry, `no ACCEPT in time` |
| `TestM12AcceptWaitBounded` | A talking bot that never answers fails `AcceptTimeout` at 4 × `Timeouts.Accept`; a silent one at `Timeouts.Accept`; the partial is kept | Talking case fails: 0.3 s instead of 1.2 s |
| `TestM12LateAcceptMismatchRefused` | A late ACCEPT with the wrong position, port, or (passive) token is `AcceptMismatch`, nothing connects or listens, the partial is unchanged | Fails as `AcceptTimeout`: the timer fired before the late ACCEPT |
| `TestM12StaleAcceptForEarlierResume` | Routing: an exact answer to an earlier RESUME is ignored and recorded, also on a fixed port with an earlier position; a non-matching one still reaches the pending RESUME; nothing pending, an unmatched one is ignored | The late ACCEPT reached the pending RESUME (a mismatch) |
| `TestM12SupersededStaleOffer` | M11-style lag and repeats after a cancel: one attempt, resumed, a superseded offer dropped in at least one of up to 5 runs | Fails: `offer changed` |
| `TestM12DroppedOfferAccept` | The attempt ignores an ACCEPT that answers exactly the dropped offer's RESUME, and only that | (new code) |
| `TestM12StaleJudgedWhenTaken` | The harness's sequence on one client: cancel mid-transfer, ask again; the repeat inside the (shortened) echo window, the real offer after it: one attempt, resumed | Fails: `offer changed` (3/3) |
| `TestM12LateRepeatAfterRealOffer` | A late repeat of an abandoned offer after the real offer is ignored; a fresh offer, a stale taken offer, or a fixed-port sender's equal offer is not | (new code) |
| `TestAcceptDeadlineFollowsLag` (machine) | The deadline rule step by step: first deadline, notices, close notice, repeat, cap, superseded fire, queued case, `AcceptLimit` 0 | (new rule) |

The "before" column was run with the new simulator and tests on the
unchanged library.

## Long-name rerun

`tools/interop`, iroffer-dinoex 3.34 (`xdcc-m11-iroffer:3.34`), cell
`long-name-resume` (255-byte name, 32 MiB, cut near 4 MiB and asked again
on the same client), 5 runs per rerun, on the same private Docker network
and ircd as M11. Each harness binary was built from a clean tree at the
commit it records (`LibraryDirty` false in every record). Evidence (logs,
captures) stays under the local artifacts directory, as in M11.

| Rerun | Library | Result | File |
|---|---|---|---|
| M11, stale-repeat fix | `5a27229` | 3/5 | `results/iroffer-3.34-long-name-stale-fix.jsonl` |
| M12 first | `7f5b487` (accept wait) | 1 of 2 completed, then stopped | `results/iroffer-3.34-long-name-m12-first.jsonl` |
| M12 second | `ba90c09` (+ superseded drop) | 2/5 (1 harness error) | `results/iroffer-3.34-long-name-m12-second.jsonl` |
| M12 final | `ac90a2d` (+ judged when taken) | **5/5**, hashes match | `results/iroffer-3.34-long-name-m12.jsonl` |

- **First** (`7f5b487`). Run 1 completed: its ACCEPT came 30.07 s after
  the RESUME, just past the old fixed 30 s timer, and was taken. Run 2
  failed with `offer changed`, which found the superseded stale offer
  (above). The rerun was stopped there to fix it; its run 3 is a harness
  error from the stop.
- **Second** (`ba90c09`). Runs 1 and 5 completed. Run 2 failed with
  `offer changed` again: the real offer came 62 s after the cancel, past
  the 60 s echo window (above). Run 3 is a harness error: the stopped
  first rerun had left a root-owned partial in the data directory. Run 4
  is not about ACCEPT: the first request's offer came 55 s late, the first
  phase's offer-timeout retries used 273 of the run's 300 s, and the
  resumed phase sent its RESUME at 288 s.
- **Final** (`ac90a2d`). All 5 completed with matching hashes, in 79 to
  154 s. Run 1 needed no drop: its ACCEPT came 30.07 s after the RESUME.
  Runs 2 to 5 each met the M11 sequence: the late repeat of the cancelled
  transfer's offer was taken and RESUMEd; the real offer came about 40 s
  later and superseded it; the ACCEPT for the dropped offer's RESUME came
  14 to 15 s after that and was ignored; and the ACCEPT for the real
  offer's RESUME came 51 to 52 s after it and was taken, where the old
  30 s timer would have failed the attempt.

| Final run | RESUME sent (s) | ACCEPT taken (s) | Wait | Drop |
|---|---|---|---|---|
| 1 | 51.5 | 81.5 | 30.1 s | none |
| 2 | 62.8, 102.9 | 154.0 | 51.1 s | superseded, late ACCEPT at 118.0 ignored |
| 3 | 64.8, 104.7 | 156.8 | 52.1 s | superseded, late ACCEPT at 118.8 ignored |
| 4 | 62.9, 101.0 | 152.9 | 51.8 s | superseded, late ACCEPT at 115.8 ignored |
| 5 | 63.0, 102.1 | 154.2 | 52.1 s | superseded, late ACCEPT at 117.1 ignored |

## Checks

On the final tree (`ac90a2d`): `gofmt -l .` empty; `go vet ./...` and
`staticcheck ./...` clean; `go test -count=1 -timeout 30m ./...` and
`CGO_ENABLED=1 go test -race -short -count=1 ./...` pass (root package
523 s and 207 s). New tests at `-count=300` with `-cpu 1` and `-cpu 4`:
the late-ACCEPT tests (`TestM12LateAccept*`, `TestM12AcceptWaitBounded`,
`TestM12StaleAcceptForEarlierResume`, `TestM12LateAccept` in sim,
`TestAcceptDeadlineFollowsLag` in machine) pass on `7f5b487`, the commit
that added them; later commits change only offer handling, and the full
suite passes on the final tree. The stale-offer tests
(`TestM12StaleJudgedWhenTaken`, `TestM12SupersededStaleOffer`,
`TestM12LateRepeatAfterRealOffer`, `TestM12DroppedOfferAccept`, and the
M11 `TestM11Stale*`) were rerun 300 times at each setting after their
last change. Two failures found by these stress runs were fixed (the
dropped offer's ACCEPT routed early; the test's close-notice timing), as
described above. apidiff against `docs/api/*.export`: no change, so the
public API is untouched and the exports were not regenerated.

## Left open

- TSEND and SSEND: no evidence; revisit with Tier 2 or a user report.
  Tier 2 awaits network staff permission.
- A late offer repeat of a transfer **no attempt took** (iroffer
  re-offering a transfer the client cancelled before its offer arrived) is
  not recognised: it equals no abandoned offer. The stress runs reached it
  only through the test's shortened echo window; the final rerun did not.
- **Offer lag against `Timeouts.Offer`** (second rerun, run 4): with 55 s
  of lag the first request's offer outlived the 60 s offer timeout more
  than once. The accept wait now follows the lag; the offer wait does not.
  Lag this large was seen only on this ircd with 255-byte lines.
- A late ACCEPT that arrives after the next attempt has started cannot
  save a partial that attempt already deleted (`ARCHITECTURE.md` §7.8).
- A fixed-port sender (mIRC) that answers an earlier RESUME at the same
  position as the pending one is indistinguishable from the answer to the
  pending one; unchanged from before M12.
- On a busy public bot the lines that show lag go to many users, so this
  client may see fewer of them than in Tier 1; the cap then bounds the
  wait. Tier 2 would show how well the rule works there.

## Changed after M12

- 2026-12-17, review item F15, owner decision "End as a refusal": in
  `ResumeRequested` a refusal notice (denied, locked, invalid pack, queue
  full, removed from the queue) no longer moves the accept deadline. It
  ends the attempt at once with the failure the same notice gives while the
  offer is awaited (`BotDenied` and `InvalidPack` are not retried), where it
  used to end as a retryable `AcceptTimeout`. Every other notice but a
  close notice still moves the deadline as described above
  (`ARCHITECTURE.md` §7.7, "Refusal while the RESUME waits").
