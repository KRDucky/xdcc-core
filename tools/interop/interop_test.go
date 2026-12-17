// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KRDucky/xdcc-core/internal/rawline"
	"github.com/KRDucky/xdcc-core/proto"
)

// These tests cover the harness's pure parts. The harness itself needs
// Docker and runs only by hand (see docs/research/m11/README.md).

// pcapBuilder writes a classic pcap with Ethernet, IPv4 or IPv6, and TCP.
type pcapBuilder struct {
	buf bytes.Buffer
	ts  uint32
}

func newPcapBuilder() *pcapBuilder {
	b := &pcapBuilder{}
	h := make([]byte, 24)
	binary.LittleEndian.PutUint32(h[0:], 0xa1b2c3d4)
	binary.LittleEndian.PutUint16(h[4:], 2)
	binary.LittleEndian.PutUint16(h[6:], 4)
	binary.LittleEndian.PutUint32(h[16:], 65535)
	binary.LittleEndian.PutUint32(h[20:], 1)
	b.buf.Write(h)
	return b
}

// add writes one segment. snap cuts the captured payload, as tcpdump -s.
func (b *pcapBuilder) add(src, dst netip.AddrPort, seq uint32, flags uint8, payload []byte, snap int) {
	tcp := make([]byte, 20)
	binary.BigEndian.PutUint16(tcp[0:], src.Port())
	binary.BigEndian.PutUint16(tcp[2:], dst.Port())
	binary.BigEndian.PutUint32(tcp[4:], seq)
	tcp[12] = 5 << 4
	tcp[13] = flags
	var ip []byte
	eth := make([]byte, 14)
	if src.Addr().Is4() {
		binary.BigEndian.PutUint16(eth[12:], 0x0800)
		ip = make([]byte, 20)
		ip[0] = 0x45
		binary.BigEndian.PutUint16(ip[2:], uint16(40+len(payload)))
		ip[9] = 6
		s, d := src.Addr().As4(), dst.Addr().As4()
		copy(ip[12:], s[:])
		copy(ip[16:], d[:])
	} else {
		binary.BigEndian.PutUint16(eth[12:], 0x86dd)
		ip = make([]byte, 40)
		ip[0] = 0x60
		binary.BigEndian.PutUint16(ip[4:], uint16(20+len(payload)))
		ip[6] = 6
		s, d := src.Addr().As16(), dst.Addr().As16()
		copy(ip[8:], s[:])
		copy(ip[24:], d[:])
	}
	frame := append(append(append(eth, ip...), tcp...), payload...)
	orig := len(frame)
	if snap > 0 && len(frame) > snap {
		frame = frame[:snap]
	}
	rh := make([]byte, 16)
	b.ts++
	binary.LittleEndian.PutUint32(rh[0:], b.ts)
	binary.LittleEndian.PutUint32(rh[8:], uint32(len(frame)))
	binary.LittleEndian.PutUint32(rh[12:], uint32(orig))
	b.buf.Write(rh)
	b.buf.Write(frame)
}

func be(v uint64, w int) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, v)
	return b[8-w:]
}

// transfer writes one DCC connection: the receiver connects, the sender
// sends size bytes in chunks, the receiver ACKs each with width w, and the
// sender closes first.
func (b *pcapBuilder) transfer(recv, send netip.AddrPort, size, chunk uint64, w int, rst bool) {
	const isn, risn = 1000, 5000
	b.add(recv, send, risn, tcpSYN, nil, 0)
	b.add(send, recv, isn, tcpSYN|tcpACK, nil, 0)
	rseq := uint32(risn + 1)
	for off := uint64(0); off < size; off += chunk {
		n := min(chunk, size-off)
		b.add(send, recv, isn+1+uint32(off), tcpACK, make([]byte, n), 96)
		b.add(recv, send, rseq, tcpACK, be(off+n, w), 96)
		rseq += uint32(w)
	}
	if rst {
		b.add(send, recv, isn+1+uint32(size), tcpRST, nil, 0)
		return
	}
	b.add(send, recv, isn+1+uint32(size), tcpFIN|tcpACK, nil, 0)
	b.add(recv, send, rseq, tcpFIN|tcpACK, nil, 0)
}

