# M11 report: interoperability, Tier 1

**Date:** 2026-12-16
**Authorization:** owner go-ahead for M3 to M12, 2026-12-15, with design
decisions delegated. Tier 1 only: a private Docker network with a local
ircd, no public network, no third-party server, software-generated content.

M11 was split into parts on separate branches. Each part has its own
section.

## Harness and iroffer-dinoex

**Branch:** `m11-harness`, on `main` at `acfc077`.
**Scope:** the Tier 1 harness (`tools/interop`), the sender contract the
client containers implement, the iroffer-dinoex matrix, the Tier 1 answers
to the compatibility questions for iroffer, and a simulator scenario for
every way iroffer differed from the simulator's iroffer-like profile.

### Harness

`tools/interop` is a `main` package, outside the library. One command runs
a sender's matrix:

```sh
CGO_ENABLED=0 go build -trimpath -o bin/interop ./tools/interop
bin/interop run -sender iroffer -iroffer 3.34 -runs 3 -big-runs 2 \
    -data <dir with 12 GiB free> -evidence <evidence root>
bin/interop run -sender weechat -data ... -evidence ...   # a contract sender
```

Per cell it creates an internal Docker network with IPv4 and IPv6 subnets
and an ngircd (the E1 image); starts the sender; and per run starts a
receiver container in which the library, with `link/ircclient` as its IRC
connection, requests the pack exactly as a host would, while two tcpdumps
capture IRC (full) and DCC (160-byte snapshots). The driver checks the
received file's SHA-256 against the source, summarises the capture (who
connected, bytes, the width of the final ACK, who sent the first FIN, any
RST), and appends one evidence record per run to
`docs/research/m11/results/<sender>.jsonl` and `.csv`. (Since the
post-M12 review the default results file is in the run's evidence
directory, and records are copied into `results/` deliberately; see
`docs/research/m11/README.md`.) Raw evidence (logs,
captures, results, sender logs) stays outside the repository. Every
container and network it makes is removed at the end, also on SIGINT.

The sender contract for client containers, the record fields and the
receiver's behaviour are in `docs/research/m11/README.md`. The contract
gained, from the client agents' work: run as the owner of `/out`; exit 3
for a mode the client cannot do (recorded `unsupported`, not failed); and
`PRIVMSG <NICK> :quit` from the receiver when every transfer has ended.

Two harness details matter for reading the results:

- **Queue.** A `Client` sends one request per bot at a time (the per-bot
  gate, `ARCHITECTURE.md` §6), so one client never waits in a bot's queue.
  The queue cell runs two receiver stacks (two `Client`s, two nicks) in one
  container; the second asks once the first transfer holds 8 MiB of an
  8 MB/s transfer. Both connect from one address, which iroffer counts as
  one person, so the cell sets `maxtransfersperperson 2`.
- **Throughput** is bounded by the scratch dataset (ZFS, zstd), which took
  incompressible data at about 59 MB/s with `fsync` in a `dd` test. The
  MB/s column measures that disk, not the library or the sender.

### iroffer-dinoex versions

The latest release is **3.34** (tag `mod3_34`, commit `daa26c6`,
2025-12-19; tarball on iroffer.net dated 2025-12-28). E1 used `c4dbbee`, the
unreleased 3.35 development head (its `VERSION` says 3.35). Both were built
from the upstream repository with `docs/research/m11/iroffer/Dockerfile`
(`IROFFER_COMMIT`). `iroffer -v` printed
`iroffer-dinoex 3.34 - openssl, see https://iroffer.net/`.

Bot configuration for every cell: `slotsmax 4`, `maxtransfersperperson 1`,
`queuesize 10`, `nomd5sum`, `nocrc32`, packs added from the console.
Cells add `passive_dcc`, `mirc_dcc64`, `slotsmax 1`, `restrictsend`,
`restrictsend_timeout 5` or `overallmaxspeed` as listed.

### Results: iroffer-dinoex 3.34

