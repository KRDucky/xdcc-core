# XDCC Core Architecture

**Status (2026-12-17):** implemented. Phase 0 design, revised after independent review (2026-10-31), ported to Go (2026-12-15), and built in M1 to M12: every package in the §3 layout exists, and the public API was approved by the owner at `acfc077` (`v0.1.0-rc.1`, M10). Where a section still shows a design sketch, the code and its doc comments are authoritative; sections changed by a milestone say so. Real-world evidence is Tier 1 only (E1, M11; `COMPATIBILITY.md` §1.1).

Ported from the Rust design on 2026-12-15 (docs/GO_PORT.md). The Rust version is in git history before that date.

**Platform scope:** Linux only. Windows and macOS support is out of scope.

## 1. Purpose and principles

XDCC Core is a reusable Go library (module `github.com/KRDucky/xdcc-core`, Go 1.27, `CGO_ENABLED=0`, GPL-3.0-or-later) that requests a pack from an XDCC bot, negotiates a DCC transfer, downloads the file safely, and resumes interrupted downloads. Curator imports it as an ordinary Go module.

1. **Never report false success.** Completion is proven locally.
2. **Untrusted input is parsed once at the edge,** into types that cannot represent invalid values. Go gives every type a zero value, so such types also refuse their zero value (GO_PORT.md §3, GD-2).
3. **Protocol logic is pure.** Parsers and state machines do no I/O, which makes them testable, fuzzable, and deterministic.
4. **Evidence over folklore.** Compatibility behaviour is data in a profile, each value traceable to `PROTOCOL_SPEC.md`.
5. **Host-agnostic.** The library works with its own IRC client or inside an application that owns its connection.
6. **Keep the partial.** Failure never destroys downloaded data, unless the caller explicitly asks.

**Non-goals for v0.1:** sending files (being a bot), DCC CHAT, search across bots, a CLI, and a GUI.

## 2. System view

```mermaid
flowchart TB
    Host[Host application]
    subgraph Core[xdcc-core]
      API[Public API: Client, Transfer, Events]
      Session[Session actor]
      Machine[State machines: pure]
      Proto[Protocol codecs: pure]
      Policy[Security policy: pure]
      Profile[Bot profiles: data]
      Task[Transfer goroutines]
      Store[Storage]
      Link[link.Link]
    end
    IRC[(IRC server)]
    Bot[(Bot DCC socket)]
    Disk[(Download directory)]

    Host --> API
    API --> Session
    Session --> Machine
    Session --> Proto
    Session --> Policy
    Session --> Profile
    Session --> Link
    Session --> Task
    Task --> Machine
    Task --> Store
    Link <--> IRC
    Task <--> Bot
    Store --> Disk
```

## 3. Module and package structure

### Evaluated options

| Candidate split | Verdict | Reason |
|---|---|---|
| Separate module for protocol parsing | No | Same release cadence, no independent users yet. A package already gives the isolation: a host that imports only `proto` links nothing else. |
| Separate module for IRC integration | No | `link.Link` is a small channel pair in package `link`. The built-in client is its own package, `link/ircclient`, so a host that owns its connection never imports it. |
| Separate module for DCC transfer | No | Tightly coupled to state machines and storage |
| Separate module for bot compatibility | No | Profiles are small data tables |
| Separate public API module | No | A facade over one module adds nothing |
| Test harness | **Yes**, as package `internal/sim` in this module | It needs the library's public API only, and `internal/` stops any other module importing it, which is what keeping it unpublished requires. A separate module would add a second `go.mod` to version for no gain. |
| Fuzz targets | **No separate tree** | Native `FuzzXxx` functions in `_test.go` files, run by `go test -fuzz`, with corpora in each package's `testdata/fuzz/`. They need no other toolchain. |

`internal/sim` was chosen over a top-level `sim/` (the name GO_PORT.md §1 uses): a top-level package would be importable by Curator and so become API under §8.1, which a test harness must not be.

### Recommended layout

One module. Making `proto` a nested module later keeps its import path, so it is non-breaking if a real consumer appears, though carving out a nested module needs care to avoid ambiguous imports.

```text
xdcc-core/
├── go.mod                module github.com/KRDucky/xdcc-core, go 1.27
├── *.go                  package xdcc: Client, Transfer, Event, TransferError, Config,
│                         and, unexported, the engine and DCC net layer (M6)
├── proto/                IRC lines, CTCP, DCC, XDCC commands, notices (M1, G0)
├── policy/               NetPolicy, filename sanitiser, limits (M2, G0)
├── link/                 link.Link channel pair, epochs (M6)
│   └── ircclient/        Built-in IRC client with TLS, SASL, STS (M10)
├── internal/
│   ├── machine/          Negotiation and transfer state machines (M3)
│   ├── store/            Partial files, sidecars, finalisation, recovery (M5)
│   ├── linkside/         The library side of a link.Link, out of hosts' reach (M6)
│   ├── rawline/          Raw outbound lines for this module's tests and tools (rc.2)
│   ├── sim/              Fake IRC server and scriptable bot (M4)
│   └── golden/           Golden-vector replay for tests (G0)
├── tools/
│   ├── interop/          M11 Tier 1 harness, package main, not part of the library
│   └── l3replay/         M9 L3 power-loss replay workload and checker, package main
├── <package>/testdata/   Golden vectors and fuzz corpora, never compiled into a binary
├── *_test.go             Integration tests in package xdcc_test, using internal/sim
└── docs/                 Includes docs/research/, reproducible evidence that is never built or shipped
```

There is no `profile/` package. Bot differences are simulator profiles in `internal/sim`; M12 found no Tier 1 evidence that the library needs per-bot profiles (`M12_REPORT.md`). The ACK width is a policy (`AckPolicy`, M9), not a profile.

**Changed in M6:** the engine (session actor, transfer tasks, retry, reconciler) and the DCC net layer (connect, reader, ACK writer) are unexported code in the root package, in `session.go`, `task.go`, `reconciler.go` and `dcc.go`, not packages `internal/engine` and `internal/dccnet`. The public types (`Transfer`, `Event`, `Status`, `TransferError`) are built and updated by the engine at every step; a separate package would have needed either exported setters on them, or a second copy of each type and a translation layer. Keeping both in one package keeps them unexported, so they are still not API under §8.1. The rules of §4 for those layers still apply, and are kept by file: `dcc.go` decides no policy, and the engine files parse no protocol. Passive listening (M8) is added the same way.

Go has no visibility level between one package and everyone, so anything outside `internal/` is importable by Curator and becomes API; the packages §8.1 calls internal live under `internal/`, and the toolchain refuses imports of them from other modules.

The CI check that forbids `unsafe`, `reflect` and cgo covers the whole tree, `internal/` and `tools/` included.

### Features

Go has no build features. The split that features gave is enforced by import rules instead.

| Former feature | Go equivalent |
|---|---|
| `runtime` | Packages `xdcc` (root, with the engine and DCC net layer), `internal/store`, `link`. A host that imports only pure packages never links them. |
| `irc-client` | Package `link/ircclient`. It is the only package that imports `crypto/tls`. |
| `hash-md5` | A configuration option, off by default. `crypto/md5` is in the standard library, so nothing is added to the module. |

**Import rules.** The pure packages are `proto`, `policy`, `profile`, and `internal/machine`. They have no I/O, start no goroutines, and read no clock.

| Pure packages must not | Why |
|---|---|
| Import a runtime package: `xdcc`, `link`, `link/ircclient`, `internal/store` | The layering of §4 |
| Directly import `os`, `io/fs`, `net` (but `net/netip` is allowed), `syscall`, `golang.org/x/sys/...`, `crypto/rand`, `math/rand`, `math/rand/v2`, `log`, `log/slog` | No I/O and no randomness (GO_PORT.md §3, Determinism) |
| Contain a `go` statement | No goroutines |
| Call `time.Now`, `time.Since`, `time.Until`, `time.Sleep`, `time.After`, `time.Tick`, `time.NewTimer`, `time.NewTicker`, or `time.AfterFunc` | Time is passed in. `time` itself is allowed, for `time.Duration`. |

**Proposal, to be added with M3:** a test in CI reads each pure package's direct imports with `go list -json`, and its source with `go/parser`, and fails on any row above. Transitive standard-library imports are not checked, since the standard library reaches `os` internally without doing I/O for the caller. Today's direct imports of `proto` and `policy` already satisfy these rules.

## 4. Module responsibilities

| Package | Owns | Must not |
|---|---|---|
| `proto` | Bytes to typed messages and back | Do I/O, read clocks, or allocate unboundedly |
| `policy` | Decisions on addresses, names, limits | Touch sockets or files |
| `internal/machine` | States, transitions, invariants. Takes events and returns actions. | Do I/O. Time is passed in. |
| `profile` | Compatibility values | Contain logic or weaken security |
| `internal/store` | All filesystem access, through a directory descriptor and `openat2` lookups beneath it (§5) | Interpret network input as paths |
| DCC net layer (`dcc.go` in `xdcc`) | Sockets, ACK framing, listener lifetime | Decide policy. It receives an approved address type. |
| Engine (`session.go`, `task.go`, `reconciler.go`, `client.go` in `xdcc`) | Goroutines, channels, timers, retry | Contain protocol parsing |
| `link` | IRC channel pair, epochs | Understand DCC |
| `link/ircclient` | The built-in IRC client (M10): TLS, SASL, registration, joins, STS, reconnect, flood control. A host of `link` like any other. | Understand DCC or XDCC, track channel state beyond its configured channels, or answer CTCP |

`policy.ApprovedAddr` has unexported fields, and only `NetPolicy.Check` builds a non-zero one. The engine's connect takes that type and refuses its zero value. So the type system requires a decision, though more weakly than a compile-time proof, because any package can write the zero value (GO_PORT.md GD-2). Connect still checks again immediately before dialling (SEC-2); both are in `attempt.connect` since M6. `policy.SafeName` works the same way for SEC-4. It lives in `policy`, not `store`, because sanitising needs no filesystem and later layers share it.

## 5. Dependencies

Versions are those in `go.mod` on 2026-12-15. The standard library comes first: a third-party module is added only when the standard library cannot do the job, and each addition needs review. No third-party IP prefix library is used: `policy.IPPrefix` is small and also handles IPv4-mapped rules (M2).

### Runtime

| Module or package | Version | Licence | Why |
|---|---|---|---|
| Standard library | Go 1.27 | BSD-3-Clause | Goroutines, channels, `context`, `time`, `net`, `os`, `sync`, `sync/atomic`, `iter`, `errors`, `log/slog` |
| `encoding/json` | standard library | BSD-3-Clause | Sidecar format |
| `hash/crc32` | standard library | BSD-3-Clause | Filename CRC32 check, sidecar `crc32` |
| `crypto/sha256` | standard library | BSD-3-Clause | Host-supplied SHA-256 |
| `crypto/md5` | standard library | BSD-3-Clause | Optional bot MD5 |
| `golang.org/x/text` | v0.44.0 | BSD-3-Clause | NFC tables for filenames, used by `policy` since M2. Unicode 17, see GO_PORT.md GD-1. |
| `golang.org/x/sys/unix` | chosen at M5 | BSD-3-Clause | **Proposal for M5, needs review.** `Openat2` with `RESOLVE_BENEATH \| RESOLVE_NO_SYMLINKS` for every lookup beneath the download directory, `Renameat2` with `RENAME_NOREPLACE`, `Linkat`, `Fdatasync`, `Flock`, and `Fstatat` with `AT_SYMLINK_NOFOLLOW`. These replace the capability-directory library of the earlier design. `openat2` needs Linux 5.6 or later; the minimum kernel, and what happens without it, is decided at M5. |

What each earlier runtime dependency became:

| Role | Go |
|---|---|
| Task runtime, timers, sockets, sync | Goroutines, channels, `time`, `net`, `sync` |
| Cancellation tokens | `context.Context` |
| Byte buffers | `[]byte` |
| Stream trait in the public API | `iter.Seq` |
| Error derivation | `errors`, with `XxxError{Kind}` types (GO_PORT.md §3) |
| Structured diagnostics | `log/slog` |
| Capability directories, `renameat2` | `golang.org/x/sys/unix`, above |
| Port-range binding, socket options | `net.ListenConfig` with a `Control` function |
| NFC for filenames | `golang.org/x/text/unicode/norm` |
| Sidecar serialisation | `encoding/json` |
| CRC32, SHA-256, MD5 | `hash/crc32`, `crypto/sha256`, `crypto/md5` |

### Built-in IRC client

| Package | Version | Licence | Why |
|---|---|---|---|
| `crypto/tls` | standard library | BSD-3-Clause | TLS to the IRC server (M10). Imported only by `link/ircclient`. |
| `crypto/x509` | standard library | BSD-3-Clause | OS trust store. On Linux, `x509.SystemCertPool` reads the system certificate files. |
| `crypto/sha256`, `crypto/hmac`, `crypto/pbkdf2`, `crypto/subtle` | standard library | BSD-3-Clause | Pinned public keys, and SASL SCRAM-SHA-256 (RFC 7677) |
| `crypto/rand`, `encoding/base64` | standard library | BSD-3-Clause | SCRAM nonce, SASL `AUTHENTICATE` payloads |
| `math/rand/v2` | standard library | BSD-3-Clause | Reconnect jitter, random fallback nicks |
| `golang.org/x/text/secure/precis` | v0.44.0 (already a dependency) | BSD-3-Clause | PRECIS preparation (RFC 8265) of SCRAM-SHA-256 usernames and passwords |

No third-party IRC library is used (see Rejected, below). The client was written against the IRCv3 specifications for capability negotiation, SASL 3.1 and STS, and checked against Ergo 2.19.1 in an env-gated test (`M10_REPORT.md`).

### Test only

| Module or package | Version | Why |
|---|---|---|
| `pgregory.net/rapid` | v1.3.0 (MPL-2.0) | Property tests |
| `testing.AllocsPerRun`, `runtime.ReadMemStats` | standard library | Allocation bounds, measured without `t.Parallel`. M1 uses them for the 16 KiB check. |
| `go test -fuzz` | standard library | Fuzzing |
| `t.TempDir` | standard library | Isolated directories |
| `testing/synctest` | standard library | **Proposal, needs review.** A fake clock inside a test bubble, for engine timer tests from M4. |

Linux file identity uses device and inode at M5 (`unix.Stat_t` fields `Dev` and `Ino`), for the publication probe and recovery rows in §7.10.

### Rejected

| Candidate | Reason |
|---|---|
| Third-party Go IRC libraries | Not evaluated one by one (unverified). `proto` already parses IRC from bytes, bounded and fuzzed (M1), and a second parser would be a second path to audit. Filenames must survive byte-exact for RESUME, including non-UTF-8. A Go `string` can hold any bytes, so this is no longer a type problem, but each library's line handling would still need auditing. A host using such a library can still integrate through `link.Link`, if it can supply raw line bytes. |
| Parser combinator libraries | Grammar is small. Plain slice code is easier to audit and bound. |
| Third-party DNS resolvers | SEC-3 forbids resolving offer addresses. `net.Resolver` is enough for the IRC server. |
| `golang.org/x/sync` | A buffered channel is the transfer semaphore, and `sync.WaitGroup` joins goroutines. Reconsider if the same error-group pattern recurs. |
| Concurrency model checkers | No custom lock-free code beyond single-word atomics with compare-and-swap. CI already runs `go test -race`. |
| Network fault-injection frameworks | Reconsider if `internal/sim` fault injection proves insufficient |
| `os.Root` alone | Standard library. It confines names beneath a directory, but it follows symbolic links that stay inside it, which SEC-5 forbids, and it has no no-replace rename for F2. Reconsider if it gains both. |

## 6. Ownership and concurrency

### Ownership

| Thing | Owner | Shared how |
|---|---|---|
| IRC socket | Host, or the built-in pump | Never shared with the library |
| Library end of the link | Session actor, exclusively | Not shared |
| Host end of the link | Host. The two halves can be used from different goroutines. | Not shared |
| Pending requests table | Session actor only | Not shared |
| DCC socket | One transfer task | Never shared. The ACK writer uses its write half; `net.Conn` allows concurrent `Read` and `Write`. |
| Partial file, sidecar, advisory lock | One storage worker goroutine | Never shared. Requests arrive as jobs. If publication is left unknown, the reconciliation record takes over the handles and lock. A recovery job holds the lock of a partial that has no transfer, only while it runs. |
| Publication gate | `TransferShared`, one `atomic.Uint32` | Changed only by compare-and-swap |
| Publication ledger | Storage worker writes, others read. The reconciler writes it after a handoff. | Atomic stage value |
| Reconciliation records | One reconciler per `Client` | Handed over by the worker or supervisor, never shared afterwards |
| Recovery job queue | One reconciler per `Client` | At most one queued job per partial |
| Transfer state | The transfer's state machine | Published as snapshots |
| Terminal outcome | `TransferShared`, written once | Pointer, read by handles and streams. Immutable after commit. |
| Config | Pointer | Immutable after `NewClient` copies it |

No mutex is held across a channel operation, a system call, or anything else that can wait. There is no shared mutable protocol state.

### Tasks

A task here is one goroutine with one job.

```mermaid
flowchart LR
    Client -- commands --> Session
    Pump[Host or built-in pump] -- link.Event --> Session
    Session -- OutboundItem --> Pump
    Session -- mailbox, non-blocking send --> T1[Transfer task]
    T1 -- line requests --> Session
    T1 -- commit once --> Cell[Outcome cell]
    T1 -- latest status --> Watch[Status cell]
    T1 -- publish, never waits --> Subs[Subscriber channels]
    T1 --> Acker[ACK writer]
    Cell --> Handle[Transfer handle]
    Watch --> Handle
    Cell --> Subs
    T1 -- jobs, bounded --> Worker[Storage worker goroutine]
    Worker -- validated position --> Acker
    Worker -- commit after claim --> Cell
    Super[Supervisor] -. resolves dead task or worker .-> Cell
    Worker -. publication unknown, hands off .-> Recon[Reconciler goroutine]
    Super -. publication unknown, hands off .-> Recon
    Recon -. probe job, commit only on a conclusive probe .-> Cell
    Recon -. recovery job, results only .-> Report[Recovery report]
```

