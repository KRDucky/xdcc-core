# SPDX-License-Identifier: GPL-3.0-or-later
"""Small DCC receiver used only to check the mIRC sender image on its own.

Research artifact, not production code, not part of the Go module. Python 3
standard library only; run with `python3 -I`. It joins the channel, waits for
DCC SEND offers from the sender, and runs one scenario:

  full         accept the first offer and receive the whole file
  resume       receive --cut bytes of the first offer, close the connection,
               PRIVMSG the sender "resend", answer the re-offer with
               DCC RESUME at --resume-at (default: --cut), check the overlap
               against the bytes already held, then receive the rest
  resume-only  no first transfer: answer the first offer with DCC RESUME at
               --resume-at, using a partial file made from --source, and
               record whether ACCEPT arrives (edge positions)
  ignore       record the first offer and do not answer it

Active offers are connected to; passive offers (port 0 plus token) are
answered with our own listening address (--listen-ip, IPv4 or IPv6). ACKs are
absolute positions, --ack 4 (classic, modulo 2^32), 8 (64-bit), auto (8 when
the size exceeds 32 bits) or none. After the last byte the receiver keeps
reading until the sender closes or --grace seconds pass, and records how the
sender closed (EOF, reset, or still open). At the end it sends "quit".

One JSON record is written to --record.
"""
import argparse
import hashlib
import ipaddress
import json
import os
import select
import socket
import struct
import sys
import time

CTCP = "\x01"
READ_SIZE = 256 * 1024
T0 = time.monotonic()


def log(msg):
    print(f"[{time.monotonic() - T0:9.3f}] {msg}", flush=True)


class Irc:
    def __init__(self, host, port, nick, family):
        infos = socket.getaddrinfo(host, port, family, socket.SOCK_STREAM)
        last = None
        for fam, typ, proto, _, addr in infos:
            try:
                s = socket.socket(fam, typ, proto)
                s.settimeout(30)
                s.connect(addr)
                break
            except OSError as e:
                last = e
        else:
            raise ConnectionError(f"cannot connect to IRC: {last}")
        self.sock = s
        self.buf = b""
        self.lines = []
        self.send(f"NICK {nick}")
        self.send(f"USER {nick} 0 * :m11 mirc check receiver")

    def send(self, line):
        log(f"irc> {line!r}")
        self.sock.sendall(line.encode() + b"\r\n")

    def read_line(self, deadline):
        while b"\n" not in self.buf:
            left = deadline - time.monotonic()
            if left <= 0:
                return None
            r, _, _ = select.select([self.sock], [], [], min(left, 1.0))
            if not r:
                continue
            data = self.sock.recv(65536)
            if not data:
                raise ConnectionError("IRC connection closed")
            self.buf += data
        raw, self.buf = self.buf.split(b"\n", 1)
        line = raw.rstrip(b"\r").decode("utf-8", "replace")
        if line.startswith("PING"):
            self.send("PONG" + line[4:])
            return ""
        self.lines.append([round(time.monotonic() - T0, 3), line])
        return line

    def wait_for(self, pred, timeout):
        deadline = time.monotonic() + timeout
        while True:
            line = self.read_line(deadline)
            if line is None:
                return None
            if line:
                v = pred(line)
                if v:
                    return v


def privmsg_from(line, nick):
    """Returns the PRIVMSG text if the line is a PRIVMSG from nick."""
    if not line.startswith(":"):
        return None
    prefix, _, rest = line[1:].partition(" ")
    if prefix.split("!", 1)[0].lower() != nick.lower():
        return None
    cmd, _, rest = rest.partition(" ")
    if cmd != "PRIVMSG":
        return None
    _, _, text = rest.partition(" :")
    return text