Library `13d0e53` (with the close-notice echo fix), harness on the same
commit, 2026-12-16. Small cells 3 runs, 5 GiB cells 2 runs.
Files are seeded pseudo-random data. "Hash" counts runs whose SHA-256
matched the source. "ACK" is the width of the receiver's final ACK on the
DCC connection, from the capture. Raw records:
`docs/research/m11/results/iroffer-3.34.jsonl` (and `.csv`).

| Cell | Runs | Outcome | As expected | Hash | ACK | Notes |
|---|---|---|---|---|---|---|
| active, 64 MiB | 3 | completed | 3/3 | 3/3 | 4 | |
| passive (`passive_dcc`) | 3 | completed | 3/3 | 3/3 | 4 | |
| dcc64-small (`mirc_dcc64`, 64 MiB) | 3 | completed | 3/3 | 3/3 | 4 | |
| resume-active, 1 GiB cut at 128 MiB | 3 | cancelled, resumed, completed | 3/3 | 3/3 | 4 | RESUME at 134.18 to 134.26 MB |
| resume-passive | 3 | cancelled, resumed, completed | 3/3 | 3/3 | 4 | |
| ipv6-active | 3 | completed | 3/3 | 3/3 | 4 | |
| ipv6-passive | 3 | completed | 3/3 | 3/3 | 4 | |
| queue (`slotsmax 1`, two receivers) | 3 | both completed | 3/3 | 3/3 | 4 | second served as `Sending you queued pack #2`; `Added you to the main queue ... position 1` seen in 2 of 3 runs |
| form-lower `xdcc send #1` | 3 | completed | 3/3 | 3/3 | 4 | |
| form-bare `XDCC SEND 1` | 3 | completed | 3/3 | 3/3 | 4 | |
| form-get `XDCC GET #1` | 3 | completed | 3/3 | 3/3 | 4 | |
| form-ctcp `\x01XDCC SEND #1\x01` | 3 | completed | 3/3 | 3/3 | 4 | |
| long-name-resume, 255-byte name | 3 | 1 completed, 2 timed out (300 s) | 1/3 | 1/3 | 4 | lag and late offer repeats, see below; 3/5 on rerun with `0261b18`, 3/5 again with the stale-repeat fix; **5/5 in M12** (`M12_REPORT.md`) |
| zero-length | 3 | failed `invalid pack` | 3/3 | n/a | | iroffer never adds a 0-byte file |
| restrictsend-default, not in a channel | 3 | completed | 3/3 | 3/3 | 4 | `restrictsend` is off by default |
| restrictsend-on, not in a channel | 3 | failed `bot denied the request` | 3/3 | n/a | | |
| restrictsend-leave, PART at 1 MiB | 3 | closed, retry denied | 3/3 | n/a | 4 | closed about 60 s after the PART |
| 5gib-dcc64-off | 2 | completed | 2/2 | 2/2 | 8 | |
| 5gib-dcc64-on | 2 | completed | 2/2 | 2/2 | 8 | |
| 5gib-resume-past-4gib | 2 | cancelled, resumed, completed | 2/2 | 2/2 | 8 | RESUME at 4.83 GB |

Every completed transfer was closed by the sender (`FIN:sender`) after the
final ACK. The only sender RSTs were on transfers the receiver had already
given up in the two failed long-name runs.

The long-name cell is the one place the lag hurt. Every line from the bot
reached the client 10 to 45 s late (about 15 s per long line), so the
bot's offer repeats, close notices and ACCEPTs for earlier transfers kept
arriving while the client was on a later one. The cell was rerun 5 times
with the final library (`0261b18`): 3 completed with a matching hash (90
to 110 s), 1 ran out of time and 1 failed `already requested` after its
retries (`results/iroffer-3.34-long-name-rerun.jsonl`). In 4 of the 5 the
resume began again from zero: the ACCEPT came just over the 30 s
`Timeouts.Accept` after the RESUME, and with no RESUME ever answered the
next attempt starts from zero (`ARCHITECTURE.md` §7.8). See "Left open".

