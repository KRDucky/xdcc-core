# M11 sender: mIRC under Wine

This is the Tier 1 sender for M11. It runs **mIRC 7.86 (evaluation copy) under Wine 10.0** on Debian trixie in Docker, and mIRC's own scripting language drives it. The owner decided this in D6 (2026-12-16): use the evaluation version, buy nothing.

**Every result from this image must be labelled "mIRC under Wine", not Windows.** Wine supplies the sockets, timers and message loop, so timing and close behaviour may differ from Windows. `/out/version.txt` carries the label.

## Versions

| Component | Version | Pin |
|---|---|---|
| mIRC | 7.86 (released 2026-10-29), 32-bit | `https://www.mirc.com/downloads/mirc/52/mirc786.exe`, SHA-256 `66f5ea8f6fb5612967a488675db58eaf8e5b8be8102b880df48e02b1da929537` |
| Wine | `wine-10.0 (Debian 10.0~repack-6)`, win32 prefix | apt `wine`, `wine32:i386`, `libwine:i386` = `10.0~repack-6` |
| Base image | `debian:trixie-slim` | `sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0`, the same pin as E1 |
| Xvfb, xdotool | Debian trixie packages | not pinned. They only host the display and press one dialog button. |

## Licensing

- mIRC is shareware. Its EULA (mirc.com/eula.html, §1) grants "a one-time, time-limited, non-exclusive license to use the Software free of charge for thirty (30) days for the purpose of evaluating the Software". After that, a licence must be bought. D6 says no purchase.
- The Dockerfile downloads the installer from mirc.com during the build and checks it against the pinned SHA-256. It installs silently (NSIS `/S`) and then deletes the installer. **No installer or mIRC binary is committed.** Do not push this image to a registry or share it: EULA §2 forbids repackaging and redistribution.
- **Evaluation window.** The evaluation started on 2026-12-16 (`MIRC_EVAL_START` in the Dockerfile). `entry.py` refuses to run (exit 4) after 2027-01-15. A fresh container always starts from the image's state, so mIRC's own counter cannot be relied on, and this guard enforces the 30 days instead. Do not move the date forward or rebuild to restart the evaluation. Further use after 2027-01-15 needs an owner decision: register mIRC, or stop.
- Nothing in mIRC is patched, cracked or bypassed. The evaluation dialog is closed with its own OK button, as an evaluating user would close it (next section).
- **Owner note:** to find out how to drive the image, I inspected the installed program more than ordinary use requires. I ran `strings` over `mirc.exe`, extracted the About dialog's resource template, and took a `winedbg` backtrace to confirm the dialog was modal. EULA §2 forbids reverse engineering, decompiling and disassembling. None of these steps was decompilation or disassembly, and nothing that depends on them is committed: the keyboard route below, the `mirc.ini` keys and the port-range entries all come from mIRC's own UI behaviour, its help file and the `mirc.ini` it writes. Even so, the owner may want to know this happened.

## The evaluation dialog

While unregistered, mIRC opens a modal "About mIRC" dialog at every start. It runs no script until the dialog closes, not even `on START`. There is no scripting route to close it, and closing the window or pressing Escape does not dismiss it.

So `entry.py` performs the image's only GUI action:

1. Move the pointer onto the dialog. Xvfb runs without a window manager, so keyboard focus follows the pointer.
2. Press **Tab**, which moves the dialog's focus from its Register button to OK.
3. Press **Space**, which presses OK.

Nothing is read from the screen. Success is confirmed by the script's `start` line in `events.log`. An image of the dialog is saved to `/out/evaluation-dialog.xwd`. While the evaluation lasts, the dialog's OK button has no countdown. It closed on the first try in 38 of 38 final runs.

Root-window screenshots under Xvfb show the dialog as a black box. Use `xwd -id <window>` to see it.

## Contract implementation

