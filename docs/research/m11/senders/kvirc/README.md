# M11 sender: KVIrc

Tier 1 sender container for the M11 interoperability matrix. It runs the KVIrc Qt client under Xvfb on a private Docker network against the local ngircd from E1. KVIrc's own DCC module sends the file. A KVS script (KVIrc's scripting language), started with `kvirc -e "parse ..."`, only decides when to run `dcc.send` or `dcc.rsend -z`, and when to quit. There is no screen scraping and no simulated input.

## Version

| Item | Value |
|---|---|
| Client | KVIrc 5.2.6 'Quasar' (sources date 20160102, built 2025-01-08), Debian package `kvirc 4:5.2.6-2+b1` |
| Base image | `debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0` |
| Packages | `kvirc=4:5.2.6-2+b1` and `kvirc-data=4:5.2.6-2` (pinned; `KVIRC_VERSION` build argument); `xvfb` and `python3` at the Debian trixie versions current at build time |
| Recorded at run time | `/out/version.txt`, from `kvirc --version` and `dpkg-query` |

## Files

| File | Role |
|---|---|
| `Dockerfile` | Image. Runs as uid 10002 by default; any uid works. |
| `entry.py` | Checks the environment, records the version, and prepares a KVIrc settings directory (see below). Starts Xvfb and `kvirc -f -n <rc> -e "parse -e /opt/m11/m11_sender.kvs"`, waits, and maps the result to the exit code. |
| `m11_sender.kvs` | KVS script: DCC options, connect, join, wait for TARGET, `dcc.send` or `dcc.rsend -z`, `resend`, `quit`, timeout, event log. |

## Headless start

A fresh KVIrc opens a modal Setup Wizard and never reaches the script. The entry point avoids it without touching the GUI. Reading `KviApplication_setup.cpp` (Debian source package) shows that KVIrc skips setup when two conditions hold. First, the rc file names an existing, writable `LocalKvircDirectory` that has a `config/` subdirectory. Second, its `SourcesDate` is a number at least `0x20080324`. KVIrc stores this as the *decimal* value of the hex date, so 5.2.6 needs `SourcesDate=538312962` (`0x20160102`); the string `20160102` is too small. The entry point writes that rc file and passes it with `-n`. It also writes a `config/main.kvc` that turns off the "Update Default Scripts" question and the server-list dialog. The DCC options in `main.kvc` were *not* applied, for reasons not investigated. The script therefore sets them at run time with `option`.

## Build and run

```sh
docker --context default build -t xdcc-m11-kvirc docs/research/m11/senders/kvirc
docker --context default run --rm --network <net> --user "$(id -u):$(id -g)" \
  -v <dir>:/data:ro -v <outdir>:/out \
  -e IRC_HOST=10.0.0.2 -e IRC_PORT=6667 -e NICK=sender -e CHANNEL='#m11' -e TARGET=receiver \
  -e FILE=/data/file.bin -e MODE=active -e DCC_IP=10.0.0.10 -e DCC_PORTS=40000-40100 -e TIMEOUT_S=600 \
  xdcc-m11-kvirc
```

Run with `--user` matching the owner of the `/out` mount. Otherwise the entry point exits 2 because `/out` is not writable. KVIrc state lives in the container's own `/tmp/sender`. D-Bus and i18n warnings on stdout are harmless.

Optional, outside the contract: `M11_FAST_SEND=0` or `1` sets `boolUseFastDccSend`. The default, 1, is what the contract cells use. It exists only for the Q1 runs below.

## How it implements the contract