After the stale-repeat fix (below) the cell was run 5 more times
(`results/iroffer-3.34-long-name-stale-fix.jsonl`; the binary was built
from the fix commit before a test-only timing change was folded into it,
so its recorded commit `5a27229` has the same library code as the pushed
one): again 3 completed with
a matching hash (79 to 163 s) and 2 ran out of time. Both failures start
the same way: iroffer logged `Resumed at 4152404` as soon as the RESUME
arrived, but its ACCEPT reached the client 57 s later, after the 30 s
`Timeouts.Accept`. The retries then met offers for transfers already
cancelled (one on a new port, so not an equal repeat) and `already
requested`. The stale-repeat drop fired once (run 4) and saved that
attempt, but the run had already lost its resume. The remaining failure
is the lag against the accept timeout, not equal repeats.

### Comparison: iroffer-dinoex 3.35-dev

The E1 build (`c4dbbee`, `VERSION` 3.35), with library `10875ae`, on a
subset: active 3/3, passive 3/3, resume-active 3/3 (RESUME at 134.18 to
134.27 MB), and 5 GiB with `mirc_dcc64` off 1/1 (8-byte ACKs). All
completed with matching hashes and closed by the sender, as on 3.34.
Records: `results/iroffer-3.35-dev.jsonl`. (`10875ae` carried the offer
drop reverted later; it never acted here, since every new offer came from
a new port.)

### Client senders through the library