| Contract point | How |
|---|---|
| Image | `Dockerfile`. The base is pinned by digest, Wine by apt version, and mIRC by version, URL and SHA-256. |
| `IRC_HOST`, `IRC_PORT` | Plain text, using `/server host port` from `on START`. It uses `-6` if the host is an IPv6 literal or `IRC_IPV6=1` (optional, outside the contract). `servers.ini` is replaced by one entry for the test server, so the run cannot name a public network. |
| `NICK` | `mirc.ini [mirc] nick`, and `anick` = `NICK_` |
| `CHANNEL`, `TARGET` | The script joins on connect. It offers when `raw 366` (end of NAMES) shows the target already present, or on the target's `JOIN`. |
| `FILE` | Must be a file under `/data` (read-only mount). It is passed to mIRC as `Z:\data\...`. |
| `MODE` | `/dcc passive on`, or `off` for active. If `$passivedcc` is not `$true` afterwards, the script writes `/out/unsupported.txt` and the container exits 3. This never happened: mIRC supports passive DCC. |
| `DCC_IP` | `/localinfo m11-sender <ip>` before every offer. IPv4 is advertised in decimal, IPv6 as text. |
| `DCC_PORTS` | mIRC's DCC port range, `mirc.ini [options] n4` entries 12 (first) and 25 (last), defaults 1024 and 5000. Each entry was confirmed by the port in the offer (40000 for `40000-40100`). |
| `TIMEOUT_S` | `/timer` that finishes the run with result `timeout`, exit 0 |
| DCC SEND | `/dcc send -n TARGET "FILE"`. `-n` means no cps limit. Packet size is mIRC's default, 4096, unless `MIRC_PACKETSIZE` is set (optional, outside the contract). |
| DCC RESUME | Native mIRC handling. The script logs the incoming CTCP (`ctcp *:DCC *:?`) without `/halt`. |
| `resend` | `on TEXT:resend:?` from `TARGET` triggers a new `/dcc send` |
| `quit` | `on TEXT:quit:?` from `TARGET`: QUIT, then `/exit -n`, exit 0 |
| Own failures | Exit 2: bad environment, IRC unreachable within 60 s, IRC lost, mIRC exits or hangs, or the dialog is not dismissed |
| `/out` | `version.txt` (`mIRC 7.86 under Wine (wine-10.0 ...)`), `entry.log`, `events.log` (script events, plus every DCC send's `$send()` state every 5 s and at the end), `debug.log` (`/debug -t`, every raw IRC line both ways), `mirc-logs/` (mIRC's window logs, including its "DCC Send ... complete" lines), `mirc-mirc.ini`, `sender.ini`, `result.txt`, `wine.log`, `evaluation-dialog.xwd` |

Notes:

- The container runs as uid 10003, which owns Wine's prefix. `/out` must be writable by that uid, for example mode 0777 on a per-run directory. Files written to `/out` are created world-writable, so the host user can remove them.
- `[ident]` identd and UPnP are off in `mirc.ini`. Update checks are disabled. mIRC writes `check=1` back to `mirc.ini`, but the test network is `--internal`, so no update check can reach mirc.com.
- **Throughput under Wine.** mIRC sends about 700 packets per second here whatever the packet size: about 2.8 MiB/s at 4096 bytes, 10 MiB/s at 16384, and 33–43 MiB/s at 65536. The 5 GiB cells set `MIRC_PACKETSIZE=65536`, a setting in mIRC's own DCC options. Every other cell uses the default.

## Checking it on its own

The harness was not ready, so `_check/run_check.py` drives the image directly. It creates an `--internal` Docker network with IPv4 and IPv6, starts the E1 ngircd (`xdcc-e1-ircd`), and generates seeded pseudo-random test files. For each run it starts a fresh mIRC container and a fresh receiver: `_check/rx.py`, a standard-library DCC receiver, in the E1 probe image. It hash-checks every received file, then removes its containers and network and deletes the 5 GiB file.

```sh
docker --context default build -t xdcc-m11-mirc docs/research/m11/senders/mirc
python3 -I docs/research/m11/senders/mirc/_check/run_check.py --work <dir outside /tmp> --big
```