func writeTemp(t *testing.T, b []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "c.pcap")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSummariseDCC(t *testing.T) {
	recv := netip.MustParseAddrPort("172.30.1.4:50000")
	send := netip.MustParseAddrPort("172.30.1.3:40000")
	b := newPcapBuilder()
	b.transfer(recv, send, 10000, 1000, 4, false)
	// A second connection, a resume from 4000 with 8-byte ACKs, ended by
	// an RST from the sender. ACK values are absolute positions.
	recv2 := netip.MustParseAddrPort("172.30.1.4:50001")
	b.add(recv2, send, 1, tcpSYN, nil, 0)
	b.add(send, recv2, 100, tcpSYN|tcpACK, nil, 0)
	b.add(send, recv2, 101, tcpACK, make([]byte, 6000), 96)
	b.add(recv2, send, 2, tcpACK, be(10000, 8), 96)
	b.add(send, recv2, 6101, tcpRST, nil, 0)
	path := writeTemp(t, b.buf.Bytes())

	conns, total, err := summariseDCC(path, recv.Addr(), []uint64{0, 4000})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2+20+2+5 || len(conns) != 2 {
		t.Fatalf("total %d, conns %+v", total, conns)
	}
	c := conns[0]
	if !c.ReceiverConnected || c.DataBytes != 10000 || c.AckBytes != 40 || c.FirstFIN != "sender" || c.RST != "" {
		t.Errorf("first: %+v", c)
	}
	if ackWidthSeen(c) != "4" {
		t.Errorf("first width %q", ackWidthSeen(c))
	}
	c = conns[1]
	if c.DataBytes != 6000 || !c.AckFinal8 || c.RST != "sender" || c.FirstFIN != "" || ackWidthSeen(c) != "8" {
		t.Errorf("second: %+v width %q", c, ackWidthSeen(c))
	}

	// A trimmed copy keeps the head, the tail and every SYN, FIN and RST.
	trimmed := filepath.Join(t.TempDir(), "t.pcap")
	if err := trimPcap(path, trimmed, total, 2, 2); err != nil {
		t.Fatal(err)
	}
	var n, flagged int
	if _, err := scanPcapFile(trimmed, func(pk *pcapPacket) {
		n++
		if pk.flags&(tcpSYN|tcpFIN|tcpRST) != 0 {
			flagged++
		}
	}); err != nil {
		t.Fatal(err)
	}
	if flagged != 7 || n != 8 { // 7 flagged, and the one unflagged packet in the tail
		t.Errorf("trimmed: %d packets, %d flagged", n, flagged)
	}
}