The client images of the senders branch (PR #24, #25), driven through the
contract, with the library as receiver. Harness and library `18b3a93`
(WeeChat, irssi, HexChat, KVIrc) and `0261b18` (mIRC). Small cells 3 runs, 5 GiB cells 1 run each. Exit 3 from
a sender means the client cannot do the mode; such cells are recorded
`unsupported`, not failed. Records: `results/<client>.jsonl`.

| Sender | active | passive | resume active, passive | IPv6 active, passive | 5 GiB default (8-byte ACKs) | 5 GiB `AckWidth4` |
|---|---|---|---|---|---|---|
| WeeChat 4.6.3 | 3/3 | unsupported | 3/3, unsupported | 3/3, unsupported | completed | completed |
| irssi 1.4.5 | 3/3 | 3/3 | 3/3, 3/3 | 3/3, 3/3 | completed | completed |
| HexChat 2.16.2 | 3/3 | 3/3 | 3/3, 3/3 | unsupported | completed | completed |
| KVIrc 5.2.6 | 3/3 | 3/3 | 3/3, 3/3 | 3/3, 3/3 | completed, receiver closed | completed, receiver closed |
| mIRC 7.86 under Wine | 3/3 | 3/3 | 3/3, 3/3 | 3/3, 3/3 | completed (`MIRC_PACKETSIZE` 65536) | **mIRC aborted**; library failed cleanly |

Every completed run matched the source hash. Findings:

- **8-byte ACKs on 5 GiB.** The clients read only 4-byte ACKs (senders
  branch), yet with the library's default 8-byte ACKs WeeChat, irssi and
  HexChat sent all 5 GiB and closed, and KVIrc sent all 5 GiB. KVIrc's
  abort after about 260 KB on 8-byte ACKs, seen in the senders' standalone
  check, did not occur here (1 run). The library's completion does not
  depend on how the sender reads ACKs: it ends on its own byte count.
- **KVIrc never closes** after the last byte, with either ACK width. The
  library proves completion from its byte count, closes, and reports
  `completed` with a matching hash; KVIrc then logs `Remote end has closed
  the connection` with every byte sent. So the library completes against
  KVIrc with `AckWidth4` too.
- **mIRC 7.86 under Wine** (evaluation copy; not Windows) needs 8-byte
  ACKs above 4 GiB: with the default policy it sent all 5 GiB and closed
  after the final ACK; with `AckWidth4` it closed (FIN, then RST) after
  1.3 MB, at the second ACK. The library reported the close as resumable,
  retried, got no new offer (the contract sender re-offers only on the
  resend trigger), and failed `no offer in time` after its retry budget
  (720 s), keeping the partial. No false success and no hang. So D9's
  default is required for mIRC; `AckWidth4` breaks it.
- **mIRC reuses one DCC port** (40000) for every send, so the offer for a
  new transfer is byte for byte the offer of the cancelled one. This
  exposed a library regression introduced during M11 (below).
- **mIRC quotes the name in ACCEPT** (`DCC ACCEPT "m11-1GiB.bin" ...`)
  although its offer had none; the library matched it.
- One mIRC resume run (resume-active run 2) began from an 872 MB partial
  left by an interrupted earlier session (root-owned, so the harness
  could not delete it; fixed in `080fc68`). Its hash matched; the other
  two runs started clean.
- Not exercised through the library: an initial ACK (the library never
  sends one), mIRC never closing without ACKs (the library always ACKs),
  and a RESUME at or past the size (no cell makes one; a partial longer
  than the offer is held as `HeldLongerThanSize`, not resumed). mIRC's
  behaviour in those cases is in the senders' report; an M12 cell with a
  pre-seeded full-length partial would check the last one end to end.
- **Resume.** Every client accepted the library's RESUME 64 KiB below the
  128 MiB cut and sent from there (Q7). In passive mode every client's
  ACCEPT had port 0 and the token (Q18); no client sent a zero token
  (Q13).
- **Passive offer address.** The address in a passive offer was 1.1.1.1
  (irssi), 0.0.0.199 (HexChat), 127.0.0.1 (KVIrc) and the real address
  (mIRC, iroffer). The receiver connects nowhere in passive mode, so it does
  not matter; the library ignores it.
- **Offers** were always a CTCP in a PRIVMSG to the requesting nick (Q10);
  mIRC also sends a plain `NOTICE ... :DCC Send <name> (<address>)`, which
  the library takes as an ordinary bot notice with no hint.

### Answers for iroffer-dinoex

Each answer is for iroffer-dinoex 3.34 on Tier 1 only, from the runs
above and the captures; "source" marks what was read in its code.

- **Q1 (8-byte ACKs above 4 GiB).** Yes. With the default `AckPolicy`
  (D9) the library sent 8-byte ACKs on 5 GiB files, with `mirc_dcc64` off
  (2/2) and on (2/2), and on a resume past 4 GiB (2/2). iroffer took them,
  sent every byte, and closed after the final ACK with no RST. Below
  4 GiB the library sent 4-byte ACKs, also with `mirc_dcc64` on (3/3).
- **Q2 (RST hypothesis).** Not reproduced here, as expected: the library's
  8-byte ACK above 4 GiB is the case E1 found safe. E1's 4-byte runs with
  3.35-dev stand. A 4-byte run on 3.34 above 4 GiB was not made (the
  contract cell `5gib-active-ack4` is for client senders).
- **Q5 (request forms).** All the forms work: `XDCC SEND #1`,
  `xdcc send #1`, `XDCC SEND 1`, `XDCC GET #1`, and the request as a CTCP
  (`\x01XDCC SEND #1\x01`), 3/3 each.
- **Q7 (overlap resume).** Yes. The library asks to resume up to 64 KiB
  below the end of its durable partial and compares the bytes sent again
  (`ResumeAuto`, the default). iroffer answered every such RESUME with
  ACCEPT at that position and sent from there, and every comparison
  matched (active and passive, 3/3 each; past 4 GiB, 2/2). A RESUME at or past the size is
  refused with `You can't resume the transfer at a point greater than the
  size of the file` (source).
- **Q8 (RESUME line fit).** A 255-byte name fits: the offer line was about
  355 bytes and the RESUME about 300, under the 512-byte limit, and
  iroffer matched it (by name with `strcasestr`, or by port, source).
  Shortening was not needed. What made this cell hard was the lag: each
  long line from the bot reached the client 10 to 45 s late (ngircd's
  flood penalty grows with line length), which brought out the late-repeat
  problem in "Library bugs found and fixed" and "Left open".
- **Q10 (offer channel).** Offers come only as a CTCP in a PRIVMSG to the
  requesting nick, in every run (captures). Source agrees: no NOTICE or
  channel offers.
- **Q13 and Q18 (passive token, port with token).** The passive offer is
  `DCC SEND <name> <bot address> 0 <size> <token>`, with the bot's real
  address (not 0), port 0, and a token that is iroffer's transfer counter
  from 1 (so never 0). The library's reply `DCC SEND <name> <own address>
  <port> <size> <token>` was accepted over IPv4 and IPv6; a passive RESUME
  `DCC RESUME <name> 0 <position> <token>` was answered by
  `DCC ACCEPT <name> 0 <position> <token>`. iroffer never sent a nonzero
  port with a token.
- **Q15 (channel presence).** `restrictsend` is off by default: a receiver
  in no channel was served (3/3). With it on, a request from outside the
  channels is denied (`XDCC SEND denied, you must be on a known channel
  to request a pack`), and leaving the channels during a transfer closes
  it (`Closing Connection: You are no longer on a known channel`) after
  `restrictsend_timeout` (default 300 s) at the next once-a-minute check:
  about 60 s after the PART with a 5 s timeout. No warning is sent by
  default. The library reports the close as resumable and the retry as
  denied.
- **Q17 (zero-length).** iroffer never offers one: it refuses to add a
  0-byte file (`has size of 0 byte!`), so a request gets
  `Invalid Pack Number, Try Again` and the library fails `invalid pack`
  (3/3).

### Deviations from the simulator's iroffer-like profile

Each became a `sim.BotConfig` option, off by default so earlier scenarios
keep their meaning, with a scenario test in `internal/sim/scenario_test.go`
(`TestM11*`):

| Observed in 3.34 | Profile before | Sim option and test |
|---|---|---|
| Output is paced: notices arrived 1 to 45 s after the event, behind replies to later requests. The lag comes from the ircd's flood control on the bot's lines (long lines lag most: the 255-byte-name cell) and iroffer's queue. | Lines sent at once | `OutputLag`; `TestM11OutputLag` |
| Every transfer it closes gets `** Closing Connection: <reason>` (`Transfer canceled by user`, `Unable to transfer data (Connection reset by peer)`), and `XDCC CANCEL` with nothing running gets `You don't have a transfer running`. | Silent, except the connect timeout | `CloseNotices`; `TestM11CloseNotices` |
| `Sending you pack #1 ("x"), which is 64MB. (resume supported)`; queue notice prefixed `** All Slots Full, ` (or `** You can only have 1 transfer at a time, ` for the per-person limit); `Transfer Completed (65536 kB, 29.712 sec, 2205.7 kB/sec)` with `nomd5sum`; RESUME at or past the size answered `You can't resume the transfer at a point greater than the size of the file` (source). | Shorter texts, md5sum | `Texts34`; `TestM11Texts34`, `TestM11QueueText34` |
| An empty file is never added (`File ... has size of 0 byte!`), so a request for it is `Invalid Pack Number`. | Offers 0-byte packs | `RefuseEmpty`; `TestM11RefuseEmpty` |
| `restrictsend`: leaving the channels closes the transfer only after `restrictsend_timeout` (default 300 s), checked once a minute; observed 60 s after the PART with a 5 s timeout. No warning notice by default. | Closed at once | `RestrictTimeout`; `TestM11RestrictTimeout` |
| A transfer it closed no longer counts for "already requested" or for slots. | Counted until its goroutine ended | Fixed in the profile |
| An offer nobody connected to is sent again about 30 s later; with the lag the repeat can follow a cancel and a new request. | Reminder notices only | `ReOfferAfter` (with the new fault `FaultUnreachable`, a refused port whose transfer keeps waiting); `TestM11ReOffer`, `TestM11StaleReOfferCostsNoAttempt`, `TestM11StaleReOfferCascade` |
| (mIRC, not iroffer) every send from one fixed port, so a new transfer's offer equals the old one. | A new port per transfer | `ReusePort`; `TestM11FixedPortReOfferAfterCancel` |

The texts were checked against the library's notice rules
(`TestM11NoticeTexts34`): every one classifies as before.

### Library bugs found and fixed

**Late close notice after an abort** (commit `dfe4b3e`). In the shake-out,
the 255-byte-name resume cell could not resume for two minutes and then
failed `offer changed`. iroffer's paced notice
`Closing Connection: Unable to transfer data` for the transfer the
receiver had cancelled arrived after the library had asked again, while
it waited for the offer. The library read it as the answer to the new
request and failed the attempt; the attempt's `XDCC CANCEL` closed the
bot's new transfer; that close notice failed the next attempt; and so on
until the retry delays outgrew the lag. A stale offer then reached a later
attempt, whose RESUME iroffer matched by name, and the real offer ended
the transfer as `offer changed`.

Fix, with no API change: for 60 s after an attempt that sent a request
ends without completing, a close notice from that bot is taken as the echo
of the client's own abort, reported as a notice, and fails nothing
(`echo.go`, `ARCHITECTURE.md` §7.8). A genuine close in that window costs
the offer timeout. `TestM11LateCloseNoticeAfterCancel` reproduces the loop
with the simulator's output lag (it failed 6 of 6 runs before the fix and
passes after); `TestM11CloseNoticeWithoutAbortStillFails` checks that a
close notice with no earlier abort still fails the attempt.

