# E1 report: self-hosted ACK experiment against iroffer-dinoex

**Date:** 2026-12-15
**Branch:** `e1-ack`
**Scope:** Q1 (iroffer part) and Q2 of `COMPATIBILITY.md`, the §11.3 table of `PROTOCOL_SPEC.md`, and a recommendation for D9. DEVELOPMENT_PLAN §2, "E1: Self-hosted ACK experiment".
**Authorization:** the owner asked for this run on 2026-12-15, after it was described as a local experiment in Docker containers with generated data, no public networks, no third-party servers or bots, and nothing published.

## Summary

- Every row of the §11.3 table is **confirmed** on a running iroffer-dinoex at the pinned commit. The bot's own debug log shows the predicted first-ACK decision and the predicted final value for every cell.
- In every run where the model predicts a falsely high value (100 of 100 runs), the bot closed after reading 4,380 bytes of a backlog of ACKs, without reading the final ACK, and always with an RST. With the receiver at full speed (about 1.5 GB/s) the last 0.3 to 2.3 MB were lost in 23 of 60 such runs. With the receiver reading at 200 MB/s they were lost in 30 of 30, 0.6 to 2.4 MB each. The lost bytes never left the bot. In every case the bot logged and sent "Transfer Completed".
- **Q2: supported**, for this commit and configuration. The mechanism is observed, not inferred. It does not show that public reports of ">4 GiB fails in the last bytes" have this cause.
- 8-byte ACKs worked in all 120 runs of the 12 8-byte cells (sets A to D), with or without `mirc_dcc64`, an initial ACK, or a resume. 4-byte ACKs worked only in the two cells the model calls safe (fresh or resume at 1 GiB, no initial ACK, no `mirc_dcc64`).
- **D9 recommendation:** keep 8-byte ACKs above 4 GiB as the default, and keep the "no ACK before data" rule.
- WeeChat 4.6.3 as a sender completed all 12 runs with 4-byte and 8-byte ACKs, but never by ACK: it closed about 2 to 3 seconds after its last byte, on its "no ACK" timer. irssi, HexChat and KVIrc were not run.

## Setup

Everything ran on one host, in Docker containers on a network created with `--internal`, so no run could reach the internet. Images were built on the default network, which fetched Debian packages and the pinned iroffer source.

| Part | Version | Notes |
|---|---|---|
| Host | Linux 7.3.0-11-generic, x86_64, Docker 29.10.1 | 24 CPUs |
| Base image | `debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0` | all images |
| Bot | iroffer-dinoex 3.35, commit `c4dbbeeeedcd53dadeb058255d0e85accdad7d82` (2026-08-16), `./Configure -no-http -no-telnet`, OpenSSL 3.5.10 | image `sha256:0e4c99a81fada3cfc25e92dc876bc7027b50f6371972f14cef7481b87125d7ee` |
| ircd | ngircd 27-2 (Debian) | image `sha256:708110ac788c5d88ce0bac73f6d0c1b90ad9c4e226037e081389b18320b94413` |
| Probe | Python 3.13.5, standard library only; tcpdump 4.99.5, libpcap 1.10.5 | images listed per run set below |
| Data | one file of 6 GiB (6,442,450,944 bytes) from `/dev/urandom` | SHA-256 below |

SHA-256 of the generated file, whole and from each resume offset:

| Range | SHA-256 |
|---|---|
| `[0, 6 GiB)` | `a48a0d2c0e4fa4a9e815e9d2560184e1a71329a543cdc8d8f637bab01cb13b4e` |
| `[1 GiB, 6 GiB)` | `5b45cea42fb3ba5fb8f0afce1091d57d94d68bdf917f1354ca7e011be0a739ab` |
| `[5 GiB, 6 GiB)` | `96c2e05371fa7a3ee794105ced34ce0364fdeb1c3054fb541c4c99d9fac63727` |

**Bot configuration** (`docs/research/e1/iroffer/entrypoint.sh`). One network, one channel, the file added as pack 1 by `autoadd_dir`. `downloadhost *!*@*`, `slotsmax 4`, `maxtransfersperperson 1`, `nomd5sum`, `nocrc32`. Passive DCC is off (no `passive_dcc`). No speed limits. `mirc_dcc64` is added or left out per bot session. The transfer timeouts are fixed in the source (180 seconds idle, §12), and no run came near them. The bot ran as an unprivileged user, and was restarted for each `mirc_dcc64` setting in each round, so a configuration was never changed under a running bot.