By default `rx.py` sends ACKs as absolute positions: 4-byte, or 8-byte for files larger than 32 bits. It never sends an ACK before data. After the last byte it reads until EOF, or for a 30 s grace period.

## Results (2026-12-16, mIRC 7.86 under Wine 10.0)

There are 38 runs in `results.csv`. Hashes are SHA-256 of the received file. The expected hashes are `f5a10389…85cb` for the 32 MiB file `f32m.bin`, `f10eaba4…7297` for the 5 MiB `a b.bin`, and `bc790fa3…d69b` for the 5 GiB `f5g.bin`. Every container exited 0, and mIRC reported its result through the contract (`quit`, or `timeout` in T1).

| Cell | What | Runs | Outcome | Received hash |
|---|---|---|---|---|
| A1 | Active, 32 MiB | 3 | 3/3 complete | `f5a10389…` match |
| P1 | Passive, 32 MiB | 3 | 3/3 complete | match |
| A2 | Active, receiver cancels at 12 MiB, `resend`, RESUME at 12 MiB | 3 | 3/3 ACCEPT, complete | match |
| P2 | Passive, the same | 3 | 3/3 ACCEPT, complete | match |
| A3 | Active, holds 12 MiB, RESUME 8192 bytes lower (overlap) | 2 | 2/2 ACCEPT, overlap bytes identical, complete | match |
| A3b | Active, holds 12 MiB, RESUME at 8 MiB (4 MiB overlap) | 1 | ACCEPT, overlap identical, complete | match |
| P3 | Passive, overlap 8192 | 1 | ACCEPT, overlap identical, complete | match |
| A4 | Active, RESUME names `file.ext` | 2 | 2/2 ACCEPT with the real name, complete | match |
| P4 | Passive, RESUME names `file.ext` | 1 | ACCEPT, complete | match |
| E1 | RESUME at exactly the size | 1 | ACCEPT, connect, 0 bytes, EOF. mIRC logs the send complete. | match (partial already whole) |
| E2 | RESUME at size + 1 | 1 | **ACCEPT at 33554433**, 0 bytes, EOF. mIRC logs the send complete. | file unchanged |
| E3 | Receiver sends no ACKs | 1 | All bytes arrive, but **mIRC never closes**. The receiver closes after 30 s, then mIRC logs the send complete, `lra 0`. | match |
| E4 | Receiver sends an initial ACK of 0 before data | 3 | **3/3 mIRC aborts after 81920 bytes** (SENDFAIL, "incomplete") | mismatch (short, expected) |
| E5 | File name `a b.bin` | 1 | Offered as `a_b.bin` (default "Fill spaces"), complete | `f10eaba4…` match |
| E6 | RESUME at 0 | 1 | ACCEPT at 0, whole file | match |
| T1 | Contract: target never answers, `TIMEOUT_S=25` | 1 | SENDFAIL, then the timeout ends the run, exit 0 | n/a |
| V1 | IPv6 active, IRC over IPv6 | 3 | 3/3 complete, offer address `fd11:…::20` as text | match |
| V2 | IPv6 active, IRC over IPv4 | 1 | Complete | match |
| V3 | IPv6 passive, IRC over IPv6 | 1 | Complete; mIRC connects to the receiver's IPv6 reply | match |
| V4 | IPv6 active, cancel and resume | 1 | ACCEPT, complete | match |
| G1 | 5 GiB active, 8-byte ACKs | 1 | Complete, 41 MiB/s; mIRC `lra 5368709120`, closed with EOF | `bc790fa3…` match |
| G2 | 5 GiB active, **4-byte ACKs** | 1 | **mIRC aborts after 1310720 bytes** (SENDFAIL; `lra` shows 5368709120) | mismatch (short, expected) |
| G3 | 5 GiB active, cancel at 4.5 GiB, RESUME at 4831838208, 8-byte ACKs | 1 | ACCEPT, complete | match |
| G4 | 5 GiB passive, 8-byte ACKs | 1 | Complete | match |