**Dropping equal offers broke fixed-port senders: tried and reverted**
(`10875ae`, reverted in `0261b18`). In the matrix (library `13d0e53`),
long-name-resume timed out in 2 of 3 runs. iroffer repeats an offer
nobody has connected to after 30 s; with 15 to 45 s of lag, the repeat for
the transfer the receiver had cancelled reached it after it had asked
again. The library took it as the answer to the new request and sent a
RESUME for the old port, which iroffer matched by name to its newest
transfer; the ACCEPT came after the 30 s accept timeout, the retry met
`You already requested that pack`, and the run ran out of time.

`10875ae` made the echo window also drop, for 60 s, any offer equal (name,
endpoint, size) to one an abandoned attempt had taken; long-name-resume
then passed 5/5. But mIRC sends every transfer from one port, so its offer
for the new request after a cancel is exactly the old one, and every such
offer was dropped: mIRC's resume cell failed `no offer in time`. iroffer
with a narrow `tcprange` can do the same. The client cannot tell a late
repeat from a fixed-port sender's new offer, and taking a late repeat only
costs a failed connection and a retry, so `0261b18` removes the drop and
keeps the close-notice echo window. `TestM11FixedPortReOfferAfterCancel`
(new simulator option `ReusePort`) fails with the dropping code (six
attempts, no offer taken) and passes now; `TestM11StaleReOfferCostsARetry`
(simulator `ReOfferAfter` and `FaultUnreachable`) keeps the iroffer repeat
as a scenario that must still complete. With `0261b18` the long-name cell
was run again: 3 of 5 completed (above).

