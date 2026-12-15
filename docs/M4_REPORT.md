# M4 report: simulated IRC server and XDCC bot

**Date:** 2026-12-15
**Branch:** `m4-sim`
**Package:** `internal/sim`
**Authorization:** owner go-ahead for M3 to M11 (M12 provisionally), 2026-12-15. The owner delegated design decisions, so the choices below were made without review.

## What was built

`internal/sim` is the test harness of DEVELOPMENT_PLAN §3.3. It is a fake IRC network with scriptable XDCC bots. Later milestones (M5 to M11) use it to drive the library end to end on the loopback interface.

| Part | File | Behaviour |
|---|---|---|
| FakeIrcd | `ircd.go` | Registration (001 to 005, 422; 432, 433), `CAP LS`, `PING`/`PONG`, `JOIN` with 353/366, `PART`, `NICK`, `QUIT`, `PRIVMSG`/`NOTICE` to nicks and channels, 401/403/421. Nicks and channels fold by rfc1459. Relayed lines are cut at the 512-byte limit, CRLF included [S1 §2.3], and over-long inbound lines are cut and the rest discarded. A full send queue drops the client, as real servers do. Fault helpers: `Disconnect`, `Kick`, `InjectRaw`. |
| IRC parsing | `irc.go` | The sim's own line parser, prefix, tags, CTCP and rfc1459 folding. It shares no code with `proto`. |
| Bot | `bot.go` | An actor goroutine with a per-bot trace. It handles `XDCC SEND/GET #n` and `n`, the `CDCC` alias, CTCP-tagged commands, `CANCEL`, `REMOVE`, slots and the main queue, "already requested", `restrictsend`-style channel checks, name rewriting and quoting, `DCC RESUME`/`ACCEPT` with `t_find_resume` matching and a verbatim position echo, refusal of a position past the end, and passive offers with token = transfer id and the receiver's `DCC SEND` reply. |
| Data | `transfer.go` | iroffer-like: sends run ahead of ACKs, then wait until `lastack >= size` or the idle timeout, then shutdown and close [I1 §10]. spec-1994: stop-and-wait in 1 KiB packets [S4]. Connect timeout with "DCC pending" reminders [I1 §12]. |
| ACK decoding | `ackview.go` | A port of `SenderView` from `docs/research/ack_behaviour_model.py`: width detection B2 and wrap handling B3 (PROTOCOL_SPEC §11.3). |
| Content | `content.go` | `Seeded(seed, size)`: ChaCha8 per 64 KiB block, so reads at any offset are cheap and repeatable, and multi-GiB packs need no memory. `Bytes` for literal content. |
| Faults | `fault.go` | 28 kinds, each with `Source()` citing §3.3 or PROTOCOL_SPEC. `Attempt` limits a fault to the n-th transfer of a nick and pack. |

### Profiles

- **`spec-1994`**: an unquoted offer with a size, no notices, no queue, no RESUME, no passive mode, 1 KiB stop-and-wait, 4-byte ACKs, close after the final ACK.
- **`iroffer-like`**: iroffer-dinoex at the pinned commit [I1], with §6 notices, §7.3 names, §8 passive offers, §9 resume, §10 and §11.3 ACK handling, and §12 timeouts. Its options are `Mirc64`, `SpacesInFilenames`, `Passive` and `RequireChannel`.

### Faults

These are the deviations and failures of §3.3 that M5 to M8 need:
- **Connection:** reset at an offset, early FIN, stall, refused, black hole, slowloris, close before the final ACK, RST after the last byte.
- **Data:** more bytes than offered, same-length corruption, the pack changing between attempts.
- **Offers:** duplicate, changed re-offer, an offer from a third party, raw offer text, a missing final 0x01, a lower-case tag.
- **Notices:** none, after the offer, a misleading "Transfer Completed", a wrong MD5.
- **Resume:** ignored, wrong position, wrong port, wrong token, a rewritten name, an unsolicited ACCEPT.
- **IRC:** the bot quits.

The IRC-level faults of §3.3 are `Server.Disconnect`, `Kick` and `InjectRaw`.

## Acceptance

| Criterion (DEVELOPMENT_PLAN M4) | Evidence |
|---|---|
| `spec-1994` and `iroffer-like` profiles run | `TestSpec1994`, `TestIrofferActive`, `TestPassive`, `TestResume` and 30 more scenario tests. Each download is checked against the content's SHA-256. |
| The same seed gives the same event trace | `TestDeterminism` runs a full scenario twice with seed 42 and compares the bot traces and the received SHA-256. The ports the OS assigns are masked. `TestContentDeterminism` covers content. |
| Self-tests use a raw TCP scripted client, independent of the engine | `scenario_test.go` has its own line reader, offer parser and ACK loop. `TestIndependence` fails if any file in the package imports a non-standard-library path, including every package of this module. |
| Each simulated behaviour cites its `PROTOCOL_SPEC.md` source | Comments in `bot.go` and `transfer.go` cite [I1], [S3], [S4], [V1], [V2] and the section numbers. `TestFaultCitations` checks that every fault has a source. |
| ACK model reproduced | `TestAckModelReplay` replays the 11 cases of `ack_behaviour_model.py` with the same expected values. |

**Validation:**
- Local: gofmt, `go mod tidy -diff`, vet, staticcheck, `go test ./...`, `go test -race -count=3 ./internal/sim` and govulncheck all pass. The sim tests take about 9 s.
- Coverage of `internal/sim` is above 75% for every function except three defensive paths: a short read at the end of `Bytes`, the send-queue overflow, and the writer's error path.

## Choices made

1. **Standard library only.** It enforces the independence rule mechanically, and the sim needs nothing more.
2. **Real sockets and timers, not virtual time.** The plan asks for the same trace from the same seed, not the same timing. Timeouts are configurable (the §12 defaults are 180 s), and the tests use 0.3 to 3 s.
3. **Bots are virtual users inside the server**, not TCP clients. This keeps the trace in order: one actor per bot appends to it.
4. **Port masking in the determinism check.** Listening ports come from the OS. Everything else in the trace is a function of the seed and the script.
5. **No IRCv3 beyond an empty `CAP LS`, no SASL and no TLS.** M10 adds them when the built-in client needs them. Reconnect and netsplit faults come from `Disconnect`.

## Not done, and why

- **Flood limits and server-side rate limiting.** No milestone before M10 sends at a rate that would trigger them.
- **IPv6 offers.** `encodeAddr` writes IPv6 text, and `BotConfig.Host` accepts an IPv6 address, but no test uses one yet. M8 adds them.
- **The `mirc_dcc64` forced-wide profile** is covered by `TestAckModelReplay`, not by a socket test.