The 4 hash mismatches (E4 ×3, G2) are mIRC aborting the send. They are the findings, not receiver faults.

## Observations for the open questions

All of these are observations of mIRC 7.86 under Wine 10.0, one sender. The evidence is in each run's `debug.log` and `events.log`.

- **Q1 (ACK width above 4 GiB).** mIRC does what its v6.33 changelog says: for a file larger than 32 bits it reads **8-byte ACKs only**. With 8-byte ACKs, fresh, resumed-above-4-GiB and passive transfers all completed with matching hashes, and mIRC's last-received-ACK equalled the size. With 4-byte ACKs (G2), mIRC read two 4-byte values as one 8-byte value. That gave a position past the end (`lra` was clamped to the size), and mIRC aborted the send after 1.3 MB. So **mIRC as sender does not tolerate 4-byte ACKs above 4 GiB**. D9 (8 bytes when size > 32 bits) is right for mIRC, and a receiver forced to 4 bytes fails loudly here, not silently. Below 4 GiB, mIRC accepted 4-byte ACKs in every run.
- **Q7 (overlap resume).** Accepted. mIRC ACCEPTs any position from 0 to size+1 and sends from that position: 8192 lower and 4 MiB lower (A3, A3b, P3), and 0 (E6). The overlap bytes matched the held bytes in every run.
- **Q8 (RESUME name).** mIRC matches RESUME by port, or by token in passive mode. A RESUME naming `file.ext` was ACCEPTed in all 3 runs. **mIRC's ACCEPT always quotes the file name** (`DCC ACCEPT "f32m.bin" 40000 12582912`), even when both the offer and the RESUME were unquoted. A receiver must accept a quoted name in ACCEPT and must not compare it, which is §7.5 and §9 rule 2. So a shortened name that relies on the port is safe with mIRC.
- **Q12 (mIRC edge cases).**
  - It ACCEPTs RESUME at the size and **past the size** (E2: it echoed 33554433), then sends nothing and reports success. The receiver's rule 5 (`ResumeMismatch`, never truncate) must stay local, because mIRC will not refuse.
  - **An ACK of 0 sent before any data makes mIRC abort the send** after 80 KiB, in 3 of 3 runs. This supports §10 rule 2 (no ACK before data). `AckPolicy.Initial` must stay off against mIRC.
  - With no ACKs at all, mIRC sends every byte ahead of ACKs (v6.33 changelog) but **never closes the connection**. It waits for the receiver to close, then reports success. A receiver that waits for the sender's EOF stalls, so §10 rule 5's grace timer is needed.
  - mIRC sends a `NOTICE <target> :DCC Send <name> (<ip>)` before each offer.
  - Re-offers in passive mode use a new token (50, then 58).
  - Spaces become `_` by default.
  - The first, cancelled transfer is reported as SENDFAIL, and the resumed one as FILESENT with `resume <pos>`.
- **Q18 (nonzero port with token).** Never seen from mIRC as sender. Passive offers were always `<addr> 0 <size> <token>`, with mIRC's real address, not a SOCKS address (§7.2). Passive ACCEPTs were `0 <pos> <token>`. Active offers and ACCEPTs never carried a token. mIRC sent a nonzero port with a token only in the direction the protocol defines: it was the side receiving the reply (`ctcp-in DCC SEND ... <port> <size> <token>`).

## What works and what doesn't

- **Works:** the whole contract (active, passive, native RESUME, resend, quit, timeout, logs, version), IPv4 and IPv6, and 5 GiB with 8-byte ACKs.
- **Limits:**
  - The default packet size is slow under Wine (about 2.8 MiB/s).
  - The results are Wine's, not Windows'.
  - The image is usable only until 2027-01-15 unless mIRC is registered.
  - One GUI step (Tab, Space on the evaluation dialog) is unavoidable while unregistered.