**A stale repeat cost an attempt, and could cascade** (fixed after
`0261b18`, in "Drop a stale repeat when the connection to it fails").
Taking a late repeat was not only one failed connection: the failed
connect sent `XDCC CANCEL`, which cancelled the bot's transfer for the
new request, whose real offer then also became a late arrival for the
next attempt. CI caught it as a 1-in-120 failure of the test then named
`TestM11StaleReOfferCostsARetry`. The library now remembers, per bot, the
offers abandoned attempts had taken (at most 8, for the 60 s echo
window). An offer equal to one of them is still taken, so a fixed-port
sender keeps working; only if the connection to it fails is it treated
as a stale repeat: the attempt drops it, sends no cancel, does not count
a retry or use an attempt, emits `EventOfferRejected` (cause
`connect failed`) and waits on for an offer within the first offer
deadline. At most 3 such drops per attempt; the next failure is an
ordinary connect failure. `TestM11StaleReOfferCascade` (repeat timed to
land in the retry) fails without the change (6 attempts, 3 connect-failed
retries) and passes with it; `TestM11StaleReOfferCostsNoAttempt` (the
renamed test) asserts one connect-failed retry at most; and
`TestM11StaleReOfferBounded` checks that a bot whose every offer is
unreachable still fails in bounded time. Both stale tests passed 2000
runs each (1000 at `-cpu 1` and 1000 at `-cpu 4`, 16 shards in
parallel); `TestM11FixedPortReOfferAfterCancel` still passes.

