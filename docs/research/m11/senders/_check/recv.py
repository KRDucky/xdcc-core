# SPDX-License-Identifier: GPL-3.0-or-later
"""M11 sender check: a small DCC receiver for verifying one sender container.

Research artifact, not production code, not part of the Go module. Python 3
standard library only; run with python3 -I. It joins the channel, waits for a
DCC SEND from the sender nick, receives it (active: connects; passive: listens
and answers the token offer), ACKs with the chosen width and hash-checks the
result. Optionally it cancels mid-way, asks the sender to re-offer with
"resend", and resumes with DCC RESUME at an offset (at the cut, or below it
for an overlap resume). At the end it tells the sender "quit". It writes one
JSON record with every raw sender line it saw, for corpus questions (offer
form, address form, token use).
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
import sys
import time

CTCP = "\x01"
READ = 256 * 1024


def log(msg):
    print(f"[{time.time():.3f}] {msg}", flush=True)


class Irc:
    def __init__(self, host, port, nick, sink):
        self.sock = socket.create_connection((host, port), timeout=30)
        self.sock.setblocking(False)
        self.buf = b""
        self.sink = sink
        self.send(f"NICK {nick}")
        self.send(f"USER {nick} 0 * :M11 check receiver")

    def send(self, line):
        self.sock.setblocking(True)
        self.sock.sendall(line.encode() + b"\r\n")
        self.sock.setblocking(False)

    def poll(self, timeout=0.0):
        r, _, _ = select.select([self.sock], [], [], timeout)
        if not r:
            return []
        data = self.sock.recv(65536)
        if not data:
            raise ConnectionError("IRC connection closed")
        self.buf += data
        out = []
        while b"\n" in self.buf:
            raw, self.buf = self.buf.split(b"\n", 1)
            line = raw.rstrip(b"\r").decode("utf-8", "replace")
            if line.startswith("PING"):
                self.send("PONG" + line[4:])
                continue
            self.sink(line)
            out.append(line)
        return out

    def wait_for(self, pred, timeout):
        end = time.monotonic() + timeout
        while time.monotonic() < end:
            for line in self.poll(0.5):
                m = pred(line)
                if m:
                    return m
        return None


def parse_msg(line):
    m = re.match(r"^:([^! ]+)\S* (PRIVMSG|NOTICE) (\S+) :(.*)$", line)
    return m.groups() if m else None


def split_ctcp_args(text):
    """Splits a DCC CTCP body; a double-quoted name may contain spaces."""
    body = text.strip(CTCP)
    m = re.match(r'^DCC (\w+) "([^"]*)" (.*)$', body)
    if m:
        return [m.group(1), m.group(2)] + m.group(3).split()
    parts = body.split()
    return parts[1:] if parts and parts[0] == "DCC" else []


def parse_offer(text):
    if not (text.startswith(CTCP + "DCC SEND ") and text.endswith(CTCP)):
        return None
    p = split_ctcp_args(text)
    if len(p) < 5:
        return None
    off = dict(name=p[1], ip_raw=p[2], port_raw=p[3], size_raw=p[4],
               token=p[5] if len(p) > 5 else None, extra=p[6:])
    ip = p[2]
    if re.fullmatch(r"-?\d+", ip):
        off["ip_form"] = "integer"
        off["ip"] = str(ipaddress.IPv4Address(int(ip) & 0xFFFFFFFF))
        off["ip_signed"] = int(ip) < 0
    else:
        a = ipaddress.ip_address(ip)
        off["ip_form"] = f"ipv{a.version}-literal"
        off["ip"] = str(a)
    off["port"] = int(p[3])
    off["size"] = int(p[4])
    off["size_signed"] = p[4].startswith("-")
    off["port_signed"] = p[3].startswith("-")
    off["passive"] = off["port"] == 0
    off["nonzero_port_with_token"] = off["port"] != 0 and off["token"] is not None
    return off


class Acker:
    def __init__(self, sock, width):
        self.sock, self.width = sock, width
        self.partial, self.newest, self.written = b"", None, 0

    def queue(self, v):
        self.newest = v

    def flush(self):
        while True:
            if not self.partial:
                if self.newest is None:
                    return
                v = self.newest
                self.partial = struct.pack(">I", v & 0xFFFFFFFF) if self.width == 4 else struct.pack(">Q", v)
                self.newest = None
            try:
                n = self.sock.send(self.partial)
            except (BlockingIOError, InterruptedError):
                return
            self.written += n
            self.partial = self.partial[n:]


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--server", required=True)
    ap.add_argument("--port", type=int, default=6667)
    ap.add_argument("--nick", required=True)
    ap.add_argument("--sender", required=True)
    ap.add_argument("--channel", required=True)
    ap.add_argument("--ack-width", type=int, choices=(4, 8), default=4)
    ap.add_argument("--listen-ip", help="own address for passive answers")
    ap.add_argument("--listen-port", type=int, default=45000)
    ap.add_argument("--save", help="write the file here (needed for resume); else stream-hash")
    ap.add_argument("--cut", type=int, default=0, help="close after this many bytes, then resume")
    ap.add_argument("--resume-at", type=int, default=0, help="RESUME position (default: the cut)")
    ap.add_argument("--expect-size", type=int, required=True)
    ap.add_argument("--expect-sha256", required=True)
    ap.add_argument("--offer-timeout", type=float, default=90)
    ap.add_argument("--stall", type=float, default=60)
    ap.add_argument("--grace", type=float, default=30, help="wait for the sender's close after the last byte")
    ap.add_argument("--no-quit", action="store_true", help="do not tell the sender to quit")
    ap.add_argument("--out", required=True)
    a = ap.parse_args()
    rec = dict(args=vars(a), started=time.time(), sender_lines=[], attempts=[])

    def sink(line):
        p = parse_msg(line)
        if p and p[0].lower() == a.sender.lower():
            rec["sender_lines"].append(dict(t=round(time.time(), 3), kind=p[1], to=p[2],
                                            text=p[3].replace(CTCP, "\\x01")))

    def on_term(signum, frame):
        raise SystemExit("stopped by the check runner (sender exited)")

    signal.signal(signal.SIGTERM, on_term)
    rc = 2
    try:
        rc = run(a, rec, sink)
    except (Exception, SystemExit) as e:  # any failure still ends in a record
        rec["error"] = f"{type(e).__name__}: {e}"
    rec["finished"] = time.time()
    with open(a.out, "w") as f:
        json.dump(rec, f, indent=1)
    log(f"result ok={rec.get('sha256_ok')} error={rec.get('error')}")
    return rc


def wait_offer(irc, a, rec):
    def pred(line):
        p = parse_msg(line)
        if p and p[0].lower() == a.sender.lower():
            off = parse_offer(p[3])
            if off:
                off.update(via=p[1], to=p[2], to_channel=p[2].startswith(("#", "&", "+", "!")))
                return off
        return None
    return irc.wait_for(pred, a.offer_timeout)


def wait_accept(irc, a):
    def pred(line):
        p = parse_msg(line)
        if p and p[0].lower() == a.sender.lower() and p[3].startswith(CTCP + "DCC ACCEPT"):
            return split_ctcp_args(p[3])
        return None
    return irc.wait_for(pred, 60)


def open_data(irc, a, off, start):
    """Returns a connected data socket for this offer, active or passive."""
    if not off["passive"]:
        return socket.create_connection((off["ip"], off["port"]), timeout=30)
    if not a.listen_ip:
        raise RuntimeError("passive offer but no --listen-ip")
    fam = socket.AF_INET6 if ":" in a.listen_ip else socket.AF_INET
    ls = socket.socket(fam, socket.SOCK_STREAM)
    ls.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    ls.bind((a.listen_ip, a.listen_port))
    ls.listen(1)
    ipf = str(int(ipaddress.IPv4Address(a.listen_ip))) if fam == socket.AF_INET else a.listen_ip
    name = f'"{off["name"]}"' if " " in off["name"] else off["name"]
    irc.send(f"PRIVMSG {a.sender} :{CTCP}DCC SEND {name} {ipf} {a.listen_port} {off['size']} {off['token']}{CTCP}")
    end = time.monotonic() + 60
    while time.monotonic() < end:
        r, _, _ = select.select([ls], [], [], 0.5)
        if r:
            s, peer = ls.accept()
            ls.close()
            return s
        irc.poll(0)
    ls.close()
    raise TimeoutError("sender did not connect to the passive listener")


def transfer(irc, a, data, start, size, limit, fh, h):
    """Receives from start until size (or limit for a cut). Returns a stats dict."""
    data.setblocking(False)
    acker = Acker(data, a.ack_width)
    pos, t0, t_full, end_kind, last = start, time.monotonic(), None, None, time.monotonic()
    while True:
        now = time.monotonic()
        if t_full is not None and now - t_full > a.grace:
            end_kind = "TIMEOUT_AFTER_FULL"
            break
        if now - last > a.stall:
            end_kind = "STALL"
            break
        wl = [data] if (acker.partial or acker.newest is not None) else []
        r, w, _ = select.select([data, irc.sock], wl, [], 1.0)
        if irc.sock in r:
            irc.poll(0)
        if data in w:
            try:
                acker.flush()
            except OSError:
                pass
        if data in r:
            try:
                chunk = data.recv(READ)
            except ConnectionResetError:
                end_kind = "RST"
                break
            except (BlockingIOError, InterruptedError):
                continue
            if not chunk:
                end_kind = "FIN"
                break
            last = time.monotonic()
            room = size - pos
            chunk = chunk[:max(room, 0)]
            if fh:
                fh.write(chunk)
            if h:
                h.update(chunk)
            pos += len(chunk)
            acker.queue(pos)
            try:
                acker.flush()
            except OSError:
                pass
            if limit and pos >= limit:
                end_kind = "CUT_BY_RECEIVER"
                break
            if pos >= size and t_full is None:
                t_full = time.monotonic()
    t_end = time.monotonic()
    data.close()
    return dict(start=start, end_position=pos, bytes=pos - start, end_kind=end_kind,
                seconds=round(t_end - t0, 3),
                mbytes_per_s=round((pos - start) / 1e6 / max(t_end - t0, 1e-6), 1),
                close_after_full_ms=round((t_end - t_full) * 1000, 1) if t_full else None,
                ack_bytes_written=acker.written)


def run(a, rec, sink):
    irc = Irc(a.server, a.port, a.nick, sink)
    if not irc.wait_for(lambda l: " 001 " in l, 30):
        rec["error"] = "no IRC welcome"
        return 2
    irc.send(f"JOIN {a.channel}")
    irc.wait_for(lambda l: " 366 " in l, 15)
    size = a.expect_size
    fh = open(a.save, "w+b") if a.save else None
    h = None if a.save else hashlib.sha256()
    off = wait_offer(irc, a, rec)
    if not off:
        rec["error"] = "no DCC SEND offer"
        return 2
    rec["offers"] = [off]
    if off["size"] != size:
        rec["error"] = f"offer size {off['size']} differs from {size}"
        return 2
    data = open_data(irc, a, off, 0)
    st = transfer(irc, a, data, 0, size, a.cut, fh, h)
    rec["attempts"].append(st)
    if a.cut:
        pos = a.resume_at or st["end_position"]
        rec["resume_position"] = pos
        time.sleep(1)
        irc.send(f"PRIVMSG {a.sender} :resend")
        off2 = wait_offer(irc, a, rec)
        if not off2:
            rec["error"] = "no re-offer after resend"
            return 2
        rec["offers"].append(off2)
        port = off2["port"]
        tok = f" {off2['token']}" if off2["passive"] else ""
        name = f'"{off2["name"]}"' if " " in off2["name"] else off2["name"]
        irc.send(f"PRIVMSG {a.sender} :{CTCP}DCC RESUME {name} {port} {pos}{tok}{CTCP}")
        acc = wait_accept(irc, a)
        if not acc:
            rec["error"] = "no DCC ACCEPT"
            return 2
        rec["accept"] = acc
        if int(acc[3]) != pos:
            rec["error"] = f"ACCEPT position {acc[3]} differs from {pos}"
            return 2
        fh.seek(pos)
        fh.truncate(pos)
        data = open_data(irc, a, off2, pos)
        st = transfer(irc, a, data, pos, size, 0, fh, None)
        rec["attempts"].append(st)
    if fh:
        fh.flush()
        fh.seek(0)
        h = hashlib.sha256()
        while True:
            b = fh.read(1 << 20)
            if not b:
                break
            h.update(b)
        fh.close()
    final = rec["attempts"][-1]
    rec["sha256"] = h.hexdigest()
    rec["received_size"] = final["end_position"]
    rec["sha256_ok"] = final["end_position"] == size and rec["sha256"] == a.expect_sha256
    if not a.no_quit:
        irc.wait_for(lambda l: False, 2)
        irc.send(f"PRIVMSG {a.sender} :quit")
        irc.wait_for(lambda l: False, 2)
    irc.send("QUIT :done")
    return 0 if rec["sha256_ok"] else 1


if __name__ == "__main__":
    sys.exit(main())