**Probe** (`docs/research/e1/probe/probe.py`). It registers, joins `#e1`, sends `XDCC SEND #1`, and parses the `DCC SEND`. For a resume cell it sends `DCC RESUME` at the offset, waits for `DCC ACCEPT`, and checks the echoed position. It connects, reads in batches of up to 256 KiB, hashes the received region, and after each batch queues an ACK of the absolute position: 4 bytes big-endian modulo 2^32, or 8 bytes big-endian. With "initial ACK on" it also sends an ACK of the start position (0 or the offset) right after connecting, before any data. ACK writes never block reading: if the socket cannot take a frame, the newest value replaces unsent ones, but a partly written frame is always finished. In practice no frame was ever coalesced, because the bot's socket buffers always had room (`ack_frames_coalesced` is 0 in every record). After the last byte it reads until EOF, RST, or 200 seconds. It records bytes received, whether the hash of `[start, size)` matches, how the connection ended, and timings.

**Capture.** The probe runs `tcpdump -s 96` on its own interface for the DCC connection. `pcaptrim.py` keeps the handshake, every FIN and RST, and the last 60 packets, then deletes the raw capture. From the full capture it computes who closed and how, how much of the stream the bot put on the wire, and how many ACK bytes the bot's kernel acknowledged. tcpdump reported 0 dropped packets in every run.

**What "closed before the final ACK" means here.** iroffer, with no speed limit, does not read ACKs while sending: it selects the socket for reading only when over a speed limit (`dinoex_transfer.c`, `t_select_fdset`). It reads them all in its `WAITING` state, after every byte is queued, 4,380 bytes per read, and checks `lastack >= size` after each read. Its "Log:" line reports `Recv N kB`, the ACK bytes it read, rounded down. When `N * 1024 + 1023` is below the ACK bytes the probe wrote, the bot closed without reading the final ACK frame. That is the column used below. The order of packets on the wire is not a good measure, because on this fast link the final ACK often reaches the bot's socket before the bot gets around to its first read.

### Run sets

| Set | What | Runs | Probe image |
|---|---|---|---|
| A | Full matrix, receiver at full speed, 3 rounds | 72 | `sha256:2be0f623fd182d26d222dc1dba94c6c6c31b156e881070949dd895de3149ba8a` (v1) |
| B | Full matrix, receiver at full speed, 3 rounds | 72 | `sha256:62a2cfc6ae1daa9c1707064253100f4c11dd7b3d897aadc28d3277b9507e9bbb` (v2) |
| C | Full matrix, receiver reading at 200 MB/s, 3 rounds | 72 | v2 |
| D | Full matrix, 1 round, iroffer `debug 55` | 24 | v2 |
| W | WeeChat as sender, optional | see below | v3 |

The matrix is 6 GiB × {fresh, resume at 1 GiB, resume at 5 GiB} × {4-byte, 8-byte} × {initial ACK on, off} × {`mirc_dcc64` on, off}, 24 cells. Within each bot session the 12 cells ran in a seeded random order.

Probe v1 stopped reading as soon as an ACK write failed with a reset, so in set A it could miss bytes that had reached its own socket. v2 keeps reading after a failed write, and adds `--pace-mbps`. v3 adds `--offer-only` for client senders. The ACK strategy is the same in all three. Set A's loss counts are therefore an upper bound on what a careful receiver loses, and its "bytes never on the wire" figures, which come from the capture, are unaffected. In set B the bytes lost equal the bytes never on the wire in all 10 lossy runs.

Set D runs the bot at debug level 55, which logs each ACK value the bot computes once it is finishing, and a hexdump of each read. It shows the bot's own view of the ACK stream. Debug output slows the bot's final reads, and no run in set D lost data, so set D is used only for the bot's interpretation.

## Results

### Sets A and B: receiver at full speed (6 runs per cell)

Throughput was about 1 to 2 GB/s. "Bot forced 64-bit" counts the log line `Acknowleged N Bytes, forcing 64bit`. With `mirc_dcc64` set the mode is set when the transfer starts and nothing is logged. "Bot close" is from the capture: `FIN`, `RST` with no FIN, or `FIN then RST`. "Tail lost" is the number of runs where the received region was short, with the range of missing bytes.