| Contract point | Implementation |
|---|---|
| DCC options | `option boolUserDefinedPortRange 1`, `uintDccMinPort`/`uintDccMaxPort` from DCC_PORTS. |
| Connect | `server -q=NICK IRC_HOST IRC_PORT` (plain text unless `-s`). Username and real name come from `main.kvc`. |
| Join CHANNEL | `join` in the `OnIRC` event (login complete). The 1 s timer confirms the channel window exists. |
| Wait for TARGET | `$chan.ison(TARGET, $channel(CHANNEL))` every second. |
| Send, active | `dcc.send -i=DCC_IP TARGET FILE`. `-i` binds the listening socket to DCC_IP, and the offer advertises it. |
| Send, passive | `dcc.rsend -z TARGET FILE`, the "mIRC zero port" form. The offer carries port 0 and a token, and KVIrc connects to the receiver's reply. |
| DCC RESUME | KVIrc's DCC module, with its defaults: `boolAcceptMismatchedPortDccResumeRequests = 0`, `boolAcceptBrokenFileNameDccResumeRequests = 1`. The script does nothing. |
| `resend` | `PRIVMSG NICK :resend` from TARGET (`OnQueryMessage`) runs the same command again. |
| `quit` / TIMEOUT_S | `PRIVMSG NICK :quit` from TARGET, or the TIMEOUT_S timer, writes `status.txt`, runs `quit`, then `quit -q` after 2 s, which ends KVIrc. If KVIrc still runs 15 s after `status.txt` is written, the entry point terminates it. |
| Failure | No connection in 60 s, no join in 90 s, or `OnIRCConnectionTerminated`: `status.txt` = `error ...`, exit 1. |
| Logs | `/out/version.txt`, `/out/status.txt`, `/out/events.log` (script events plus `OnDCCFileTransferConnectionInProgress/Begin/Success/Failed` with session id, file, bytes, status and KVIrc's failure reason), `/out/kvirc-logs/` (KVIrc's console log), `/out/kvirc-stdout.log`, `/out/xvfb.log`. KVIrc has no separate DCC log. |

Exit codes: 0 = quit or timeout; 1 = client-level failure; 2 = bad environment or `/out` not writable; 3 = not used, since every mode is supported; 4 = KVIrc crashed or hung past TIMEOUT_S + 120 s. A DCC transfer that KVIrc itself aborts, for example on an ACK error, is not a container failure. The container still exits 0, and the failure appears in `events.log` and on the receiver side.

## What it supports

| Feature | Result |
|---|---|
| Active DCC SEND | Yes. Offer `DCC SEND name <ipv4-as-integer> <port> <size>`, no token. |
| Passive DCC SEND | Yes (`dcc.rsend -z`). Offer `DCC SEND name 2130706433 0 <size> <token>`: the address is a hard-coded 127.0.0.1. The token is a counter from `DccBroker::addZeroPortTag()` that starts at 1 per KVIrc run, so it is never 0. |
| DCC RESUME | Yes, active and passive. Active ACCEPT: `DCC ACCEPT name <port> <pos>`. Passive ACCEPT: `DCC ACCEPT name 0 <pos> <token>`. |
| Overlap resume | Accepted: ACCEPT at 16 MiB after about 24 MiB had been received. KVIrc then reported success for the 48 MiB it sent. |
| IPv6 active | Yes. `-i=<IPv6>` binds the listener there, and the offer carries the IPv6 literal. |
| IPv6 passive | Yes. The offer still says 127.0.0.1. KVIrc connects to the IPv6 literal in the receiver's reply. |
| Send pacing | `boolUseFastDccSend = 1` by default: KVIrc sends `uintDccSendPacketSize` (16384) blocks without waiting for ACKs. With fast send off, it sends the next block only when the last ACK equals the file position. |
| ACKs it accepts | 4-byte frames only (`DccSendThread` in `DccFileTransfer.cpp`). An ACK above the file position, or one that goes *down*, is an "Acknowledge error" and aborts the transfer. The exception is files of 4 GiB or more, where a decrease is counted as a 32-bit wrap. Success requires the 32-bit `uLastAck >= size`. |
| ACKs it sends | Not applicable. The container only sends. |

## Verification

Checked on its own with `../_check/run_check.py`. That script uses a private `--internal` dual-stack Docker network, the E1 `xdcc-e1-ircd` image, and the `_check/recv.py` receiver. Small cells use a 64 MiB file of random bytes. Resume cells cut after 24 MiB, then send `resend` and `DCC RESUME`. The overlap cell resumes at 16 MiB. `big` cells use a 5 GiB random file, which is deleted after the run. Every received file was checked against the source's SHA-256. Run on 2026-12-16; raw records are in `results.csv`.

