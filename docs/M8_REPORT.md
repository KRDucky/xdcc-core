# M8 report: passive DCC and IPv6

**Date:** 2026-12-15
**Branch:** `m8-passive`, on `m7-resume`
**Authorization:** owner go-ahead for M3 to M11, 2026-12-15, with design decisions delegated.

## What was built

| Part | File | Behaviour |
|---|---|---|
| Policy | `passive.go` | `SecurityPolicy.Passive`, a `PassivePolicy` with `Enabled`, `Advertise`, `Bind`, `Ports` and `SourceCheck`, checked by `NewClient`. Off by default. The window is `Timeouts.Listen`, default 60 s. |
| Listener | `passive.go` | One listener per attempt, on a free port of the range from a random start. It accepts one connection that passes the source check, closes, and hands that connection to the transfer. It also closes when the attempt ends. |
| Source check | `passive.go` | Compares the connecting address with a usable offer address. `SourceCheckWarnOnly` accepts and emits `EventSourceMismatch`. `SourceCheckRequireMatch` closes the connection, keeps listening, and refuses offers with no usable address. |
| Reply | `proto.EncodePassiveReply` | `DCC SEND <name> <addr> <port> <size> <token>`, with name, size and token echoed. IPv4 as a decimal number, IPv6 as text. |
| Passive resume | `task.go` | RESUME carries `0 <position> <token>`, and the session expects the passive ACCEPT shape. The engine compares the ACCEPT's token bytes with the offer's. The machine compares numbers, so the engine passes it a mismatch as a token of 1. |
| Errors and events | `internal/machine`, `events.go` | `KindListenFailed` (no port could be opened; resumable), `EventListening` (the advertised address and port), `EventSourceMismatch` (`Peer`, `Refused`). |
| Simulator | `internal/sim` | `BotConfig.PassiveSource` dials from a chosen loopback address, for wrong-source tests. |
| Guide | `ARCHITECTURE.md` §9.1 | Container and NAT guide. |

## Required tests

| Plan item | Test | Result |
|---|---|---|
| Off by default | `TestPassiveOffByDefault` | Refused with `PolicyRefused`, no listener |
| Passive download | `TestPassiveDownload` | Completes, one listener, connected from the offer's address |
| Second connection refused | `TestPassiveDownload` | A connection to the advertised port while data flows is refused (`ECONNREFUSED`) |
| Passive resume | `TestPassiveResume` | Resumes; the RESUME line ends with the token |
| Wrong token | `TestPassiveAcceptWrongToken` | `AcceptMismatch`, no listener |
| Timeout | `TestPassiveTimeout` | `ListenTimeout` after the window; the listener refuses afterwards |
| Wrong source | `TestPassiveWrongSource` | Warn only: completes with one `EventSourceMismatch`. Require match: every connection refused, `ListenTimeout`. An intruder from another address does not stop the bot's own connection. An offer with no usable address is refused. |
| Port exhaustion | `TestPassivePortExhaustion` | A range whose only port is taken fails with `ListenFailed`; a range with a free port uses that port |
| IPv6 active and passive | `TestIPv6` | Active from `::1` completes when the address policy allows it, and is refused by the default policy. Passive on `::1` completes with `SourceCheckRequireMatch`. |
| Policy validation | `TestPassivePolicyValidation`, `proto.TestEncodePassiveReply` | Bad addresses, mixed families, bad ranges and unknown checks refused |

**Acceptance: the listener never outlives its window, and accepts exactly once, in all tests.** Every passive test calls `checkListeners`, which dials each advertised port after the transfer ends and requires `ECONNREFUSED`. A second connection during the transfer is refused in `TestPassiveDownload`.

**The tests can fail.** Each was run against a broken engine:

| Mutation | Caught by |
|---|---|
| Token comparison removed | `TestPassiveAcceptWrongToken` |
| Source check removed | `TestPassiveWrongSource` |
| Both closes after an accept removed | `TestPassiveDownload` |
| Both closes at the end of an attempt removed | `TestPassiveTimeout` |

Removing either close alone was not caught: each path has two, by design, and either is enough.

**Stability.** The M8 tests passed 30 times in a row under `-race`. The whole module passes `go test -race -short ./...`, `go vet`, `staticcheck` and `gofmt`.

## Decisions

| Decision | Choice | Reason |
|---|---|---|
| Where the policy lives | `SecurityPolicy.Passive`, as sketched in ARCHITECTURE §8.8 | It is a security setting, and the sketch had it there |
| Usable offer address | Valid, not unspecified, and not in `0.0.0.0/8`. Private addresses count. | The tests and LAN bots use loopback and private addresses. Requiring a public address would make `SourceCheckRequireMatch` unusable there. |
| A refused connection under `SourceCheckRequireMatch` | Closed. The listener keeps waiting until the window ends. | Failing the attempt instead would let anyone who can reach the port cancel the download. |
| Port choice | A random start within the range, then each port in turn | Two clients sharing a range do not both try the first port |
| Port exhaustion | `KindListenFailed`, retried like other resumable failures | A port is often free again after a short wait. Reported apart from `ConnectFailed`, so hosts can tell their own network from the bot's. |
| Events | `EventListening` and `EventSourceMismatch`, not the sketched `EventWarning` | `EventWarning` was never implemented in M6. Typed events are easier to handle than a warning enum. Open for the owner's API review. |
| Reply encoder | `proto.EncodePassiveReply`, not a `DccMessage` kind | Parse and encode round-trip for every `DccMessage`. The parser refuses this shape (D16), and only a sender reads it. |

## Not done

- Real NAT and container behaviour are beyond the simulator (the plan's stated risk). The guide is written from the protocol and the library's behaviour, and was not checked against a real router.
- The tests run only against the simulator's iroffer-like bot. Other senders' passive handling is for M11, against self-hosted software only.