| Start | ACK | Initial ACK | `mirc_dcc64` | Runs | Hash OK | Bot forced 64-bit | Bot close | Closed before final ACK | Tail lost (bytes) | Bot log outcome |
|---|---|---|---|---|---|---|---|---|---|---|
| fresh | 4 | off | off | 6 | 6/6 | 0/6 | FIN x6 | 0/6 | 0/6 | Transfer Completed, ACK went backwards warning x6 |
| fresh | 4 | on | off | 6 | 5/6 | 6/6 | FIN then RST x5, RST x1 | 6/6 | 1/6 (919,812) | Transfer Completed x6 |
| fresh | 8 | off | off | 6 | 6/6 | 6/6 | FIN x6 | 0/6 | 0/6 | Transfer Completed x6 |
| fresh | 8 | on | off | 6 | 6/6 | 6/6 | FIN x6 | 0/6 | 0/6 | Transfer Completed x6 |
| resume 1 GiB | 4 | off | off | 6 | 6/6 | 0/6 | FIN x6 | 0/6 | 0/6 | Transfer Completed, ACK went backwards warning x6 |
| resume 1 GiB | 4 | on | off | 6 | 3/6 | 6/6 | RST x3, FIN then RST x3 | 6/6 | 3/6 (880,764 to 2,330,520) | Transfer Completed x6 |
| resume 1 GiB | 8 | off | off | 6 | 6/6 | 6/6 | FIN x6 | 0/6 | 0/6 | Transfer Completed x6 |
| resume 1 GiB | 8 | on | off | 6 | 6/6 | 6/6 | FIN x6 | 0/6 | 0/6 | Transfer Completed x6 |
| resume 5 GiB | 4 | off | off | 6 | 2/6 | 6/6 | RST x4, FIN then RST x2 | 6/6 | 4/6 (306,192 to 1,130,024) | Transfer Completed x6 |
| resume 5 GiB | 4 | on | off | 6 | 4/6 | 6/6 | FIN then RST x4, RST x2 | 6/6 | 2/6 (337,032 to 653,588) | Transfer Completed x6 |
| resume 5 GiB | 8 | off | off | 6 | 6/6 | 6/6 | FIN x6 | 0/6 | 0/6 | Transfer Completed x6 |
| resume 5 GiB | 8 | on | off | 6 | 6/6 | 6/6 | FIN x6 | 0/6 | 0/6 | Transfer Completed x6 |
| fresh | 4 | off | on | 6 | 5/6 | n/a | FIN then RST x5, RST x1 | 6/6 | 1/6 (620,060) | Transfer Completed x6 |
| fresh | 4 | on | on | 6 | 4/6 | n/a | FIN then RST x4, RST x2 | 6/6 | 2/6 (668,008 to 1,116,592) | Transfer Completed x6 |
| fresh | 8 | off | on | 6 | 6/6 | n/a | FIN x6 | 0/6 | 0/6 | Transfer Completed x6 |
| fresh | 8 | on | on | 6 | 6/6 | n/a | FIN x6 | 0/6 | 0/6 | Transfer Completed x6 |
| resume 1 GiB | 4 | off | on | 6 | 4/6 | n/a | FIN then RST x4, RST x2 | 6/6 | 2/6 (1,061,864 to 1,263,168) | Transfer Completed x6 |
| resume 1 GiB | 4 | on | on | 6 | 4/6 | n/a | FIN then RST x4, RST x2 | 6/6 | 2/6 (870,664 to 1,105,308) | Transfer Completed x6 |
| resume 1 GiB | 8 | off | on | 6 | 6/6 | n/a | FIN x6 | 0/6 | 0/6 | Transfer Completed x6 |
| resume 1 GiB | 8 | on | on | 6 | 6/6 | n/a | FIN x6 | 0/6 | 0/6 | Transfer Completed x6 |
| resume 5 GiB | 4 | off | on | 6 | 2/6 | n/a | RST x4, FIN then RST x2 | 6/6 | 4/6 (392,160 to 1,210,304) | Transfer Completed x6 |
| resume 5 GiB | 4 | on | on | 6 | 4/6 | n/a | FIN then RST x4, RST x2 | 6/6 | 2/6 (1,061,320 to 1,367,116) | Transfer Completed x6 |
| resume 5 GiB | 8 | off | on | 6 | 6/6 | n/a | FIN x6 | 0/6 | 0/6 | Transfer Completed x6 |
| resume 5 GiB | 8 | on | on | 6 | 6/6 | n/a | FIN x6 | 0/6 | 0/6 | Transfer Completed x6 |

Totals over sets A and B, 144 runs:

| Group | Runs | Hash OK | Closed before final ACK | Any RST | Tail lost |
|---|---|---|---|---|---|
| 8-byte, every cell | 72 | 72 | 0 | 0 | 0 |
| 4-byte, cells the model calls safe | 12 | 12 | 0 | 0 | 0 |
| 4-byte, cells the model calls early | 60 | 37 | 60 | 60 | 23 |

