# SPDX-License-Identifier: GPL-3.0-or-later
"""E1 research receiver: requests one XDCC pack and records how the send ends.

Research artifact, not production code, not part of the Go module. Python 3
standard library only. It joins IRC, sends XDCC SEND, handles DCC SEND, can
RESUME at a chosen position, connects, receives, and sends ACKs with a chosen
strategy. It writes one JSON record describing the transfer and its end.

ACK strategy:
  --ack-width 4   absolute position modulo 2^32, big-endian (classic DCC)
  --ack-width 8   absolute position, 64-bit big-endian (mIRC 6.33+ style)
  --initial-ack   also send an ACK of the start position right after connecting,
                  before any data (0 for a fresh transfer, the offset on resume)
Normal ACKs are sent after each read batch. ACK writes never block the receive
path: if the socket cannot take a frame, unsent frames are replaced by the
newest value, but a frame that was partly written is always completed.
"""
import argparse
import hashlib
import ipaddress
import json
import os
import re
import select
import signal
import socket
import struct
import subprocess
import sys
import time
import traceback

READ_SIZE = 256 * 1024
CTCP = "\x01"


def log(msg):
    print(f"[{time.time():.3f}] {msg}", flush=True)


class Irc:
    def __init__(self, host, port, nick):
        self.sock = socket.create_connection((host, port), timeout=30)
        self.sock.setblocking(False)
        self.buf = b""
        self.nick = nick
        self.lost = False  # set when the server closed the connection
        self.lines = []  # every line from the bot, for the record
        self.send(f"NICK {nick}")
        self.send(f"USER {nick} 0 * :E1 probe")

    def send(self, line):
        self.sock.setblocking(True)
        self.sock.sendall(line.encode() + b"\r\n")
        self.sock.setblocking(False)

    def poll(self):
        """Reads available lines, answers PING, returns parsed lines."""
        out = []
        try:
            data = self.sock.recv(65536)
        except BlockingIOError:
            return out
        if not data:
            raise ConnectionError("IRC connection closed")
        self.buf += data
        while b"\n" in self.buf:
            # Split at the earliest line end; a bare \n ends a line too.
            raw, self.buf = self.buf.split(b"\n", 1)
            if raw.endswith(b"\r"):
                raw = raw[:-1]
            line = raw.decode("utf-8", "replace")
            if line.startswith("PING"):
                self.send("PONG" + line[4:])
                continue
            out.append(line)
        return out

    def wait_for(self, pred, timeout, sink=None):
        """Returns the first true pred(line), or None on timeout or a lost connection."""
        end = time.monotonic() + timeout
        while time.monotonic() < end and not self.lost:
            select.select([self.sock], [], [], 0.5)
            try:
                lines = self.poll()
            except ConnectionError:
                self.lost = True
                return None
            for line in lines:
                if sink is not None:
                    sink(line)
                m = pred(line)
                if m:
                    return m
        return None


def parse_privmsg(line):
    m = re.match(r"^:([^! ]+)\S* (PRIVMSG|NOTICE) (\S+) :(.*)$", line)
    if not m:
        return None
    return m.group(1), m.group(2), m.group(3), m.group(4)


def parse_dcc_send(text):
    if not (text.startswith(CTCP + "DCC SEND ") and text.endswith(CTCP)):
        return None
    parts = text.strip(CTCP).split()
    # DCC SEND name ip port size [token]; names here have no spaces.
    if len(parts) < 6:
        return None
    name, ip, port, size = parts[2], parts[3], int(parts[4]), int(parts[5])
    if ip.isdigit():
        ip = str(ipaddress.IPv4Address(int(ip)))
    return dict(name=name, ip=ip, port=port, size=size)


