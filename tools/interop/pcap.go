// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"sort"
)

// A minimal reader for classic pcap files with Ethernet frames, as tcpdump
// writes them for "-i eth0": IPv4 or IPv6 carrying TCP, no VLAN tags or
// IPv6 extension headers (none occur on the test network). It summarises
// the DCC connections of a run and writes a trimmed copy.

type pcapPacket struct {
	ts       int64 // microseconds
	raw      []byte
	hdr      [16]byte
	src, dst netip.AddrPort
	seq, ack uint32
	flags    uint8
	payLen   int    // TCP payload length from the IP header
	payload  []byte // the captured part of the payload
}

const (
	tcpFIN = 0x01
	tcpSYN = 0x02
	tcpRST = 0x04
	tcpACK = 0x10
)

// pcapHeader is a file's global header and how to read its records.
type pcapHeader struct {
	raw   [24]byte
	order binary.ByteOrder
	nano  bool
}

// scanPcapFile calls fn for each TCP packet of the file at path, in order.
// fn must not keep the packet: its buffers are reused.
func scanPcapFile(path string, fn func(*pcapPacket)) (pcapHeader, error) {
	f, err := os.Open(path)
	if err != nil {
		return pcapHeader{}, err
	}
	defer f.Close()
	return scanPcap(bufio.NewReaderSize(f, 1<<20), fn)
}

func scanPcap(r io.Reader, fn func(*pcapPacket)) (pcapHeader, error) {
	var h pcapHeader
	if _, err := io.ReadFull(r, h.raw[:]); err != nil {
		return h, fmt.Errorf("pcap header: %w", err)
	}
	switch {
	case binary.LittleEndian.Uint32(h.raw[:]) == 0xa1b2c3d4:
		h.order = binary.LittleEndian
	case binary.BigEndian.Uint32(h.raw[:]) == 0xa1b2c3d4:
		h.order = binary.BigEndian
	case binary.LittleEndian.Uint32(h.raw[:]) == 0xa1b23c4d:
		h.order, h.nano = binary.LittleEndian, true
	case binary.BigEndian.Uint32(h.raw[:]) == 0xa1b23c4d:
		h.order, h.nano = binary.BigEndian, true
	default:
		return h, errors.New("not a pcap file")
	}
	if lt := h.order.Uint32(h.raw[20:]); lt != 1 {
		return h, fmt.Errorf("link type %d, want Ethernet (1)", lt)
	}
	buf := make([]byte, 1<<18)
	for {
		var pk pcapPacket
		if _, err := io.ReadFull(r, pk.hdr[:]); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return h, nil // a capture cut while writing ends here
			}
			return h, err
		}
		sec, frac := h.order.Uint32(pk.hdr[0:]), h.order.Uint32(pk.hdr[4:])
		if h.nano {
			frac /= 1000
		}
		pk.ts = int64(sec)*1e6 + int64(frac)
		incl := h.order.Uint32(pk.hdr[8:])
		if incl > uint32(len(buf)) {
			return h, fmt.Errorf("packet of %d bytes", incl)
		}
		pk.raw = buf[:incl]
		if _, err := io.ReadFull(r, pk.raw); err != nil {
			return h, nil
		}
		if decodeTCP(&pk) {
			fn(&pk)
		}
	}
}

// decodeTCP fills the TCP fields; it reports false for anything else.
func decodeTCP(pk *pcapPacket) bool {
	b := pk.raw
	if len(b) < 14 {
		return false
	}
	et := binary.BigEndian.Uint16(b[12:])
	b = b[14:]
	var src, dst netip.Addr
	var l4 []byte
	var l4Len int
	switch et {
	case 0x0800:
		if len(b) < 20 || b[9] != 6 {
			return false
		}
		ihl := int(b[0]&0x0f) * 4
		total := int(binary.BigEndian.Uint16(b[2:]))
		if len(b) < ihl {
			return false
		}
		src, dst = netip.AddrFrom4([4]byte(b[12:16])), netip.AddrFrom4([4]byte(b[16:20]))
		l4, l4Len = b[ihl:], total-ihl
	case 0x86dd:
		if len(b) < 40 || b[6] != 6 {
			return false
		}
		src, dst = netip.AddrFrom16([16]byte(b[8:24])), netip.AddrFrom16([16]byte(b[24:40]))
		l4, l4Len = b[40:], int(binary.BigEndian.Uint16(b[4:]))
	default:
		return false
	}
	if len(l4) < 20 {
		return false
	}
	off := int(l4[12]>>4) * 4
	pk.src = netip.AddrPortFrom(src, binary.BigEndian.Uint16(l4[0:]))
	pk.dst = netip.AddrPortFrom(dst, binary.BigEndian.Uint16(l4[2:]))
	pk.seq, pk.ack = binary.BigEndian.Uint32(l4[4:]), binary.BigEndian.Uint32(l4[8:])
	pk.flags = l4[13]
	pk.payLen = max(l4Len-off, 0)
	if len(l4) > off {
		pk.payload = l4[off:min(len(l4), off+pk.payLen)]
	}
	return true
}

// DCCConn summarises one DCC connection, as seen from the receiver.
type DCCConn struct {
	Receiver, Sender  string // address:port of each side
	ReceiverConnected bool   // the receiver sent the SYN (active DCC)
	DataBytes         uint64 // highest stream offset the sender put on the wire
	AckBytes          uint64 // bytes the receiver sent (ACK frames)
	AckSegments       int
	FirstAckSegment   int    // payload length of the receiver's first segment
	AckTail           string // hex of the receiver's last ACK bytes, up to 8
	AckFinal8         bool   // the last 8 receiver bytes are the stream's end as a 64-bit value
	AckFinal4         bool   // the last 4 are its low 32 bits
	FirstFIN          string // "sender", "receiver" or ""
	RST               string // who sent an RST: "sender", "receiver", "both" or ""
	DurationMS        int64  // SYN to the last packet
	Packets           int
}