In all 100 early closes (sets A to D) the bot reported `Recv 4 kB`: it closed after its first read of 4,380 bytes, while 12.6 KB to 4.6 MB of ACKs were still unread. Every lossy run closed with an RST and no FIN. The bytes missing at the receiver never appeared on the wire in any lossy run of set B (`bot_stream_missing_on_wire` equals `tail_missing`); the bot's kernel discarded them from the send queue. When the send queue had drained before the close, the bot sent its FIN, then an RST when it closed with unread data, and the receiver had everything.

### Set D: the bot's own view

With debug level 55 the bot logs the value it computes for each ACK frame once it is finishing. First values and final values, one run per cell:

| Cell | First value logged | Last value logged | Final = size |
|---|---|---|---|
| fresh, 4, off, dcc64 off | 13,140 | 6,442,450,944 | yes |
| fresh, 4, on, dcc64 off | 0, "forcing 64bit" | 108,676,674,207,501,324 | **no** |
| fresh, 8, off, dcc64 off | 0, "forcing 64bit" | 6,442,450,944 | yes |
| fresh, 8, on, dcc64 off | 0, "forcing 64bit" | 6,442,450,944 | yes |
| resume 1 GiB, 4, off, dcc64 off | 1,073,759,344 | 6,442,450,944 | yes |
| resume 1 GiB, 4, on, dcc64 off | 1,073,741,824, "forcing 64bit", then 4,611,686,018,427,387,904 | 4,668,404,069,135,140,112 | **no** |
| resume 1 GiB, 8, off, dcc64 off | 0, "forcing 64bit" | 6,442,450,944 | yes |
| resume 1 GiB, 8, on, dcc64 off | 0, "forcing 64bit" | 6,442,450,944 | yes |
| resume 5 GiB, 4, off, dcc64 off | "forcing 64bit", then 4,611,742,454,297,657,344 | 4,715,038,755,326,485,016 | **no** |
| resume 5 GiB, 4, on, dcc64 off | 1,073,741,824, "forcing 64bit", then 4,611,686,018,427,387,904 | 4,712,781,320,515,190,576 | **no** |
| resume 5 GiB, 8, off, dcc64 off | 1, "forcing 64bit", then 4,294,967,296 | 6,442,450,944 | yes |
| resume 5 GiB, 8, on, dcc64 off | 1, "forcing 64bit", then 4,294,967,296 | 6,442,450,944 | yes |
| fresh, 4, off, dcc64 on | 56,435,870,326,272 | 45,111,072,312,546,660 | **no** |
| fresh, 4, on, dcc64 on | 4,380 | 79,273,431,171,463,284 | **no** |
| fresh, 8, off, dcc64 on | 4,380 | 6,442,450,944 | yes |
| fresh, 8, on, dcc64 on | 0 | 6,442,450,944 | yes |
| resume 1 GiB, 4, off, dcc64 on | 4,611,704,831,457,908,072 | 4,683,547,694,327,636,792 | **no** |
| resume 1 GiB, 4, on, dcc64 on | 4,611,686,019,501,138,488 | 4,685,710,914,736,308,584 | **no** |
| resume 1 GiB, 8, off, dcc64 on | 1,073,754,964 | 6,442,450,944 | yes |
| resume 1 GiB, 8, on, dcc64 on | 1,073,741,824 | 6,442,450,944 | yes |
| resume 5 GiB, 4, off, dcc64 on | 4,611,742,455,371,464,760 | 4,665,826,676,440,070,912 | **no** |
| resume 5 GiB, 4, on, dcc64 on | 4,611,686,019,501,138,488 | 4,649,761,419,985,123,508 | **no** |
| resume 5 GiB, 8, off, dcc64 on | 5,368,739,780 | 6,442,450,944 | yes |
| resume 5 GiB, 8, on, dcc64 on | 5,368,709,120 | 6,442,450,944 | yes |

In the "no" rows the first value the bot computed after switching was already above the file size, so it closed after the first read. In the 4-byte "yes" rows the bot logged a warning at each 2^32 wrap (`Acknowleged 3764 Bytes after 4294966680 Bytes`) and lifted the value correctly.

### Set C: receiver reading at 200 MB/s

The same matrix with the probe reading at no more than 200 MB/s (10^8 × 2 bytes per second), like a client limited by its disk. The bot then has its socket buffers full when it reaches `WAITING`.

