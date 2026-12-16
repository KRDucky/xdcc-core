# M11 sender: irssi

Tier 1 sender container for the M11 interoperability matrix. It runs irssi on a private Docker network against the local ngircd from E1. irssi's own DCC code sends the file. A Perl script only decides when to run `/DCC SEND`, and when to quit.

## Version

| Item | Value |
|---|---|
| Client | irssi 1.4.5 (20231003 1405), Debian package `irssi 1.4.5-1+b5` |
| Base image | `debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0` |
| Packages | `irssi=1.4.5-1+b5` (pinned by the build argument `IRSSI_VERSION`); `tmux` and `python3` at the Debian trixie versions current at build time |
| Recorded at run time | `/out/version.txt`, from `irssi --version` and `dpkg-query` |

## Files

| File | Role |
|---|---|
| `Dockerfile` | Image. Runs as uid 10002 by default; any uid works. |
| `entry.py` | Checks the environment, records the version, starts irssi in a detached tmux session, waits, and maps the result to the exit code. |
| `m11_sender.pl` | irssi autorun script: connect, join, wait for TARGET, `/DCC SEND`, `resend`, `quit`, timeout, event log. |

irssi has no headless mode and needs a terminal, so it runs inside `tmux new-session -d`. Nothing reads the terminal. All control is in the Perl script.

## Build and run

```sh
docker --context default build -t xdcc-m11-irssi docs/research/m11/senders/irssi
docker --context default run --rm --network <net> --user "$(id -u):$(id -g)" \
  -v <dir>:/data:ro -v <outdir>:/out \
  -e IRC_HOST=10.0.0.2 -e IRC_PORT=6667 -e NICK=sender -e CHANNEL='#m11' -e TARGET=receiver \
  -e FILE=/data/file.bin -e MODE=active -e DCC_IP=10.0.0.10 -e DCC_PORTS=40000-40100 -e TIMEOUT_S=600 \
  xdcc-m11-irssi
```

Run with `--user` matching the owner of the `/out` mount. Otherwise the entry point exits 2 because `/out` is not writable. irssi state lives in the container's own `/tmp/sender`.

## How it implements the contract