| Cell | Runs | Outcome | Hash OK | Median MB/s | Sender exit | Data end | Close after last byte (ms) | Offer (ip form/port/token) |
|---|---|---|---|---|---|---|---|---|
| active | 3 | ok x3 | 3/3 | 290 | 0 | FIN | 200 | integer/40000 |
| active-w8 | 3 | FAIL: short transfer, 267696 of 67108864 bytes; FAIL: short transfer, 269880 of 67108864 bytes x2 | 0/3 | 382 | 0 | FIN | - | integer/40000 |
| passive | 3 | ok x3 | 3/3 | 201 | 0 | FIN | 200 | integer/0/token 1 |
| resume | 3 | ok x3 | 3/3 | 193 | 0 | FIN | 200 | integer/40000 |
| resume-overlap | 3 | ok x3 | 3/3 | 228 | 0 | FIN | 200 | integer/40000 |
| passive-resume | 3 | ok x3 | 3/3 | 190 | 0 | FIN | 200 | integer/0/token 1 |
| ipv6 | 3 | ok x3 | 3/3 | 502 | 0 | FIN | 100 | ipv6-literal/40000 |
| passive-ipv6 | 3 | ok x3 | 3/3 | 293 | 0 | FIN | 200 | integer/0/token 1 |
| big-w4 | 1 | ok | 1/1 | 80 | 0 | TIMEOUT_AFTER_FULL | 30030 | integer/40000 |
| big-w8 | 1 | ok | 1/1 | 81 | 0 | TIMEOUT_AFTER_FULL | 30030 | integer/40000 |
| big-w4-nofast | 1 | FAIL: short transfer, 4294967296 of 5368709120 bytes | 0/1 | 49 | 0 | STALL | - | integer/40000 |
| big-w8-nofast | 1 | FAIL: short transfer, 4294983674 of 5368709120 bytes | 0/1 | 46 | 0 | STALL | - | integer/40000 |

`-w8` means the receiver sent 8-byte ACKs; every other cell used 4-byte ACKs. `-nofast` cells ran with `M11_FAST_SEND=0`. Rates are on one host over a Docker bridge. They compare clients, not networks.

## Notes for COMPATIBILITY.md

- **Q1 (8-byte ACKs above 4 GiB):** KVIrc does **not** tolerate them as a sender, and above 4 GiB it never reports success with either width:
  - 8-byte ACKs on a 64 MiB file: "Acknowledge error" after about 260 KB, 3 of 3 runs. The first 4-byte frame KVIrc reads is the zero high word. That value is below the last ACK, so KVIrc treats it as a decreasing ACK and aborts.
  - 5 GiB with fast send (default), either width: every byte arrives and hash-checks, but KVIrc keeps the connection open. Its success test compares the 32-bit last ACK with the 64-bit size, so it never passes. The receiver closed after its 30 s grace, and KVIrc logged "Remote end has closed the connection" as a failed transfer. A receiver that waits for the sender to close would hang until a timeout. For 8-byte ACKs on a 4 GiB-plus file, KVIrc's wrap handling (`bAckHack`) counts each decrease as a 32-bit wrap instead of failing.
  - 5 GiB with fast send off: stalls at 4 GiB. Sending gates on the 32-bit last ACK equalling the 64-bit file position, which cannot hold past 4 GiB (4294967296 bytes with 4-byte ACKs, 4294983674 with 8-byte ACKs).
- **Q5 (request forms):** Not applicable. KVIrc is not an XDCC bot and answers no `XDCC SEND` request without an extra script.
- **Q7 (overlap resume):** Accepted. ACCEPT came at the requested lower position, and the file hash-checked.
- **Q9 (signed integers):** None seen. The passive placeholder is the positive 2130706433.
- **Q10 (NOTICE or channel offers):** None. Every offer was a CTCP in a `PRIVMSG` to the nick.
- **Q13 (zero token in passive offers):** Not from KVIrc. Tokens count up from 1 in each KVIrc run. Observed: 1 on every first offer, and 2 on the re-offer in passive-resume cells. A receiver that keys passive sessions by token alone would see the same token from every new KVIrc process.
- **Q18 (non-zero port with a token):** Not seen. Active offers carry no token. Passive offers use port 0 with the token.
