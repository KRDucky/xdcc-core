# M11 sender: HexChat

Tier 1 sender container for the M11 interoperability matrix. It runs the HexChat GTK client under Xvfb on a private Docker network against the local ngircd from E1. HexChat's own DCC code sends the file. A HexChat Python plugin only decides when to run `/DCC SEND` or `/DCC PSEND`, and when to quit. There is no screen scraping and no simulated input.

## Version

| Item | Value |
|---|---|
| Client | HexChat 2.16.2, Debian package `hexchat 2.16.2-1+b6` |
| Base image | `debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0` |
| Packages | `hexchat=2.16.2-1+b6`, `hexchat-python3=2.16.2-1+b6`, `hexchat-common=2.16.2-1` (pinned; `HEXCHAT_VERSION` build argument); `xvfb` and `python3` at the Debian trixie versions current at build time |
| Recorded at run time | `/out/version.txt`, from `hexchat --version` and `dpkg-query` |

## Files

| File | Role |
|---|---|
| `Dockerfile` | Image. Runs as uid 10002 by default; any uid works. |
| `entry.py` | Checks the environment, records the version, refuses an IPv6 `DCC_IP` (exit 3), and writes a minimal `hexchat.conf`. Starts Xvfb and `hexchat -a -d <cfgdir>`, waits, and maps the result to the exit code. |
| `m11_sender.py` | HexChat Python plugin, autoloaded from `<cfgdir>/addons`: connect, join, wait for TARGET, `/DCC SEND` or `/DCC PSEND`, `resend`, `quit`, timeout, event log. |

## Build and run

```sh
docker --context default build -t xdcc-m11-hexchat docs/research/m11/senders/hexchat
docker --context default run --rm --network <net> --user "$(id -u):$(id -g)" \
  -v <dir>:/data:ro -v <outdir>:/out \
  -e IRC_HOST=10.0.0.2 -e IRC_PORT=6667 -e NICK=sender -e CHANNEL='#m11' -e TARGET=receiver \
  -e FILE=/data/file.bin -e MODE=active -e DCC_IP=10.0.0.10 -e DCC_PORTS=40000-40100 -e TIMEOUT_S=600 \
  xdcc-m11-hexchat
```

Run with `--user` matching the owner of the `/out` mount. Otherwise the entry point exits 2 because `/out` is not writable. HexChat state lives in the container's own `/tmp/sender`. An arbitrary uid without a passwd entry only causes a GLib warning.

Optional, outside the contract: `M11_FAST_SEND=0` or `1` sets `dcc_fast_send`. The default, 1, is what the contract cells use. It exists only for the Q1 runs below.

## How it implements the contract

| Contract point | Implementation |
|---|---|
| Configuration | `hexchat.conf`: `irc_nick1` and `irc_user_name` = NICK, `dcc_ip` = DCC_IP, `dcc_ip_from_server = 0`, `dcc_port_first`/`dcc_port_last` from DCC_PORTS. It also sets `gui_slist_skip = 1` and turns off the join/quit dialogs and the DCC windows, so no dialog waits for input. |
| Connect | `/SERVER -insecure IRC_HOST IRC_PORT`. HexChat 2.16's `/SERVER` uses TLS unless told otherwise. Without `-insecure` it sends a TLS ClientHello to the plain-text ircd and hangs before registering. |
| Join CHANNEL | `/JOIN` from the 1 s timer after numeric 001, retried every 10 s until our nick is in the channel's user list. |
| Wait for TARGET | `find_context(channel=CHANNEL).get_list("users")` every second. |
| Send, active | `/DCC SEND TARGET FILE`. |
| Send, passive | `/DCC PSEND TARGET FILE`. HexChat offers port 0 with a token. |
| IPv6 DCC_IP | Refused: `/out/unsupported.txt` and exit 3. HexChat's DCC is IPv4-only: `AF_INET` sockets and a 32-bit address in the offer. In the check, an IPv6 `dcc_ip` did not fail. `dcc_get_my_address` only takes an IPv4 answer, so HexChat silently offered the IRC connection's local IPv4 address. The receiver then connected over IPv4, so a "v6" cell would have passed over IPv4. |
| DCC RESUME | HexChat's DCC code. The plugin does nothing. |
| `resend` | `PRIVMSG NICK :resend` from TARGET (`hook_server("PRIVMSG")`) runs the same `/DCC SEND` or `/DCC PSEND` again. |
| `quit` / TIMEOUT_S | `PRIVMSG NICK :quit` from TARGET, or the TIMEOUT_S timer, writes `status.txt`, runs `/QUIT`, then `/TIMER 2 KILLALL`. HexChat exits 0, and so does the container. Calling `/KILLALL` directly inside a plugin callback crashed HexChat with SIGSEGV during unload. Going through HexChat's own `/TIMER` avoids that. If HexChat still runs 15 s after `status.txt` is written, the entry point terminates it. |
| Failure | No connection in 60 s, no join in 90 s, or the `Disconnected` event: `status.txt` = `error ...`, exit 1. |
| Logs | `/out/version.txt`, `/out/status.txt`. `/out/events.log` holds plugin events plus HexChat's DCC text events (`DCC SEND Offer/Connect/Complete/Failed/Abort`, `DCC RESUME Request`, `DCC Stall`, `DCC Timeout`, ...), each with a snapshot of HexChat's `dcc` list (type, status, port, size, pos, resume, cps). `/out/hexchat-raw-in.log` holds every incoming raw IRC line. `/out/hexchat-logs/` holds HexChat's text logs; `/out/hexchat-stdout.log` and `/out/xvfb.log` are also kept. HexChat has no separate DCC log. |