// summariseDCC returns one summary per connection of the capture, in order
// of their SYN. receiver is the receiver's address. start is each
// connection's starting stream position, the resume offset, which the ACK
// check needs; it is matched to connections in order.
func summariseDCC(path string, receiver netip.Addr, starts []uint64) ([]DCCConn, int, error) {
	type key struct{ a, b netip.AddrPort }
	type state struct {
		c          DCCConn
		isn        uint32
		haveISN    bool
		first, end int64
		tail       []byte
		tailNext   uint32
		order      int
	}
	conns := map[key]*state{}
	var n, total int
	_, err := scanPcapFile(path, func(pk *pcapPacket) {
		total++
		fromRecv := pk.src.Addr() == receiver
		k := key{pk.src, pk.dst}
		if !fromRecv {
			k = key{pk.dst, pk.src}
		}
		st := conns[k]
		if st == nil {
			if pk.flags&tcpSYN == 0 {
				return // a connection that began before the capture
			}
			st = &state{order: n, first: pk.ts}
			n++
			st.c.Receiver, st.c.Sender = k.a.String(), k.b.String()
			conns[k] = st
		}
		st.c.Packets++
		st.end = pk.ts
		if pk.flags&tcpSYN != 0 && pk.flags&tcpACK == 0 {
			st.c.ReceiverConnected = fromRecv
		}
		if !fromRecv && pk.flags&tcpSYN != 0 {
			st.isn, st.haveISN = pk.seq, true
		}
		if !fromRecv && st.haveISN && pk.payLen > 0 {
			end := uint64(pk.seq-st.isn-1) + uint64(pk.payLen)
			// Offsets past 4 GiB wrap the 32-bit sequence space.
			for end+1<<31 < st.c.DataBytes {
				end += 1 << 32
			}
			st.c.DataBytes = max(st.c.DataBytes, end)
		}
		if fromRecv && pk.payLen > 0 {
			st.c.AckBytes += uint64(pk.payLen)
			st.c.AckSegments++
			if st.c.FirstAckSegment == 0 {
				st.c.FirstAckSegment = pk.payLen
			}
			if len(pk.payload) == pk.payLen {
				if pk.seq != st.tailNext {
					st.tail = nil // a gap or a retransmission: restart the tail
				}
				st.tail = append(st.tail, pk.payload...)
				if len(st.tail) > 8 {
					st.tail = st.tail[len(st.tail)-8:]
				}
				st.tailNext = pk.seq + uint32(pk.payLen)
			} else {
				st.tail = nil
			}
		}
		side := "sender"
		if fromRecv {
			side = "receiver"
		}
		if pk.flags&tcpFIN != 0 && st.c.FirstFIN == "" {
			st.c.FirstFIN = side
		}
		if pk.flags&tcpRST != 0 {
			switch st.c.RST {
			case "":
				st.c.RST = side
			case side:
			default:
				st.c.RST = "both"
			}
		}
	})
	if err != nil {
		return nil, total, err
	}
	out := make([]*state, 0, len(conns))
	for _, st := range conns {
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].order < out[j].order })
	res := make([]DCCConn, len(out))
	for i, st := range out {
		st.c.DurationMS = (st.end - st.first) / 1000
		st.c.AckTail = hex.EncodeToString(st.tail)
		var start uint64
		if i < len(starts) {
			start = starts[i]
		}
		total := start + st.c.DataBytes
		if len(st.tail) >= 8 && binary.BigEndian.Uint64(st.tail[len(st.tail)-8:]) == total {
			st.c.AckFinal8 = true
		}
		if len(st.tail) >= 4 && binary.BigEndian.Uint32(st.tail[len(st.tail)-4:]) == uint32(total) {
			st.c.AckFinal4 = true
		}
		res[i] = st.c
	}
	return res, total, nil
}

// ackWidthSeen infers the ACK frame width of a connection: 8 when the last
// eight bytes were the 64-bit end position, 4 when only the last four
// matched, and "" when neither did (no final ACK seen).
func ackWidthSeen(c DCCConn) string {
	switch {
	case c.AckFinal8 && c.AckBytes%8 == 0 && c.FirstAckSegment%8 == 0:
		return "8"
	case c.AckFinal4:
		return "4"
	}
	return ""
}

// trimPcap copies the TCP packets of the capture at src to dst, keeping
// every SYN, FIN and RST, the first head packets and the last tail ones.
// total is the number of TCP packets in src.
func trimPcap(src, dst string, total, head, tail int) error {
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	w.Write(make([]byte, 24)) // the global header, written at the end
	var i int
	var werr error
	h, err := scanPcapFile(src, func(pk *pcapPacket) {
		if i < head || i >= total-tail || pk.flags&(tcpSYN|tcpFIN|tcpRST) != 0 {
			w.Write(pk.hdr[:])
			if _, err := w.Write(pk.raw); err != nil && werr == nil {
				werr = err
			}
		}
		i++
	})
	if err != nil {
		return err
	}
	if werr != nil {
		return werr
	}
	// Now the header is known: write it over the placeholder.
	if err := w.Flush(); err != nil {
		return err
	}
	if _, err := f.WriteAt(h.raw[:], 0); err != nil {
		return err
	}
	return f.Close()
}