| Start | ACK | Initial ACK | `mirc_dcc64` | Runs | Hash OK | Bot forced 64-bit | Bot close | Closed before final ACK | Tail lost (bytes) |
|---|---|---|---|---|---|---|---|---|---|
| fresh | 4 | off | off | 3 | 3/3 | 0/3 | FIN x3 | 0/3 | 0/3 |
| fresh | 4 | on | off | 3 | 0/3 | 3/3 | RST x3 | 3/3 | 3/3 (1,319,660 to 2,184,040) |
| fresh | 8 | off | off | 3 | 3/3 | 3/3 | FIN x3 | 0/3 | 0/3 |
| fresh | 8 | on | off | 3 | 3/3 | 3/3 | FIN x3 | 0/3 | 0/3 |
| resume 1 GiB | 4 | off | off | 3 | 3/3 | 0/3 | FIN x3 | 0/3 | 0/3 |
| resume 1 GiB | 4 | on | off | 3 | 0/3 | 3/3 | RST x3 | 3/3 | 3/3 (772,928 to 952,508) |
| resume 1 GiB | 8 | off | off | 3 | 3/3 | 3/3 | FIN x3 | 0/3 | 0/3 |
| resume 1 GiB | 8 | on | off | 3 | 3/3 | 3/3 | FIN x3 | 0/3 | 0/3 |
| resume 5 GiB | 4 | off | off | 3 | 0/3 | 3/3 | RST x3 | 3/3 | 3/3 (760,476 to 899,048) |
| resume 5 GiB | 4 | on | off | 3 | 0/3 | 3/3 | RST x3 | 3/3 | 3/3 (742,672 to 1,296,212) |
| resume 5 GiB | 8 | off | off | 3 | 3/3 | 3/3 | FIN x3 | 0/3 | 0/3 |
| resume 5 GiB | 8 | on | off | 3 | 3/3 | 3/3 | FIN x3 | 0/3 | 0/3 |
| fresh | 4 | off | on | 3 | 0/3 | n/a | RST x3 | 3/3 | 3/3 (837,612 to 1,551,444) |
| fresh | 4 | on | on | 3 | 0/3 | n/a | RST x3 | 3/3 | 3/3 (830,336 to 2,405,344) |
| fresh | 8 | off | on | 3 | 3/3 | n/a | FIN x3 | 0/3 | 0/3 |
| fresh | 8 | on | on | 3 | 3/3 | n/a | FIN x3 | 0/3 | 0/3 |
| resume 1 GiB | 4 | off | on | 3 | 0/3 | n/a | RST x3 | 3/3 | 3/3 (952,256 to 1,229,360) |
| resume 1 GiB | 4 | on | on | 3 | 0/3 | n/a | RST x3 | 3/3 | 3/3 (981,400 to 1,726,000) |
| resume 1 GiB | 8 | off | on | 3 | 3/3 | n/a | FIN x3 | 0/3 | 0/3 |
| resume 1 GiB | 8 | on | on | 3 | 3/3 | n/a | FIN x3 | 0/3 | 0/3 |
| resume 5 GiB | 4 | off | on | 3 | 0/3 | n/a | RST x3 | 3/3 | 3/3 (646,632 to 1,007,348) |
| resume 5 GiB | 4 | on | on | 3 | 0/3 | n/a | RST x3 | 3/3 | 3/3 (905,196 to 1,674,032) |
| resume 5 GiB | 8 | off | on | 3 | 3/3 | n/a | FIN x3 | 0/3 | 0/3 |
| resume 5 GiB | 8 | on | on | 3 | 3/3 | n/a | FIN x3 | 0/3 | 0/3 |

Every early close lost the tail: 30 of 30 runs, 646,632 to 2,405,344 bytes, always an RST with no FIN, and in every run the missing bytes are exactly the bytes that never appeared on the wire. All 36 8-byte runs and all 6 safe 4-byte runs completed with a FIN. The bot logged `Transfer Completed` in all 72 runs.

## Comparison with PROTOCOL_SPEC §11.3

The model's three columns map to observations as follows. "Forced 8-byte" is the `forcing 64bit` log line (sets A, B, D). "Final state correct" is the bot's last computed value in set D. "`lastack >= size` too early" is a close before the final ACK was read (sets A to D).