- **Session actor:** one goroutine per IRC connection. Owns the library end of the link. Routes each line to a transfer, using nick and request state.
- **Transfer task:** one goroutine per transfer. Runs retries. Drives the state machine.
- **Storage worker:** one dedicated goroutine per transfer. It owns every file operation for that partial, and runs them one at a time. A blocking file system call occupies an OS thread while it lasts, and the runtime starts other threads for other goroutines, so a slow disk stalls only its own transfer. The transfer limit (at most 4,096, `policy.MaxConcurrentTransfers`) also bounds those threads, well below the runtime's initial limit of 10,000. See "Storage worker and publication".
- **Supervisor:** waits for the exit signals of the transfer task and the storage worker. It commits only what the gate and ledger establish, and it never infers an outcome from a goroutine having ended.
- **Reconciler:** at most one goroutine per `Client`, alive only while it has work. It runs two job types, one at a time, and the job type sets what is allowed, not the goroutine. See "Publication probe", "Reconciliation", and "Reconciler jobs".
- **ACK writer:** owns the socket's write half and reads a latest-value cell (below). It always sends the newest position, and it can never stall the read path. Frame writes complete fully: a write that times out is tried again, and only a broken write half stops the writer, without failing the attempt. This implements `PROTOCOL_SPEC.md` §10. The frame width, and whether one ACK of the request position goes out before any data, come from the transfer's `AckPolicy` (§8.8); the default is rule D9 with no initial ACK.
- **Back-pressure:** socket reads wait for space in the bounded job channel (capacity 8), so a slow disk throttles TCP naturally. Observers exert no back-pressure on anything.
- **Limits:** a buffered channel of capacity `MaxConcurrentTransfers` is the global transfer semaphore. A per-bot gate defaults to one.

**The session actor never waits on a transfer.** It delivers to each transfer's mailbox, a channel of capacity 64, with a non-blocking send: a `select` with the send and a `default` case. On a full mailbox, a notice is dropped and counted. An offer or ACCEPT that cannot be delivered fails that attempt with `MailboxOverflow`, class `Resumable`. Per-nick rate limits run first, so a full mailbox needs a flood or a stuck transfer, and it affects only that transfer. The mailbox belongs to the transfer, not the attempt, so the session stamps each item with the transfer's request generation, sent with the request, and whether the route was between requests. An attempt acts only on mail for its own request. Other mail, left by an earlier attempt or delivered in the retry wait, fails nothing: an active offer in it answered no live request and is remembered as stale, as an abandoned one is (§7.8), an ACCEPT in it shows the sender answers `RESUME`, and a link-down in it is past. An overflow raised before an attempt starts is cleared. A permanent close applies whatever request it came under.

**Routing.** Each inbound DCC message or notice goes to at most one transfer, chosen the same way every time. Several transfers can match one nick: the per-bot gate allows one transfer per requested bot, but a nick named in `WithAcceptNicks` can also be another transfer's bot, and routes follow nick changes. The session keeps, per route, a phase (awaiting an offer, offered, or idle), the order in which its current request was made, the wire name of the last offer it delivered, and the tail of a pending RESUME. A transfer tells the session, before it sends the line, that it is about to request a pack (awaiting, a new order, no RESUME pending) or send RESUME (the RESUME's tail), and between attempts that it expects nothing (idle). Requests and the lines that follow go through the same FIFO channel, so the session knows the expectation before any reply can arrive. Among the routes whose bot or accepted nicks match the sender:

| Message | Candidates | Ranking, best first |
|---|---|---|
| DCC SEND | All | A route whose last offer had the same wire name, so a retransmitted or changed re-offer reaches the transfer it belongs to; then awaiting, offered, idle; then a route whose requested bot is the sender over one that only accepts the sender; then the oldest request |
| DCC ACCEPT | Routes with a RESUME pending, whose tail kind parses it, and routes with an earlier RESUME it answers exactly | Tail matches the pending RESUME (the port for active DCC, the token for passive); then an exact answer (tail and position) to one of the route's last 4 earlier RESUMEs; then requested bot over accepted nick; then the oldest request. An exact answer to an earlier RESUME that is not the pending one is late (M12, §7.8): it is ignored and counted, and records on the transfer that the sender answers RESUME. With no match the best candidate with a RESUME pending still gets it, and its machine fails the attempt with `AcceptMismatch`, as with a single route. |
| Notice | All | Awaiting, offered, idle; then requested bot over accepted nick; then the oldest request |

A delivered offer moves its route to offered. With one candidate the rule reduces to the earlier behaviour, delivery by nick, except that an ACCEPT with no RESUME pending is ignored as unsolicited. XDCC offers carry no pack number, so two transfers waiting on one nick for different packs cannot be told apart by the offer alone. The rule makes the choice deterministic and keeps re-offers with the transfer they belong to; a host that needs certainty requests from such a nick one pack at a time.

**Panics.** In Go an unrecovered panic in any goroutine ends the whole process, the host included. So every goroutine the library starts that runs library or host code has a top-level deferred function that recovers a panic and reports it. The transfer task commits `Failed(Internal)` where an outcome is still allowed. The storage worker reports a panicking job and its exit (below). An attempt's DCC reader, ACK writer, dialer and passive acceptor wake the task, which fails the attempt with `Internal` (`RetryNever`), not as a stall. In the reconciler a panicking probe leaves its record dormant, holding its lock, and a panicking recovery job reports its partial at row 6 with the panic as the error; the goroutine goes on. The session goes down for good. Deferred calls run while a panic unwinds, so exit signals fire on panic as well as on return. Helper goroutines that only forward a value (timer callbacks, a context watcher) call nothing that can panic and have none. A fatal runtime error, such as running out of memory, cannot be recovered and is a process crash.

### Outcome, status, and events

Reporting has three separate surfaces, and **no transfer ever waits on a consumer**.

| Surface | Mechanism | Delivery | Can block the transfer |
|---|---|---|---|
| Terminal outcome | Write-once cell in `TransferShared`: a compare-and-swap claims the write, then a `done` channel is closed | Authoritative. Committed exactly once, retained. | Never |
| Status and progress | Latest-value cell: the value behind a mutex, and one notify channel of capacity 1 per watcher | Latest value | Never |
| Observational events | One bounded channel per subscriber, capacity 256, with a missed count | Best effort. A slow subscriber misses events and is told so. | Never |

**Latest-value cell.** An update reads, changes and stores the value under one lock, so concurrent writers (the transfer task, and whichever goroutine commits the outcome) never lose each other's changes, and once the state is terminal a later progress update keeps it. The writer stores the new value, then makes a non-blocking send of an empty struct on each watcher's notify channel. A full notify channel already holds a pending wake-up, so the send is skipped. Each watcher, after any update, either has a wake-up pending or will next read a value at least that new. Notifications coalesce, and the writer never waits. The ACK writer is the single watcher of its own cell.

**Outcome cell.** The commit claims the cell with `CompareAndSwap`, stores the outcome, and then closes `done`. Only the claimant closes it, so it is closed exactly once. `Wait` selects on `done` and its context.

| Rule | Behaviour |
|---|---|
| OE-1 Commit first | The transfer task commits the outcome to the cell before publishing `Finished`. `Wait` reads only the cell. |
| OE-2 Publishing never waits | Each subscriber gets a non-blocking send. A full channel drops that event and adds one to that subscriber's missed count. With no subscribers there is nothing to send. |
| OE-3 Overflow | A full channel drops the new event, not the oldest. Before the subscriber's next delivered item, or before `Finished`, the stream yields an `ItemLagged` item with `Missed`, and it stays subscribed. Go forces a change here: the earlier design overwrote the oldest entry of a shared ring, and a sender cannot remove the oldest element of a Go channel without racing its receiver. So a lagging subscriber now sees older events and misses newer ones. The current state is always available from `Status`. |
| OE-4 Terminal delivery | `Finished` is derived from the cell, not read from the channel. Each stream yields it exactly once, then ends, so a lagging subscriber can miss intermediate events but never the outcome. A transfer with no outcome yields no `Finished` (OE-14). |
| OE-5 No subscribers | Normal. Events are discarded. Progress, completion, cancellation, and cleanup are unaffected. |
| OE-6 Dropped subscribers | A subscriber leaves by breaking out of its `range` loop or cancelling the context it passed, and that unregisters it. One that only stops reading keeps its bounded channel, with drops counted, until the transfer's stream ends. Neither affects the transfer or other subscribers. |
| OE-7 Multiple subscribers | Each has its own channel and missed count. A slow one lags alone. `Events` can be called, and its result ranged over, any number of times. |
| OE-8 Late subscribers | The stream begins with an `ItemSnapshot` item holding `Status`. If already terminal, it yields `Snapshot`, then `Finished`, then ends. Earlier events are not replayed. |
| OE-9 Cancellation | `Cancel` is synchronous and idempotent. It attempts the gate compare-and-swap, then calls the transfer's `context.CancelFunc`, which may be called more than once and from several goroutines. It needs no channel capacity, and returns a `CancelDisposition`. |
| OE-10 Shutdown | `Shutdown` waits up to a deadline, never on subscribers, and commits only what the gate and ledger establish. A transfer that cannot be resolved is listed in `ShutdownReport`, with no outcome committed (see "Shutdown"). |
| OE-11 Dropped handles | A `*Transfer` the host stops using needs no action, and the transfer continues. Go has no destructor, so there is nothing to detach. |
| OE-12 Retention | The registry keeps the last 1,024 finished outcomes, then evicts the oldest (SEC-7). A held handle keeps its own pointer to the outcome, so it stays valid. After eviction `client.Transfer(id)` reports false. |
| OE-13 Decision points | `ResumeAsk` must not depend on a subscriber. The pending decision is visible in `Status`, and `DecisionTimeout` (default 300 s) ends the transfer with `ResumeDecisionTimeout`, partial kept. |
| OE-14 Unresolved transfers | An unknown publication is not an outcome, so nothing is committed and no `Finished` is produced. It is visible through `Unresolved()`, `Status`, and the `PublicationUnresolved` event (see "Reconciliation"). |

### IRC link contract

An earlier design had one link object whose send and receive both needed exclusive access, so a pending receive blocked sending, and what happened to a message when a wait was abandoned was undefined. It is replaced by a **pair of independent bounded channels**. Reading and writing cannot block each other by construction, and `Client` needs no type parameter.

```go
// Package link.

// Epoch identifies one IRC connection. The host increments it on each connection.
type Epoch uint64

type EventKind uint8

const (
	EventReady EventKind = iota
	EventLine
	EventNickChanged
	EventDown
)

func (k EventKind) String() string

// Event is one item from the host. Kind says which fields are set.
type Event struct {
	Kind        EventKind
	Epoch       Epoch
	OwnNick     []byte            // EventReady
	CaseMapping proto.CaseMapping // EventReady
	Line        InboundLine       // EventLine
	Nick        []byte            // EventNickChanged
	Reason      DownReason    // EventDown
}

type OutboundItem struct {
	Epoch Epoch
	Line  proto.OutboundLine
	Class LineClass
}

// Link is the library end. NewClient consumes it.
type Link struct {
	// Has unexported fields.
}

// Host is the host end.
type Host struct {
	Inbound  *InboundTx
	Outbound *OutboundRx
}

func New(config Config) (*Link, Host)

// Deliver waits for capacity, for ctx, or for the link to close.
// Safe for concurrent use.
func (tx *InboundTx) Deliver(ctx context.Context, ev Event) error

// TryDeliver never waits. It returns ErrFull or ErrClosed.
func (tx *InboundTx) TryDeliver(ev Event) error

// Close reports that the host will deliver nothing more. Idempotent.
func (tx *InboundTx) Close()

// C returns the outbound channel. The session closes it after its last item.
func (rx *OutboundRx) C() <-chan OutboundItem

// Close reports that the host will read nothing more. Idempotent.
func (rx *OutboundRx) Close()
```

| Topic | Contract |
|---|---|
| **Concurrency** | The directions are independent. A pending read never delays a write, and a full outbound queue never stops inbound draining. |
| **Ownership** | `Client` owns `link.Link`. The host owns `InboundTx` and `OutboundRx`, and can use them from separate goroutines. The built-in client is just another pump over the same pair. |
| **Line format** | Raw bytes with no CRLF. `InboundLine` refuses more than 8191 + 512 bytes. `proto.OutboundLine` already refuses CR, LF, and NUL. `NewInboundLine` copies its input, and `Deliver` and `TryDeliver` copy `OwnNick` and `Nick`, so the host may reuse its buffers once the call returns. |
| **Ordering** | FIFO within each direction. No ordering holds across directions. Lines are not reordered by class. |
| **Delivery** | At most once. Acceptance by a channel does not mean the server received the line. Lost lines surface as protocol timers, never as false state. |
| **Inbound back-pressure** | Capacity 256. `Deliver` waits for capacity. The session drains continuously, because it never waits on transfers or outbound capacity. |
| **Host that cannot wait** | `TryDeliver` returns `ErrFull`, and the line may be dropped. A dropped line is equivalent to a lost IRC message. |
| **Outbound back-pressure** | Capacity 64. The session holds a bounded queue. Its `select` has a send case on the outbound channel that is enabled only when a line is waiting: otherwise the case uses a nil channel, which never proceeds. |
| **Transfer line requests** | A transfer sends its line request to the session in a `select` with `ctx.Done()` and a `LineSendTimeout` timer (default 30 s). Timeout fails the attempt with `LinkStalled`, class `Resumable`. A request that waits for `EventReady` is held by the session, at most 1,024 of them, the size of the outbound queue that `EventReady` moves them to (SEC-7). At the bound, requests the transfer already abandoned are dropped first; if it is still full, the new request fails as a full queue does, and the attempt fails with `LinkStalled`. |
| **Best-effort lines** | `XDCC CANCEL` and `XDCC REMOVE` use a non-blocking send, and are dropped and counted if full. Cancellation never waits for the link. |
| **Closing** | The library never closes the inbound channel, since several host goroutines may send on it and a send on a closed Go channel panics. Closure is a separate `done` channel that `Deliver` also selects on. The outbound channel has one sender, the session, so the session closes it. |
| **Pacing** | Flood control belongs to the pump. The built-in client paces lines with a token bucket, its own control lines first, the library's in order, and drops a `ClassBestEffort` item that finds no token. An embedding host applies its own. |
| **Keepalive** | The pump answers PING. It is IRC transport, and the library does not depend on it. |

**Cancellation safety.** In Go, when a `select` chooses one case, the communications of the other cases do not happen (Go specification, "Select statements"). A send or receive that is a `select` case therefore either completes or has no effect. Every row relies on that.

| Operation | Guarantee |
|---|---|
| Receive from `OutboundRx.C()` | If another case wins, no item was consumed. |
| Session inbound read | Same guarantee |
| Session outbound send | If another case wins, the line was not sent and stays at the head of the session's queue. No line is lost or duplicated, so no separate reserve step is needed. Epoch filtering still applies when it is sent. |
| `Deliver` | If ctx ends or the link closes first, the event was not delivered, `Deliver` returns an error, and the caller still holds the event. This is stronger than before, where an abandoned delivery could drop the event unseen. Delivering it again is the host's choice, and a repeated line is filtered by epoch like any other. |
| Pump socket write | The host holds the item until the write finishes. A `Write` that returns an error may have written part of the line. That is a link failure, and the pump must report `EventDown`. |

**Epochs and disconnection.**

| Event | Behaviour |
|---|---|
| `EventReady` with a new epoch | The session records nick and casemapping. `EventReady` means registered and able to send. Channel membership is the pump's job, so a pump must join required channels first. |
| Item from an old epoch | The pump discards any `OutboundItem` whose epoch is not current, so a queued `XDCC SEND` cannot leak onto a later connection and double-request a pack. The session ignores stale inbound events. |
| `EventDown` | Attempts in `Negotiation` fail with `LinkLost`, class `Resumable`. Queued outbound lines are dropped. **Transfers in `Data` continue**, since DCC is a separate TCP connection. If a bot then closes the transfer, as iroffer can [I1], that appears as early EOF. |
| Retry after `EventDown` | Waits for the next `EventReady`, within the retry budget |
| `InboundTx.Close` | Treated as a permanent `EventDown`. New requests fail with `LinkClosed`. Active `Data` transfers finish. Go has no destructor, so a host that abandons `InboundTx` without closing it looks like a quiet link. |
| `OutboundRx.Close` | The session treats it as permanent `EventDown`. |
| `Client` shut down | The session closes the outbound channel after its queued items, so a `range` over `C()` ends after them. `Deliver` returns `ErrClosed`. |

### Built-in IRC client

Package `link/ircclient` (M10) is a host of the pair above for applications with no IRC connection of their own. `ircclient.New(cfg, host)` takes the `Host` of a `link.New` pair whose `Link` an `xdcc.Client` consumes, and `Client.Run(ctx)` connects and reconnects until ctx ends, the library shuts down, or a fatal error occurs. When Run returns it closes both host halves, which the library treats as a permanent `EventDown`.