**File names read as notice hints** (commit `48bd8a1`). Found while
checking the 3.34 notice texts, not in a run: the classifier matched its
fragments anywhere in a notice, and iroffer's `Sending you pack #1
("name")` and mIRC's `DCC Send <name> (<address>)` carry the file name. A
pack named `Access Denied.mkv` was refused as `bot denied the request`,
and one named `Closing Connection.bin` failed as a close. The classifier
now skips the quoted `("...")` name and gives the mIRC line no hint
(`PROTOCOL_SPEC.md` §6 rule 5). `TestM11NoticeNamesDoNotClassify` and
`TestM11DeniedNamedPackCompletes` fail without the change and pass with
it.

### Harness fixes during the runs

Besides `18b3a93` (the relay counted `XDCC CANCEL` as a request, so the
re-offer trigger fired early and WeeChat's resume cell timed out):

**Library commit taken from the build** (`f06631a`). The
receiver runs the harness binary, so the library under test is the one
the binary was built from; the driver had recorded the worktree's HEAD at
run time. Three result files written while a newer commit or edits were
in the worktree were corrected by hand to the binary's commit: the
HexChat and KVIrc runs (binary `18b3a93`; the tracked edits then in the
worktree were not in it) and the 3.35-dev runs (binary `10875ae`).

**Run timeout scales with the file** (`b7a91f7`). A fixed 300 s
cut off mIRC's 1 GiB resume at about 2.8 MiB/s; the first mIRC session
was stopped. The second was stopped when it showed the offer-drop
regression; the third, with `0261b18`, is the one recorded.

**A download directory that cannot be cleared stops the run**
(`080fc68`). The receiver runs as root and hands its files over when it
ends, so a stopped session left root-owned partials that the driver's
ignored `RemoveAll` could not delete; one mIRC run resumed from one.

### Left open

- **Lagged bot output against the default timeouts** (long-name cell,
  3/5 with the final library, before and after the stale-repeat fix).
  **Closed in M12** (`M12_REPORT.md`): the accept wait follows the bot's
  lag, an ACCEPT for an earlier RESUME is ignored, and a stale repeat
  superseded by the real offer is dropped; the cell passed 5/5
  (`results/iroffer-3.34-long-name-m12.jsonl`). The text below is the M11
  state.
  With 10 to 57 s of lag, iroffer's ACCEPTs outlive the 30 s accept
  timeout, and a late repeat on a new port is not equal to any abandoned
  offer, so the stale-repeat drop cannot catch it. Candidates for M12:
  honour a late ACCEPT while the retry waits, or advise a longer
  `Timeouts.Accept` for lagged networks. The
  other cells, with normal-length lines, never met this.
- **ACK width per sender** (M12: no profile needed, the default D9 width
  meets mIRC; `M12_REPORT.md`): mIRC 7.86 needs 8-byte ACKs above 4 GiB; every
  other client completed with either width. KVIrc's abort after about
  260 KB on 8-byte ACKs, seen in the senders' standalone check, did not
  occur through the library (1 run); more runs, or a comparison of ACK
  cadence with that check, would settle it.
- **4-byte ACKs above 4 GiB on iroffer 3.34** were not run (E1 covered
  3.35-dev); an `-ack 4` iroffer cell would close it.
- **Not exercised end to end:** a RESUME at or past the size, an initial
  ACK, and a sender that never closes without ACKs (the library always
  ACKs). A cell with a pre-seeded full-length partial would test the
  first.
- **Queue notice**: in one of three queue runs the `Added you to the main
  queue` notice did not appear, although the pack was served as `queued
  pack`; harmless, unexplained.
- **mIRC resume-active run 2** started from a leftover partial (fixed in
  the harness, `080fc68`); a clean rerun of that cell is cheap.
- **`LibraryDirty`** uses Go's `vcs.modified`, which also counts
  untracked files: build the harness from a clean tree (the results here
  were built from detached clean checkouts, or corrected by hand as noted).
- **Throughput** figures measure the scratch disk (about 59 MB/s with
  `fsync`), not the library.
- Untouched here: Q3, Q4, Q6, Q9, Q11, Q14, Q16, Q19, Q20 (corpus or
  public-network questions); no public network was used.
- Images left in place for reuse: `xdcc-m11-iroffer:3.34` and
  `xdcc-m11-iroffer:3.35-dev` (built here), and the E1 and sender images.