class Acker:
    """Non-blocking ACK writer with coalescing and frame completion."""

    def __init__(self, sock, width):
        self.sock = sock
        self.width = width
        self.partial = b""  # rest of a frame that was partly written
        self.newest = None  # newest value not yet started
        self.frames_started = 0
        self.frames_coalesced = 0
        self.bytes_written = 0
        self.last_started_value = None
        self.final_value_started_at = None
        self.final_value_done_at = None
        self.target_final = None

    def encode(self, value):
        if self.width == 4:
            return struct.pack(">I", value & 0xFFFFFFFF)
        return struct.pack(">Q", value)

    def queue(self, value):
        if self.newest is not None:
            self.frames_coalesced += 1
        self.newest = value

    def pending(self):
        return bool(self.partial) or self.newest is not None

    def flush(self):
        while True:
            if not self.partial:
                if self.newest is None:
                    return
                self.partial = self.encode(self.newest)
                self.last_started_value = self.newest
                self.frames_started += 1
                if self.newest == self.target_final and self.final_value_started_at is None:
                    self.final_value_started_at = time.monotonic()
                self.newest = None
            try:
                n = self.sock.send(self.partial)
            except (BlockingIOError, InterruptedError):
                return
            self.bytes_written += n
            self.partial = self.partial[n:]
            if (not self.partial and self.last_started_value == self.target_final
                    and self.final_value_done_at is None):
                self.final_value_done_at = time.monotonic()


def start_capture(path, iface):
    cmd = ["tcpdump", "-i", iface, "-p", "-s", "96", "-B", "65536", "-n", "-U",
           "-Z", "root", "-w", path, "tcp and not port 6667"]
    proc = subprocess.Popen(cmd, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)
    time.sleep(1.0)
    return proc


def stop_capture(proc):
    time.sleep(1.0)
    proc.send_signal(signal.SIGINT)
    try:
        _, err = proc.communicate(timeout=30)
    except subprocess.TimeoutExpired:
        proc.kill()
        _, err = proc.communicate()
    return err.decode("utf-8", "replace").strip().splitlines()[-3:]


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--server", default="xdcc-e1-ircd")
    ap.add_argument("--port", type=int, default=6667)
    ap.add_argument("--nick", required=True)
    ap.add_argument("--bot", default="e1bot")
    ap.add_argument("--channel", default="#e1")
    ap.add_argument("--pack", default="1")
    ap.add_argument("--offer-only", action="store_true",
                    help="send no XDCC request; wait for the sender to offer (client senders)")
    ap.add_argument("--offer-timeout", type=float, default=60.0)
    ap.add_argument("--ack-width", type=int, choices=(4, 8), required=True)
    ap.add_argument("--initial-ack", action="store_true")
    ap.add_argument("--resume", type=int, default=0)
    ap.add_argument("--expect-size", type=int, required=True)
    ap.add_argument("--expect-sha256", required=True, help="SHA-256 of [resume, size)")
    ap.add_argument("--grace", type=float, default=60.0,
                    help="seconds to wait for the end after the last byte")
    ap.add_argument("--stall", type=float, default=240.0,
                    help="seconds without data before giving up")
    ap.add_argument("--pace-mbps", type=float, default=0,
                    help="limit the read rate to this many MB/s (10^6 bytes); 0 = no limit")
    ap.add_argument("--capture", help="pcap path; runs tcpdump in this netns")
    ap.add_argument("--iface", default="eth0")
    ap.add_argument("--out", required=True)
    ap.add_argument("--chown", help="uid:gid for output files")
    a = ap.parse_args()

    rec = dict(nick=a.nick, ack_width=a.ack_width, initial_ack=a.initial_ack,
               resume=a.resume, expect_size=a.expect_size, pace_mbps=a.pace_mbps,
               started=time.time())
    bot_lines = []

    def sink(line):
        p = parse_privmsg(line)
        if p and p[0].lower() == a.bot.lower():
            bot_lines.append([round(time.time(), 3), p[1], p[3]])

    cap = None
    if a.capture:
        cap = start_capture(a.capture, a.iface)
    try:
        receive(a, rec, sink)
    except Exception as e:  # any other failure still ends in a record
        traceback.print_exc()
        rec["error"] = f"probe failed: {type(e).__name__}: {e}"
    return finish(a, rec, bot_lines, cap)