| Case (§11.3) | Model | Observed | Verdict |
|---|---|---|---|
| Fresh, 4-byte wrapping | no, yes, no | not forced 0/6; final = size; early 0/6 | **confirmed** |
| Fresh, 8-byte | yes, yes, no | forced 12/12 (initial on and off); final = size; early 0/12 | **confirmed** |
| Fresh, 4-byte with initial ACK of 0 | yes, no, yes | forced 6/6; final 1.1 × 10^17; early 6/6 | **confirmed** |
| Resume at 1 GiB, 4-byte | no, yes, no | not forced 0/6; final = size; early 0/6 | **confirmed** |
| Resume at 1 GiB, 8-byte | yes, yes, no | forced 12/12; final = size; early 0/12 | **confirmed** |
| Resume at 1 GiB, 4-byte with initial ACK at offset | yes, no, yes | forced 6/6; final 4.7 × 10^18; early 6/6 | **confirmed** |
| Resume at 5 GiB, 4-byte wrapping | yes, no, yes | forced 6/6; final 4.7 × 10^18; early 6/6 | **confirmed** |
| Resume at 5 GiB, 8-byte | yes, yes, no | forced 6/6; final = size; early 0/6 | **confirmed** |
| Resume at 5 GiB, 8-byte with initial ACK | yes, yes, no | forced 6/6; final = size; early 0/6 | **confirmed** |
| `mirc_dcc64` set, 4-byte | n/a, no, yes | final wrong in 6/6 cells of set D; early 36/36 (fresh, 1 GiB, 5 GiB, initial on and off) | **confirmed** |
| `mirc_dcc64` set, 8-byte | n/a, yes, no | final = size in 6/6 cells of set D; early 0/36 | **confirmed** |

The counts are from sets A and B, and set C agrees (above). The matrix also covers one combination the table does not list: resume at 5 GiB, 4-byte, initial ACK on, without `mirc_dcc64`. The model predicts forced, wrong, early, and that is what happened (6/6 early).

The standing table in §11.3:

| Claim | E1 result |
|---|---|
| iroffer-dinoex contains this first-ACK heuristic | Its behaviour matches on a running bot, in all 24 cells. |
| The heuristic misclassifies the rows in bold | **Observed**, no longer only modelled: the `forcing 64bit` lines and the set D values. |
| A falsely high value makes the bot stop waiting for the final ACK. It closes with `shutdown(SHUT_RDWR)` then `close`. | **Observed.** The bot closed straight after its first read in `WAITING` in all 100 early runs. The capture shows a FIN (from `shutdown`) when the send queue had drained, followed by an RST, and an RST with no FIN otherwise. |
| This causes real-world reset failures | Still a hypothesis. See Q2. |

The model assumes the configured `mirc_dcc64` mode reaches every transfer, while the source sets it only when the transfer first opens the pack file (`research/README.md`). E1 ran one transfer at a time, so each transfer opened the file and the flag applied, as the 6 `mirc_dcc64` 4-byte cells show. Concurrent transfers of one pack were not tested, so that question stays open.

## Q2: the RST hypothesis

**Supported**, for iroffer-dinoex at commit `c4dbbeee` with the configuration above.

The hypothesis is that unread ACK bytes in the bot's receive queue at close make the kernel send an RST, which can destroy tail data still in flight. Each part was observed:

1. The bot closes before the final ACK whenever its ACK decoding goes wrong: 100 of 100 runs in the predicted cells (sets A to D), and 0 of 140 elsewhere.
2. At that moment it has read 4,380 bytes and left 12.6 KB to 4.6 MB of ACKs unread. The capture shows its kernel had acknowledged all but at most 16 bytes of them at TCP level, so they sat in its receive queue.
3. Its close always produces an RST (100 of 100). When data is still queued for sending, there is no FIN at all.
4. The bytes still queued are discarded: in sets B and C the missing tail equals the bytes that never appeared on the wire, in all 40 lossy runs. So the loss is of data the bot's kernel had not yet sent, not of packets already on the wire; with probe v2 everything that reached the receiver's socket was read. The receiver sees ECONNRESET, or EOF after a failed ACK write.
5. The bot logs `Transfer Completed` and sends the user `** Transfer Completed` in every one of these runs, lossy or not.

Whether the tail is lost depends on how much data is still queued when the bot gets to its first read in `WAITING`. At full speed on this link it happened in 23 of 60 early runs (sets A and B). With the receiver reading at 200 MB/s it happened in 30 of 30 (set C). A slower receiver, or a longer path, leaves more data queued, so loss becomes the normal outcome rather than an occasional one.

What this does not show: that the public reports of large transfers failing in the last bytes [X2] have this cause. It shows that this cause exists and is enough to produce that symptom with this bot.

