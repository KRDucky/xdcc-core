# SPDX-License-Identifier: GPL-3.0-or-later
"""Trims an E1 capture to the end of the DCC transfer and summarises how it ended.

Research artifact, standard library only. Reads a classic pcap (Ethernet, IPv4)
written by tcpdump with a small snaplen, finds the DCC connection named in the
probe's JSON record, and writes:
  - a trimmed pcap with the handshake, every FIN or RST, and the last packets;
  - a JSON summary: who closed first and how, the order of the bot's close and
    the probe's final ACK frame, how much of the stream the bot put on the wire,
    and how many ACK bytes the bot's kernel acknowledged.
"""
import collections
import json
import struct
import sys

KEEP_LAST = 60
FIN, SYN, RST = 0x01, 0x02, 0x04


def read_header(f):
    """Reads and checks the pcap file header; returns it with its byte order and time scale."""
    hdr = f.read(24)
    if len(hdr) < 24:
        raise SystemExit(f"pcap header truncated ({len(hdr)} bytes)")
    magic = struct.unpack("<I", hdr[:4])[0]
    if magic == 0xA1B2C3D4:
        endian, scale = "<", 1e-6
    elif magic == 0xA1B23C4D:
        endian, scale = "<", 1e-9
    else:
        raise SystemExit(f"unsupported pcap magic {magic:#x}")
    linktype = struct.unpack(endian + "I", hdr[20:24])[0]
    if linktype != 1:
        raise SystemExit(f"unsupported linktype {linktype}")
    return hdr, endian, scale


def packets(path):
    with open(path, "rb") as f:
        hdr, endian, scale = read_header(f)
        while True:
            rh = f.read(16)
            if len(rh) < 16:
                return
            sec, frac, incl, orig = struct.unpack(endian + "IIII", rh)
            data = f.read(incl)
            yield hdr, rh, data, sec + frac * scale, orig


def parse_tcp(data):
    if len(data) < 14 + 20 or struct.unpack(">H", data[12:14])[0] != 0x0800:
        return None
    ip = data[14:]
    ihl = (ip[0] & 0x0F) * 4
    total = struct.unpack(">H", ip[2:4])[0]
    if ip[9] != 6:
        return None
    src = ".".join(str(b) for b in ip[12:16])
    dst = ".".join(str(b) for b in ip[16:20])
    tcp = ip[ihl:]
    if len(tcp) < 20:
        return None
    sport, dport, seq, ack = struct.unpack(">HHII", tcp[:12])
    doff = (tcp[12] >> 4) * 4
    flags = tcp[13]
    paylen = total - ihl - doff
    payload = tcp[doff:]  # possibly truncated by the snaplen
    return dict(src=src, dst=dst, sport=sport, dport=dport, seq=seq, ack=ack,
                flags=flags, paylen=paylen, payload=payload)


class Unwrap:
    """Turns 32-bit sequence numbers into 64-bit stream offsets."""

    def __init__(self, isn):
        self.isn = isn
        self.last = 0

    def __call__(self, seq):
        rel = (seq - self.isn - 1) & 0xFFFFFFFF
        base = self.last & ~0xFFFFFFFF
        cand = base | rel
        if cand < self.last - (1 << 31):
            cand += 1 << 32
        elif cand > self.last + (1 << 31) and cand >= (1 << 32):
            cand -= 1 << 32
        self.last = max(self.last, cand)
        return cand