Exit codes: 0 = quit or timeout; 1 = client-level failure; 2 = bad environment or `/out` not writable; 3 = IPv6 `DCC_IP`, which is unsupported; 4 = HexChat crashed or hung past TIMEOUT_S + 120 s.

## What it supports

| Feature | Result |
|---|---|
| Active DCC SEND | Yes. Offer `DCC SEND name <ipv4-as-integer> <port> <size>`, no token. |
| Passive DCC SEND | Yes (`/DCC PSEND`). Offer `DCC SEND name 199 0 <size> <token>`. The address is the literal `199`, the known HexChat placeholder (see the `hexchat-like` profile). The token comes from `new_id()`: it starts at a random 1 to 255 and then counts up, so it is never 0 in practice. |
| DCC RESUME | Yes, active and passive. Active ACCEPT: `DCC ACCEPT name <port> <pos>`. Passive ACCEPT: `DCC ACCEPT name 0 <pos> <token>`. |
| Overlap resume | Accepted: ACCEPT at 16 MiB after 24 MiB had been received. |
| IPv6 | No: exit 3 for an IPv6 `DCC_IP`. A passive offer answered with an IPv6 address also cannot work, because the outgoing socket is `AF_INET`. The `ipv6` and `passive-ipv6` cells therefore end in exit 3. The silent IPv4 fallback was seen in a check run made before the refusal was added: with `DCC_IP` set to an IPv6 address, the offer carried the IRC socket's IPv4 address as an integer. |
| Send pacing | `dcc_fast_send = 1` by default: HexChat sends `dcc_blocksize` (1024) blocks without waiting for ACKs. With fast send off, it sends the next block only when `ack >= pos & 0xffffffff`. |
| ACKs it accepts | 4-byte frames only (`dcc_handle_new_ack` takes 4 bytes into a `guint32`). It is done when all data is sent and `ack >= size & 0xffffffff`, so it compares low words above 4 GiB. |
| ACKs it sends | Not applicable. The container only sends. |

## Verification

Checked on its own with `../_check/run_check.py`. That script uses a private `--internal` dual-stack Docker network, the E1 `xdcc-e1-ircd` image, and the `_check/recv.py` receiver. Small cells use a 64 MiB file of random bytes. Resume cells cut after 24 MiB, then send `resend` and `DCC RESUME`. The overlap cell resumes at 16 MiB. `big` cells use a 5 GiB random file, which is deleted after the run. Every received file was checked against the source's SHA-256. Run on 2026-12-16; raw records are in `results.csv`.

| Cell | Runs | Outcome | Hash OK | Median MB/s | Sender exit | Data end | Close after last byte (ms) | Offer (ip form/port/token) |
|---|---|---|---|---|---|---|---|---|
| active | 3 | ok x3 | 3/3 | 143 | 0 | FIN | 41 | integer/40000 |
| active-w8 | 3 | ok x3 | 3/3 | 129 | 0 | FIN | 41 | integer/40000 |
| passive | 3 | ok x3 | 3/3 | 166 | 0 | FIN | 42 | integer/0/token 105,191,72 |
| resume | 3 | ok x3 | 3/3 | 156 | 0 | FIN | 0 | integer/40000 |
| resume-overlap | 3 | ok x3 | 3/3 | 153 | 0 | FIN | 42 | integer/40000 |
| passive-resume | 3 | ok x3 | 3/3 | 164 | 0 | FIN | 0 | integer/0/token 140,189,217 |
| ipv6 | 3 | unsupported x3 | n/a | - | 3 | - | - | - |
| passive-ipv6 | 3 | unsupported x3 | n/a | - | 3 | - | - | - |
| big-w4 | 1 | ok | 1/1 | 107 | 0 | FIN | 42 | integer/40000 |
| big-w8 | 1 | ok | 1/1 | 128 | 0 | FIN | 0 | integer/40000 |
| big-w4-nofast | 1 | ok | 1/1 | 62 | 0 | FIN | 0 | integer/40000 |
| big-w8-nofast | 1 | ok | 1/1 | 62 | 0 | FIN | 0 | integer/40000 |

`-w8` means the receiver sent 8-byte ACKs; every other cell used 4-byte ACKs. `-nofast` cells ran with `M11_FAST_SEND=0`. Rates are on one host over a Docker bridge. They compare clients, not networks.

## Notes for COMPATIBILITY.md

- **Q1 (8-byte ACKs above 4 GiB):** HexChat tolerates them as a sender. 5 GiB completed with hash OK for 4- and 8-byte ACKs, with fast send on (default) and off. With fast send off and 8-byte ACKs, each 8-byte ACK reads as two 4-byte frames, and the low half passes the `ack >= pos & 0xffffffff` gate. All four 5 GiB runs ended with HexChat's own "DCC SEND Complete".
- **Q5 (request forms):** Not applicable. HexChat is not an XDCC bot and answers no `XDCC SEND` request without an extra script.
- **Q7 (overlap resume):** Accepted. ACCEPT came at the requested lower position (16 MiB after 24 MiB), and the file hash-checked. Not tested: resume combined with 8-byte ACKs. From the source, HexChat's "BitchX fix" (`ack < resumable` turns on `ackoffset`, for files up to 4 GiB) could misread the zero high word as an offset ACK and close early.
- **Q9 (signed integers):** None. The address is printed with `%u`, the size unsigned. The passive placeholder is `199`.
- **Q10 (NOTICE or channel offers):** None. Every offer was a CTCP in a `PRIVMSG` to the nick.
- **Q13 (zero token in passive offers):** Not from HexChat. Tokens start at a random 1 to 255 and count up. Observed tokens on 9 passive offers: 72 to 218.
- **Q18 (non-zero port with a token):** Not seen. Active offers carry no token. Passive offers use port 0 with the token.