def parse_send(text):
    """Parses 'DCC SEND <name> <addr> <port> <size> [token]' (CTCP stripped)."""
    body = text[len("DCC SEND "):]
    if body.startswith('"'):
        end = body.rfind('" ')
        name_wire, tail = body[:end + 1], body[end + 2:].split()
    else:
        parts = body.split()
        n = 5 if len(parts) >= 5 and parts[-3] == "0" else 4
        n = min(n, len(parts))
        tail = parts[-(n - 1):]
        name_wire = " ".join(parts[:-(n - 1)])
    addr, port, size = tail[0], int(tail[1]), int(tail[2])
    token = tail[3] if len(tail) > 3 else None
    if ":" in addr:
        ip = str(ipaddress.IPv6Address(addr))
    elif "." in addr:
        ip = str(ipaddress.IPv4Address(addr))
    else:
        ip = str(ipaddress.IPv4Address(int(addr)))
    return dict(name_wire=name_wire, addr_field=addr, ip=ip, port=port,
                size=size, token=token, raw=text)


class Acker:
    """Non-blocking ACK writer: unsent frames are replaced by the newest
    value, but a frame already partly written is always completed."""

    def __init__(self, sock, width):
        self.sock, self.width = sock, width
        self.partial = b""
        self.latest = None
        self.sent_frames = 0
        self.last_value = None

    def queue(self, value):
        if self.width:
            self.latest = value

    def flush(self):
        while True:
            if not self.partial:
                if self.latest is None:
                    return
                v = self.latest
                self.latest = None
                if self.width == 4:
                    self.partial = struct.pack(">I", v & 0xFFFFFFFF)
                else:
                    self.partial = struct.pack(">Q", v)
                self.last_value = v
                self.sent_frames += 1
            try:
                n = self.sock.send(self.partial)
            except (BlockingIOError, InterruptedError):
                return
            self.partial = self.partial[n:]


def open_data(irc, a, offer, position, rec):
    """Returns a connected data socket for this offer, actively or passively."""
    if offer["port"] != 0:
        fam = socket.AF_INET6 if ":" in offer["ip"] else socket.AF_INET
        s = socket.socket(fam, socket.SOCK_STREAM)
        s.settimeout(30)
        s.connect((offer["ip"], offer["port"]))
        rec["connects"].append(dict(kind="active", ip=offer["ip"], port=offer["port"]))
        return s
    lip = a.listen_ip
    fam = socket.AF_INET6 if ":" in lip else socket.AF_INET
    ls = socket.socket(fam, socket.SOCK_STREAM)
    ls.bind((lip, 0))
    ls.listen(1)
    lport = ls.getsockname()[1]
    addr_field = lip if ":" in lip else str(int(ipaddress.IPv4Address(lip)))
    irc.send(f"PRIVMSG {a.sender} :{CTCP}DCC SEND {offer['name_wire']} {addr_field} "
             f"{lport} {offer['size']} {offer['token']}{CTCP}")
    ls.settimeout(60)
    s, peer = ls.accept()
    ls.close()
    rec["connects"].append(dict(kind="passive", listen=f"{lip}:{lport}", peer=str(peer[0])))
    return s