## Q1, iroffer part

"Do live bots behave correctly with 8-byte ACKs above 4 GiB?" For this iroffer build: **yes**, in every cell, with and without `mirc_dcc64`, fresh and resumed, with and without an initial ACK: 120 runs in sets A to D. The second half of Q1, whether 4-byte-only senders tolerate 8-byte ACKs, has one data point, WeeChat 4.6.3, which does (see "Other senders").

## D9 recommendation

**Keep 8-byte ACKs as the default for files above 4 GiB (`> 0xFFFFFFFF`), and keep rule 2 of §10, no ACK before data.**

Reasons:

1. Against this iroffer, 8-byte ACKs never failed, in either `mirc_dcc64` setting and at any start position. 4-byte ACKs failed in 4 of the 6 `mirc_dcc64`-off cells (initial ACK, or resume above 4 GiB), and in all 6 `mirc_dcc64`-on cells, with silent tail loss in 1 to 4 of 6 runs per cell with the receiver at full speed, and in every run with the receiver at 200 MB/s.
2. The receiver cannot tell how a bot is configured. `mirc_dcc64` is a documented option and breaks every 4-byte case above 4 GiB. A 4-byte default would also fail every resume above 4 GiB on a default bot.
3. The 4-byte failure is silent at the bot. It reports success. Only the receiver's own completion check catches it, which `ARCHITECTURE.md` §7.5 already requires.
4. An initial ACK at connect did not hurt 8-byte transfers here, but it is what breaks 4-byte transfers in two cells. Rule 2 costs nothing and removes that path for any sender that guesses width from the first value.
5. WeeChat 4.6.3, a sender that frames in 4 bytes, completed with 8-byte ACKs exactly as with 4-byte ones.

What the recommendation does not cover: irssi, HexChat and KVIrc as senders. If one of them breaks with 8-byte ACKs, a profile can force 4 bytes; per point 1, such a profile must not be used for resumes above 4 GiB against iroffer-like bots.

## Other senders

Optional matrix, run because the iroffer matrix was complete. **WeeChat** 4.6.3 (Debian `weechat-headless 4.6.3-1`), default settings, image `sha256:e69d02abb30ca159a1b6c88346dccf598dfc2039e3b8544b7690d4b170f6ec6a`, probe v3 `sha256:9a2825441951879effdfa0b93fb92cad0546c9f6b84d277482e9edbe5d680a6a`. A fresh WeeChat container per run joined the ircd and ran `/dcc send` to the probe. The probe accepted, resumed if asked, and ACKed as above, without an initial ACK.

| Cell | Runs | Hash OK | Sender close | Close after last data byte | Final ACK after last data byte |
|---|---|---|---|---|---|
| fresh (6 GiB), 4-byte | 3 | 3/3 | FIN x3 | 2.49 to 2.80 s | about 41 ms |
| fresh (6 GiB), 8-byte | 3 | 3/3 | FIN x3 | 2.41 to 2.81 s | about 41 ms |
| resume at 5 GiB, 4-byte | 3 | 3/3 | FIN x3 | 2.33 to 2.90 s | about 41 ms |
| resume at 5 GiB, 8-byte | 3 | 3/3 | FIN x3 | 2.12 to 2.82 s | about 41 ms |

WeeChat accepted the resume at 5 GiB and echoed the position in all 6 resume runs. It never sent an RST, so it had read every ACK when it closed. It never closed on an ACK either: the close came 2 to 3 seconds after the final ACK arrived, which matches its fallback in `xfer-dcc.c` (4.6.3), "send OK since 2 seconds or more, and no ACK received, then consider it's OK". By reading, it compares a 32-bit ACK with the 64-bit size, so neither ACK width can satisfy `ack >= size` above 4 GiB, and with 8-byte ACKs it reads each frame as two 4-byte values. Both widths therefore end the same way, by the timer. This matches the `[?]` in §11.2 for the comparison, but the transfer does complete, because of the timer. A receiver that has not received everything within 2 seconds of WeeChat queuing the last byte was not tested. WeeChat's own transfer status (done or failed) was not captured, because the xfer buffer was not logged.

For Q1's second half, this is one data point: WeeChat 4.6.3 tolerates 8-byte ACKs above 4 GiB, in the sense that the transfer completes as it does with 4-byte ACKs.

## What was not run, and limits