def summarise(pcap_path, rec, out_pcap):
    port = rec["offer"]["port"]
    width = rec["ack_width"]
    ack_total = rec.get("ack_bytes_written") or 0
    final_written = rec.get("final_ack_written")
    tail = collections.deque(maxlen=KEEP_LAST)
    keep_idx = set()
    allpk = []
    s = dict(bot_fin_t=None, bot_rst_t=None, probe_fin_t=None, probe_rst_t=None,
             bot_last_data_t=None, bot_stream_end=0, probe_final_ack_pkt_t=None,
             bot_kernel_acked_probe_bytes=0, probe_kernel_acked_bot_bytes=0,
             packets=0, rst_count_from_bot=0)
    bot_unwrap = probe_unwrap = None
    bot_isn = probe_isn = None
    hdr = None
    first_t = None
    kept = []  # (index, rh, data)
    idx = -1
    conn = None  # (probe addr, probe port, bot addr, bot port) from the probe's SYN
    for hdr, rh, data, t, orig in packets(pcap_path):
        p = parse_tcp(data)
        if not p or port not in (p["sport"], p["dport"]):
            continue
        # The DCC connection is the first one the probe opens to the offer
        # port; packets of any other connection on that port are not counted.
        tup = (p["src"], p["sport"], p["dst"], p["dport"])
        if conn is None and p["dport"] == port and p["flags"] & (SYN | 0x10) == SYN:
            conn = tup
        if tup != conn and tup[2:] + tup[:2] != conn:
            continue
        idx += 1
        s["packets"] += 1
        if first_t is None:
            first_t = t
        from_bot = p["sport"] == port
        if p["flags"] & SYN:
            if from_bot:
                bot_isn = p["seq"]
                bot_unwrap = Unwrap(bot_isn)
            else:
                probe_isn = p["seq"]
                probe_unwrap = Unwrap(probe_isn)
        special = bool(p["flags"] & (SYN | FIN | RST))
        if from_bot:
            if p["paylen"] > 0 and bot_unwrap:
                end = bot_unwrap(p["seq"]) + p["paylen"]
                s["bot_stream_end"] = max(s["bot_stream_end"], end)
                s["bot_last_data_t"] = t
            if p["flags"] & FIN and s["bot_fin_t"] is None:
                s["bot_fin_t"] = t
            if p["flags"] & RST:
                s["rst_count_from_bot"] += 1
                if s["bot_rst_t"] is None:
                    s["bot_rst_t"] = t
            if p["flags"] & 0x10 and probe_unwrap and not p["flags"] & RST:
                s["bot_kernel_acked_probe_bytes"] = max(
                    s["bot_kernel_acked_probe_bytes"], probe_unwrap(p["ack"]))
        else:
            if p["paylen"] > 0 and probe_unwrap:
                start = probe_unwrap(p["seq"])
                if final_written and start + p["paylen"] == ack_total and s["probe_final_ack_pkt_t"] is None:
                    s["probe_final_ack_pkt_t"] = t
                    special = True
            if p["flags"] & FIN and s["probe_fin_t"] is None:
                s["probe_fin_t"] = t
            if p["flags"] & RST and s["probe_rst_t"] is None:
                s["probe_rst_t"] = t
            if p["flags"] & 0x10 and bot_unwrap and not p["flags"] & RST:
                s["probe_kernel_acked_bot_bytes"] = max(
                    s["probe_kernel_acked_bot_bytes"], bot_unwrap(p["ack"]))
        item = (idx, rh, data)
        if special:
            kept.append(item)
        tail.append(item)
    merged = {i: (rh, d) for i, rh, d in kept}
    for i, rh, d in tail:
        merged[i] = (rh, d)
    if hdr is None:  # no packet records: the trimmed capture is the header alone
        with open(pcap_path, "rb") as f:
            hdr = read_header(f)[0]
    with open(out_pcap, "wb") as f:
        f.write(hdr)
        for i in sorted(merged):
            rh, d = merged[i]
            f.write(rh)
            f.write(d)
    # Relative times, in ms from the bot's last data packet.
    ref = s["bot_last_data_t"]
    rel = {}
    for k in ("bot_fin_t", "bot_rst_t", "probe_fin_t", "probe_rst_t", "probe_final_ack_pkt_t"):
        rel[k.replace("_t", "_ms_after_last_bot_data")] = (
            round((s[k] - ref) * 1000, 3) if (s[k] is not None and ref is not None) else None)
    bot_close_t = min([x for x in (s["bot_fin_t"], s["bot_rst_t"]) if x is not None], default=None)
    if bot_close_t is None:
        order = "bot did not close"
    elif s["probe_final_ack_pkt_t"] is None:
        order = "bot closed; final ACK never on the wire"
    elif bot_close_t < s["probe_final_ack_pkt_t"]:
        order = "bot closed before the final ACK"
    else:
        order = "bot closed after the final ACK"
    if s["bot_fin_t"] is not None and (s["bot_rst_t"] is None or s["bot_fin_t"] <= s["bot_rst_t"]):
        first_close = "FIN" if s["bot_rst_t"] is None else "FIN then RST"
    elif s["bot_rst_t"] is not None:
        first_close = "RST"
    else:
        first_close = "none"
    expected = rec.get("expected_bytes") or (rec["expect_size"] - rec.get("start", 0))
    return dict(
        capture_packets_dcc=s["packets"],
        kept_packets=len(merged),
        bot_close=first_close,
        bot_rst_packets=s["rst_count_from_bot"],
        close_order=order,
        bot_stream_bytes_on_wire=s["bot_stream_end"],
        bot_stream_missing_on_wire=max(expected - s["bot_stream_end"], 0),
        probe_tcp_acked_bot_bytes=s["probe_kernel_acked_bot_bytes"],
        bot_tcp_acked_probe_bytes=s["bot_kernel_acked_probe_bytes"],
        probe_ack_bytes_written=ack_total,
        probe_ack_bytes_unacked_by_bot_tcp=max(ack_total - s["bot_kernel_acked_probe_bytes"], 0),
        **rel,
    )


def main():
    pcap_path, rec_path, out_pcap, out_json = sys.argv[1:5]
    with open(rec_path) as f:
        rec = json.load(f)
    summary = summarise(pcap_path, rec, out_pcap)
    with open(out_json, "w") as f:
        json.dump(summary, f, indent=1)
    print(json.dumps(summary))


if __name__ == "__main__":
    main()
