# M11 sender: WeeChat

Tier 1 sender container for the M11 interoperability matrix. It runs WeeChat (headless) on a private Docker network against the local ngircd from E1. WeeChat's xfer plugin sends the file. A WeeChat Python script only decides when to run `/dcc send`, and when to quit. It builds on the E1 image (`docs/research/e1/weechat`) and on `run_weechat.py`, which ran `/dcc send` from `-r` commands.

## Version

| Item | Value |
|---|---|
| Client | WeeChat 4.6.3, Debian package `weechat-headless 4.6.3-1` |
| Base image | `debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0` (as in E1) |
| Packages | `weechat-headless`, `weechat-plugins` and `weechat-python`, all `=4.6.3-1` (pinned by the build argument `WEECHAT_VERSION`); `python3` at the Debian trixie version current at build time |
| Recorded at run time | `/out/version.txt`, from `weechat-headless --version` and `dpkg-query` |

## Files

| File | Role |
|---|---|
| `Dockerfile` | Image. Runs as uid 10002 by default; any uid works. |
| `entry.py` | Checks the environment, records the version, refuses `MODE=passive` (exit 3), and starts `weechat-headless --stdout` with the script. Waits, and maps the result to the exit code. |
| `m11_sender.py` | WeeChat Python script: settings, connect, join, wait for TARGET, `/dcc send`, `resend`, `quit`, timeout, event log. |

## Build and run

```sh
docker --context default build -t xdcc-m11-weechat docs/research/m11/senders/weechat
docker --context default run --rm --network <net> --user "$(id -u):$(id -g)" \
  -v <dir>:/data:ro -v <outdir>:/out \
  -e IRC_HOST=10.0.0.2 -e IRC_PORT=6667 -e NICK=sender -e CHANNEL='#m11' -e TARGET=receiver \
  -e FILE=/data/file.bin -e MODE=active -e DCC_IP=10.0.0.10 -e DCC_PORTS=40000-40100 -e TIMEOUT_S=600 \
  xdcc-m11-weechat
```

Run with `--user` matching the owner of the `/out` mount. Otherwise the entry point exits 2 because `/out` is not writable. WeeChat state lives in the container's own `/tmp/sender`.

Optional, outside the contract: `M11_FAST_SEND=0` or `1` sets `xfer.network.fast_send`. The default, on, is what the contract cells use. It exists only for the Q1 runs below.

## How it implements the contract

| Contract point | Implementation |
|---|---|
| Connect | `/server add m11 IRC_HOST/IRC_PORT -notls` (WeeChat 4 defaults to TLS), `nicks` and `username` = NICK, `autoreconnect off`, then `/connect`. |
| Join CHANNEL | `autojoin` = CHANNEL. A 1 s timer confirms our own nick in the `irc_nick` infolist. |
| Wait for TARGET | The same timer looks TARGET up in the `irc_nick` infolist for `m11,CHANNEL`. |
| Send, active | `/dcc send TARGET FILE` in the server buffer, with `xfer.network.own_ip = DCC_IP` and `xfer.network.port_range = DCC_PORTS`. |
| Send, passive | Not supported. The entry point writes `/out/unsupported.txt` and exits 3 before WeeChat starts. `/dcc send` always listens and offers an address and port. WeeChat 4.6 only *answers* passive offers as a receiver (`file_recv_passive`, the token form of `DCC SEND` in `irc.so`). |
| DCC RESUME | WeeChat's xfer plugin. The script does nothing. |
| `resend` | `PRIVMSG NICK :resend` from TARGET (signal `m11,irc_in2_privmsg`, parsed with `irc_message_parse`) runs `/dcc send` again. |
| `quit` / TIMEOUT_S | `PRIVMSG NICK :quit` from TARGET, or the TIMEOUT_S timer, writes `status.txt` and runs `/quit -yes`. WeeChat exits 0, and so does the container. |
| Failure | No connection in 60 s, no join in 90 s, or `irc_server_disconnected`: `status.txt` = `error ...`, exit 1. |
| Logs | `/out/version.txt`, `/out/status.txt`, `/out/events.log` (script events plus every `xfer_*` signal with type, status, size, pos, ack, start_resume, port, token, fast_send, blocksize), `/out/weechat-logs/` (logger, including `core.weechat` with the xfer messages and the server buffer), `/out/weechat-stdout.log`. WeeChat has no separate DCC log. |

Exit codes: 0 = quit or timeout; 1 = client-level failure; 2 = bad environment or `/out` not writable; 3 = `MODE=passive`, which is unsupported; 4 = WeeChat crashed or hung past TIMEOUT_S + 120 s.

## What it supports