| Contract point | Implementation |
|---|---|
| Connect | `/CONNECT -nocap -rawlog /out/irssi-rawlog.txt IRC_HOST IRC_PORT "" NICK`. Plain text. `user_name` is NICK. |
| Join CHANNEL | `/JOIN` from the 1 s timer once the server is marked connected. irssi sets `connected` only after its own 001 handling. Its Perl server objects are snapshots, so the script fetches the server again on every tick. |
| Wait for TARGET | `channel_find(CHANNEL)->nick_find(TARGET)` every second. |
| Send, active | `/DCC SEND TARGET FILE`, with `dcc_own_ip = DCC_IP` (also the bind address) and `dcc_port = "<first> <last>"` from DCC_PORTS. |
| Send, passive | `/DCC SEND -passive TARGET FILE`. irssi offers port 0 with a token. |
| DCC RESUME | irssi's DCC code. The script does nothing. |
| `resend` | `PRIVMSG NICK :resend` from TARGET runs the same `/DCC SEND` again. |
| `quit` / TIMEOUT_S | `PRIVMSG NICK :quit` from TARGET, or the TIMEOUT_S timer, writes `status.txt` and runs `/QUIT`. irssi exits 0, and so does the container. |
| Failure | No connection in 60 s, no join in 90 s, or a lost connection: `status.txt` = `error ...`, exit 1. |
| Logs | `/out/version.txt`, `/out/status.txt`, `/out/events.log` (script events plus irssi's `dcc created/connected/closed/destroyed` and `dcc error *` signals with type, address, port, size, transferred), `/out/irssi-rawlog.txt` (raw IRC in both directions). irssi has no separate DCC log. |

Exit codes: 0 = quit or timeout; 1 = client-level failure; 2 = bad environment or `/out` not writable; 3 = not used, since every mode is supported; 4 = irssi crashed or hung past TIMEOUT_S + 120 s.

## What it supports

| Feature | Result |
|---|---|
| Active DCC SEND | Yes. Offer `DCC SEND name <ipv4-as-integer> <port> <size>`. |
| Passive DCC SEND | Yes (`-passive`). Offer `DCC SEND name 16843009 0 <size> <token>`. The address is the constant 1.1.1.1. The token is `rand() % 64`, so it can be 0. Observed tokens were 13 to 55. irssi connects to the address in the receiver's reply. |
| DCC RESUME | Yes, active and passive. Active ACCEPT: `DCC ACCEPT name <port> <pos>`. Passive ACCEPT: `DCC ACCEPT name 0 <pos> <token>`. |
| Overlap resume (resume below the bytes already received) | Accepted: ACCEPT at 16 MiB after 24 MiB had been received. |
| IPv6 active | Yes. The offer carries the IPv6 literal from `dcc_own_ip`, and irssi listens on it. |
| IPv6 passive | Yes. The receiver's IPv6 literal in the reply is used for the outgoing connect. |
| Send pacing | irssi writes 512-byte blocks whenever the socket is writable. It does not wait for ACKs while sending, so there is no window and no fast-send switch. |
| ACKs it accepts | 4-byte big-endian frames only (`dcc_send_read_size` reads 4 bytes into a `guint32`). After the last byte, it closes when one frame equals `transfd & 0xffffffff`. |
| 5 GiB, 4-byte ACKs | Complete, hash OK. irssi closed 41 ms after the last byte. |
| 5 GiB, 8-byte ACKs | Complete, hash OK. Each 8-byte ACK is read as two 4-byte frames. The low half matches `transfd & 0xffffffff`, so the close still comes, but 13.9 s after the last byte (one run). The likely cause is the queue of ACK frames that irssi reads 4 bytes per main-loop callback. It is twice as long with 8-byte ACKs. The cause is not proven. |
| ACKs it sends | Not applicable. The container only sends. |

## Verification

Checked on its own with `../_check/run_check.py`. That script uses a private `--internal` dual-stack Docker network, the E1 `xdcc-e1-ircd` image, and the `_check/recv.py` receiver. Small cells use a 64 MiB file of random bytes. Resume cells cut after 24 MiB, then send `resend` and `DCC RESUME`. The overlap cell resumes at 16 MiB. `big` cells use a 5 GiB random file, which is deleted after the run. Every received file was checked against the source's SHA-256. Run on 2026-12-16; raw records are in `results.csv`.

| Cell | Runs | Outcome | Hash OK | Median MB/s | Sender exit | Data end | Close after last byte (ms) | Offer (ip form/port/token) |
|---|---|---|---|---|---|---|---|---|
| active | 3 | ok x3 | 3/3 | 89 | 0 | FIN | 1 | integer/40000 |
| active-w8 | 3 | ok x3 | 3/3 | 75 | 0 | FIN | 18 | integer/40000 |
| passive | 3 | ok x3 | 3/3 | 81 | 0 | FIN | 0 | integer/0/token 16,33,50 |
| resume | 3 | ok x3 | 3/3 | 87 | 0 | FIN | 0 | integer/40000 |
| resume-overlap | 3 | ok x3 | 3/3 | 91 | 0 | FIN | 0 | integer/40000 |
| passive-resume | 3 | ok x3 | 3/3 | 83 | 0 | FIN | 1 | integer/0/token 33,50,55 |
| ipv6 | 3 | ok x3 | 3/3 | 101 | 0 | FIN | 0 | ipv6-literal/40000 |
| passive-ipv6 | 3 | ok x3 | 3/3 | 84 | 0 | FIN | 0 | integer/0/token 16,39 |
| big-w4 | 1 | ok | 1/1 | 56 | 0 | FIN | 41 | integer/40000 |
| big-w8 | 1 | ok | 1/1 | 47 | 0 | FIN | 13944 | integer/40000 |

`-w8` means the receiver sent 8-byte ACKs; every other cell used 4-byte ACKs. Rates are on one host over a Docker bridge. They compare clients, not networks.

## Notes for COMPATIBILITY.md

- **Q1 (8-byte ACKs above 4 GiB):** irssi tolerates them as a sender. The 5 GiB file completed with both widths. With 8-byte ACKs the close came about 14 s after the last byte, against 41 ms with 4-byte ACKs (one run each).
- **Q5 (request forms):** Not applicable. irssi is not an XDCC bot and answers no `XDCC SEND` request without an extra script.
- **Q7 (overlap resume):** Accepted. irssi answered `DCC ACCEPT` at the requested lower position and sent from there.
- **Q9 (signed integers):** None. Address, port and size are printed unsigned (`%s` for the integer address, `PRIuUOFF_T` for size). The passive placeholder address is the positive constant 16843009.
- **Q10 (NOTICE or channel offers):** None. Every offer was a CTCP in a `PRIVMSG` to the nick.
- **Q13 (zero token in passive offers):** Possible. The token is `rand() % 64`, so roughly 1 offer in 64 carries token 0. None of the 12 observed passive offers did.
- **Q18 (non-zero port with a token):** Not seen. Active offers carry no token. Passive offers and passive ACCEPTs use port 0 with the token.