- Only iroffer-dinoex at commit `c4dbbeee`, built as above, with this configuration. No speed limit was set. With an overall or per-transfer speed limit, iroffer reads ACKs during the send (`t_select_fdset`), so the first ACK is decoded earlier and less ACK data is queued at close. The decision is the same code, but the loss rate could differ. Not tested.
- One host, a Docker bridge, no added latency or loss. On a path with more data in flight, more data is queued at close. Set C approximates a slower receiver but not a long path.
- One transfer at a time. Concurrent transfers of one pack, and the `mirc_dcc64` flag in that case, were not tested.
- The probe is not the library. It does what the plan asks for, not what `xdcc-core` will do, although its ACK strategy follows §10 rules 3 and 4.
- Passive DCC, TLS, and IPv6 were not used.
- The probe leaves Nagle's algorithm on, so a small ACK can wait for the previous one to be acknowledged. Its final ACK reached the wire up to about 40 ms after the last data byte. That does not change the iroffer results, where the bot closed on the first 4,380 bytes it read, long before the final ACK mattered.
- HexChat and KVIrc are GUI programs and were not run. irssi was not run: driving it headless as a sender needs a script or plugin, which E1 did not build. So the other-senders matrix has WeeChat only, and Q1's second half stays open for irssi, HexChat and KVIrc.
- The other-senders matrix asks for 5 GiB files. The WeeChat runs used the same 6 GiB file, which is also above 4 GiB.
- After the runs, review fixes went into the scripts: the probe splits IRC lines at a bare `\n` and stops polling a closed IRC connection; `pcaptrim.py` counts only the probe's own DCC connection; the runners record a missing probe result as an error row and keep the probe's stderr; `ensure_data` rehashes a changed file; `summarise.py` accepts a run with no bot ACK count. None changes a recorded result: no run lost IRC, every capture held one connection on the offer port and summarises identically, every run wrote a record, and the summaries above are unchanged.
- A second round hardened the error paths only: the probe now writes a record with an error, or with end `SOCKET_ERROR`, when the DCC connection is refused, a read or ACK write fails with any socket error, or IRC drops before the transfer; the runners record an unreadable probe record or capture as an error instead of stopping; a capture with no packets gives a header-only trimmed pcap; `reproduce.sh` reaches the summaries even when the optional set W fails. No recorded run took any of these paths: all 252 records have an end of FIN or RST and no error, no probe log has a traceback, every run kept a trimmed capture, and re-trimming the 252 captures, rebuilding the CSVs and the summaries give byte-identical output.

## Reproduce

From `docs/research/e1/`:

```sh
sh reproduce.sh /path/to/data /path/to/evidence
```

It builds the images, generates the data if missing, and runs sets A, D, B, C and W (`E1_SKIP_WEECHAT=1` skips W). Each set can also be run alone with `run_matrix.py` or `run_weechat.py`; `--help` lists the options. `summarise.py runs.csv ...` prints the per-cell tables above. All Docker objects are named `xdcc-e1-*`, and the scripts remove their containers and network when they finish.

| File | Purpose |
|---|---|
| `probe/probe.py`, `probe/Dockerfile` | Research receiver and its image |
| `iroffer/Dockerfile`, `iroffer/entrypoint.sh` | Bot image built from the pinned commit, and its generated config |
| `ircd/Dockerfile`, `ircd/ngircd.conf` | Local IRC server |
| `weechat/Dockerfile` | WeeChat headless as an optional sender |
| `run_matrix.py` | iroffer matrix: data, images, network, runs, records |
| `run_weechat.py` | WeeChat sender runs |
| `pcaptrim.py` | Trims a capture and summarises how the transfer ended |
| `summarise.py` | Per-cell tables from the run records |
| `runs-*.csv` | Every run record of sets A to D and W |

The iroffer image fetches the upstream source at build time. No upstream code is copied into this repository (see `research/README.md`, licence note).

## Evidence

On the test host, in its evidence directory for E1 (not in the repository), one directory per run set (`a-unpaced`, `b-unpaced`, `c-paced200`, `d-debug`, `w-weechat`), plus `smoke` for the first two manual runs. Each holds `setup.json` (image IDs, data hashes, seed), `runs.csv`, `run_matrix.log`, per-run JSON records with the bot's log lines for that transfer, trimmed captures (`*.end.pcap`), and the bot logs and configs per session. Set A also keeps the CSV in its first format (`runs.orig-format.csv`), before the "closed before final ACK" column was redefined as above. The full debug output of set D (1.6 GB) and the raw captures were deleted. The CSVs are also committed as `docs/research/e1/runs-*.csv`.