def receive(s, path, position, size, a, rec, verify=None):
    """Receives from position to size into path. verify is bytes already held
    beyond position (overlap) that the incoming data must match."""
    s.setblocking(False)
    width = a.ack
    if width == "auto":
        width = 8 if size > 0xFFFFFFFF else 4
    width = 0 if width == "none" else int(width)
    acker = Acker(s, width)
    pos = position
    overlap_ok = True
    vbuf = verify or b""
    f = open(path, "r+b" if os.path.exists(path) else "wb")
    f.seek(position)
    if a.initial_ack and width:
        acker.queue(position)
    stop_at = a.cut if (a.cut and rec["phase"] == "first") else None
    closed = None
    t_start = time.monotonic()
    t_done = None
    while True:
        acker.flush()
        want_w = [s] if (acker.partial or acker.latest is not None) else []
        timeout = 1.0
        if t_done is not None:
            timeout = max(0.0, a.grace - (time.monotonic() - t_done))
            if timeout == 0:
                closed = "still-open-after-grace"
                break
        r, w, _ = select.select([s], want_w, [], min(timeout, 1.0))
        if not r:
            if t_done is None and time.monotonic() - t_start > a.stall:
                closed = "stalled"
                break
            continue
        try:
            data = s.recv(READ_SIZE)
        except ConnectionResetError:
            closed = "reset"
            break
        except BlockingIOError:
            continue
        if not data:
            closed = "eof"
            break
        if t_done is not None:
            rec.setdefault("bytes_after_size", 0)
            rec["bytes_after_size"] += len(data)
            continue
        if vbuf:
            k = min(len(vbuf), len(data))
            if data[:k] != vbuf[:k]:
                overlap_ok = False
            vbuf = vbuf[k:]
        if stop_at is not None and pos + len(data) >= stop_at:
            data = data[:stop_at - pos]
            f.write(data)
            pos += len(data)
            acker.queue(pos)
            acker.flush()
            closed = "cut-by-receiver"
            break
        f.write(data)
        pos += len(data)
        acker.queue(pos)
        if pos >= size:
            t_done = time.monotonic()
            acker.flush()
    f.close()
    try:
        s.setblocking(True)
        s.settimeout(2)
        s.shutdown(socket.SHUT_RDWR)
    except OSError:
        pass
    s.close()
    secs = time.monotonic() - t_start
    return dict(start=position, end=pos, closed_by=closed, seconds=round(secs, 3),
                mib_s=round((pos - position) / 1048576 / secs, 1) if secs else None,
                ack_width=width, ack_frames=acker.sent_frames, last_ack=acker.last_value,
                overlap_ok=overlap_ok if verify else None)