| Concern | Behaviour |
|---|---|
| Connection | TLS by default: system roots or `TLSConfig.RootCAs`, `ServerName`, client certificates, or `PinnedKeys` (SHA-256 of the leaf's SubjectPublicKeyInfo) instead of chain verification. There is no switch that disables verification. Plaintext only with `Config.Plaintext`. |
| Registration | `CAP LS 302`, `PASS`, `NICK`, `USER`. On a plaintext connection with a server password, `PASS`, `NICK` and `USER` wait for the end of `CAP LS` (or a 421 or 451, or 10 s), so the password never crosses a connection the server asks to upgrade by STS. Capabilities are read for `sasl` and `sts` only; message tags are tolerated on every line and passed to the library unchanged. |
| SASL | PLAIN (TLS only), EXTERNAL, SCRAM-SHA-256, with 400-byte `AUTHENTICATE` chunks. SCRAM usernames and passwords are prepared with PRECIS (`UsernameCasePreserved`, `OpaqueString`); what PRECIS refuses fails `New`. SCRAM over plaintext is allowed, with a logged warning, since it exposes the password to an offline dictionary attack. A configured mechanism that is missing or fails is fatal: the client never registers without its account. |
| Nicks | `Nick`, then `AltNicks`, then `Nick_`, `Nick_2` and so on, on 432, 433, 436 and 437 during registration. If a nick was in use or unavailable, up to five random nicks follow (five bytes of `Nick` and four random characters); if those are refused too, the registration timeout ends the connection and it is retried with backoff. Only every nick refused as erroneous (432) is fatal. Once ready under another nick, the client sends `NICK` for `Nick` every 90 s, and at once on `RPL_MONOFFLINE` if the server offers `MONITOR`, until it has it. |
| Ready | `EventReady` with a new epoch, the nick and `CASEMAPPING` once 001, the end of the MOTD, and every configured join have been answered (joined, refused, or forwarded by 470), each wait bounded by `Timeouts.Join`. A later `CASEMAPPING` re-keys pending joins and rejoins. Lines are delivered from then on, except PING, which the client answers. |
| Liveness | After `PingInterval` of silence the client sends PING; with nothing within `PingTimeout` the connection is lost. |
| Rejoin | Configured channels are joined on every connection, and after a KICK if `RejoinOnKick`. |
| STS | An upgrade advertised on plaintext ends the connection at once, for TLS on the advertised port for the rest of the run. A duration from a TLS connection is stored in an `STSStore` (in memory by default, host-provided to persist) and rescheduled at close; while it lasts the host is reached only by TLS, on the stored port. `duration=0` deletes it. |
| Reconnect | Exponential backoff from `Backoff.Base` to `Max`, each delay drawn between half and all of it, reset only by a connection that stayed registered for `Max` (at most a minute). Refused certificates, passwords, bans, erroneous nicks and SASL are fatal instead. |
| Flood control | Token bucket, default 5 lines then one per 2 s, after registration. Order: QUIT, then the client's control lines, then library items in queue order; while both wait, a control line and a library item take turns. Only the latest PING is answered, and the client's own pending lines are bounded (drops counted in `ControlDropped`), so a PING flood neither grows memory nor starves the library. A best-effort item with no token is dropped and counted. |
| Shutdown | QUIT, then up to `Timeouts.Quit` for the server to close; `EventDown` with `DownHostRequest`. |

### Storage worker and publication

**Why a dedicated goroutine.** An earlier design assumed that aborting a task could stop publication, and primary documentation says otherwise. In Go nothing can stop another goroutine at all, so the conclusion is the same.

| Fact | Source |
|---|---|
| No goroutine can be stopped from outside. `runtime.Goexit` ends only the goroutine that calls it, and no other goroutine is affected. | [runtime.Goexit](https://pkg.go.dev/runtime#Goexit) |
| Cancellation is advisory. A `CancelFunc` "tells an operation to abandon its work" and "does not wait for the work to stop". A goroutine stops only when it observes `ctx.Done()` and returns. | [context.CancelFunc](https://pkg.go.dev/context#CancelFunc) |
| Threads blocked in system calls do not count against `GOMAXPROCS`, and their number is not limited by it | [runtime](https://pkg.go.dev/runtime) (Environment Variables) |
| A program that needs more than `SetMaxThreads` threads crashes. The initial limit is 10,000. A new thread is created when a goroutine is ready and every existing thread is blocked. | [runtime/debug.SetMaxThreads](https://pkg.go.dev/runtime/debug#SetMaxThreads) |
| Deadlines, and `Close` cancelling pending I/O, apply only to files that support deadlines, and ordinary files usually do not | [os.File.SetDeadline](https://pkg.go.dev/os#File.SetDeadline), [os.File.Close](https://pkg.go.dev/os#File.Close) |
| On Linux a regular file cannot join the poller and stays in blocking mode. Its `Close` returns without waiting, and the descriptor is closed only when calls in flight on it return. | Go 1.27 source, `os/file_unix.go` (`newFile`) and `internal/poll/fd_unix.go` (`FD.Close`). **Read in the source, not a documented guarantee.** |
| When `main` returns, the program exits without waiting for other goroutines. `os.Exit` runs no deferred calls. | [Go specification, Program execution](https://go.dev/ref/spec#Program_execution), [os.Exit](https://pkg.go.dev/os#Exit) |
| An unrecovered panic terminates the program | [Go specification, Handling panics](https://go.dev/ref/spec#Handling_panics) |
| Atomic operations behave as if sequentially consistent, and an observed atomic write synchronises before the read | [sync/atomic](https://pkg.go.dev/sync/atomic) |

So a goroutine having ended, or having been cancelled, tells you nothing about a filesystem operation. Its result can be learned only from whatever owns that operation.

**Design.** Each transfer has one storage worker, a goroutine started at `Preflight`. The transfer semaphore bounds how many exist. It uses `os` and `golang.org/x/sys/unix` directly, on descriptors it owns.

| Property | Behaviour |
|---|---|
| Jobs | `Inspect`, `Restart`, `Open`, `Chunk`, `Checkpoint(trigger)`, `Verify`, `Finalize`, `Release`, `Discard`, `Close`. Run strictly in order. Every file operation of a transfer is one of these, so the task never waits on the disk outside a job and keeps serving `Cancel` and the shutdown deadline: `Inspect` (the new-request recovery pass, then the partial's state) and `Restart` (the host's `DecideRestartFromZero`) are waited for that way, and `Open` is not waited for at all. The task submits it with the verdict and goes on to connect or send `RESUME`; every data job queues behind it, and its answer, which comes first, ends the attempt if the open failed or found the files changed since preflight. `Release` gives up the open partial with its exit checkpoint and keeps the worker, for an offer found stale. `Discard` with no partial open deletes the request's partial by name, under its lock, only if its sidecar records that transfer and is not `finalizing`: it never publishes. |
| State owned | File handles, advisory lock, sidecar, `V`, `W`, `D`, poison flag |
| Transfer task ends | The transfer task is the only sender on the job channel, and closes it in a deferred call, so it closes on return or panic. Closing cannot interrupt a running job. The worker finishes the queued jobs, since a closed channel still yields its buffered items, then runs `Checkpoint(Failure)`, releases the lock, and exits. |
| Client shutdown | There is no runtime to drop. `Shutdown` stops waiting at its deadline, and a worker still in a job keeps running while the process lives, listed in `StorageBusy`. |
| Panic in the worker | A panic in a job is recovered around that job: the job's caller gets an `Internal` error naming the panic, the worker releases its lock and sends the exit signal at once, and it answers every later job as closed, without an exit checkpoint, since nothing it holds is trusted after the panic. A panic outside a job is recovered by the top-level deferred function, which sends the exit signal. The supervisor then reads the ledger ("After the worker exits"). |
| Process exit | `main` returning, `os.Exit`, or a signal stops the worker at an arbitrary point. This is a process crash, and §7.9 and §7.10 recovery applies. |
| A second transfer on the partial | Refused while the lock is held, as `Held(Busy)` |

**The publication gate** is the single point that decides whether a transfer can still be cancelled. It is one `atomic.Uint32`, and `Closed { discard }` is two of its values.

| Gate value | Meaning |
|---|---|
| `Open` | Nothing is committed to publication. Cancellation is possible. |
| `Closed { discard }` | Publication can never happen for this transfer |
| `Claimed` | The worker owns the outcome. Cancellation is too late. |

Only two transitions exist, both atomic compare-and-swaps from `Open`.

- `Open → Closed`: by `Cancel`, shutdown, or any path committing a non-publication outcome.
- `Open → Claimed`: by the worker, as the **first action of the `Finalize` job**.

A queued `Finalize` that loses to `Cancel` does nothing. Claiming inside the job means a gate can never say `Claimed` for work that never started.

**The ledger** records how far publication went. The worker writes it, or the reconciler once a record has been handed over, and each stage is stored **before** its operation begins, or after it returns where stated.

| Stage | Stored | Knowledge |
|---|---|---|
| `Claimed` | At claim | Publication committed. Nothing changed on disk yet. |
| `IntentDurable` | After F1 returns | Recovery would publish |
| `PublishInFlight` | Before F2 starts | The file may or may not be published. **Only the worker or a probe can know.** If a probe returns `Different` and the conflict policy chooses a new name, the stage returns to `IntentDurable` for that name's F1. This is the ledger's only backward move. |
| `PublishUnknown` | After a probe returns `Indeterminate` and the record is handed over | F2 has ended, and its effect is not known |
| `Published` | After F2 returns success, or after a probe returns `Same` | The file is at its final name |
| `Cleaned` | After F5 returns | Nothing is left to do |

**Who may commit.** All commits go through one first-writer-wins operation, so INV-6 holds whichever path runs first.

| Gate | Situation | Committer | Outcome |
|---|---|---|---|
| `Open` | Pre-publication failure | Transfer task, after closing the gate | `Failed` |
| `Closed` | Cancelled | Transfer task, or the supervisor if the task is gone | `Cancelled`, or `Failed` for an earlier failure |
| `Claimed` | Normal | Storage worker, only | `Completed`, or `Failed` from F1 or a conclusive F2 result |
| `Claimed` | Worker died, ledger settles it | Supervisor, with no filesystem access | See "After the worker exits" |
| `Claimed` | Publication unknown, worker gone | Reconciler, only on a conclusive probe | See "Reconciliation" |

The task closes the gate, Open to Closed, before it commits a pre-publication failure, so a `Cancel` racing the commit cannot answer `Accepted` for a transfer that ends `Failed`: one that finds the gate closed that way answers `AlreadyFinished`, and one that closed it first makes the outcome `Cancelled`. A `Failed` carries its cause where one is known, a store, dial or line error, so `errors.Is` and `errors.As` reach it. The worker reports the claim the moment it makes it, and `Status` shows `Finalizing` from then on, the state in which `Cancel` answers `TooLate`.
| `Claimed` | Deadline passed, ledger at `Published` or later | Shutdown | `Completed`, with conservative fields |
| `Claimed` | Deadline passed, ledger below `Published` | **Nobody** | Listed as unresolved |

**Supervisor algorithm.**

1. Wait for the transfer task's exit signal. It returned normally, returned after cancellation, or panicked and recovered. The signal alone decides nothing.
2. If the outcome is committed, go to step 5.
3. Attempt `Open → Closed`. If the gate is `Closed`, commit `Failed(Internal)` when the task panicked, otherwise `Cancelled`.
4. If the gate is `Claimed`, commit nothing, and wait for the worker.
5. Wait for the worker's exit signal, sent by a deferred function so it also fires on panic. If it ended uncommitted, apply "After the worker exits".

**After the worker exits.** The ledger is read first, because it is evidence that does not depend on the filesystem still being readable.

| Ledger | What it proves | Action |
|---|---|---|
| `Claimed`, `IntentDurable` | F2 never started | Commit `Failed(Internal)`, with `IntentPersisted` for `IntentDurable`. No probe. |
| `PublishInFlight` | F2 may have acted. A panic means it is no longer running. | Hand the record to the reconciler for an immediate probe |
| `PublishUnknown` | The worker already handed the record over | Nothing |
| `Published`, `Cleaned` | The file reached its final name | Commit `Completed` with `Publication = NameUnconfirmed` and `CleanupPending = true`. No probe. |

### Publication probe

One classification, used by the worker, the reconciler, and startup recovery. It compares names against the file's identity, using no-follow lookups (`fstatat` with `AT_SYMLINK_NOFOLLOW`) relative to the open directory descriptor. Identity is the device and inode recorded at open. After a restart it is the sidecar's `file_id`.

**A failed inspection is never evidence about publication.** `ENOENT` is the only lookup error that means a name is absent. Every other error, such as `EIO`, `ESTALE`, `EACCES`, or a timeout, is a failed lookup. So is a platform that cannot return a stable identity.

| Lookup of `N` | Lookup of `P` | Result | Meaning |
|---|---|---|---|
| Same identity | Anything, including failed | `Same` | Publication confirmed |
| Absent | Same identity | `Absent` | Confirmed not published, under FA-1 and FA-2 |
| Different file | Same identity | `Different` | Something else owns `N`, and the file is still at `P` |
| Failed | Anything | `Indeterminate` | `N` could not be inspected |
| Absent or different file | Failed, absent, or another file | `Indeterminate` | The file is at neither name, so the probe cannot say what happened to it |

`Absent` and `Different` are one conclusive class, "not published at `N`", and differ only in the policy applied. They need `P` to be confirmed, because publication could have moved the file.

The probe rests on two filesystem assumptions, stated in §7.10 as FA-1 and FA-2.

### Reconciliation

An `Indeterminate` result is not retried in place, and it does not end the transfer. Nothing is committed, and responsibility passes as follows.

| Situation | Responsible | What keeps the state |
|---|---|---|
| Worker running, including a stuck F2 or a stuck probe of its own | Storage worker | Its handles and lock |
| Worker gone, publication unknown, `Client` running | The `Client`'s reconciler | Reconciliation record |
| `Client` shut down, or the process exited | Startup recovery in the next `Client` | The `finalizing` sidecar on disk. Nothing in memory. |

**The record** holds the partial handle, directory handle, advisory lock, identity, ledger, and transfer slot. These sit in `TransferShared`, so they survive a worker panic. Keeping them open matters. The lock makes any new request on this partial `Held(Busy)`, and the open handle stops the inode being reused, so identity stays meaningful.

| Bound | Rule |
|---|---|
| Goroutines | One reconciler per `Client`. It starts with the first job, and exits when no record is armed and no recovery job is queued. A second is never started, even if a job hangs. |
| Concurrency | One job at a time. Armed records go in turn, and before any recovery job, because a transfer is waiting on them. |
| Schedule | Records from the supervisor are probed at once. Others wait the first delay. Delays start at 5 s and double to a 5 min cap. |
| Budget | 8 attempts per record, about 10 minutes. The record then goes dormant, and keeps everything it holds. |
| Re-arming | `Client.ReconcileUnresolved()` is synchronous, idempotent, and does not wait for the work. It gives each dormant record one more attempt, and repeated calls before that attempt runs have no further effect. It also queues recovery jobs (see "Reconciler jobs"). |
| Records | Each keeps its transfer slot, so the transfer limit bounds them. Dormant records reduce capacity until they resolve or the `Client` restarts. |

A job that never returns stalls this goroutine, and the others wait for it. They stay unresolved, which is true. That is the price of a fixed goroutine count.

**A probe job only inspects and commits.** It never runs F2 to F5, never deletes, and never applies a conflict policy.

| Probe result | Commit | Then |
|---|---|---|
| `Same` | `Completed` with `Publication = NameUnconfirmed` and `CleanupPending = true` | Lock and slot released. Recovery does the cleanup. |
| `Absent` | `Failed(Storage)`, or `Failed(Internal)` after a worker panic, with `IntentPersisted` | Lock and slot released. Recovery row 1 may publish, under D18. |
| `Different` | `Failed(FinalExists)` | Lock and slot released. Recovery row 4 holds the partial. |
| `Indeterminate` | Nothing | Next attempt, or dormant |

**While publication is unknown.**

| Surface | Behaviour |
|---|---|
| `Wait(ctx)` | Stays pending. It resolves only if a worker or reconciler commits. Returning early because ctx ended changes nothing, so a host bounds it with a context deadline. |
| `Outcome()` | Reports false |
| `Unresolved()` | Returns the `UnresolvedTransfer`, with the owner, cause, and attempts so far |
| `Status` | `State` is `PublicationUnknown` |
| Events | `PublicationUnresolved` on entry and whenever the owner changes. No `Finished`. |
| Stream end | Open while the worker or reconciler owns the transfer. When the owner becomes `NextStartup`, the stream delivers that event and ends, with no `Finished`. |
| `Cancel()`, `CancelAndDiscard()` | `TooLate`. Nothing is deleted. |
| New request, or `Resume` for the partial | `Held(Busy)` while the record holds the lock |
| `RestartFromZero` resume decision | Refused for the same reason |
| Retry engine | Does not run, because only a terminal `Failed` can be retried |

A dormant record leaves `Wait` pending with nothing scheduled. So does an owner of `NextStartup`, and in that case nothing in this process can resolve it. Hosts use `Unresolved()` or the shutdown report to stop waiting.

### Reconciler jobs

The reconciler goroutine only executes work. **What a job may do comes from its type, never from the goroutine it runs on.** There are two types.

| | Probe job | Recovery job |
|---|---|---|
| Subject | A claimed transfer in this process with no outcome | A partial left at §7.10 row 6 or 7 by an earlier recovery, with no transfer in this process |
| Created by | Handoff, the schedule, or a re-arm | `ReconcileUnresolved()`, one per such partial. A partial with a record never gets one. |
| State owner | The record, owner `Reconciler` | No `ResolutionOwner`, since no transfer exists. The `finalizing` sidecar on disk is the state, and between jobs nothing is held in memory but the report. |
| Lock | Already held by the record. Released only by a conclusive commit, or at shutdown. | Taken without blocking (`flock` with `LOCK_NB`) when the job starts, and released when it ends. If it is busy, the job changes nothing, records the skip, and the partial stays eligible. |
| Transfer slot | Held by the record | None |
| Evidence | The publication probe | Lookups made in this job, after taking the lock. A result from an earlier job or pass is never reused. |
| May change | The ledger and the transfer's outcome | Only what §7.10 rows 1 to 3 direct, plus the held status and report |
| Never | Run F2 to F5, clean up, delete, write the sidecar, apply a conflict policy | Commit an outcome, touch a record, apply a conflict policy, discard a partial |
| Result visible in | `Wait`, `Outcome`, `Unresolved`, events | `RecoveryReport()` and `Partials()` |
| Retry bound | 8 attempts, then one per re-arm | None automatic: no schedule and no budget. At most one queued job per partial, however often the host calls. |
| At shutdown | One more attempt, then the record closes | Queued jobs are dropped, and a running job stops at its next stop check |

**A recovery job runs in this order.**

1. Try the lock.
2. Read the sidecar, look up `P` and `N`, and choose the §7.10 row.
3. For rows 4 to 7, update the held status and the report, and change no file.
4. For rows 1 to 3, do what the row directs. A stop check comes before F2, F3, F4, and F5, and during a digest check. After stop is set, no further step begins.
5. Release the lock. Any failed check, lookup, or step ends the job there, with no retry inside it.

Every point where a job can stop is a state recovery already handles, so a stopped job is equivalent to a crash at that step.

**`Indeterminate` authorises nothing, in either job type.** It never changes a file name, the partial, or the sidecar, at any step. In a probe job the record stays open. In a recovery job the partial is row 6. An earlier conclusive observation in the same job does not outlive it: if a repeated F2 ends `Indeterminate`, the job stops before F3, and no cleanup follows.

A long job delays others, without making anything false. A row 1 digest check of a large file holds this goroutine for its whole length, and queued jobs wait.

### Cancellation

A `context.Context` tree: the client's root context, then one child per transfer from `context.WithCancel`. The gate decides the outcome, and the context only stops work.

| When `Cancel()` runs | Gate result | `CancelDisposition` | Outcome |
|---|---|---|---|
| Any time before `Finalize` starts, including during `Verifying` | `Closed` | `Accepted` | `Cancelled`, partial kept. A running storage job finishes first, and cannot be interrupted. |
| `Finalize` queued, not started | `Closed` | `Accepted` | `Cancelled`. The job sees the closed gate and does nothing. |
| After claim, before F2 | `Claimed` | `TooLate` | Publication continues. `Completed`, or `Failed` from F1 or a conclusive F2 result. |
| During F2 | `Claimed` | `TooLate` | As above. The operation cannot be recalled. |
| After F2 | `Claimed` | `TooLate` | `Completed` |
| Publication unknown | `Claimed` | `TooLate` | None yet. See "Reconciliation". |
| After the outcome is committed | n/a | `AlreadyFinished` | Unchanged |

| Trigger | Behaviour |
|---|---|
| `Cancel()` accepted | Stop reading. Run `Checkpoint(Cancel)`. Send best-effort `XDCC CANCEL`, or `XDCC REMOVE` when queued. Keep the partial. Commit `Cancelled`. |
| `CancelAndDiscard()` accepted | As above, then a `Discard` job deletes partial and sidecar. It runs only after the gate is `Closed`, so it can never race publication, and it only deletes files this transfer created. It is never applied after `TooLate`. Between attempts, in the retry wait, no worker holds the partial's lock, so nothing is deleted and an existing partial is reported as `PartialDiscardPending`. |
| `Shutdown(ctx, ShutdownGraceful)` | See below |
| Process death | Sidecars and partial files allow a later resume (§7.9, §7.10) |

Every `select` in the transfer task can be left by any of its cases, by the rule in "IRC link contract", and every blocking point includes `ctx.Done()`. A socket `Read` does not observe a context, so the transfer task registers `context.AfterFunc(ctx, ...)` to set a past read deadline on the DCC connection, which makes a pending `Read` return. A chunk handed to the worker is recorded in the §7.6 counters, or fails the transfer.

### Shutdown

1. Stop new requests.
2. For each transfer, attempt the same gate change as `Cancel()`.
3. Wait for transfers to resolve, until the deadline: the earlier of ctx's deadline and `ShutdownDeadline` (default 30 s). Subscribers are never waited on.
4. Set the reconciler's stop flag for recovery jobs. Queued ones are dropped, and no new one is accepted. Before the deadline, the reconciler gives every record, dormant ones included, one more attempt, within the time left.
5. At the deadline, stop waiting for the remaining transfer tasks. They cannot be aborted, but their contexts were cancelled in step 2, and every blocking point in a transfer task watches its context, so they return without waiting on storage. The supervisor commits `Cancelled` for closed gates, whether or not the task is still running, and a task the deadline stops with its gate closed commits `Cancelled` itself, so a closed gate never ends as an unresolved entry. A worker still running a job keeps running, and is listed in `StorageBusy`.
6. Stop the reconciler. It starts no further job. A worker still running can hand off a record after the reconciler's last receive, so the `Client` counts storage workers from `Begin` until they exit, and keeps receiving handed-off records, closing each at once, until none is left; a worker hands off before it exits, so the last one's record is received. No worker begins after that. Every record still open is closed, which releases its handles, lock, and slot, and its owner becomes `NextStartup`. A probe still running is abandoned, but it keeps its own record, so no record is used by two goroutines: when the probe returns, a conclusive result is committed, as a worker's would be after `Shutdown`, and otherwise the record is closed then. A recovery job still running is listed in `RecoveryBusy`. It keeps its partial's lock until it reaches its next stop check, and takes no further step. Its result is not reported, and the next recovery establishes the state from the disk.
7. For each claimed transfer with no outcome, read the ledger.

| Ledger at deadline | Action | Why |
|---|---|---|
| `Published` or `Cleaned` | Commit `Completed`, with `Publication = NameUnconfirmed` and `CleanupPending = true` | Publication is known. Fields may understate, and the worker's later commit is ignored. |
| `Claimed`, `IntentDurable`, `PublishInFlight` | Commit nothing, and add to `Unresolved`, owner `Worker` | The true result is unknown, and any terminal value could be false |
| `PublishInFlight` or `PublishUnknown`, with the worker gone | Commit nothing, and add to `Unresolved`, owner `NextStartup` | As above, and a failed inspection is not evidence |

**Goroutines after `Shutdown` returns.** Go has no runtime to drop, and nothing joins goroutines at exit. `Shutdown` returns at the deadline even if a storage worker, a probe, or a recovery job is still inside a system call. Those goroutines leak until the call returns, and they are the ones listed in the report. The host may exit at any time afterwards, which counts as a process crash for storage. `Shutdown` may be called once; later calls, and other methods that start work, return `ErrClientClosed`. Go has no way to consume the `Client` value, so this is checked at run time.

```go
type ShutdownReport struct {
	Finished     int
	Unresolved   []UnresolvedTransfer // no outcome committed
	StorageBusy  []TransferID         // Cancelled, but a job is still running
	RecoveryBusy []PartialID          // a recovery job has not reached a stop check
}

type UnresolvedTransfer struct {
	ID        TransferID
	Stage     PublicationStage
	FinalName policy.SafeName
	Owner     ResolutionOwner
	Cause     UnresolvedCause
	Attempts  uint32
}

type ResolutionOwner uint8

const (
	OwnerWorker ResolutionOwner = iota
	OwnerReconciler
	OwnerNextStartup
)

func (o ResolutionOwner) String() string

type UnresolvedCause uint8

const (
	CauseOperationRunning    UnresolvedCause = iota // the worker has not returned from F1 or F2
	CauseLookupFailed                               // a name could not be inspected
	CauseIdentityUnavailable                        // the filesystem gives no stable identity
	CauseFileAtNeitherName                          // the file is at neither name
)

func (c UnresolvedCause) String() string
```

**Unresolved is a report, not a terminal state.** For a running worker, no probe runs, since the answer could change a moment later, and a probe of the same directory can hang the same way.

| What happens next | Result |
|---|---|
| The worker finishes while the process lives | It commits normally, even after `Shutdown` returned, if its result is conclusive. Held handles see it. Exactly once holds. |
| The worker's probe is `Indeterminate` after `Shutdown` | No reconciler remains. The record it hands off is closed at once (step 6), and the owner becomes `NextStartup`, which no later write changes back. Nothing is committed. |
| The process exits first | No outcome in this process. Startup recovery establishes the state from the disk. |
| The operation never returns | `Wait` stays pending, and `Outcome()` reports false. Nothing in user space can resolve a stuck kernel operation. Hosts bound the wait with a context deadline, which is safe because leaving `Wait` changes nothing. Streams stay open. |
| The operation returned, and publication could not be established | `Wait` stays pending, and `Outcome()` reports false, as in "Reconciliation". Streams end when the owner becomes `NextStartup`. |

So `Wait` can stay pending in two cases: a storage operation that never returns, and a publication that nothing has yet been able to establish, including after the operation returned an error. Exiting with unresolved transfers is safe, and it counts as a process crash for storage.

### Error propagation

```mermaid
flowchart TB
    Parse[Parse error] -- counted and logged, no state change --> Session
    Policy[Policy refusal] --> Reject[Offer rejected, event emitted]
    Io[OS error: os.PathError, syscall.Errno] --> Class[Classified]
    Class --> TE[TransferError]
    TE --> Retry{RetryClass}
    Retry -- Resumable --> Backoff[Backoff and retry]
    Retry -- Never --> Failed[Terminal Failed]
    SE[link.Event EventDown] -- negotiating attempts fail --> TE
```

Rules:

1. A parse failure never affects a transfer or a session.
2. No panics on any input (GO_PORT.md §3). Fuzz targets fail on a panic. Every goroutine the library starts recovers at its top, as in "Tasks", because an unrecovered panic would end the host's process.
3. Each error type has a `Kind` field, read with `errors.As`, so hosts need not match strings. `proto`'s error types are values, and `errors.Is(err, proto.XxxError{Kind: k})` matches a kind.
4. OS errors are wrapped with context, operation and role, and stay reachable through `Unwrap`, so `errors.Is(err, syscall.ENOSPC)` works.

## 7. State machines

Implemented as a state value plus a pure function:

```go
func Step(s State, in Input, now time.Duration, p *Params) (State, []Action)
```

`State` is a struct whose `Kind` is a `uint8` enum, with per-state fields, as `proto.DCCMessage` is. `now` is monotonic time since an origin the engine chooses, the same convention as `policy.OfferRateLimiter.Check`. The machine reads no clock. `Params` holds the configuration and profile, and `Step` does not modify it. It is not named `ctx`, so it is not mistaken for a `context.Context`. `Input` covers parsed IRC events, socket and disk results, timers, and cancel. `Action` covers send a line, connect, listen, open a partial, set a timer, emit an event. The engine executes actions. Property tests (`rapid`) can run the machine with no sockets at all.

### 7.1 Overview

Two machines are chained. `Negotiation` runs on the IRC side until a socket is ready. `Data` runs after that. A retry returns from `Data` to `Negotiation` with a new attempt number.

### 7.2 Negotiation machine

```mermaid
stateDiagram-v2
    [*] --> Preflight
    Preflight --> Requesting: checks pass
    Preflight --> Failed: policy or storage refusal
    Requesting --> AwaitingOffer: XDCC SEND sent
    AwaitingOffer --> Queued: queue notice hint
    Queued --> AwaitingOffer: slot hint
    AwaitingOffer --> OfferReceived: matching offer
    Queued --> OfferReceived: matching offer
    OfferReceived --> ResumeRequested: P greater than 0
    OfferReceived --> Connecting: active, P is 0
    OfferReceived --> Listening: passive, P is 0
    ResumeRequested --> Connecting: ACCEPT, active
    ResumeRequested --> Listening: ACCEPT, passive
    OfferReceived --> [*]: complete partial and overlap 0, enters Data at Verifying
    Connecting --> [*]: socket ready, enters Data
    Listening --> [*]: socket ready, enters Data
    AwaitingOffer --> Failed: timer or denial
    Queued --> Failed: limit or removal
    OfferReceived --> Failed: policy refusal
    ResumeRequested --> Failed: ACCEPT mismatch, refusal or timer
    Connecting --> Failed: connect error or timer
    Listening --> Failed: timer
    AwaitingOffer --> Cancelled: cancel
    Queued --> Cancelled: cancel
    OfferReceived --> Cancelled: cancel
    ResumeRequested --> Cancelled: cancel
    Connecting --> Cancelled: cancel
    Listening --> Cancelled: cancel
```

`P` is defined in §7.6. A complete partial with overlap disabled skips the network and sends best-effort `XDCC CANCEL`. A `link.Event` of kind `EventDown` fails any non-terminal negotiation state with `LinkLost`.

| State | Valid inputs | Invalid inputs, ignored and counted |
|---|---|---|
| `AwaitingOffer` | Matching offer, notices, timer, cancel, link lost | ACCEPT, offer from another nick |
| `Queued` | As above | ACCEPT |
| `OfferReceived` | Internal policy result | Identical offers are dropped. A different offer fails the attempt with `OfferChanged` at once. |
| `ResumeRequested` | ACCEPT, identical re-offer, notices, timer, cancel | Mismatched ACCEPT is terminal for this attempt. New offer with different size fails the attempt. A refusal notice (denied, locked, invalid pack, queue full, removed from the queue) fails the attempt at once with the failure, retry class and `XDCC CANCEL` it gives while the offer is awaited (F15, owner decision 2026-12-17). An identical re-offer and any other notice but a close notice, including queue and "already requested" notices, extend the accept timer (§7.7) and change nothing else. |
| `Connecting`, `Listening` | Socket result, timer, cancel | Offers |

An identical duplicate offer is a no-op in every state, since iroffer can retransmit [I1]. A duplicate that differs in any field (size, address, port, name, or passive token) fails the attempt with `OfferChanged`, because resume state would otherwise be ambiguous. Offers in `Connecting`, `Listening`, and Data states are ignored and counted.

### 7.3 Data machine

```mermaid
stateDiagram-v2
    [*] --> VerifyingOverlap: Vt greater than 0
    [*] --> Receiving: Vt is 0, A below size
    [*] --> Draining: size is 0
    [*] --> Verifying: complete partial, overlap 0
    VerifyingOverlap --> Receiving: V reaches Vt, A below size
    VerifyingOverlap --> Draining: V reaches Vt, A equals size
    VerifyingOverlap --> Failed: bytes differ
    VerifyingOverlap --> Failed: EOF early, stall
    Receiving --> Draining: A reaches size
    Receiving --> Failed: EOF early, overrun, stall, disk error
    Draining --> Verifying: peer closed or grace timer
    Draining --> Failed: extra data
    Verifying --> Finalizing: all checks pass
    Verifying --> Failed: size or hash mismatch
    Receiving --> Verifying: no size, clean EOF
    Verifying --> EndedUnverified: no size, partial synced
    Finalizing --> Completed: durable rename
    Finalizing --> Failed: F1 failure, or publication confirmed not to have happened
    Receiving --> Cancelled: cancel
    VerifyingOverlap --> Cancelled: cancel
    Draining --> Cancelled: cancel
    Verifying --> Cancelled: cancel
    Completed --> [*]
    EndedUnverified --> [*]
    Failed --> [*]
    Cancelled --> [*]
```

| Transition | Forbidden because |
|---|---|
| Anything → `Completed`, except from `Finalizing` | Only one path proves success |
| `Receiving` → `Verifying` directly | Must pass through `Draining` to detect overrun. One exception: an offer without a size (§7.4) has no end to drain to, so its clean EOF goes straight to `Verifying`, and from there only to `EndedUnverified`. |
| `Verifying` → `Completed` or `Finalizing` for an offer without a size | No size, no proof of the whole file (§7.5 check 1) |
| `VerifyingOverlap` → `Failed` after writing | Overlap never writes, so a mismatch leaves the partial untouched |
| `Finalizing` → `Failed` after publication | The file is published. Later failures are reported on `Completed` (§7.10). |
| `Finalizing` → `Cancelled` | `Finalizing` begins at the gate claim, after which cancellation is too late |
| `Finalizing` → any terminal state on `Indeterminate` | A failed inspection establishes nothing. The transfer stays non-terminal, shown as `PublicationUnknown` (§6). |
| `Failed` or `Cancelled` → any | Terminal. A retry is a new attempt, not a state revival. |
| `Queued` → `Receiving` | Every connection requires an approved offer |
| Any state on a notice → `Completed` | Notices are untrusted |
| Any state on EOF alone → `Completed` | EOF proves nothing |

### 7.4 Terminal states

| State | Meaning | Partial |
|---|---|---|
| `Completed`, with `Integrity` and `Publication` | File is at its final name, with structural checks passed | Removed, the sidecar too, unless cleanup is pending |
| `Failed`, with `Kind` and `Retry` | Attempts exhausted, or non-retryable | Kept |
| `Cancelled` | The gate closed before claim, so nothing was published | Kept, or discarded on request |

| `EndedUnverified`, with `Unverified{Path, Bytes}` | An offer without a size ended with a clean EOF. Only with `AllowUnknownSize`. | Kept at its partial name, synced, with its sidecar |

`EndedUnverified` (M9) is deliberately not `Completed`, and its `Err` is `ErrEndedUnverified`. Without a size the library cannot tell a whole file from one whose sender closed early, so it never publishes one: the bytes stay at `<name>.xdccpart`, which `Unverified.Path` names, and the host decides what they are. By default every offer without a size is refused by policy before any connection.

With `AllowUnknownSize`, the machine takes `Z` as a limit, `MaxFileSize` or else the policy default of 64 GiB: more is `Overrun`, as for a sized offer. Only a clean EOF (FIN) ends the transfer, and only after at least one byte of this attempt and the whole resume overlap; a reset or read error is `EarlyEOF` and resumes as usual, and so does a stall. Linux reports a received RST to whichever call meets it first, so when an ACK write meets it the next read returns a plain EOF; the engine therefore sends the final ACK and waits for it before taking an EOF as clean, and an ACK write that met `ECONNRESET` or `EPIPE` makes the EOF a reset (found by `TestUnknownSize/reset_resumes`, which failed 32 of 60 runs without it). A sender that closes without reading our ACKs therefore looks reset. Before ending, the partial is synced and checked as for a completed file, except checks 1, 2 and 10: its length must equal `A`, and an expected SHA-256 must match. The sidecar records `size: 0` and `unsized: true`, so a later request resumes it with `RESUME` like any partial, and an offer of the same name with a size is a different file (`Held(IdentityMismatch)`). An expected size on the request refuses an offer without one (`SizeChanged`). An `EndedUnverified` partial is not removed by the library.

The known limit: a sender that closes cleanly before the end produces an `EndedUnverified` with fewer bytes, indistinguishable from the whole file. The test `TestUnknownSize` covers it.

`PublicationUnknown` is not a terminal state and has no entry here (§6).

Throughout this document, `Failed(Kind)` is shorthand for a `TerminalState` of kind `TerminalFailed` whose `*TransferError` has that `Kind`, and `Held(Reason)` for a partial whose held status has that reason.

### 7.5 How a false "complete" is prevented

`Completed` requires **all** of the following, evaluated locally in this order. Symbols are defined in §7.6.

1. `Z` (the offered size) is known, and fixed on entry to `Data`.
2. `P + V + W == Z`, so the whole range is accounted for.
3. `V == Vt`, so the overlap was verified in full.
4. `R == V + W`, so no received byte is unaccounted for.
5. Nothing beyond `Z` was accepted. Excess bytes were read into a bounded buffer, discarded, and failed the transfer.
6. Every write was checked, and short writes were looped.
7. `partial.Sync()` (fsync) returned success (F0 in §7.10).
8. `fstat(partial).len == Z` on the open handle.
9. Any requested digest matches. A host-required digest that cannot be computed is a failure.
10. No-replace publication succeeded, or a probe returned `Same` (F2 in §7.10).

Directory sync is not a precondition. Its result is reported as `Publication`, because once the name is visible, failing the transfer would be false, and a retry would hit `FinalExists`.

For the same reason, `Cancelled` is committed only after the gate closed, and `Failed` is committed only when the file is known not to be published.

These signals never contribute: bot notices, `Transfer Completed` text, EOF, ACK counts, and elapsed time.

**What `Completed` means.** There are three distinct levels, and they must not be blurred.

| Level | Guarantee | Applies to |
|---|---|---|
| **Structural completion** | The published file has exactly `Z` bytes, every byte was received in order on this protocol's accounting, nothing was overwritten, and no partial was published. | Every `Completed` |
| **Content integrity against a trusted digest** | The file's bytes match a SHA-256 that the host obtained from a source it trusts. | Only `IntegritySHA256HostSupplied` |
| **Corruption check from an untrusted source** | Bot MD5 or a CRC32 in the filename matched. This detects accidental corruption, and a malicious sender can supply a matching value. | `IntegrityMD5BotSupplied`, `IntegrityCRC32Filename` |

**Undetectable under `SizeOnly`.** Without a digest, these end as `Completed` with `Integrity = SizeOnly`, by design and without any error:

- Same-length corruption anywhere in the data.
- Same-length substitution of the file by the sender or a network attacker.
- Changed content outside the resume overlap.

No test may require otherwise. See `DEVELOPMENT_PLAN.md` §4.

**Hash on resume.** Hashing covers the whole file during `Verifying`, reading from disk. An incremental hash state is not relied on, since a resumed transfer has no state for the earlier bytes. For large files this is a meaningful cost, and only runs when a hash exists.

**Sequence at the end.**

1. `A` reaches `Z`, through a write or through overlap verification.
2. Final ACK is sent. It reports receipt, and it does not assert durability. The bot waits on it, and its timer should not run through a slow `fsync`.
3. Read until EOF or grace timer. Any further byte fails with `Overrun`.
4. `Verifying`, then `Finalizing`.

If the machine dies between steps, §7.9 and §7.10 define recovery.

### 7.6 Transfer accounting and invariants

The earlier single `received` and `written` counters could not describe overlap, since overlap bytes are received but never written. These symbols replace them. `research/accounting_check.py` runs the equations.

| Symbol | Name | Scope | Meaning |
|---|---|---|---|
| `Z` | `size` | Transfer | Offered size |
| `L` | `file_len` | Attempt start | Length of the partial on disk |
| `D` | `durable_pos` | Persistent | Position covered by the last completed checkpoint |
| `O` | `overlap_limit` | Config | Maximum overlap, default 64 KiB |
| `E` | `trusted_len` | Attempt | Existing bytes treated as valid. `E = min(L, D)`. |
| `Vt` | `overlap_target` | Attempt | `Vt = min(O, E)` |
| `P` | `request_pos` | Attempt | Where the sender starts. `P = E - Vt`. |
| `R` | `rx_bytes` | Attempt | Bytes read from the socket and accepted this attempt |
| `V` | `overlap_verified` | Attempt | Existing bytes confirmed by comparison, `0 <= V <= Vt` |
| `W` | `new_written` | Attempt | Bytes newly written to the file this attempt |
| `A` | `validated_pos` | Attempt | Absolute position validated locally. `A = P + V + W`. |

All are `uint64` in Go. The equations below never subtract a larger value from a smaller one, so none can wrap.

**Equations.** These hold whenever no chunk is mid-processing.

| ID | Equation | Meaning |
|---|---|---|
| AC-1 | `R == V + W` | Every byte was verified or written |
| AC-2 | `W > 0` implies `V == Vt` | Nothing is written before the overlap passes |
| AC-3 | `P + R <= Z` | Overrun is refused before any accounting |
| AC-4 | `A == P + R` | Position follows the stream |
| AC-5 | `L_now == E + W` once `W > 0` | New data follows the trusted prefix directly |
| AC-6 | `D <= Z`, and `D` never decreases | Checkpoints only move forward |
| AC-7 | `D` changes only through checkpoint rule CE in §7.9, to a value `T > D` or, at finalisation, `T == Z` | Periodic, cancel, and failure callers share one rule |
| AC-8 | While `V < Vt`, `A < E == D`, so no position may be recorded | Overlap can never move `D` |

**Processing a chunk.** A chunk can straddle the overlap boundary, so it is split: the first `Vt - V` bytes are compared with the file at `P + V`, and the rest are written at `E + W`. A compare failure stops processing, leaving `V` unchanged.

**The untrusted tail.** Bytes beyond `E` are not discarded at startup. The file is truncated to `E` immediately before the first new write of an attempt. If negotiation fails or the overlap mismatches, the partial stays byte-identical. mIRC adopted the same timing in v6.11 [V2].

**ACK eligibility.**

| ID | Rule |
|---|---|
| AK-1 | The ACK value is always `A` |
| AK-2 | Eligible only when `A > P`, so never before the first byte of the attempt is verified or written |
| AK-3 | Values strictly increase within an attempt |
| AK-4 | Bytes that fail comparison never contribute to an ACK |
| AK-5 | ACKs depend on `A`, not `D`. They report receipt and promise no durability. |
| AK-6 | Width follows `AckPolicy`. The value is unaffected. |

**Progress.** Public `Progress.Position` is `max(E, A)`, which never moves backwards during overlap, and the bytes-per-second figure counts `W` only. Re-downloaded overlap is not new progress.

**Completion.** See §7.5. In these symbols, `A == Z`, `V == Vt`, and `R == V + W`, with `L_now == Z` by `fstat`.

**Retries.** Each attempt recomputes `E`, `Vt`, and `P` from `L` and `D`, and resets `R`, `V`, and `W`. `D` persists. The retry budget's progress check uses `W`, so a sender that repeatedly delivers only the overlap makes no progress.

**Overlap mismatch.** Terminal `ResumeMismatch`, class `Never`, with `W == 0`, no ACK for the differing chunk, no truncation, and `D` unchanged.

**Edge cases.** Rows come from `research/accounting_check.py`, with `O = 64`.

| Case | `Z` | `L` | `D` | `P` | `Vt` | `W` | RESUME | Notes |
|---|---|---|---|---|---|---|---|---|
| Fresh | 1000 | 0 | 0 | 0 | 0 | 1000 | No | |
| Normal resume | 1000 | 400 | 400 | 336 | 64 | 600 | Yes | |
| Untrusted tail | 1000 | 500 | 400 | 336 | 64 | 600 | Yes | 100 tail bytes cut at first write |
| Partial smaller than overlap | 1000 | 40 | 40 | 0 | 40 | 960 | No | Fresh connection, verifying 40 bytes |
| Partial equal to overlap | 1000 | 64 | 64 | 0 | 64 | 936 | No | |
| Complete partial, overlap on | 1000 | 1000 | 1000 | 936 | 64 | 0 | Yes | `W = 0`, completes on `V` alone |
| Complete partial, overlap off | 1000 | 1000 | 1000 | 1000 | 0 | 0 | No | No network, best-effort `XDCC CANCEL` |
| Overlap off | 1000 | 400 | 400 | 400 | 0 | 600 | Yes | |
| Zero-length file | 0 | 0 | 0 | 0 | 0 | 0 | No | No ACK, drain, publish empty file |

`L > Z`, or `L < D`, never reaches negotiation (§7.9).

### 7.6.1 Invariants

| ID | Invariant |
|---|---|
| INV-1 | `R`, `V`, `W`, and `A` are monotonic within an attempt |
| INV-2 | AC-1 to AC-8 hold whenever no chunk is mid-processing |
| INV-3 | ACK value `<= A <= Z` |
| INV-4 | No ACK while `A == P` |
| INV-5 | `Completed` is reachable only through §7.5 |
| INV-6 | The terminal outcome is committed exactly once, before `Finished` is published |
| INV-7 | At most one socket per transfer per attempt |
| INV-8 | A partial is opened by at most one transfer |
| INV-9 | The sidecar's `durable_offset` never exceeds the partial's synced length |
| INV-10 | `E <= D` in every attempt |
| INV-11 | `Z`, `wire_name`, port, and token are immutable within an attempt |
| INV-12 | Terminal states have no outgoing transitions |
| INV-13 | No transfer task waits on an observer |
| INV-14 | A final name appears only after F0, the gate claim, and F1 in §7.10 |
| INV-15 | The gate leaves `Open` at most once, and never changes afterwards |
| INV-16 | `Cancelled` implies the gate is `Closed`, and the worker never performed F1 or later |
| INV-17 | `Completed` implies F2 returned success or a probe returned `Same`. After a claim, `Failed` needs positive evidence: a ledger below `PublishInFlight`, or a probe result of `Absent` or `Different`. |
| INV-18 | No filesystem operation for a partial runs outside its storage worker, except a probe job or a recovery pass (§7.10) |
| INV-19 | After a sync failure, the poison flag stays set and `D` does not change for that worker's lifetime |
| INV-20 | `Indeterminate` never commits an outcome, and never leads to a publish, cleanup, or delete, in any job or recovery pass |
| INV-21 | A claimed transfer with no outcome always has one owner: worker, reconciler, or next startup |
| INV-22 | A `Client` has at most one reconciler goroutine running one job. Each record has a bounded number of attempts between host actions, and each partial at most one queued recovery job. |
| INV-23 | A probe job changes no file name, partial, or sidecar. A recovery job changes one only under the partial's lock, on lookups made in that job, as §7.10 rows 1 to 3 direct. |

### 7.7 Timers

| Timer | Default | Basis |
|---|---|---|
| Offer wait | 60 s, `Timeouts.Offer`; up to 4 × while the bot lags | Client choice. The offer goes through the bot's paced output as the ACCEPT does, so each line from the bot that neither answers nor ends the request (a reminder, another transfer's notice) moves the deadline to `Timeouts.Offer` after that line. It never moves past 4 × `Timeouts.Offer` after the wait began, and never earlier. A bot that says nothing still fails at `Timeouts.Offer`. |
| Queue wait | 6 h, `Timeouts.Queue` | Client choice. Zero selects the default, so there is no setting for no limit; a long one serves. |
| RESUME to ACCEPT | 30 s, `Timeouts.Accept`; up to 4 × while the bot lags | Well inside iroffer's 180 s limit. The first deadline is `Timeouts.Accept` plus the bot's reply lag, the time from the request to the offer (not measured for a queued request). Each identical re-offer or notice other than a close notice or a refusal from the bot moves it to `Timeouts.Accept` after that line; a refusal ends the attempt. It never moves past 4 × `Timeouts.Accept` after the RESUME, and never earlier. See "Late ACCEPT under lag" below. |
| TCP connect | 20 s | Client choice |
| Passive listen | 60 s, `Timeouts.Listen` | Client choice. The listener closes when it fires, and when the attempt ends for any reason. |
| Stall, no bytes | 120 s | Below iroffer's 180 s no-contact limit |
| Minimum rate, `Config.MinRate` | Off. When set, window 60 s unless given. | Optional (SECURITY.md T8). Each window must bring `BytesPerSec × window` bytes, or the attempt fails `TooSlow` (`Resumable`). It runs in `VerifyingOverlap` and `Receiving`, and catches a sender that trickles just often enough to keep the stall timer from firing. |
| Queue wait, per attempt | — | Runs from the first queue notice of the attempt. A bot that alternates queue and "sending" notices cannot restart it (M9). |
| Drain grace | 10 s | Client choice |
| ACK interval | 1 s or 1 MiB, or after read batch | Client choice |
| Checkpoint | 30 s or 256 MiB of `W` | Trades durability against `fsync` cost. Overlap bytes never count. |
| Shutdown deadline | 30 s | Client choice. A shorter deadline on the context passed to `Shutdown` wins. |
| Reconciliation | 5 s, doubling to 5 min, 8 attempts | Long enough for a brief outage, then quiet until a host asks (§6). Probe jobs only. Recovery jobs have no timer. |

**Late ACCEPT under lag** (M12). In the M11 long-name cell iroffer-dinoex 3.34 applied each RESUME as soon as it read it (`t_find_resume` calls `t_setresume`, then queues the ACCEPT, and logs `Resumed at`), but the ACCEPT reached the client 57 s later through the bot's paced output, past the 30 s timer. The attempt failed and sent `XDCC CANCEL`, which closed the bot's resumed transfer; the next attempt started from zero, and the retries met late offer repeats and `You already requested that pack`. The cell passed 3 of 5. Options weighed:

| Option | Verdict |
|---|---|
| Connect anyway after the timer, downloading from zero | Rejected. iroffer has already moved the transfer to the RESUME position, so the data would start at `P` and be written at 0. Only an overlap mismatch would catch it, and only if the bytes differ. |
| Honour the late ACCEPT once the attempt has failed, until the retry asks again | Rejected as the fix. The failed attempt's `XDCC CANCEL` closes the transfer the ACCEPT is for; not cancelling leaves the bot holding it, so the retry meets `already requested`. In effect it is a longer timer whose length is the retry jitter. Kept only as evidence, below. |
| A larger default | Rejected. Any fixed value is wrong for some lag, and it delays the fallback for a sender without RESUME, which says nothing. |
| Wait while the bot shows lag | Chosen. |

The chosen rule rests on two facts the client can observe without new API. The offer answers the request through the same output as the ACCEPT, so the time from the request to the offer is a lower bound on the lag the ACCEPT meets. And a lagging bot's output keeps arriving: in M11 a line came every 10 to 18 s (reminders, the offer repeat, `Sending you pack`), and the ACCEPT was behind them. A sender without RESUME that says nothing still fails after `Timeouts.Accept`; one that talks but never answers fails at 4 × `Timeouts.Accept`, inside iroffer's 180 s. The ACCEPT is checked exactly as before (§9 of `PROTOCOL_SPEC.md`): position, port or token. A close notice does not extend the wait, since it can end the transfer the ACCEPT is for.

**Refusal while the RESUME waits** (F15, owner decision 2026-12-17). A refusal notice (denied, locked, invalid pack, queue full, removed from the queue) that reaches the attempt while its RESUME waits ends it at once, as the same notice does while the offer is awaited: the same `ErrorKind` (`BotDenied`, `InvalidPack`, `QueueFull`, `QueueRemoved`), the same retry class (`Never` for the first two, so the transfer fails with no retry; `AfterDelay` for the queue ones) and the same best-effort `XDCC CANCEL`. The partial is kept, as for any refusal: only a missed ACCEPT can make the next attempt restart from zero. Before this decision a refusal there only moved the accept deadline, as lag (M12), so the attempt failed later as `AcceptTimeout` (`Resumable`) and spent retries on a bot that had refused. The notice is attributed exactly as in the offer wait: the session routes it by sender (§6, "Routing"), and the attempt acts only on mail stamped with its own request, so a refusal left by an earlier request or delivered between requests is stale and fails nothing. "Already requested" is not a refusal (it is `Resumable`) and, like a queue notice, only moves the deadline; a close notice neither ends the wait nor moves it.

An ACCEPT that still arrives after its attempt gave up answers a RESUME no attempt waits for. The session remembers each route's last 4 RESUMEs (tail and position): an ACCEPT that answers one of them exactly, and is not an answer to the pending one, is ignored, where before it went to the pending RESUME and failed its attempt with `AcceptMismatch`, terminal for automatic retry. It also shows the sender answers RESUME, so a later attempt does not restart from zero (§7.8).

The longer wait exposed one more late arrival (first M12 rerun, run 2). The host cancelled and asked again; iroffer's repeat of the cancelled transfer's offer arrived after the new request, the attempt took it and sent RESUME for its port, and iroffer matched the RESUME by name to the new transfer. The new transfer's own offer then arrived while the RESUME waited and failed the attempt as `OfferChanged`, terminal. So, while a RESUME waits, a new active offer of the same name and size on another endpoint, when the offer taken equals one an abandoned attempt took in the bot's echo window (`echo.go`), shows the taken one was a late repeat: the attempt drops it as it drops a stale repeat whose connection failed (§7.8, `EventOfferRejected` with cause `OfferChanged`, no cancel, no attempt spent, within the same 3 per attempt) and takes the new offer, resuming on it. The ACCEPT for the first RESUME is then late and ignored: by the session once it has the second RESUME, and by the attempt if the session routed it before that (the attempt remembers the dropped offer's RESUME and ignores an ACCEPT that answers it exactly and not the pending one). Whether the taken offer was such a repeat is judged when it is taken: in both M12 reruns that met this, iroffer's real offer came 62 s after the cancel, past the 60 s window, though the repeat came 21 s after it. In the other order, the real offer taken first and the late repeat after it, the repeat (equal to an abandoned offer, while the offer taken is not) is ignored with `EventOfferRejected` instead of failing the attempt as `OfferChanged`. Any other differing offer still fails the attempt with `OfferChanged`; a fixed-port sender's new offer equals the old one and never takes this path.

### 7.8 Retry and recovery

| Failure | Class | Action |
|---|---|---|
| Early EOF, reset, stall | `Resumable` | New request, resume |
| Connect failed, listen timed out | `Resumable` | New request |
| IRC link lost | `Resumable` | Wait for link and rejoin, then new request |
| `Closing Connection` hint | `Resumable` | New request. For 60 s after an attempt that sent a request ends without completing, a close notice from that bot is taken as the late echo of the client's own abort and fails nothing (`echo.go`, found in M11: iroffer's paced output delivered it after the next request). An offer equal to one an abandoned attempt took is still taken, since a fixed-port sender (mIRC) sends exactly that for a new transfer. If the connection to it fails, or, while its RESUME waits, the bot offers the same file on another endpoint (M12, §7.7), it was a late repeat of a transfer the bot closed: the attempt drops it and waits again for the offer, under its first offer deadline, sending nothing and spending no attempt (at most 3 per attempt, then the failure counts as before). Failing the attempt instead sent XDCC CANCEL, which closed the bot's live transfer, whose own repeat failed the next attempt, until the attempts were spent. |
| No offer in time | `Resumable` | Limited |
| `You already requested` hint | `Resumable` | `XDCC CANCEL`, wait, new request |
| Queue full, slots full | `AfterDelay` | Long delay |
| Invalid pack, denied, locked | `Never` | Terminal |
| ACCEPT position mismatch | `Never` | Terminal for automatic retry |
| No ACCEPT in time | `Resumable` | New request. Unless the sender has answered a RESUME of this transfer, it is taken not to support RESUME (the 1994 DCC has none), so this and every later attempt of the transfer deletes its own partial and starts from zero. A sender that has answered one supports RESUME, so a late ACCEPT from it is a delay and the next attempt resumes. So does a sender whose ACCEPT for an earlier RESUME arrived after its attempt gave up (§7.7, "Late ACCEPT under lag"), if it arrives before the next attempt starts. One that arrives later than that cannot save the partial: that attempt has already restarted. |
| Overlap mismatch, hash mismatch | `Never` | Terminal, keep partial for inspection |
| Link stalled, mailbox overflow | `Resumable` | New request |
| Below the minimum rate (`TooSlow`) | `Resumable` | New request, resume |
| Sync failure (`DurabilityFailed`) | `Never` | Terminal. See §7.9. |
| Held partial (§7.9) | `Never` | Surfaced for host decision |
| Resume decision timeout | `Never` | Terminal, keep partial |
| `size` changed from sidecar | `Never` | Terminal. New file requires host decision. |
| Policy refusal | `Never` | Terminal |
| Disk full, permission | `Never` | Terminal |
| Publication confirmed not to have happened | `Never` | Terminal. A new request runs recovery first (§7.10). |
| Publication unknown | Not applicable | Not terminal, so no retry. See §6. |
| Overrun | `Never` | Terminal |

Backoff: 30 s base, doubling, 10 min cap, full jitter, 5 retries (`RetryPolicy.MaxAttempts` counts failed attempts allowed before the failure is final, so 6 attempts in all). Each zero field of `Config.Retry` takes its default, except `BotBudget`, whose zero turns the budget off. A per-bot budget bounds total retries across transfers: `RetryPolicy.BotBudget` retries per bot (folded under RFC 1459) per `BotWindow`, by default 20 per hour, in fixed windows. A retry the budget refuses ends the transfer with the failure that asked for it. The table holds at most 1024 bots; with it full of live entries a new bot gets no retries, so many nicks cannot grow it. Progress resets the attempt count only after `W` reaches 1 MiB in an attempt, which stops a bot that disconnects instantly from causing an infinite loop. Jitter is drawn by the engine and passed to the machine, which reads no randomness.

Progress counts only new ground: the bytes by which an attempt's final position passes the furthest position any earlier attempt of the transfer reached, capped at its `W`. An attempt that restarts from zero and fails where the last one failed has moved bytes but made no progress. Without this rule, a sender with no RESUME that resets at the same offset every time looped for ever (found in M7, `TestNoRetryLoopWithoutResume`).

### 7.9 Sidecar and checkpoints

`<name>.xdccmeta` holds versioned JSON, one per partial, written with `encoding/json`.

```json
{
  "version": 1,
  "seq": 42,
  "phase": "receiving",
  "network": "example",
  "bot": "Bot|01",
  "pack": 5,
  "wire_name_b64": "...",
  "final_name": null,
  "file_id": null,
  "file_birth": null,
  "size": 6442450944,
  "durable_offset": 1073741824,
  "sha256": null,
  "md5": null,
  "created": "...",
  "updated": "...",
  "crc32": "..."
}
```

`crc32` covers the other fields. It detects a torn or stale write and is not a security control. Unknown versions are refused and never overwritten. `file_id` is the inode, without the device, which can change across a restart. F1 records it, and it stays null if the filesystem gives no stable identity. `file_birth` is the inode's birth time from `statx` in nanoseconds, null where the filesystem gives none. M5 found that ext4 reuses a freed inode number at once, so after a restart an inode alone can name a different file; identity requires equal birth times, and a missing one matches only a missing one: a sidecar written where the filesystem gives no birth time still resumes there, but a recorded birth time with none now, or none recorded with one now, cannot confirm the file, and recovery holds it as publication unknown (row 6).

`seq` increases on every write, including phase records. **Atomic rename is not durability.** It gives readers old-or-new, but a crash can persist the rename before the new file's data, and `fsync` on a file does not necessarily persist its directory entry ([fsync(2)](https://man7.org/linux/man-pages/man2/fsync.2.html)). The ordered protocol below handles both. `research/durability_model.py` shows the earlier procedure losing its sidecar under a pessimistic model, and this one staying safe.

**Creation.** No data is written until the sidecar is durable.

1. Create the partial exclusively (`O_CREAT | O_EXCL`, through `openat2`).
2. Write the first sidecar with `durable_offset = 0` using CP3 to CP6. CP6 also makes the partial's name durable.

**Checkpoint protocol.**

| Step | Action | Failure |
|---|---|---|
| CP1 | Evaluate rule CE. On skip, stop here. Otherwise it gives target `T`. | n/a |
| CP2 | `unix.Fdatasync` on the partial | Set poison, abort attempt, `DurabilityFailed` |
| CP3 | Write the new state with `durable_offset = T`, `seq + 1`, to `<name>.xdccmeta.tmp` | Abort attempt |
| CP4 | `tmp.Sync()` (fsync) | Set poison, abort attempt |
| CP5 | Atomically rename the temp file over the sidecar | Abort attempt |
| CP6 | Sync the directory where supported: `Sync()` on the directory's `*os.File` | `Unsupported`: continue, and record it. `Failed`: set poison, abort attempt. |
| CP7 | Set in-memory `D = T` | n/a |

**Checkpoint eligibility, rule CE.** This is the one rule for every caller. Callers only submit a `Checkpoint(trigger)` job. The storage worker evaluates the rule when the job runs, between chunks, so `A`, `V`, and `W` are always quiescent. `research/accounting_check.py` implements the same function.

```text
plan_checkpoint(trigger):
    if poisoned:                    skip
    if V < Vt:                      skip     # overlap not finished
    if trigger == Finalize:
        if A == Z:                  record T = Z    # may equal D, the phase is what changes
        else:                       skip, internal error
    if A <= D:                      skip     # nothing new to record
    record T = A
```

| Trigger | Source | Note |
|---|---|---|
| `Timer` | §7.7 interval | A skip is normal during overlap |
| `ByteThreshold` | `W` since the last record | Counts new bytes only, so overlap cannot fire it |
| `Cancel` | Accepted cancel | Best effort |
| `Failure` | Failed attempt, or the job channel closing | Best effort. Runs on sync-failure paths too, where poison makes it a no-op. |
| `Finalize` | F1 | The only trigger that may rewrite the sidecar without advancing `D`, because it records a phase |

| Moment, with `D = E = 400`, `O = 64` | `V` | `W` | `A` | Result |
|---|---|---|---|---|
| Before overlap starts | 0 | 0 | 336 | Skip |
| Partway through overlap | 32 | 0 | 368 | Skip |
| Overlap boundary, no new bytes | 64 | 0 | 400 | Skip, `A == D` |
| After new bytes | 64 | 10 | 410 | Record 410 |

**Why these conditions.**

- `A <= D` keeps `D` from decreasing. The earlier CP1 set `T = A` unconditionally, which would have moved `D` backwards during overlap, and only the failure path had a guard.
- `V < Vt` is implied by `A <= D`, since `A < E <= D` during overlap (AC-8). It is kept as an explicit defence, so a future change to `E` or `D` cannot silently let unverified bytes through. Removing it changes no result today.
- `A` counts only bytes verified or written, so unverified bytes cannot advance `D`. Bytes read but still queued do not count.
- Poison closes a second gap. The earlier failure path ran a best-effort checkpoint even after a failed sync, which could have recorded data the kernel had already dropped.

**A failed sync is never retried on the same data.** After a failed `fsync`, Linux can drop the dirty pages and mark them clean, so a later `fsync` can succeed without the data reaching disk ([LWN](https://lwn.net/Articles/752063/)). On any sync failure, the worker sets its poison flag, `D` does not advance, the attempt ends, and bytes after `D` are untrusted. On CP6 failure, the on-disk sidecar may show either value, which is safe because the data sync at CP2 already covered `T`.

**Recovery for each interrupted step.** Every case below leaves `durable_offset` at or below the synced data.

| Interrupted | State after restart | Recovery |
|---|---|---|
| Creation, before the sidecar is durable | Partial, no valid sidecar | `Held(Orphan)` |
| Between checkpoints | Old sidecar, `L >= D` | `E = D`. The tail is cut at the first new write. |
| Before CP2 finishes | Old sidecar, unsynced tail | As above |
| CP2 done, before CP5 | Old sidecar, possible stale temp file | Remove the temp file, then as above. Some synced data is re-downloaded. |
| CP5 done, before CP6 | After power loss, old or new sidecar | Either is valid, because data was synced through `T` first |
| CP6 done | New sidecar | Normal |

**Held partials.** A held partial is never auto-resumed and never auto-deleted. It is listed by `Client.Partials` for a host decision.

| Condition | Status |
|---|---|
| No sidecar | `Held(Orphan)` |
| Empty sidecar, or bad `crc32` | `Held(CorruptSidecar)`. Should not occur with this protocol on an honest filesystem, and is handled anyway. |
| Unknown version | `Held(UnknownVersion)` |
| `L < D` | `Held(ShorterThanCheckpoint)`, since synced data has gone missing |
| `L > Z` | `Held(LongerThanSize)` |
| Bot, pack, name, or size differs from the request | `Held(IdentityMismatch)` |
| Advisory lock held, for example by a worker still running in this process | `Held(Busy)` |
| More than one hard link, not explained by §7.10 row 3 | `Held(UnexpectedLinks)` |
| Publication could not be established at startup (§7.10 row 6) | `Held(PublicationUnknown)`. The host cannot resume, restart, or discard it until a later recovery settles it. |

### 7.10 Finalisation and publication

| Step | Action | On failure |
|---|---|---|
| F0 | Set final permissions, then `partial.Sync()` (fsync) | `Failed(DurabilityFailed)`, nothing published. Still cancellable. |
| G | Gate claim, the first action of the `Finalize` job | Lost to cancel: the job ends and touches nothing |
| F1 | Sidecar: `phase = finalizing`, `final_name = N`, `file_id`, `durable_offset = Z`, through rule CE with trigger `Finalize`, then CP2 to CP7 | `Failed(DurabilityFailed)`, nothing published. Sets `IntentPersisted` if CP5 ran. |
| F2 | Publish without replacing. Linux: `unix.Renameat2` with `RENAME_NOREPLACE`. On `EINVAL`: `unix.Linkat` (`linkat(2)`) within the directory descriptor. | See "F2 results" |
| F3 | Sync the directory | See below |
| F4 | Hard-link path only: remove the partial name (`unlinkat`), then sync the directory | See below |
| F5 | Remove the sidecar, then sync the directory | See below |
| F6 | Commit `Completed` | n/a |

The storage worker runs G to F6 as one uninterrupted job, so no cancellation or deadline can split it. Steps F1 onward run only after a successful claim.

**F2 results.** A returned error does not prove nothing happened. On network filesystems a reply can be lost after the server acted.

| Result | Meaning | Action |
|---|---|---|
| Success | Published | Continue to F3 |
| `EINVAL` on rename | Unsupported, and nothing happened | Use the hard-link path |
| `EEXIST`, or any other error | Not established | Run the publication probe (§6) |

| Probe result | Action in the worker |
|---|---|
| `Same` | Ledger `Published`. Continue to F3. |
| `Absent` | `Failed(Storage)`, with `IntentPersisted` |
| `Different` | Conflict policy. A chosen new name repeats F1. Otherwise `Failed(FinalExists)`. |
| `Indeterminate` | Ledger `PublishUnknown`. Hand the record to the reconciler and exit, with no outcome. If no reconciler remains, close the record, and startup recovery owns it. |

`EEXIST` goes through the probe too. Only an inspection can tell another file at `N` from this one, and a lookup that fails after `EEXIST` shows neither.

**Filesystem assumptions.** `Absent` and `Different` are conclusive only under these. Both are assumed for local filesystems and are unverified until M5. Neither is assumed to hold on network or FUSE filesystems.

| ID | Assumption | If broken |
|---|---|---|
| FA-1 | An F2 that has returned has no later effect | A delayed operation can publish after `Absent`. This gives a false `Failed`, and a later recovery reports the file. |
| FA-2 | A successful lookup or `ENOENT` reflects the directory at that moment, not a stale cache | A stale negative lookup after a lost reply gives a false `Failed`. `research/durability_model.py` demonstrates both failures. |

No-replace publication stays safe if either breaks, since nothing is overwritten. The harm is a false `Failed`, and `IntentPersisted` tells the host recovery may still publish.

`RENAME_NOREPLACE` requires filesystem support and fails with `EINVAL` otherwise ([rename(2)](https://man7.org/linux/man-pages/man2/rename.2.html)). If neither path is available, fail with an explicit error. A check-then-rename is never used.

**Recovery at startup.** It runs for every sidecar with `phase = finalizing`, needs no network, and is idempotent. A crash during recovery is resolved by running it again. `P` and `N` below are the partial and final names.

| # | `P` | `N` | Interpretation | Action |
|---|---|---|---|---|
| 1 | Present | Absent | Publication did not persist | Check length, and digest if one is recorded, then repeat from F2 |
| 2 | Absent | Same file | Published | Check `N` is regular with length `Z`, then do F3 and F5 |
| 3 | Present | Same file | Crash between hard link and removal | Do F3, F4 and F5, removing only the `P` name |
| 4 | Present or absent | Different file | Something else created `N` | `Held(FinalConflict)`, delete nothing |
| 5 | Absent | Absent | Both names lost | `Held(PartialMissing)`, delete nothing |
| 6 | Any | Any | A lookup failed, and row 7 does not apply | `Held(PublicationUnknown)`, change nothing |
| 7 | Lookup failed | Same file | Published, cleanup blocked | Change nothing. Report `CleanupPending`. A later recovery finishes it. |

"Same file" compares `P` and `N` directly by device and inode, on Linux. When `P` is absent, it compares `N` with the sidecar's `file_id`. A null `file_id` in that case is a failed lookup, so it is row 6. A `P` that does not match a recorded `file_id` has been replaced, which is also row 6. So is a sidecar that cannot be read because of an I/O error.

Rows 1 to 5 need every lookup to have succeeded. Recovery uses the probe's inputs and the same rule that a failed inspection is not evidence. A failed lookup is never read as absent, because that would select row 1 or row 2 and change files on no evidence. Rows 4 and 5 with `P` gone are `Indeterminate` in probe terms, and recovery holds them.

The F2 that row 1 repeats classifies its results as in the worker, but recovery has no transfer and no conflict policy, so it acts differently.

| Probe result after a repeated F2 | Action in recovery |
|---|---|
| `Same` | Continue as row 1 directs. If `N` cannot then be looked up, report the lookup error with `CleanupPending` and keep the sidecar; the next recovery sees row 2. |
| `Absent` | Stop. Sidecar kept, and the next recovery sees row 1. |
| `Different` | `Held(FinalConflict)`, reported as row 4 |
| `Indeterminate` | `Held(PublicationUnknown)`, reported as row 6, so the reconciler retries it. Stop, with no cleanup. |

**Where recovery runs.** One table and one evidence rule, with three triggers. Each pass holds the partial's lock while it acts, so two passes on one partial cannot overlap, and the second sees `Held(Busy)`. The lock is on the file the name held when the pass opened it. If the name the row acts on, `P`, or `N` when `P` is absent, holds another file by the time the pass looks it up again, the lock does not cover that file, and the pass leaves it as `Held(Busy)` too.

| Pass | Runs on | Trigger | Bound |
|---|---|---|---|
| Startup | `NewClient` | Every `finalizing` sidecar | One pass per startup, with no retry loop |
| New request | That request's storage worker, as its `Inspect` or `Open` job | A request for the partial | One per request, within the transfer limit. Its entry replaces the partial's in `RecoveryReport()`. If it published the file this request asks for (the sidecar records the same network, bot, pack and, once an offer is known, wire name and size, and the host's SHA-256 if one is given), the transfer completes with that file and downloads nothing: `Completed` with `NameUnconfirmed`, `SizeOnly` or `SHA256HostSupplied`. Another request's file leaves the name taken, and this request's publication meets it as a conflict. |
| Recovery job | Reconciler goroutine | `Client.ReconcileUnresolved()`, for partials at row 6 or 7 | One queued per partial. Permissions, order, and shutdown are in §6 "Reconciler jobs". |

A recovery job's partials have no transfer and no outcome, so its results appear only in `RecoveryReport()` and `Partials()`. `Store.Inspect` only reads: a `finalizing` sidecar is reported held, publication unknown, and left to these passes.

**Mode of a held or republished file.** F0 gives the partial the final mode before the gate is claimed, and that mode stays while publication is unknown: on an `Indeterminate` handoff and at recovery rows 4 to 6 the file is verified and waits only for its name, so it is not made private again. The private mode comes back only when publication conclusively did not happen (claim lost, F0 or F1 failed, F2 `Absent`, or `Different` with no rename left), and then row 1 gives the final mode again, with an `fsync`, before it repeats F2, through the descriptor it holds locked. A file is never published with the private mode. If a directory cannot be scanned at all, the report says so, and nothing is concluded about its contents.

**The hard-link check.** `SECURITY.md` §6 refuses a partial with more than one hard link. The two-name state of row 3 is the single exception, valid only with `phase = finalizing`, a matching `final_name`, and the same file identity. It goes through recovery and never through resume. Elsewhere a second link is treated as an attack (`Held(UnexpectedLinks)`). The earlier design had no such path, so a crash at that point could never recover.

**`IntentPersisted`.** A `Failed` from F1 or a conclusive F2 result means the file was not published when the outcome was committed. If the intent reached disk, recovery row 1 may publish the verified file later, and that appears in `RecoveryReport`, separate from the committed outcome. A new request for the same partial runs recovery first.

**Failure after publication.** Once F2 succeeds, the file is visible and has passed every check, so the transfer is not reported as failed. A later problem is reported honestly on `Completed`.

| Failure | State | Reported | Later |
|---|---|---|---|
| F3 sync fails | Name visible, sidecar kept | `Publication = NameUnconfirmed`, plus a warning | Row 2 or row 1 at next startup. Power loss before then can roll the name back to row 1, so a host that saw this status may briefly find the file back at its partial name. |
| F3 unsupported | Name visible | `Publication = NameDurabilityUnknown` | Proceed to F4 and F5 |
| F4 removal fails | Two names, sidecar kept | `CleanupPending = true` | Row 3 at next startup |
| F5 removal fails | Published, stale sidecar | `CleanupPending = true` | Row 2 at next startup |

**Reporting across restarts.** Exactly-once covers one in-process transfer instance. Recovery is reported separately through `Client.RecoveryReport()`, which lists what each recovery did. It is at-least-once: a transfer already reported as `Completed` with its sidecar retained can appear again. A crash after F5 but before F6 leaves a published file and no record, so a host that never saw the outcome will find the file and get `FinalExists` on a repeat request. A transfer left unresolved at exit has no outcome in any process, so `RecoveryReport` is the only record of how it ended.

**What this does and does not establish.**

| Environment | File sync | Directory sync | No-replace publish | Claim |
|---|---|---|---|---|
| Linux, local journaling filesystem | `os.File.Sync` (fsync), `unix.Fdatasync` | `Sync()` on a directory's `*os.File` (fsync on a directory fd) | `RENAME_NOREPLACE` | Designed for. Claimed only for filesystems tested at level L3: ext4 (`data=ordered` and `data=writeback`) and xfs, default mkfs options, Linux 6.8 (M9, `M9_REPORT.md`). Other filesystems, kernels and options are untested. |
| NFS, SMB, FUSE, overlay | Server or driver dependent | Varies | May return `EINVAL` | No power-loss claim. Must fail explicitly. |
| Device that ignores flushes | Cannot be detected | Cannot be detected | n/a | No guarantee is possible |

**Measured in M5** (`internal/store` `TestPlatformBehaviour` and the full store suite, Linux 7.3, 2026-12-15; ext4, xfs, btrfs and tmpfs on loop devices in a privileged container, ZFS on the host). Level L1 only: these results say nothing about power loss.

| Filesystem | `RENAME_NOREPLACE` | onto an existing name | `linkat` | onto an existing name | directory `fsync` | stable identity across rename | missing name | symlink under `RESOLVE_NO_SYMLINKS` | `..` under `RESOLVE_BENEATH` | Store suite |
|---|---|---|---|---|---|---|---|---|---|---|
| ext4 | ok | `EEXIST` | ok | `EEXIST` | ok | yes, but inode numbers are reused at once (`file_birth` needed) | `ENOENT` | `ELOOP` | `EXDEV` | pass |
| xfs | ok | `EEXIST` | ok | `EEXIST` | ok | yes | `ENOENT` | `ELOOP` | `EXDEV` | pass |
| btrfs | ok | `EEXIST` | ok | `EEXIST` | ok | yes | `ENOENT` | `ELOOP` | `EXDEV` | pass |
| tmpfs | ok | `EEXIST` | ok | `EEXIST` | ok | yes | `ENOENT` | `ELOOP` | `EXDEV` | pass |
| ZFS (OpenZFS) | ok | `EEXIST` | ok | `EEXIST` | ok | yes | `ENOENT` | `ELOOP` | `EXDEV` | pass |

None of these returned `EINVAL` for `RENAME_NOREPLACE`, so the hard-link path is tested by failpoint, not by a real filesystem. FA-1 and FA-2 are not observable on local filesystems by these tests; they remain assumptions, and network and FUSE filesystems remain untested.

**Measured in M9, level L3** (`tools/l3replay`, Linux 6.8, 2026-12-16): dm-log-writes replay of a store workload to every log entry after mkfs, 769 points on ext4 and 270 on xfs, with recovery, convergence and the `durable_offset` check at each. All passed; details in `M9_REPORT.md`.

`fsync(2)` itself notes that some older kernels and less-used filesystems may not flush disk caches. Durability here means "subject to the platform honouring its sync calls".

## 8. Public API

Everything below is a proposal, except §8.3, which is implemented. Names may change during M1 to M10. The stable boundary is frozen at M10. Sketches follow GO_PORT.md §3: enums are `uint8` types with constants and a `String` method, errors are `XxxError` types with a `Kind` field, cancellation and deadlines come from a `context.Context`, and events are delivered through iterators backed by channels. The public types are in the root package, `xdcc`, unless a package is named.

**Zero values.** Every Go type has one, and a host can write it. Where an enum's zero value would assert something about a result, the zero is the weakest claim: `IntegrityLevel` 0 is `IntegritySizeOnly`, `Publication` 0 is `PublicationNameUnconfirmed`, `RetryClass` 0 is `RetryNever`, and `TerminalKind` 0 is `TerminalNone`, which is never committed. So an uninitialised value never overstates a result (principle 1). This is a Go-forced addition to the earlier design.

### 8.1 Stability boundary

| Stable from v0.1 | Internal |
|---|---|
| `Client`, `NewClient`, `Transfer`, `PackRequest`, `proto.PackRef`, `proto.BotNick` | The unexported engine, `internal/machine`, actor messages |
| `Event`, `EventItem`, `Status`, `Progress`, `TerminalState` | Timer implementation |
| `TransferError`, `ErrorKind`, `RetryClass` | Sidecar internals |
| `Config`, `SecurityPolicy`, `policy.NetPolicy`, `RetryPolicy` | ACK writer |
| `profile.BotProfile`, `profile.ID` | Exact profile values, which are documented but can change |
| `link.Link`, `link.Host`, `InboundTx`, `OutboundRx`, `link.Event` | Built-in client internals |
| `proto.DCCMessage`, `proto.DCCOffer`, `proto.XDCCCommand`, parse functions | Line-buffer details |

Adding a constant to an exported enum type, or a field to an exported struct, is allowed in a minor release. So host code gives every `switch` over a library enum a `default` case, and writes struct literals with field names. Inside the library, switches stay exhaustive (GO_PORT.md §3). The ACK default was decided after E1, as D9: 8 bytes above 4 GiB.

**Versions.** `VERSIONING.md` is the versioning policy; this paragraph is its summary. The module is at v0. Go's module rules make no compatibility promise for v0, and `go get -u` will move a host to a newer v0 minor, so the project states its own: within a v0 minor (for example v0.1.x), nothing in the "Stable" column is removed or changed incompatibly, and a breaking change waits for the next minor and is listed in the changelog. From v1, at or after M10, Go's import compatibility rule applies, and a later break needs a new module path ending in `/v2`. Packages under `internal/` are not API. Since M10, CI compares the exported API with the baseline in `docs/api/` using `apidiff` (`golang.org/x/exp/cmd/apidiff`): it reports incompatible changes before v1, and fails on them from v1.

### 8.2 Pack requests

```go
type PackRequest struct {
	// Has unexported fields.
}

func NewPackRequest(bot proto.BotNick, pack proto.PackRef) PackRequest

// Each With method returns a modified copy.
func (r PackRequest) WithFileName(name string) PackRequest // sanitised by policy.SafeNameFromBytes at Request
func (r PackRequest) WithExpectedSHA256(digest [32]byte) PackRequest
func (r PackRequest) WithExpectedSize(size uint64) PackRequest
func (r PackRequest) WithAcceptNicks(nicks ...proto.BotNick) PackRequest
func (r PackRequest) WithProfile(id profile.ID) PackRequest
func (r PackRequest) WithConflictPolicy(c ConflictPolicy) PackRequest
```

`PackRef` and `BotNick` are implemented in `proto`:

```go
type PackRef struct {
	Kind  PackRefKind // PackNumber or PackCRC32
	Value uint32      // a pack number is never 0
}

// ParseBotNick accepts one target: no space, ASCII control, list, mask, or channel.
func ParseBotNick(nick []byte) (BotNick, error) // errors are OutboundError values
```

A zero `PackRequest`, or one built from a zero `BotNick`, is refused by `Request`.

### 8.3 Parsing offers

Implemented in M1, and ported to Go in G0 (GO_PORT.md), in package `proto`. It imports no runtime package. Three changes from the original sketch were needed:

- `ParseCTCP` takes a `LineContext`, because a body alone cannot show how long its line was, and `DCCParseSuspectedTruncation` needs that.
- `ParseDCC` takes the pending attempt's tail kind, `ReplyTailNone` when nothing is pending, because ACCEPT cannot be parsed without it (`PROTOCOL_SPEC.md` §7.5).
- Sanitising is `policy.SafeNameFromWire(proto.WireName)`, added in M2, so `proto` does not depend on `policy`.

Byte slices in parsed values are subslices of the input, so the caller must not modify the input while a value is in use (GO_PORT.md §3).

```go
func ParseCTCP(body []byte, line LineContext) (CTCP, error)      // errors are CTCPError values
func ParseDCC(c CTCP, pending ReplyTailKind) (DCCMessage, error) // errors are DCCParseError values

func NewLineContext(messageLen int) LineContext // bytes outside the tags, without CRLF
func LineContextOf(m *IRCMessage) LineContext

type ReplyTailKind uint8

const (
	ReplyTailNone ReplyTailKind = iota // RESUME and ACCEPT are refused as unsolicited
	ReplyTailActive
	ReplyTailPassive
)

type DCCParseError struct {
	Kind DCCParseErrorKind
}

// Returned as a value. errors.Is(err, DCCParseError{Kind: k}) matches by kind
// (VERSIONING.md, pre-v1 API cleanup); so do proto's other error types.
func (e DCCParseError) Is(target error) bool

type DCCParseErrorKind uint8

const (
	DCCParseNotDCC DCCParseErrorKind = iota
	DCCParseMissingType
	DCCParseTooFewFields
	DCCParseBadFieldCount
	DCCParseEmptyName
	DCCParseUnterminatedQuote
	DCCParseUnexpectedToken
	DCCParsePortZeroWithoutToken
	DCCParseBadPort
	DCCParseBadAddress
	DCCParseImplausibleAddress
	DCCParseBadSize
	DCCParseBadPosition
	DCCParseBadToken
	DCCParseSuspectedTruncation
	DCCParseUnsolicited
	DCCParseBadName
)

// DCCMessage is untrusted. Kind says which other field holds it.
type DCCMessage struct {
	Kind   DCCMessageKind // DCCMessageSend, DCCMessageResume, DCCMessageAccept, DCCMessageOther
	Offer  DCCOffer
	Resume DCCResume
	Accept DCCAccept
	Other  DCCKind // TSEND, TDCC, SSEND, CHAT, SCHAT, unknown: named, not read
}

type DCCOffer struct {
	WireName WireName // exact bytes and quoting, for echo
	Endpoint OfferEndpoint
	Size     uint64 // valid if HasSize
	HasSize  bool   // false for the legacy shape
}

type OfferEndpoint struct {
	Kind  EndpointKind // EndpointActive or EndpointPassive
	Addr  netip.Addr   // claimed address; zero for a passive offer claiming 0.0.0.0/8
	Port  uint16       // EndpointActive, never 0 in a parsed offer
	Token Token        // EndpointPassive
}

func NewWireName(wire []byte) (WireName, error) // errors are NameError values
func (w WireName) Bytes() []byte                // exact field, quotes included
func (w WireName) IsQuoted() bool
func (w WireName) Name() []byte // without quotes
func (w WireName) IsZero() bool // the zero value is invalid
```

The rest of the M1 surface:

| Item | Purpose |
|---|---|
| `NewLineFramer`, `LineFramer.{Push, Pending, IsDiscarding, Reset}` | Bounded incremental framing. `Push` returns one `Step` with `Consumed` and an optional `Frame`. Used through the pointer `NewLineFramer` returns, and never copied, which keeps its one buffer fixed. |
| `ParseIRCMessage` | Allocation-free message parsing. Tags are parsed lazily but not exported (v0.1.0-rc.2): nothing reads them. |
| `ExtractCTCP`, `InboundCTCP.MayCarryDCCOffer` | CTCP with its carrier and target, for `PROTOCOL_SPEC.md` §4 rule 5 |
| `DCCMessage.Encode`, `EncodePassiveReply` | Canonical bodies |
| `OutboundLine`, `LineBudget`, `Privmsg`, `CTCPPrivmsg` | Validated lines with an explicit relay budget. A refused value allocates nothing. Only the builders make a line; this module's tests and tools build raw lines through `internal/rawline`. |
| `XDCCCommand`, `XDCCStyle`, `PackRef` | Request builders |
| `CaseMapping` | `ascii`, `rfc1459`, `rfc1459-strict` |

`InboundLine` from the link contract in §6 has no type yet, since nothing carries one until M6. `ParseIRCMessage` and `LineFramer` enforce its limits.

### 8.4 Starting, observing, and cancelling

```go
type Client struct {
	// Has unexported fields.
}

// NewClient runs finalisation recovery before returning (§7.10).
func NewClient(ctx context.Context, config Config) (*Client, error)

func (c *Client) Request(ctx context.Context, req PackRequest) (*Transfer, error)
func (c *Client) Partials(ctx context.Context) ([]PartialInfo, error)
func (c *Client) Resume(ctx context.Context, partial PartialID) (*Transfer, error)
func (c *Client) Transfer(id TransferID) (*Transfer, bool)
func (c *Client) Shutdown(ctx context.Context, mode ShutdownMode) (ShutdownReport, error)
func (c *Client) RecoveryReport() RecoveryReport // latest, grows as recovery reruns

// ReconcileUnresolved does not wait and is idempotent: one more probe per dormant
// record, one recovery job per row 6 or 7 partial (§6).
func (c *Client) ReconcileUnresolved()

type Transfer struct {
	// Has unexported fields.
}

func (t *Transfer) ID() TransferID
func (t *Transfer) Events(ctx context.Context) iter.Seq[EventItem]
func (t *Transfer) Status() Status                         // latest value, includes Progress
func (t *Transfer) WatchStatus() *StatusWatch              // Changed() <-chan struct{}, Status(), Close()
func (t *Transfer) Outcome() (TerminalState, bool)         // does not wait
func (t *Transfer) Unresolved() (UnresolvedTransfer, bool) // does not wait, false once terminal
func (t *Transfer) Cancel() CancelDisposition              // synchronous, idempotent
func (t *Transfer) CancelAndDiscard() CancelDisposition
func (t *Transfer) Wait(ctx context.Context) (TerminalState, error) // needs no event consumer, can stay pending (§6)

type CancelDisposition uint8

const (
	CancelAccepted CancelDisposition = iota
	CancelTooLate
	CancelAlreadyFinished
)

func (d CancelDisposition) String() string
```

`NewClient` runs finalisation recovery before returning (§7.10). A `Held(PublicationUnknown)` partial does not fail `NewClient`. It claims the link only once nothing else can fail, so after an error the host may retry with the same link. `Request` returns at once: its ctx bounds only that call, and a transfer is stopped with `Cancel` or `Shutdown`, since each transfer's context is a child of the client's (§6, "Cancellation"). A `*Transfer` is safe for concurrent use. `Wait` may be called from any number of goroutines, and each gets the same outcome. It returns `ctx.Err()` if ctx ends first, which changes nothing. `TerminalState.Err()` returns nil for `Completed` and an error otherwise, for callers that want one. `Events` may be called any number of times, and each `range` over its result is one subscription, made when the loop starts and ended by `break`, by ctx, or by the stream ending (§6). Paths are Go strings, which hold any bytes, so non-UTF-8 names survive.

Example:

```go
client, err := xdcc.NewClient(ctx, xdcc.Config{
	Server:      "irc.example.net:6697",
	Nick:        "xdccuser",
	Join:        []string{"#channel"},
	DownloadDir: "/srv/downloads",
})
if err != nil {
	return err
}

bot, err := proto.ParseBotNick([]byte("Bot|01"))
if err != nil {
	return err
}
pack := proto.PackRef{Kind: proto.PackNumber, Value: 5}
transfer, err := client.Request(ctx, xdcc.NewPackRequest(bot, pack))
if err != nil {
	return err
}

// Observing is optional. Wait alone is enough.
go func() {
	for item := range transfer.Events(ctx) {
		fmt.Println(item)
	}
}()
outcome, err := transfer.Wait(ctx)
```

Embedded in an existing IRC application, the host keeps its own connection. The contract is in §6.

```go
irc, host := link.New(link.Config{})
client, err := xdcc.NewClient(ctx, xdcc.Config{Link: irc, DownloadDir: dir})
if err != nil {
	return err
}

go func() { // host read path
	defer host.Inbound.Close()
	for raw := range socketLines {
		line, err := link.NewInboundLine(raw)
		if err != nil {
			continue
		}
		ev := link.Event{Kind: link.EventLine, Epoch: epoch, Line: line}
		if err := host.Inbound.Deliver(ctx, ev); err != nil {
			return
		}
	}
}()
go func() { // host write path, can run concurrently
	defer host.Outbound.Close()
	for item := range host.Outbound.C() {
		if item.Epoch == currentEpoch() {
			if _, err := socket.Write(item.Line.ToWire()); err != nil {
				return // the read path reports EventDown
			}
		}
	}
}()
```

### 8.5 Negotiating resume

Resume is automatic when a matching partial exists. Hosts choose the behaviour.

```go
// ResumePolicy's zero value is the default, ResumeAuto(64 << 10).
type ResumePolicy struct {
	// Has unexported fields: mode and overlap.
}

func ResumeAuto(overlap uint32) ResumePolicy // overlap may be 0, which disables it
func ResumeNever() ResumePolicy              // an existing partial is a conflict
func ResumeAsk() ResumePolicy                // emit ResumeDecisionRequired and wait

type ResumeDecision uint8

const (
	DecideResume ResumeDecision = iota
	DecideRestartFromZero
	DecideAbort
)

func (d ResumeDecision) String() string

func (t *Transfer) DecideResume(d ResumeDecision)
```

The policy is a struct with constructors rather than a struct with exported fields, because an overlap of 0 is a valid setting (§7.6, "Overlap off") and so cannot also mean "default". A pending decision appears in `Status`, and `DecisionTimeout` applies (OE-13).

The policy applies to a partial that existed before the transfer started. A transfer always resumes the partial its own earlier attempts left. It is set on `Config.Resume` and overridden per request with `PackRequest.WithResumePolicy`. A decision given before one is asked for is kept and used.

**Held partials.** Under `ResumeAsk`, a held partial (§7.9) also goes to the host, with `PartialInfo.Held` set, if restarting it is safe: `Orphan`, `CorruptSidecar`, `ShorterThanCheckpoint`, `LongerThanSize`, `IdentityMismatch` or `PartialMissing`. The host may restart or abort; `DecideResume` fails the transfer with `Held` and leaves the partial unchanged. A busy, foreign, non-regular, multiply linked, unknown-version or publishing partial is never offered. Under `ResumeAuto` and `ResumeNever` a held partial stays held. This is how a host recovers from a process kill during creation, which leaves `Held(Orphan)` (§7.9). The hold reasons are exported as `HeldNone` to `HeldForeignOwner`.

**Restart.** `DecideRestartFromZero` deletes the partial, its sidecar and any temporary sidecar, through `Store.Restart`, which refuses the same cases. It also refuses, as a storage error, a sidecar it cannot read, since that sidecar may record a finalisation. It reads the sidecar while it holds the partial's lock, so a finalisation recorded before the lock is seen. It unlinks the partial only if the name still holds the locked file. That check and the unlink are separate calls by name, because Linux has no unlink by descriptor, so a local actor that renames another file onto the name between them gets that file deleted. This residual race needs write access to the directory, which already allows deleting the file (SECURITY.md T14). `CancelAndDiscard` deletes the same way. If the sidecar's removal fails after the partial's, what is left is a sidecar alone, held as `PartialMissing`, which a later restart removes. With no partial, a sidecar alone or nothing, Restart first claims the name as a create does: it creates an empty partial exclusively and locks it, then checks and removes the sidecar and removes the claim last. A create writes its first sidecar while it holds its partial's lock, so without the claim Restart could remove a sidecar a concurrent request had just written; with it, that request is held `Busy`. A crash leaves at worst the empty claim, held as `Orphan` or resumed from zero like a crash during creation.

### 8.6 Events

```go
type EventKind uint8

const (
	EventRequested EventKind = iota
	EventQueued
	EventOfferAccepted
	EventOfferRejected
	EventResumeRequested
	EventResumeAccepted
	EventResumeDecisionRequired
	EventConnected
	EventBotNotice
	EventWarning
	EventRetrying
	EventPublicationUnresolved // not terminal, see §6
	EventListening             // passive: Peer is the advertised address and port (M8)
	EventSourceMismatch        // passive: Peer is the connecting address; Refused (M8)
	EventFinished              // always last, derived from the outcome cell
)

func (k EventKind) String() string

// Event is one observation. Kind says which fields are set.
type Event struct {
	Kind             EventKind
	Attempt          uint32             // Requested, Retrying
	QueuePosition    uint32             // Queued, valid if HasQueuePosition
	HasQueuePosition bool               // Queued
	Notice           NoticeText         // Queued (the hint), BotNotice
	Name             policy.SafeName    // OfferAccepted
	Size             uint64             // OfferAccepted
	Mode             TransferMode       // OfferAccepted, Connected
	Rejection        OfferRejection     // OfferRejected
	Position         uint64             // ResumeRequested, ResumeAccepted
	Partial          PartialInfo        // ResumeDecisionRequired
	Peer             netip.AddrPort     // Connected
	Warning          Warning            // Warning
	After            time.Duration      // Retrying
	Cause            ErrorKind          // Retrying
	Unresolved       UnresolvedTransfer // PublicationUnresolved
	Outcome          TerminalState      // Finished
}

type EventItemKind uint8

const (
	ItemSnapshot EventItemKind = iota // first item of every stream
	ItemEvent
	ItemLagged // events were dropped for this subscriber
)

type EventItem struct {
	Kind     EventItemKind
	Snapshot Status // ItemSnapshot
	Event    Event  // ItemEvent
	Missed   uint64 // ItemLagged
}

type Status struct {
	State           PublicState
	PendingDecision *PartialInfo // nil when none
	Progress        Progress
}

type Progress struct {
	Position        uint64 // max(E, A), never moves backwards
	Size            uint64
	OverlapVerified uint64 // V
	NewBytes        uint64 // W
	BytesPerSec     uint64 // based on W
}

type TerminalKind uint8

const (
	TerminalNone TerminalKind = iota // zero value only, never committed
	TerminalCompleted
	TerminalFailed
	TerminalCancelled
	TerminalEndedUnverified
)

type TerminalState struct {
	Kind       TerminalKind
	Completed  Completed          // TerminalCompleted
	Failure    *TransferError     // TerminalFailed
	Partial    PartialDisposition // TerminalCancelled
	Unverified Unverified         // TerminalEndedUnverified
}

func (s TerminalState) Err() error

type Completed struct {
	Path           string
	Size           uint64
	Integrity      IntegrityLevel
	Publication    Publication
	CleanupPending bool
	Attempts       uint32
}

type Unverified struct {
	Path  string // the partial name
	Bytes uint64
}

type PartialDisposition uint8

const (
	PartialKept PartialDisposition = iota
	PartialDiscarded
	PartialDiscardPending
)

type IntegrityLevel uint8

const (
	IntegritySizeOnly           IntegrityLevel = iota // structural only, same-length corruption is undetectable
	IntegrityCRC32Filename                            // untrusted source, accidental corruption only
	IntegrityMD5BotSupplied                           // untrusted source, accidental corruption only
	IntegritySHA256HostSupplied                       // trusted digest
)

type Publication uint8

const (
	PublicationNameUnconfirmed       Publication = iota // directory sync failed or not finished at commit, recovery will retry
	PublicationNameDurabilityUnknown                    // the filesystem does not support directory sync
	PublicationDurable                                  // directory sync succeeded
)
```

### 8.7 Errors

```go
// TransferError is shared and immutable once committed. Do not modify it.
type TransferError struct {
	Kind            ErrorKind
	Retry           RetryClass
	Partial         *PartialInfo // nil when none
	IntentPersisted bool         // recovery may still publish
	// operation, role, and the wrapped cause are unexported
}

func (e *TransferError) Error() string
func (e *TransferError) Unwrap() error // the wrapped cause, such as an *os.PathError

type ErrorKind uint8

const (
	KindInternal ErrorKind = iota
	KindBotDenied
	KindInvalidPack
	KindOfferTimeout
	KindOfferChanged
	KindPolicyRefused
	KindResumeMismatch
	KindAcceptMismatch
	KindAcceptTimeout
	KindConnectFailed
	KindListenTimeout
	KindStalled
	KindEarlyEOF
	KindOverrun
	KindSizeMismatch
	KindHashMismatch
	KindDiskFull
	KindStorage
	KindDurabilityFailed
	KindFinalExists
	KindLinkLost
	KindLinkClosed
	KindLinkStalled
	KindMailboxOverflow
	KindResumeDecisionTimeout
	KindQueueFull         // §7.8 AfterDelay
	KindQueueTimeout      // §7.8 AfterDelay
	KindQueueRemoved      // §7.8 AfterDelay
	KindAlreadyRequested  // §7.8 Resumable, after XDCC CANCEL
	KindClosingConnection // §7.8 Resumable
	KindSizeChanged       // §7.8 Never: offer size differs from the sidecar
	KindHeld              // §7.9: the partial is held for a host decision
)

func (k ErrorKind) String() string

type RetryClass uint8

const (
	RetryNever RetryClass = iota
	RetryResumable
	RetryAfterDelay
)

func (c RetryClass) String() string
```

Callers use `errors.As` with a `*TransferError` target, and `errors.Is` reaches the wrapped OS error.

### 8.8 Security and profile configuration

```go
security := xdcc.DefaultSecurityPolicy() // strict, see SECURITY.md
security.Net = netPolicy                 // *policy.NetPolicy from policy.NewNetPolicy; nil is the default
security.MaxFileSize = 64 << 30
security.AllowUnknownSize = false
security.Passive = xdcc.PassivePolicy{
	Enabled:     true,
	Advertise:   netip.MustParseAddr("203.0.113.5"),
	Bind:        netip.MustParseAddr("0.0.0.0"),
	Ports:       xdcc.PortRange{First: 49160, Last: 49170},
	SourceCheck: xdcc.SourceCheckWarnOnly,
}

client, err := xdcc.NewClient(ctx, xdcc.Config{
	Security:       security,
	DefaultProfile: profile.Standard,
	ProfileFor:     []xdcc.ProfileRule{{Bot: bot, Profile: profile.IrofferDinoex}},
	// ...
})
```

`ProfileFor` is a list of rules rather than a map keyed by nick, because nicks are compared under the server's casemapping, which is known only at run time.

Slow and hostile peers (M9) are bounded by three more `Config` fields, all with safe defaults:

```go
cfg.MinRate = xdcc.MinRate{BytesPerSec: 4 << 10, Window: time.Minute} // zero: off (§7.7)
cfg.Retry.BotBudget, cfg.Retry.BotWindow = 20, time.Hour              // per-bot retries (§7.8)
cfg.OfferRate = policy.RateConfig{Burst: 5, Window: time.Minute, TrackedKeys: 1024} // repeat offers per bot
```

`OfferRate` applies `policy.OfferRateLimiter` to offers that match a request and are not its first (SECURITY.md T9, §10), so a requested bot that floods offers cannot overflow its transfer's mailbox. Unrequested offers are dropped before it, and the first offer for each request always passes.

```go
// Package profile. Fields may be added; write literals with field names.
type BotProfile struct {
	RequestForm  RequestForm
	Ack          xdcc.AckPolicy
	OverlapBytes uint32
	Notices      NoticeRules
}
```

**ACK policy, implemented in M9.** Profiles are not implemented yet. Until they are, the ACK policy is set for a client with `Config.Ack`, and for one request with `PackRequest.WithAckPolicy`, which overrides it. A profile will set the same value.

```go
// AckPolicy's zero value is the default: rule D9, no ACK before data.
type AckPolicy struct {
	Width   AckWidth
	Initial bool // one ACK of the request position before any data
}

func DefaultAckPolicy() AckPolicy // AckPolicy{}

type AckWidth uint8

const (
	AckWidthAuto AckWidth = iota // 4 bytes up to math.MaxUint32, 8 bytes above (D9)
	AckWidth4                    // always 4 bytes; the low word above 4 GiB
	AckWidth8                    // always 8 bytes
)

func (w AckWidth) String() string
```

The values other than the default exist for senders that need them (`PROTOCOL_SPEC.md` §11.4, Q1) and to reproduce the §11.3 cases in tests. `Initial` breaks rule 2 of §10, as KVIrc does on resume, and makes iroffer-dinoex close early on a file over 4 GiB with 4-byte ACKs. No policy can make a transfer complete falsely, because completion is local (§7.5): a sender misled by its ACKs can at worst cut the tail, which ends as a resumable `EarlyEOF`. An unknown `AckWidth` is refused by `NewClient`, and by `Request` with `PolicyRefused`. ACK-less transfers (TSEND, §13) would be a later addition.

## 9. Deployment notes

- **Containers:** active mode only needs outbound TCP. Passive needs a published port range and a correct `Advertise` address. Host networking is simplest. Bridge networks must not rely on any detected address.
- **NAT:** nothing in the library depends on UPnP or `nf_conntrack_irc`. TLS to IRC stops the kernel helper from reading DCC messages, so passive needs real port forwarding [X5].

### 9.1 Passive DCC: container and NAT guide

Passive DCC (`PROTOCOL_SPEC.md` §8) turns the usual direction round: the bot offers port 0, and this host listens and sends the bot an address and port to connect to. Use it only when a bot sends passive offers, as iroffer does with `passive_dcc` or `XDCC OPTION PASSIVE`. Active mode needs nothing from the network but outbound TCP. Passive is off by default, and a passive offer is then refused with `PolicyRefused`.

The library never guesses an address. Each setting means one thing:

| Field | Meaning | Typical value |
|---|---|---|
| `Advertise` | The address the bot connects to, sent in the reply. It must be reachable from the bot. | The public address of the router, or of the host if it has one |
| `Bind` | The local address listened on. Zero means the unspecified address of `Advertise`'s family. | Zero, or a LAN address to listen on one interface only |
| `Ports` | The listening range. Zero means any free port, which only works without a firewall or NAT. | A small range, forwarded or published, such as 49160 to 49170 |
| `SourceCheck` | What to do with a connection from an address other than the offer's | `SourceCheckWarnOnly` (default), or `SourceCheckRequireMatch` when bots send their real address |
| `Timeouts.Listen` | The listener's window | 60 s |

The range needs one port per passive transfer running at once. When every port is taken, the attempt fails with `ListenFailed`, which is retried like other resumable failures.

**Behind a NAT router.** Forward `Ports` (TCP) from the router to this host, set `Advertise` to the router's public address and leave `Bind` zero. If the public address changes, the host updates `Advertise` and creates a new client: a running client keeps its configuration.

**In a container on a bridge network.** Publish the range to the host, such as `-p 49160-49170:49160-49170/tcp` with Docker, and forward it on the router too if the host is behind NAT. `Advertise` is the address the bot sees, never the container's bridge address. `Bind` stays zero, so the listener takes the container's interface. With host networking, no publishing is needed, and the rules for a plain host apply.

**IPv6.** An IPv6 `Advertise` sends the address in text form (`PROTOCOL_SPEC.md` §7.2). Most IPv6 hosts are reachable without NAT, but a host firewall still has to allow the range inbound. `Bind` and `Advertise` must be the same family. Some clients cannot read an IPv6 address in an offer (§7.2), but the reply goes to a bot, not a client, and iroffer reads both.

**What each listener does.** One listener per attempt, on one port of the range. It accepts one connection that passes `SourceCheck`, closes at once, and hands the connection to the transfer. A connection from another address is either accepted with `EventSourceMismatch`, or closed with `EventSourceMismatch` and `Refused` set while the listener keeps waiting, depending on `SourceCheck`. The listener closes when the attempt ends, whatever the reason, and never outlives `Timeouts.Listen`. `EventListening` gives the advertised address and port.

**What it costs.** The bot learns `Advertise` (`SECURITY.md` T18). DCC carries no token on the TCP connection, so the first connection that passes the source check wins (T12). Keep the window short and the range high, and prefer active mode when the bot offers it.
- **Filesystems:** NFS and FUSE may lack `RENAME_NOREPLACE` and locking semantics, and may break FA-1 and FA-2. Failure must be explicit, and M5 tests a matrix. §7.10 states what is claimed where.
- **Single binary:** the library needs no cgo and runs with `CGO_ENABLED=0`, so a host such as Curator stays a static binary.

## 10. Open design items

Decisions needing owner approval are listed in `PROJECT_MEMORY.md`.