func TestSummariseDCCIPv6PassiveAndNoFinalAck(t *testing.T) {
	recv := netip.MustParseAddrPort("[fd4d:6d31:0:1::4]:41000")
	send := netip.MustParseAddrPort("[fd4d:6d31:0:1::3]:51000")
	b := newPcapBuilder()
	// Passive: the sender connects. No final ACK: the ACK says 500 of 1000.
	b.add(send, recv, 7, tcpSYN, nil, 0)
	b.add(recv, send, 9, tcpSYN|tcpACK, nil, 0)
	b.add(send, recv, 8, tcpACK, make([]byte, 1000), 96)
	b.add(recv, send, 10, tcpACK, be(500, 4), 96)
	b.add(send, recv, 1008, tcpFIN|tcpACK, nil, 0)
	conns, _, err := summariseDCC(writeTemp(t, b.buf.Bytes()), recv.Addr(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(conns) != 1 || conns[0].ReceiverConnected || conns[0].DataBytes != 1000 || ackWidthSeen(conns[0]) != "" {
		t.Errorf("%+v", conns)
	}
}

func TestPcapRejectsOtherFormats(t *testing.T) {
	if _, err := scanPcap(bytes.NewReader(make([]byte, 24)), func(*pcapPacket) {}); err == nil {
		t.Error("a zero header was accepted")
	}
	b := newPcapBuilder()
	raw := b.buf.Bytes()
	binary.LittleEndian.PutUint32(raw[20:], 276) // Linux SLL2
	if _, err := scanPcap(bytes.NewReader(raw), func(*pcapPacket) {}); err == nil {
		t.Error("a non-Ethernet capture was accepted")
	}
}

func TestRelayRequestRewrite(t *testing.T) {
	r := &relay{bot: []byte("m11bot")}
	for line, want := range map[string]bool{
		"PRIVMSG m11bot :XDCC SEND #1":  true,
		"privmsg M11BOT :xdcc send #1":  true,
		"PRIVMSG m11bot :XDCC GET 1":    true,
		"PRIVMSG other :XDCC SEND #1":   false,
		"PRIVMSG m11bot :hello":         false,
		"NOTICE m11bot :XDCC SEND #1":   false,
		"PRIVMSG m11bot :XDCC CANCEL":   false,
		"PRIVMSG m11bot :XDCC REMOVE 2": false,
	} {
		if got := r.isRequest([]byte(line)); got != want {
			t.Errorf("isRequest(%q) = %v", line, got)
		}
	}
	l, err := rawline.New[proto.OutboundLine]([]byte("PRIVMSG m11bot :XDCC SEND #1"), proto.DefaultLineBudget())
	if err != nil {
		t.Fatal(err)
	}
	if got := string(r.toCTCP(l).Bytes()); got != "PRIVMSG m11bot :\x01XDCC SEND #1\x01" {
		t.Errorf("toCTCP = %q", got)
	}
}

func TestIrofferConfig(t *testing.T) {
	c := Cell{IPv6: true, Bot: BotOpts{Passive: true, Mirc64: true, Slots: 1, Restrict: true, RestrictTimeout: 5, MaxSpeedKB: 2048}}
	cfg := irofferConfig(c, netip.MustParseAddr("fd4d:6d31:0:1::2"))
	for _, want := range []string{"server fd4d:6d31:0:1::2 6667\n", "local_vhost ::\n", "passive_dcc\n", "mirc_dcc64\n",
		"slotsmax 1\n", "restrictsend\n", "restrictsend_timeout 5\n", "overallmaxspeed 2048\n", "user_modes +i\n"} {
		if !strings.Contains(cfg, want) {
			t.Errorf("config lacks %q:\n%s", want, cfg)
		}
	}
	plain := irofferConfig(Cell{}, netip.MustParseAddr("172.30.1.2"))
	for _, absent := range []string{"passive_dcc", "mirc_dcc64", "restrictsend", "local_vhost", "overallmaxspeed"} {
		if strings.Contains(plain, absent) {
			t.Errorf("default config has %q", absent)
		}
	}
	if !strings.Contains(plain, "slotsmax 4\n") || (Cell{}).senderConfig() != "default" {
		t.Errorf("defaults: %q", plain)
	}
}

func TestCells(t *testing.T) {
	for _, set := range [][]Cell{irofferCells, contractCells} {
		seen := map[string]bool{}
		bigSeen := false
		for _, c := range set {
			if seen[c.ID] {
				t.Errorf("duplicate cell %s", c.ID)
			}
			seen[c.ID] = true
			if c.Mode != "active" && c.Mode != "passive" {
				t.Errorf("%s: mode %q", c.ID, c.Mode)
			}
			if _, ok := styles[c.Style]; !ok {
				t.Errorf("%s: style %q", c.ID, c.Style)
			}
			if len(fmt.Sprintf("r-%s-%d", c.ID, 9)) > 30 {
				t.Errorf("%s: nick too long", c.ID)
			}
			// Room for the files at 2 MiB/s, and never under 300 s.
			if to := c.runTimeout(); to < 300 || int64(to) < c.Files[0].Size/(2*mib) {
				t.Errorf("%s: run timeout %d s", c.ID, to)
			}
			if c.big() {
				bigSeen = true
			} else if bigSeen {
				t.Errorf("%s: a small cell after a big one", c.ID)
			}
		}
	}
	if len(fileLong.Name) != 255 {
		t.Errorf("long name is %d bytes", len(fileLong.Name))
	}
	if _, err := selectCells(irofferCells, "active,queue"); err != nil {
		t.Error(err)
	}
	if _, err := selectCells(irofferCells, "nope"); err == nil {
		t.Error("an unknown cell was accepted")
	}
}

func TestRecordFiles(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "r.jsonl")
	r := Record{Cell: "active", Run: 1, Outcome: "only:completed", HashMatch: true, Size: 5}
	for i := 0; i < 2; i++ {
		if err := appendRecord(p, r); err != nil {
			t.Fatal(err)
		}
	}
	j, _ := os.ReadFile(p)
	c, _ := os.ReadFile(filepath.Join(dir, "r.csv"))
	if strings.Count(string(j), "\n") != 2 || strings.Count(string(c), "\n") != 3 {
		t.Errorf("jsonl:\n%s\ncsv:\n%s", j, c)
	}
	if len(csvRow(r)) != len(csvColumns) {
		t.Errorf("%d values for %d columns", len(csvRow(r)), len(csvColumns))
	}
}

func TestIRCLines(t *testing.T) {
	p := filepath.Join(t.TempDir(), "irc.log")
	log := newLineLog(&bytes.Buffer{})
	var buf bytes.Buffer
	log.w = &buf
	log.add("<", ":bot!b@h NOTICE me :** Sending you pack #1")
	log.add("<", ":bot!b@h PRIVMSG me :\x01DCC SEND f.bin 1 2 3\x01")
	log.add(">", "PRIVMSG bot :\x01DCC RESUME f.bin 2 1\x01")
	log.add("<", ":irc.local NOTICE me :server notice")
	os.WriteFile(p, buf.Bytes(), 0o644)
	o, a, n := ircLines(p)
	if o != "< :bot!b@h PRIVMSG me :^ADCC SEND f.bin 1 2 3^A" || a != "> PRIVMSG bot :^ADCC RESUME f.bin 2 1^A" ||
		n != "** Sending you pack #1" {
		t.Errorf("offers %q accepts %q notices %q", o, a, n)
	}
}

func TestSplitIRC(t *testing.T) {
	p, c, params := splitIRC(":n!u@h PRIVMSG #c :hello there")
	if p != "n!u@h" || c != "PRIVMSG" || len(params) != 2 || params[1] != "hello there" {
		t.Errorf("%q %q %q", p, c, params)
	}
	if _, c, params := splitIRC("ping :x"); c != "PING" || last(params) != "x" {
		t.Errorf("%q %q", c, params)
	}
}

func TestGenerateIsReproducible(t *testing.T) {
	progress = io.Discard
	defer func() { progress = os.Stderr }()
	dir := filepath.Join(t.TempDir(), "files")
	os.MkdirAll(dir, 0o755)
	f := DataFile{Name: "x.bin", Size: 3*mib + 5, Seed: 7}
	a, err := ensureFile(dir, f)
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(dir, "x.bin"))
	b, err := ensureFile(dir, f)
	if err != nil || a != b {
		t.Errorf("%s != %s (%v)", a, b, err)
	}
	if h, n := hashFile(filepath.Join(dir, "x.bin")); h != a || n != f.Size {
		t.Errorf("hashFile %s %d", h, n)
	}
}