def sha256_file(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        while True:
            b = f.read(4 * 1048576)
            if not b:
                return h.hexdigest()
            h.update(b)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--irc-host", required=True)
    ap.add_argument("--irc-port", type=int, default=6667)
    ap.add_argument("--ipv6-irc", action="store_true", help="reach IRC over IPv6")
    ap.add_argument("--nick", required=True)
    ap.add_argument("--channel", required=True)
    ap.add_argument("--sender", required=True)
    ap.add_argument("--scenario", choices=("full", "resume", "resume-only", "ignore"), default="full")
    ap.add_argument("--cut", type=int, default=0)
    ap.add_argument("--resume-at", type=int, default=None)
    ap.add_argument("--resume-name", default=None, help="name to send in RESUME, default: as offered")
    ap.add_argument("--source", help="file to build the partial from (resume-only)")
    ap.add_argument("--ack", choices=("4", "8", "auto", "none"), default="auto")
    ap.add_argument("--initial-ack", action="store_true")
    ap.add_argument("--listen-ip", default=None)
    ap.add_argument("--expect-sha256", default=None)
    ap.add_argument("--out", required=True, help="received file path")
    ap.add_argument("--record", required=True)
    ap.add_argument("--offer-timeout", type=float, default=120)
    ap.add_argument("--accept-timeout", type=float, default=20)
    ap.add_argument("--grace", type=float, default=30)
    ap.add_argument("--stall", type=float, default=120)
    ap.add_argument("--keep", action="store_true", help="keep the received file")
    ap.add_argument("--no-quit", action="store_true", help="do not ask the sender to quit")
    a = ap.parse_args()

    rec = dict(scenario=a.scenario, ack=a.ack, initial_ack=a.initial_ack, cut=a.cut,
               resume_at=a.resume_at, resume_name=a.resume_name, offers=[], ctcp_from_sender=[],
               connects=[], transfers=[], phase="first")
    result = "error"
    irc = None
    try:
        fam = socket.AF_INET6 if a.ipv6_irc else socket.AF_UNSPEC
        irc = Irc(a.irc_host, a.irc_port, a.nick, fam)
        if not irc.wait_for(lambda l: " 001 " in l, 30):
            raise RuntimeError("no welcome")
        irc.send(f"JOIN {a.channel}")

        def offer_pred(line):
            t = privmsg_from(line, a.sender)
            if t and t.startswith(CTCP):
                rec["ctcp_from_sender"].append(t.strip(CTCP))
                if t.strip(CTCP).startswith("DCC SEND "):
                    return parse_send(t.strip(CTCP))
            return None

        offer = irc.wait_for(offer_pred, a.offer_timeout)
        if not offer:
            raise RuntimeError("no offer")
        rec["offers"].append(offer)
        log(f"offer {offer}")
        if os.path.exists(a.out):
            os.unlink(a.out)
        if a.scenario == "ignore":
            result = "ignored"
        elif a.scenario in ("full", "resume"):
            s = open_data(irc, a, offer, 0, rec)
            t = receive(s, a.out, 0, offer["size"], a, rec)
            t["phase"] = "first"
            rec["transfers"].append(t)
            log(f"transfer {t}")
            if a.scenario == "resume":
                held = t["end"]
                rec["phase"] = "second"
                irc.send(f"PRIVMSG {a.sender} :resend")
                offer2 = irc.wait_for(offer_pred, a.offer_timeout)
                if not offer2:
                    raise RuntimeError("no re-offer")
                rec["offers"].append(offer2)
                result = resume_step(irc, a, offer2, held, rec)
            else:
                result = "complete" if t["end"] == offer["size"] else "short"
        else:  # resume-only
            with open(a.source, "rb") as src, open(a.out, "wb") as dst:
                want = min(a.resume_at, offer["size"])
                while want:
                    b = src.read(min(want, 4 * 1048576))
                    dst.write(b)
                    want -= len(b)
            rec["phase"] = "second"
            result = resume_step(irc, a, offer, os.path.getsize(a.out), rec)
        if result in ("complete", "short") and a.expect_sha256:
            got = sha256_file(a.out)
            rec["sha256"] = got
            rec["hash_ok"] = got == a.expect_sha256
            if not rec["hash_ok"]:
                result = "hash-mismatch"
    except Exception as e:  # noqa: BLE001 - research tool records any failure
        rec["error"] = f"{type(e).__name__}: {e}"
        log(rec["error"])
    finally:
        if irc:
            try:
                if not a.no_quit:
                    irc.send(f"PRIVMSG {a.sender} :quit")
                    irc.wait_for(lambda l: privmsg_from(l, a.sender) is not None, 3)
                irc.send("QUIT :done")
            except Exception:  # noqa: BLE001
                pass
            rec["irc_lines"] = irc.lines
        rec["result"] = result
        rec["size"] = rec["offers"][0]["size"] if rec["offers"] else None
        if not a.keep and os.path.exists(a.out):
            os.unlink(a.out)
        with open(a.record, "w") as f:
            json.dump(rec, f, indent=1)
        log(f"result {result}")
    return 0


def resume_step(irc, a, offer, held, rec):
    pos = held if a.resume_at is None else a.resume_at
    name = a.resume_name or offer["name_wire"]
    if offer["port"] == 0:
        line = f"DCC RESUME {name} 0 {pos} {offer['token']}"
    else:
        line = f"DCC RESUME {name} {offer['port']} {pos}"
    irc.send(f"PRIVMSG {a.sender} :{CTCP}{line}{CTCP}")
    rec["resume_sent"] = line

    def acc_pred(l):
        t = privmsg_from(l, a.sender)
        if t and t.startswith(CTCP):
            rec["ctcp_from_sender"].append(t.strip(CTCP))
            if t.strip(CTCP).startswith("DCC ACCEPT"):
                return t.strip(CTCP)
        return None

    acc = irc.wait_for(acc_pred, a.accept_timeout)
    rec["accept"] = acc
    if not acc:
        return "no-accept"
    verify = None
    if pos < held:
        with open(a.out, "rb") as f:
            f.seek(pos)
            verify = f.read(held - pos)
    s = open_data(irc, a, offer, pos, rec)
    t = receive(s, a.out, pos, offer["size"], a, rec, verify=verify)
    t["phase"] = "resumed"
    rec["transfers"].append(t)
    log(f"transfer {t}")
    if verify is not None and not t["overlap_ok"]:
        return "overlap-mismatch"
    return "complete" if t["end"] == offer["size"] else "short"


if __name__ == "__main__":
    sys.exit(main())