| Feature | Result |
|---|---|
| Active DCC SEND | Yes. Offer `DCC SEND name <ipv4-as-integer> <port> <size>`, no token. |
| Passive DCC SEND | No (exit 3, see above). |
| DCC RESUME | Yes. ACCEPT: `DCC ACCEPT name <port> <pos>`. |
| Overlap resume | Accepted: ACCEPT at 16 MiB after about 25 MiB had been received. |
| IPv6 active | Yes. The offer carries the IPv6 literal from `own_ip`, and WeeChat listens on it. |
| Send pacing | `xfer.network.fast_send` is on by default: blocks of 65536 bytes are sent without waiting for ACKs. The send runs in a forked child, so the parent's xfer infolist reports `ack=0` throughout. |
| ACKs it accepts | 4-byte frames only (`recv(..., 4)` into a `uint32_t`, `ntohl`). The child closes as done when `ack >= size`. If that never happens, it closes 2 s after the last byte "if no ACK was received" (`xfer-dcc.c`). |
| 5 GiB, fast send on (default) | Complete with both ACK widths. The 32-bit ACK can never reach a 5 GiB size, so the close is the 2 s fallback in both cases: 2.1 s and 3.0 s after the last byte. |
| 5 GiB, fast send off | Fails at exactly 4 GiB with either ACK width. With fast send off, the child sends the next block only while `pos <= ack`. The 32-bit `ack` can never exceed a position above 4 GiB, so sending stops at 4294967296 bytes. The receiver stalls, and WeeChat marks the transfer failed when the receiver gives up. Below 4 GiB, 8-byte ACKs keep it moving: it drains every queued frame and keeps the last, which is a low word. |
| ACKs it sends | Not applicable. The container only sends. |

## Verification

Checked on its own with `../_check/run_check.py`. That script uses a private `--internal` dual-stack Docker network, the E1 `xdcc-e1-ircd` image, and the `_check/recv.py` receiver. Small cells use a 64 MiB file of random bytes. Resume cells cut after 24 MiB, then send `resend` and `DCC RESUME`. The overlap cell resumes at 16 MiB. `big` cells use a 5 GiB random file, which is deleted after the run. Every received file was checked against the source's SHA-256. Run on 2026-12-16; raw records are in `results.csv`.

| Cell | Runs | Outcome | Hash OK | Median MB/s | Sender exit | Data end | Close after last byte (ms) | Offer (ip form/port/token) |
|---|---|---|---|---|---|---|---|---|
| active | 3 | ok x3 | 3/3 | 3707 | 0 | FIN | 1 | integer/40000 |
| active-w8 | 3 | ok x3 | 3/3 | 3862 | 0 | FIN | 1 | integer/40000 |
| passive | 3 | unsupported x3 | n/a | - | 3 | - | - | - |
| resume | 3 | ok x3 | 3/3 | 808 | 0 | FIN | 42 | integer/40000 |
| resume-overlap | 3 | ok x3 | 3/3 | 2862 | 0 | FIN | 2 | integer/40000 |
| passive-resume | 3 | unsupported x3 | n/a | - | 3 | - | - | - |
| ipv6 | 3 | ok x3 | 3/3 | 3898 | 0 | FIN | 1 | ipv6-literal/40000 |
| passive-ipv6 | 3 | unsupported x3 | n/a | - | 3 | - | - | - |
| big-w4 | 1 | ok | 1/1 | 178 | 0 | FIN | 2136 | integer/40000 |
| big-w8 | 1 | ok | 1/1 | 180 | 0 | FIN | 2985 | integer/40000 |
| big-w4-nofast | 1 | FAIL: short transfer, 4294967296 of 5368709120 bytes | 0/1 | 32 | 0 | STALL | - | integer/40000 |
| big-w8-nofast | 1 | FAIL: short transfer, 4294967296 of 5368709120 bytes | 0/1 | 32 | 0 | STALL | - | integer/40000 |

`-w8` means the receiver sent 8-byte ACKs; every other cell used 4-byte ACKs. `-nofast` cells ran with `M11_FAST_SEND=0`. Rates are on one host over a Docker bridge. They compare clients, not networks.

## Notes for COMPATIBILITY.md

- **Q1 (8-byte ACKs above 4 GiB):** With the default fast send, ACKs do not affect the transfer. Both widths completed 5 GiB, and the close is the 2 s no-ACK fallback either way. This matches E1. With fast send off, WeeChat cannot send past 4 GiB at all. Both `big-w4-nofast` and `big-w8-nofast` stalled at 4294967296 bytes, because the 32-bit ACK gates sending. That is a WeeChat sender limit regardless of ACK width, not an 8-byte ACK problem. Fast send is the default.
- **Q5 (request forms):** Not applicable. WeeChat is not an XDCC bot and answers no `XDCC SEND` request without an extra script.
- **Q7 (overlap resume):** Accepted. ACCEPT came at the requested lower position, and the file hash-checked.
- **Q9 (signed integers):** None. The address is the unsigned 32-bit integer, and the size is unsigned.
- **Q10 (NOTICE or channel offers):** None. Every offer was a CTCP in a `PRIVMSG` to the nick.
- **Q13 (zero token in passive offers):** Not applicable as a sender: WeeChat makes no passive offers.
- **Q18 (non-zero port with a token):** Not seen. Active offers carry no token.