func TestRedactPaths(t *testing.T) {
	roots := []pathRoot{
		{"/srv/scratch/data", "<data>"},
		{"/srv/scratch/data/evidence", "<evidence>"}, // inside data: keeps its own name
		{"/home/someone/src/xdcc-core", "<repo>"},
		{"/home/someone", "<home>"},
		{"", "<empty>"},
		{"relative/dir", "<relative>"},
		{"/", "<root>"},
	}
	for _, c := range []struct{ in, want string }{
		{"harness error: clear /srv/scratch/data/dl/x-1 (files left by an interrupted run?): unlinkat /srv/scratch/data/dl/x-1/p: permission denied",
			"harness error: clear <data>/dl/x-1 (files left by an interrupted run?): unlinkat <data>/dl/x-1/p: permission denied"},
		{"receiver: open /srv/scratch/data/evidence/iroffer-3.34/s/run-3/out/result.json: no such file or directory",
			"receiver: open <evidence>/iroffer-3.34/s/run-3/out/result.json: no such file or directory"},
		{"docker run -v /srv/scratch/data/files:/data:ro -v /home/someone/src/xdcc-core/docs/x:/cfg",
			"docker run -v <data>/files:/data:ro -v <repo>/docs/x:/cfg"},
		{"open /home/someone/.cache/x: denied", "open <home>/.cache/x: denied"},
		{"relative/dir and / stay", "relative/dir and / stay"},
		{"", ""},
	} {
		if got := redactPaths(c.in, roots); got != c.want {
			t.Errorf("redactPaths(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
	}
	d := &driver{data: "/srv/scratch/data", evidence: "/srv/ev", repo: "/srv/repo"}
	if got, want := d.redact("x /srv/ev/a /srv/repo/b /srv/scratch/data/c"), "x <evidence>/a <repo>/b <data>/c"; got != want {
		t.Errorf("driver.redact: got %q, want %q", got, want)
	}
}