def receive(a, rec, sink):
    """Runs one transfer and fills rec; sets rec["error"] when it cannot run."""
    irc = Irc(a.server, a.port, a.nick)

    def irc_error(msg):
        return msg + " (IRC connection lost)" if irc.lost else msg

    if not irc.wait_for(lambda l: " 001 " in l, 30):
        rec["error"] = irc_error("no IRC welcome")
        return
    irc.send(f"JOIN {a.channel}")
    irc.wait_for(lambda l: " 366 " in l, 15)
    if irc.lost:
        rec["error"] = irc_error("no JOIN")
        return
    if not a.offer_only:
        irc.send(f"PRIVMSG {a.bot} :XDCC SEND #{a.pack}")
    rec["requested_at"] = time.time()

    def dcc_pred(line):
        sink_line = parse_privmsg(line)
        if sink_line and sink_line[0].lower() == a.bot.lower():
            return parse_dcc_send(sink_line[3])
        return None

    offer = irc.wait_for(dcc_pred, a.offer_timeout, sink)
    if not offer:
        rec["error"] = irc_error("no DCC SEND offer")
        return
    rec["offer"] = offer
    log(f"offer {offer}")
    if offer["size"] != a.expect_size:
        rec["error"] = "offer size differs from the generated file"
        return

    start = 0
    if a.resume:
        irc.send(f"PRIVMSG {a.bot} :{CTCP}DCC RESUME {offer['name']} {offer['port']} {a.resume}{CTCP}")

        def acc_pred(line):
            p = parse_privmsg(line)
            if p and p[0].lower() == a.bot.lower() and p[3].startswith(CTCP + "DCC ACCEPT"):
                return p[3].strip(CTCP).split()
            return None

        acc = irc.wait_for(acc_pred, 60, sink)
        if not acc:
            rec["error"] = irc_error("no DCC ACCEPT")
            return
        rec["accept"] = acc
        start = int(acc[4])
        if start != a.resume:
            rec["error"] = f"ACCEPT position {start} differs from requested {a.resume}"
            return

    size = offer["size"]
    try:
        data = socket.create_connection((offer["ip"], offer["port"]), timeout=30)
    except OSError as e:  # refused, timed out, unreachable
        rec["error"] = f"DCC connect to {offer['ip']}:{offer['port']} failed: {e}"
        rec["connect_errno"] = e.errno
        return
    data.setblocking(False)
    t0 = time.monotonic()
    rec["connected_at"] = time.time()
    acker = Acker(data, a.ack_width)
    acker.target_final = size
    write_failed = None  # errno of a failed ACK write; reading continues after it
    if a.initial_ack:
        acker.queue(start)
        try:
            acker.flush()
        except OSError as e:  # reset, broken pipe, timed out
            write_failed = e.errno
            rec["ack_write_failed_after_ms"] = round((time.monotonic() - t0) * 1000, 3)
        rec["initial_ack_value"] = start

    h = hashlib.sha256()
    pos = start
    overrun = 0
    end_kind = None
    end_errno = None
    t_last_data = None
    t_full = None
    last_progress = time.monotonic()
    rec["reads"] = 0
    final_ack_before_end = None
    while True:
        now = time.monotonic()
        if t_full is not None and now - t_full > a.grace:
            end_kind = "TIMEOUT_AFTER_FULL"
            break
        if now - last_progress > a.stall:
            end_kind = "STALL"
            break
        wl = [data] if acker.pending() and write_failed is None else []
        # A closed IRC socket stays readable: stop watching it once lost.
        rl = [data] if rec.get("irc_lost") else [data, irc.sock]
        r, w, _ = select.select(rl, wl, [], 1.0)
        if irc.sock in r:
            try:
                for line in irc.poll():
                    sink(line)
            except ConnectionError:
                rec["irc_lost"] = True
        if data in w:
            try:
                acker.flush()
            except OSError as e:  # reset, broken pipe, timed out
                # Keep reading: data already in the receive queue may still be readable.
                write_failed = e.errno
                rec["ack_write_failed_after_ms"] = round((time.monotonic() - t0) * 1000, 3)
        if data in r:
            try:
                chunk = data.recv(READ_SIZE)
            except ConnectionResetError as e:
                end_kind = "RST"
                end_errno = e.errno
                break
            except (BlockingIOError, InterruptedError):
                continue
            except OSError as e:  # e.g. ETIMEDOUT: the connection ended without RST or FIN
                end_kind = "SOCKET_ERROR"
                end_errno = e.errno
                break
            if not chunk:
                end_kind = "FIN"
                break
            rec["reads"] += 1
            last_progress = time.monotonic()
            t_last_data = last_progress
            room = size - pos
            if len(chunk) > room:
                overrun += len(chunk) - max(room, 0)
                chunk = chunk[:max(room, 0)]
            h.update(chunk)
            pos += len(chunk)
            if chunk and write_failed is None:
                acker.queue(pos)
                try:
                    acker.flush()
                except OSError as e:  # reset, broken pipe, timed out
                    write_failed = e.errno
                    rec["ack_write_failed_after_ms"] = round((time.monotonic() - t0) * 1000, 3)
            if pos >= size and t_full is None:
                t_full = time.monotonic()
            if a.pace_mbps and pos < size:
                # Receiver-paced reading, like a client limited by its disk.
                ahead = (pos - start) / (a.pace_mbps * 1e6) - (time.monotonic() - t0)
                if ahead > 0:
                    time.sleep(min(ahead, 0.05))
    t_end = time.monotonic()
    if acker.final_value_done_at is not None:
        final_ack_before_end = True
    else:
        final_ack_before_end = False
    # Keep the IRC session briefly to catch the bot's closing notices.
    if not rec.get("irc_lost"):
        try:
            irc.wait_for(lambda l: False, 3, sink)
            if irc.lost:
                rec["irc_lost"] = True
            else:
                irc.send("QUIT :done")
        except (ConnectionError, OSError):
            rec["irc_lost"] = True
    data.close()

    rec.update(
        start=start,
        bytes_received=pos - start,
        end_position=pos,
        expected_bytes=size - start,
        tail_missing=max(size - pos, 0),
        overrun_bytes=overrun,
        sha256=h.hexdigest(),
        sha256_ok=(pos == size and h.hexdigest() == a.expect_sha256),
        end_kind=end_kind,
        end_errno=end_errno,
        ack_write_errno=write_failed,
        seconds_total=round(t_end - t0, 3),
        end_after_last_data_ms=(round((t_end - t_last_data) * 1000, 3) if t_last_data else None),
        end_after_full_ms=(round((t_end - t_full) * 1000, 3) if t_full else None),
        final_ack_written=final_ack_before_end,
        final_ack_written_before_end_ms=(round((t_end - acker.final_value_done_at) * 1000, 3)
                                         if acker.final_value_done_at else None),
        ack_frames_started=acker.frames_started,
        ack_frames_coalesced=acker.frames_coalesced,
        ack_bytes_written=acker.bytes_written,
        ack_last_value=acker.last_started_value,
        ack_partial_left=len(acker.partial),
    )


def finish(a, rec, bot_lines, cap):
    rec["bot_irc_lines"] = bot_lines
    if cap is not None:
        rec["tcpdump_stats"] = stop_capture(cap)
    rec["finished"] = time.time()
    with open(a.out, "w") as f:
        json.dump(rec, f, indent=1)
    if a.chown:
        uid, gid = (int(x) for x in a.chown.split(":"))
        for p in (a.out, a.capture):
            if p and os.path.exists(p):
                os.chown(p, uid, gid)
    log(f"result {rec.get('end_kind')} bytes={rec.get('bytes_received')} ok={rec.get('sha256_ok')} "
        f"error={rec.get('error')}")
    return 0 if "error" not in rec else 2


if __name__ == "__main__":
    sys.exit(main())
