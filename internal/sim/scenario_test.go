// SPDX-License-Identifier: GPL-3.0-or-later

package sim

import (
	"bufio"
	"crypto/md5"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The scripted client below is deliberately naive and independent of the
// library: its own line reader, offer parser and receive loop.

const wait = 5 * time.Second

type client struct {
	t     *testing.T
	nick  string
	conn  net.Conn
	lines chan string
	seen  []string
}

func dialClient(t *testing.T, srv *Server, nick string) *client {
	t.Helper()
	conn, err := net.Dial("tcp", srv.Addr())
	if err != nil {
		t.Fatal(err)
	}
	c := &client{t: t, nick: nick, conn: conn, lines: make(chan string, 1024)}
	go c.readLines()
	t.Cleanup(func() { conn.Close() })
	c.send("CAP LS 302")
	c.send("NICK " + nick)
	c.send("USER u 0 * :test client")
	c.expect(" 001 ")
	return c
}

func (c *client) readLines() {
	defer close(c.lines)
	r := bufio.NewReader(c.conn)
	for {
		l, err := r.ReadString('\n')
		if err != nil {
			return
		}
		c.lines <- strings.TrimRight(l, "\r\n")
	}
}

func (c *client) send(line string) {
	if _, err := io.WriteString(c.conn, line+"\r\n"); err != nil {
		c.t.Fatalf("%s: write: %v", c.nick, err)
	}
}

func (c *client) privmsg(to, text string) { c.send("PRIVMSG " + to + " :" + text) }

// next returns the next line, or "" after d.
func (c *client) next(d time.Duration) (string, bool) {
	select {
	case l, ok := <-c.lines:
		if ok {
			c.seen = append(c.seen, l)
		}
		return l, ok
	case <-time.After(d):
		return "", false
	}
}

// expect waits for a line containing want.
func (c *client) expect(want string) string {
	c.t.Helper()
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		l, ok := c.next(time.Until(deadline))
		if !ok {
			break
		}
		if strings.Contains(l, want) {
			return l
		}
	}
	c.t.Fatalf("%s: no line containing %q; saw:\n%s", c.nick, want, strings.Join(c.seen, "\n"))
	return ""
}

// quiet asserts no line containing s arrives within d.
func (c *client) quiet(s string, d time.Duration) {
	c.t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		l, ok := c.next(time.Until(deadline))
		if !ok {
			if time.Now().Before(deadline) {
				c.t.Fatalf("%s: connection closed during the quiet window", c.nick)
			}
			return
		}
		if strings.Contains(l, s) {
			c.t.Fatalf("%s: unexpected %q", c.nick, l)
		}
	}
}

type offer struct {
	from, name, ip string
	port, size     uint64
	token          string
}

// parseOffer reads "DCC SEND <name> <ip> <port> <size> [token]" from a
// PRIVMSG line; a name may be in double quotes.
func parseOffer(line string) (offer, bool) {
	from := strings.TrimPrefix(line[:strings.IndexByte(line, '!')], ":")
	i := strings.Index(line, "\x01")
	if i < 0 {
		return offer{}, false
	}
	body := strings.Trim(line[i:], "\x01")
	if !strings.HasPrefix(strings.ToUpper(body), "DCC SEND ") {
		return offer{}, false
	}
	rest := body[len("DCC SEND "):]
	var name string
	if strings.HasPrefix(rest, `"`) {
		end := strings.Index(rest[1:], `"`)
		name, rest = rest[1:end+1], rest[end+2:]
	} else {
		name, rest, _ = strings.Cut(rest, " ")
	}
	f := strings.Fields(rest)
	if len(f) < 3 {
		return offer{}, false
	}
	port, err1 := strconv.ParseUint(f[1], 10, 16)
	size, err2 := strconv.ParseUint(f[2], 10, 64)
	if err1 != nil || err2 != nil {
		return offer{}, false
	}
	o := offer{from: from, name: name, ip: f[0], port: port, size: size}
	if len(f) > 3 {
		o.token = f[3]
	}
	return o, true
}

func (c *client) expectOffer() offer {
	c.t.Helper()
	o, ok := parseOffer(c.expect("DCC SEND"))
	if !ok {
		c.t.Fatalf("bad offer %q", c.seen[len(c.seen)-1])
	}
	return o
}

func (o offer) addr() string {
	v, _ := strconv.ParseUint(o.ip, 10, 32)
	var a [4]byte
	binary.BigEndian.PutUint32(a[:], uint32(v))
	return fmt.Sprintf("%d.%d.%d.%d:%d", a[0], a[1], a[2], a[3], o.port)
}

type received struct {
	data []byte
	err  error // nil on a clean EOF
}

// receive reads until EOF, sending a 4-byte ACK of the file position after
// each read, as mIRC does [S4, §10].
func receive(conn net.Conn, start uint64) received {
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(wait))
	var out []byte
	buf := make([]byte, 32<<10)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			out = append(out, buf[:n]...)
			conn.Write(binary.BigEndian.AppendUint32(nil, uint32(start+uint64(len(out)))))
		}
		if errors.Is(err, io.EOF) {
			return received{data: out}
		}
		if err != nil {
			return received{data: out, err: err}
		}
	}
}

func (c *client) download(o offer, start uint64) received {
	c.t.Helper()
	conn, err := net.Dial("tcp", o.addr())
	if errors.Is(err, syscall.ECONNRESET) {
		// The sender accepted, sent and reset before this goroutine read
		// the result of connect: a reset fault on a loaded machine.
		return received{err: err}
	}
	if err != nil {
		c.t.Fatalf("connect %s: %v", o.addr(), err)
	}
	return receive(conn, start)
}

func newWorld(t *testing.T, cfg BotConfig) (*Server, *Bot) {
	t.Helper()
	srv, err := NewServer(ServerConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	if cfg.Nick == "" {
		cfg.Nick = "Bot"
	}
	if cfg.Channels == nil {
		cfg.Channels = []string{"#chan"}
	}
	if cfg.ConnectWait == 0 {
		cfg.ConnectWait = 3 * time.Second
	}
	if cfg.IdleTimeout == 0 {
		cfg.IdleTimeout = 3 * time.Second
	}
	if cfg.Packs == nil {
		cfg.Packs = []Pack{{Number: 1, Name: "file.bin", Content: Seeded(1, 300_000)}}
	}
	b, err := NewBot(srv, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return srv, b
}

func sha(b []byte) [32]byte { return sha256.Sum256(b) }

func TestIrofferActive(t *testing.T) {
	content := Seeded(1, 300_000)
	srv, _ := newWorld(t, BotConfig{Profile: IrofferLike})
	c := dialClient(t, srv, "me")
	c.privmsg("Bot", "XDCC SEND #1")
	c.expect(`** Sending you pack #1 ("file.bin")`)
	o := c.expectOffer()
	if o.name != "file.bin" || o.size != content.Size() || o.from != "Bot" || o.token != "" {
		t.Fatalf("offer %+v", o)
	}
	r := c.download(o, 0)
	if r.err != nil || sha(r.data) != content.SHA256() {
		t.Fatalf("got %d bytes, err %v", len(r.data), r.err)
	}
	sum := md5.Sum(r.data)
	c.expect(fmt.Sprintf("** Transfer Completed (%d kB, md5sum: %x)", content.Size()/1024, sum))
}

func TestSpec1994(t *testing.T) {
	content := Seeded(2, 10_000)
	srv, _ := newWorld(t, BotConfig{Profile: Spec1994,
		Packs: []Pack{{Number: 1, Name: "my file.txt", Content: content}}})
	c := dialClient(t, srv, "me")
	c.privmsg("Bot", "xdcc send 1")
	o := c.expectOffer()
	if o.name != "my_file.txt" {
		t.Fatalf("name %q", o.name)
	}
	r := c.download(o, 0)
	if r.err != nil || sha(r.data) != content.SHA256() {
		t.Fatalf("got %d bytes, err %v", len(r.data), r.err)
	}
	c.quiet("NOTICE", 200*time.Millisecond) // the 1994 protocol has no notices
}

func TestCDCCAndCTCPTag(t *testing.T) {
	srv, _ := newWorld(t, BotConfig{Profile: IrofferLike})
	c := dialClient(t, srv, "me")
	c.privmsg("Bot", "\x01XDCC SEND #1\x01")
	c.expectOffer()
	c2 := dialClient(t, srv, "you")
	c2.privmsg("Bot", "CDCC SEND 1")
	c2.expectOffer()
}

func TestNameRewriting(t *testing.T) {
	packs := []Pack{
		{Number: 1, Name: `a b|c:d?e*f<g>h/i\j"k'l` + "`" + "m\x7f.bin", Content: Bytes([]byte("x"))},
		{Number: 2, Name: "two words.bin", Content: Bytes([]byte("y"))},
	}
	srv, _ := newWorld(t, BotConfig{Profile: IrofferLike, Packs: packs, Slots: 2})
	c := dialClient(t, srv, "me")
	c.privmsg("Bot", "XDCC SEND 1")
	if o := c.expectOffer(); o.name != "a_b_c_d_e_f_g_h_i_j_k_l_m_.bin" {
		t.Fatalf("name %q", o.name)
	}
	srv2, _ := newWorld(t, BotConfig{Profile: IrofferLike, Packs: packs, SpacesInFilenames: true})
	c2 := dialClient(t, srv2, "me")
	c2.privmsg("Bot", "XDCC SEND 2")
	line := c2.expect("DCC SEND")
	if !strings.Contains(line, `DCC SEND "two words.bin" `) {
		t.Fatalf("offer %q", line)
	}
}

func TestInvalidPack(t *testing.T) {
	srv, _ := newWorld(t, BotConfig{Profile: IrofferLike})
	c := dialClient(t, srv, "me")
	c.privmsg("Bot", "XDCC SEND #9")
	c.expect("** Invalid Pack Number, Try Again")
	c.privmsg("Bot", "XDCC SEND")
	c.expect("** Invalid Pack Number, Try Again")
}

func TestPassive(t *testing.T) {
	content := Seeded(3, 100_000)
	srv, _ := newWorld(t, BotConfig{Profile: IrofferLike, Passive: true,
		Packs: []Pack{{Number: 1, Name: "p.bin", Content: content}}})
	c := dialClient(t, srv, "me")
	c.privmsg("Bot", "XDCC SEND 1")
	o := c.expectOffer()
	if o.port != 0 || o.token != "1" {
		t.Fatalf("passive offer %+v", o)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	c.privmsg("Bot", fmt.Sprintf("\x01DCC SEND p.bin 2130706433 %d %d %s\x01", port, o.size, o.token))
	ln.(*net.TCPListener).SetDeadline(time.Now().Add(wait))
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	r := receive(conn, 0)
	if r.err != nil || sha(r.data) != content.SHA256() {
		t.Fatalf("got %d bytes, err %v", len(r.data), r.err)
	}
}

func TestResume(t *testing.T) {
	content := Seeded(4, 200_000)
	const pos = 123_457
	srv, b := newWorld(t, BotConfig{Profile: IrofferLike,
		Packs: []Pack{{Number: 1, Name: "r.bin", Content: content}}})
	c := dialClient(t, srv, "me")
	c.privmsg("Bot", "XDCC SEND 1")
	o := c.expectOffer()
	// The position string is echoed verbatim, leading zero included [I1 §9].
	c.privmsg("Bot", fmt.Sprintf("\x01DCC RESUME r.bin %d 0%d\x01", o.port, pos))
	c.expect(fmt.Sprintf("DCC ACCEPT r.bin %d 0%d", o.port, pos))
	r := c.download(o, pos)
	prefix := make([]byte, pos)
	content.ReadAt(prefix, 0)
	if r.err != nil || sha(append(prefix, r.data...)) != content.SHA256() {
		t.Fatalf("got %d bytes, err %v", len(r.data), r.err)
	}
	c.expect("Transfer Completed")
	if !traceHas(b, "resume", "#1 at 123457") {
		t.Fatal("resume not traced")
	}
}

func TestResumeMatchesBySubstringAndRefusesPastEnd(t *testing.T) {
	srv, _ := newWorld(t, BotConfig{Profile: IrofferLike,
		Packs: []Pack{{Number: 1, Name: "Long Name.mkv", Content: Seeded(5, 5000)}}})
	c := dialClient(t, srv, "me")
	c.privmsg("Bot", "XDCC SEND 1")
	c.expectOffer()
	c.privmsg("Bot", "\x01DCC RESUME file.ext 1 5000\x01")
	c.expect("** Resume position is past the end of the file")
	c.privmsg("Bot", "\x01DCC RESUME name 1 100\x01") // substring of Long_Name.mkv, wrong port
	c.expect("DCC ACCEPT Long_Name.mkv 1 100")
}

func TestPassiveResume(t *testing.T) {
	srv, _ := newWorld(t, BotConfig{Profile: IrofferLike, Passive: true})
	c := dialClient(t, srv, "me")
	c.privmsg("Bot", "XDCC SEND 1")
	o := c.expectOffer()
	c.privmsg("Bot", fmt.Sprintf("\x01DCC RESUME file.bin 0 1000 %s\x01", o.token))
	c.expect(fmt.Sprintf("DCC ACCEPT file.bin 0 1000 %s", o.token))
}

func TestQueueAndSlots(t *testing.T) {
	srv, _ := newWorld(t, BotConfig{Profile: IrofferLike, Slots: 1})
	a := dialClient(t, srv, "alice")
	bb := dialClient(t, srv, "bob")
	a.privmsg("Bot", "XDCC SEND 1")
	o := a.expectOffer()
	a.privmsg("Bot", "XDCC SEND 1")
	a.expect("** You already requested that pack")
	bb.privmsg("Bot", "XDCC SEND 1")
	bb.expect(`Added you to the main queue for pack 1 ("file.bin") in position 1.`)
	bb.privmsg("Bot", "XDCC SEND 1")
	bb.expect("** You already requested that pack")
	a.download(o, 0)
	bb.expect(`** Sending you queued pack #1 ("file.bin")`)
	bb.download(bb.expectOffer(), 0)
	bb.expect("Transfer Completed")
}

func TestQueueRemove(t *testing.T) {
	srv, b := newWorld(t, BotConfig{Profile: IrofferLike, Slots: 1, ConnectWait: 300 * time.Millisecond,
		Reminders: []time.Duration{}})
	a := dialClient(t, srv, "alice")
	bb := dialClient(t, srv, "bob")
	a.privmsg("Bot", "XDCC SEND 1")
	a.expectOffer()
	bb.privmsg("Bot", "XDCC SEND 1")
	bb.expect("Added you to the main queue")
	bb.privmsg("Bot", "XDCC REMOVE")
	a.expect("DCC Timeout")
	bb.quiet("DCC SEND", 300*time.Millisecond)
	if traceHas(b, "listen", "#2") {
		t.Fatal("removed request was served")
	}
}

func TestCancel(t *testing.T) {
	srv, b := newWorld(t, BotConfig{Profile: IrofferLike})
	c := dialClient(t, srv, "me")
	c.privmsg("Bot", "XDCC SEND 1")
	c.expectOffer()
	c.privmsg("Bot", "XDCC CANCEL")
	waitTrace(t, b, "end", "#1 cancelled")
}

func TestConnectTimeoutReminders(t *testing.T) {
	srv, _ := newWorld(t, BotConfig{Profile: IrofferLike, ConnectWait: 600 * time.Millisecond,
		Reminders: []time.Duration{150 * time.Millisecond, 300 * time.Millisecond}})
	c := dialClient(t, srv, "me")
	c.privmsg("Bot", "XDCC SEND 1")
	c.expectOffer()
	c.expect("** You have a DCC pending")
	c.expect("** You have a DCC pending")
	c.expect("** Closing Connection: DCC Timeout (0 Sec Timeout)")
}

func TestRequireChannel(t *testing.T) {
	srv, b := newWorld(t, BotConfig{Profile: IrofferLike, RequireChannel: true})
	c := dialClient(t, srv, "me")
	c.privmsg("Bot", "XDCC SEND 1")
	c.expect("you must be on a known channel")
	c.send("JOIN #chan")
	c.expect(" 366 ")
	c.privmsg("Bot", "XDCC SEND 1")
	c.expectOffer()
	c.send("PART #chan")
	c.expect("You are no longer on a known channel")
	waitTrace(t, b, "end", "#1 cancelled")
}

// faultRun requests pack 1 from a bot with one fault and downloads it.
func faultRun(t *testing.T, content Content, f Fault) (offer, received, *client, *Bot) {
	t.Helper()
	srv, b := newWorld(t, BotConfig{Profile: IrofferLike, Faults: []Fault{f},
		IdleTimeout: 500 * time.Millisecond,
		Packs:       []Pack{{Number: 1, Name: "f.bin", Content: content}}})
	c := dialClient(t, srv, "me")
	c.privmsg("Bot", "XDCC SEND 1")
	o := c.expectOffer()
	return o, c.download(o, 0), c, b
}

func TestFaultsOnData(t *testing.T) {
	content := Seeded(6, 200_000)
	t.Run("close early", func(t *testing.T) {
		_, r, _, _ := faultRun(t, content, Fault{Kind: FaultCloseAt, Offset: 70_001})
		if r.err != nil || len(r.data) != 70_001 {
			t.Fatalf("got %d, err %v", len(r.data), r.err)
		}
	})
	t.Run("reset", func(t *testing.T) {
		_, r, _, b := faultRun(t, content, Fault{Kind: FaultResetAt, Offset: 70_001})
		if len(r.data) > 70_001 {
			t.Fatalf("got %d", len(r.data))
		}
		waitTrace(t, b, "end", "#1 reset")
	})
	t.Run("corrupt", func(t *testing.T) {
		_, r, _, _ := faultRun(t, content, Fault{Kind: FaultCorruptAt, Offset: 12_345})
		want := make([]byte, content.Size())
		content.ReadAt(want, 0)
		if len(r.data) != len(want) || sha(r.data) == content.SHA256() {
			t.Fatal("expected same-length corruption")
		}
		for i := range want {
			if (want[i] != r.data[i]) != (i == 12_345) {
				t.Fatalf("byte %d", i)
			}
		}
	})
	t.Run("extra bytes", func(t *testing.T) {
		_, r, _, _ := faultRun(t, content, Fault{Kind: FaultExtraBytes, N: 777})
		if uint64(len(r.data)) != content.Size()+777 {
			t.Fatalf("got %d", len(r.data))
		}
	})
	t.Run("stall", func(t *testing.T) {
		_, r, _, b := faultRun(t, content, Fault{Kind: FaultStallAt, Offset: 50_000})
		if len(r.data) != 50_000 {
			t.Fatalf("got %d", len(r.data))
		}
		waitTrace(t, b, "end", "#1 stalled")
	})
	t.Run("close before final ack", func(t *testing.T) {
		_, r, c, _ := faultRun(t, content, Fault{Kind: FaultCloseBeforeFinalAck})
		if uint64(len(r.data)) != content.Size() {
			t.Fatalf("got %d", len(r.data))
		}
		c.quiet("Transfer Completed", 200*time.Millisecond)
	})
	t.Run("misleading completed", func(t *testing.T) {
		srv, _ := newWorld(t, BotConfig{Profile: IrofferLike,
			Faults: []Fault{{Kind: FaultMisleadingCompleted, Offset: 1000}, {Kind: FaultCloseAt, Offset: 2000}},
			Packs:  []Pack{{Number: 1, Name: "f.bin", Content: content}}})
		c := dialClient(t, srv, "me")
		c.privmsg("Bot", "XDCC SEND 1")
		r := c.download(c.expectOffer(), 0)
		c.expect("Transfer Completed (misleading")
		if len(r.data) != 2000 {
			t.Fatalf("got %d", len(r.data))
		}
	})
	t.Run("wrong md5", func(t *testing.T) {
		_, r, c, _ := faultRun(t, content, Fault{Kind: FaultWrongMD5})
		sum := md5.Sum(r.data)
		l := c.expect("Transfer Completed")
		if strings.Contains(l, fmt.Sprintf("%x", sum)) {
			t.Fatal("md5 should be wrong")
		}
	})
	t.Run("pack changed", func(t *testing.T) {
		other := Seeded(99, content.Size())
		_, r, _, _ := faultRun(t, content, Fault{Kind: FaultContentChanged, Content: other})
		if sha(r.data) != other.SHA256() {
			t.Fatal("expected the other content")
		}
	})
	t.Run("slow", func(t *testing.T) {
		small := Seeded(7, 3000)
		_, r, _, _ := faultRun(t, small, Fault{Kind: FaultSlow, N: 1000, Delay: 20 * time.Millisecond})
		if sha(r.data) != small.SHA256() {
			t.Fatal("slow transfer content")
		}
	})
	t.Run("black hole", func(t *testing.T) {
		_, r, _, _ := faultRun(t, content, Fault{Kind: FaultBlackHole})
		if len(r.data) != 0 {
			t.Fatalf("got %d", len(r.data))
		}
	})
	t.Run("rst after last byte", func(t *testing.T) {
		_, _, _, b := faultRun(t, content, Fault{Kind: FaultRSTAfterLastByte})
		waitTrace(t, b, "end", "#1 reset after last byte")
	})
}

func TestFaultsOnOffers(t *testing.T) {
	run := func(t *testing.T, faults ...Fault) *client {
		srv, _ := newWorld(t, BotConfig{Profile: IrofferLike, Faults: faults})
		c := dialClient(t, srv, "me")
		c.privmsg("Bot", "XDCC SEND 1")
		return c
	}
	t.Run("refused", func(t *testing.T) {
		c := run(t, Fault{Kind: FaultRefuse})
		o := c.expectOffer()
		if conn, err := net.Dial("tcp", o.addr()); err == nil {
			conn.Close()
			t.Fatal("connection should be refused")
		}
	})
	t.Run("duplicate", func(t *testing.T) {
		c := run(t, Fault{Kind: FaultDuplicateOffer})
		if first, second := c.expectOffer(), c.expectOffer(); first != second {
			t.Fatal("duplicate offers differ")
		}
	})
	t.Run("changed", func(t *testing.T) {
		c := run(t, Fault{Kind: FaultChangedReOffer})
		a, b := c.expectOffer(), c.expectOffer()
		if b.size != a.size+1 {
			t.Fatalf("%+v then %+v", a, b)
		}
	})
	t.Run("third party", func(t *testing.T) {
		c := run(t, Fault{Kind: FaultThirdPartyOffer, Text: "Mallory"})
		c.expectOffer()
		if o := c.expectOffer(); o.from != "Mallory" {
			t.Fatalf("from %q", o.from)
		}
	})
	t.Run("no notice", func(t *testing.T) {
		c := run(t, Fault{Kind: FaultNoNotice})
		c.expectOffer()
		c.quiet("Sending you pack", 150*time.Millisecond)
	})
	t.Run("notice after offer", func(t *testing.T) {
		c := run(t, Fault{Kind: FaultNoticeAfterOffer})
		c.expectOffer()
		c.expect("Sending you pack")
	})
	t.Run("unsolicited accept", func(t *testing.T) {
		c := run(t, Fault{Kind: FaultUnsolicitedAccept})
		c.expect("DCC ACCEPT")
		c.expectOffer()
	})
	t.Run("raw text", func(t *testing.T) {
		c := run(t, Fault{Kind: FaultOfferText, Text: "DCC SEND evil\x07name 1 2"})
		c.expect("DCC SEND evil\x07name 1 2\x01")
	})
	t.Run("no final ctcp", func(t *testing.T) {
		c := run(t, Fault{Kind: FaultNoFinalCTCP})
		l := c.expect("DCC SEND")
		if strings.HasSuffix(l, "\x01") {
			t.Fatal("final 0x01 present")
		}
	})
	t.Run("lowercase", func(t *testing.T) {
		c := run(t, Fault{Kind: FaultLowercaseTag})
		c.expect("\x01dcc send file.bin")
	})
	t.Run("quit", func(t *testing.T) {
		srv, _ := newWorld(t, BotConfig{Profile: IrofferLike, Faults: []Fault{{Kind: FaultQuit}}})
		c := dialClient(t, srv, "me")
		c.send("JOIN #chan")
		c.expect(" 366 ")
		c.privmsg("Bot", "XDCC SEND 1")
		c.expectOffer()
		c.expect(":Bot!iroffer@bot.sim QUIT :Bot shutting down")
	})
	t.Run("attempt selects", func(t *testing.T) {
		c := run(t, Fault{Kind: FaultChangedReOffer, Attempt: 2})
		a := c.expectOffer()
		c.download(a, 0)
		c.expect("Transfer Completed")
		c.privmsg("Bot", "XDCC SEND 1")
		b1, b2 := c.expectOffer(), c.expectOffer()
		if b2.size != b1.size+1 {
			t.Fatal("fault not applied to attempt 2")
		}
	})
}

func TestFaultsOnResume(t *testing.T) {
	cases := []struct {
		f    Fault
		want string
	}{
		{Fault{Kind: FaultAcceptWrongPosition}, "DCC ACCEPT file.bin %d 1001"},
		{Fault{Kind: FaultAcceptWrongPort}, "DCC ACCEPT file.bin %d 1000"},
		{Fault{Kind: FaultAcceptName, Text: "file.ext"}, "DCC ACCEPT file.ext %d 1000"},
	}
	for _, tc := range cases {
		t.Run(tc.f.Kind.String(), func(t *testing.T) {
			srv, _ := newWorld(t, BotConfig{Profile: IrofferLike, Faults: []Fault{tc.f}})
			c := dialClient(t, srv, "me")
			c.privmsg("Bot", "XDCC SEND 1")
			o := c.expectOffer()
			c.privmsg("Bot", fmt.Sprintf("\x01DCC RESUME file.bin %d 1000\x01", o.port))
			port := o.port
			if tc.f.Kind == FaultAcceptWrongPort {
				port++
			}
			c.expect(fmt.Sprintf(tc.want, port))
		})
	}
	t.Run("ignored", func(t *testing.T) {
		srv, b := newWorld(t, BotConfig{Profile: IrofferLike, Faults: []Fault{{Kind: FaultIgnoreResume}}})
		c := dialClient(t, srv, "me")
		c.privmsg("Bot", "XDCC SEND 1")
		o := c.expectOffer()
		c.privmsg("Bot", fmt.Sprintf("\x01DCC RESUME file.bin %d 1000\x01", o.port))
		waitTrace(t, b, "resume", "#1 at 1000")
		c.quiet("DCC ACCEPT", 200*time.Millisecond)
	})
	t.Run("wrong token", func(t *testing.T) {
		srv, _ := newWorld(t, BotConfig{Profile: IrofferLike, Passive: true,
			Faults: []Fault{{Kind: FaultAcceptWrongToken}}})
		c := dialClient(t, srv, "me")
		c.privmsg("Bot", "XDCC SEND 1")
		o := c.expectOffer()
		c.privmsg("Bot", fmt.Sprintf("\x01DCC RESUME file.bin 0 1000 %s\x01", o.token))
		c.expect(fmt.Sprintf("DCC ACCEPT file.bin 0 1000 %s9", o.token))
	})
	t.Run("after start", func(t *testing.T) {
		srv, _ := newWorld(t, BotConfig{Profile: IrofferLike, Faults: []Fault{{Kind: FaultStallAt, Offset: 10}}})
		c := dialClient(t, srv, "me")
		c.privmsg("Bot", "XDCC SEND 1")
		o := c.expectOffer()
		conn, err := net.Dial("tcp", o.addr())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		io.ReadFull(conn, make([]byte, 10))
		c.privmsg("Bot", fmt.Sprintf("\x01DCC RESUME file.bin %d 5\x01", o.port))
		c.quiet("DCC ACCEPT", 200*time.Millisecond)
	})
}

func TestAckTraceLargeFileGuess(t *testing.T) {
	// A file over 32 bits: a first 4-byte ACK at or below the resume
	// position makes iroffer switch to 8-byte frames (B2, §11.3).
	srv, b := newWorld(t, BotConfig{Profile: IrofferLike, TraceAcks: true,
		Faults: []Fault{{Kind: FaultStallAt, Offset: 5<<30 + 10}},
		Packs:  []Pack{{Number: 1, Name: "big.bin", Content: Seeded(8, 6<<30)}}})
	c := dialClient(t, srv, "me")
	c.privmsg("Bot", "XDCC SEND 1")
	o := c.expectOffer()
	c.privmsg("Bot", fmt.Sprintf("\x01DCC RESUME big.bin %d %d\x01", o.port, uint64(5<<30)))
	c.expect("DCC ACCEPT")
	conn, err := net.Dial("tcp", o.addr())
	if err != nil {
		t.Fatal(err)
	}
	conn.Write(binary.BigEndian.AppendUint64(nil, 5<<30))
	conn.Write(binary.BigEndian.AppendUint64(nil, 5<<30+10))
	io.ReadFull(conn, make([]byte, 10))
	conn.Close()
	waitTrace(t, b, "data", "wide-guess true")
	waitTrace(t, b, "ack", fmt.Sprintf("#1 %d", uint64(5<<30+10)))
}

func traceHas(b *Bot, kind, text string) bool {
	for _, e := range b.Trace() {
		if e.Kind == kind && strings.Contains(e.Text, text) {
			return true
		}
	}
	return false
}

func waitTrace(t *testing.T, b *Bot, kind, text string) {
	t.Helper()
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if traceHas(b, kind, text) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	var lines []string
	for _, e := range b.Trace() {
		lines = append(lines, e.String())
	}
	t.Fatalf("no %s event containing %q; trace:\n%s", kind, text, strings.Join(lines, "\n"))
}

// TestDeterminism: the same seed and script give the same trace, once the
// ports the operating system picks are masked.
func TestDeterminism(t *testing.T) {
	run := func() []string {
		srv, b := newWorld(t, BotConfig{Profile: IrofferLike, Seed: 42,
			Faults: []Fault{{Kind: FaultExtraBytes, N: 100}}})
		c := dialClient(t, srv, "me")
		c.send("JOIN #chan")
		c.expect(" 366 ")
		c.privmsg("Bot", "XDCC SEND 1")
		o := c.expectOffer()
		r := c.download(o, 0)
		c.expect("Transfer Completed")
		waitTrace(t, b, "end", "#1 completed")
		var out []string
		for _, e := range b.Trace() {
			out = append(out, strings.ReplaceAll(e.String(), strconv.FormatUint(o.port, 10), "PORT"))
		}
		return append(out, fmt.Sprintf("%x", sha(r.data)))
	}
	a, b := run(), run()
	if strings.Join(a, "\n") != strings.Join(b, "\n") {
		t.Fatalf("traces differ:\n%s\n---\n%s", strings.Join(a, "\n"), strings.Join(b, "\n"))
	}
}

// TestResumeNameEndingInZero: "DCC RESUME part 0 <port> <pos>" is the active
// form for a file named "part 0", not a passive request.
func TestResumeNameEndingInZero(t *testing.T) {
	srv, _ := newWorld(t, BotConfig{Profile: IrofferLike, SpacesInFilenames: true,
		Packs: []Pack{{Number: 1, Name: "part 0", Content: Seeded(9, 5000)}}})
	c := dialClient(t, srv, "me")
	c.privmsg("Bot", "XDCC SEND 1")
	o := c.expectOffer()
	c.privmsg("Bot", fmt.Sprintf("\x01DCC RESUME part 0 %d 100\x01", o.port))
	c.expect(fmt.Sprintf(`DCC ACCEPT "part 0" %d 100`, o.port))
}

// The scenarios below model what iroffer-dinoex 3.34 did in the M11 Tier 1
// runs where it differed from the profile (docs/M11_REPORT.md).

func TestM11Texts34(t *testing.T) {
	content := Seeded(1, 300_000)
	srv, _ := newWorld(t, BotConfig{Profile: IrofferLike, Texts34: true})
	c := dialClient(t, srv, "me")
	c.privmsg("Bot", "XDCC SEND #1")
	c.expect(`** Sending you pack #1 ("file.bin"), which is 293kB. (resume supported)`)
	o := c.expectOffer()
	c.privmsg("Bot", fmt.Sprintf("\x01DCC RESUME file.bin %d %d\x01", o.port, content.Size()))
	c.expect("You can't resume the transfer at a point greater than the size of the file")
	if r := c.download(o, 0); r.err != nil || sha(r.data) != content.SHA256() {
		t.Fatalf("got %d bytes, err %v", len(r.data), r.err)
	}
	l := c.expect("** Transfer Completed (292 kB, ")
	if !strings.HasSuffix(l, " kB/sec)") || strings.Contains(l, "md5sum") {
		t.Fatalf("completed notice %q", l)
	}
	for n, want := range map[uint64]string{0: "0B", 1023: "1023B", 64 << 20: "64MB", 1 << 30: "1.0GB", 5 << 30: "5.0GB", 15 << 30: "15GB"} {
		if got := sizeStr(n); got != want {
			t.Errorf("sizeStr(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestM11QueueText34(t *testing.T) {
	srv, _ := newWorld(t, BotConfig{Profile: IrofferLike, Texts34: true, Slots: 1})
	a := dialClient(t, srv, "alice")
	bb := dialClient(t, srv, "bob")
	a.privmsg("Bot", "XDCC SEND 1")
	o := a.expectOffer()
	bb.privmsg("Bot", "XDCC SEND 1")
	bb.expect(`** All Slots Full, Added you to the main queue for pack 1 ("file.bin") in position 1. To Remove yourself at a later time type "/MSG Bot XDCC REMOVE 1".`)
	a.download(o, 0)
	bb.expect(`** Sending you queued pack #1 ("file.bin"), which is 293kB. (resume supported)`)
}

func TestM11CloseNotices(t *testing.T) {
	srv, b := newWorld(t, BotConfig{Profile: IrofferLike, CloseNotices: true,
		Packs: []Pack{{Number: 1, Name: "c.bin", Content: Seeded(2, 8<<20)}}})
	c := dialClient(t, srv, "me")
	c.privmsg("Bot", "XDCC CANCEL")
	c.expect("You don't have a transfer running")
	c.privmsg("Bot", "XDCC SEND 1")
	c.expectOffer()
	c.privmsg("Bot", "XDCC CANCEL")
	c.expect("** Closing Connection: Transfer canceled by user")
	waitTrace(t, b, "end", "#1 cancelled")

	// A receiver that resets the connection mid-transfer.
	c.privmsg("Bot", "XDCC SEND 1")
	o := c.expectOffer()
	conn, err := net.Dial("tcp", o.addr())
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64<<10)
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatal(err)
	}
	conn.(*net.TCPConn).SetLinger(0)
	conn.Close()
	c.expect("** Closing Connection: Unable to transfer data (Connection reset by peer)")
}

func TestM11OutputLag(t *testing.T) {
	const lag = 300 * time.Millisecond
	srv, _ := newWorld(t, BotConfig{Profile: IrofferLike, OutputLag: lag, CloseNotices: true})
	c := dialClient(t, srv, "me")
	c.privmsg("Bot", "XDCC SEND 1")
	c.expectOffer()
	// The close notice of the cancelled transfer arrives after the new
	// request was made, and ahead of its offer: order is kept.
	start := time.Now()
	c.privmsg("Bot", "XDCC CANCEL")
	c.privmsg("Bot", "XDCC SEND 1")
	c.expect("** Closing Connection: Transfer canceled by user")
	if d := time.Since(start); d < lag {
		t.Fatalf("close notice after %v, want at least %v", d, lag)
	}
	c.expect("** Sending you pack #1")
	c.expectOffer()
}

func TestM11ReOffer(t *testing.T) {
	srv, b := newWorld(t, BotConfig{Profile: IrofferLike, ReOfferAfter: 200 * time.Millisecond})
	c := dialClient(t, srv, "me")
	c.privmsg("Bot", "XDCC SEND 1")
	o1 := c.expectOffer()
	o2 := c.expectOffer()
	if o1 != o2 {
		t.Fatalf("repeat %+v differs from %+v", o2, o1)
	}
	if !traceHas(b, "reoffer", "#1") {
		t.Fatal("no reoffer traced")
	}
	// Connected before the repeat: no repeat.
	c.privmsg("Bot", "XDCC CANCEL")
	c.privmsg("Bot", "XDCC SEND 1")
	if r := c.download(c.expectOffer(), 0); r.err != nil {
		t.Fatal(r.err)
	}
	c.quiet("DCC SEND", 400*time.Millisecond)
}

func TestM11RefuseEmpty(t *testing.T) {
	srv, b := newWorld(t, BotConfig{Profile: IrofferLike, RefuseEmpty: true,
		Packs: []Pack{{Number: 1, Name: "empty.bin", Content: Seeded(3, 0)}}})
	c := dialClient(t, srv, "me")
	c.privmsg("Bot", "XDCC SEND 1")
	c.expect("** Invalid Pack Number, Try Again")
	c.quiet("DCC SEND", 200*time.Millisecond)
	if traceHas(b, "listen", "#1") {
		t.Fatal("an empty pack was offered")
	}
}

func TestM11RestrictTimeout(t *testing.T) {
	const grace = 400 * time.Millisecond
	srv, b := newWorld(t, BotConfig{Profile: IrofferLike, RequireChannel: true, RestrictTimeout: grace,
		CloseNotices: true, ConnectWait: 5 * time.Second})
	c := dialClient(t, srv, "me")
	c.send("JOIN #chan")
	c.expect(" 366 ")
	c.privmsg("Bot", "XDCC SEND 1")
	c.expectOffer()
	left := time.Now()
	c.send("PART #chan")
	c.expect("** Closing Connection: You are no longer on a known channel")
	if d := time.Since(left); d < grace {
		t.Fatalf("closed %v after leaving, want at least %v", d, grace)
	}
	waitTrace(t, b, "end", "#1 cancelled")

	// Back in a channel before the grace ends: the transfer goes on.
	c.send("JOIN #chan")
	c.expect(" 366 ")
	c.privmsg("Bot", "XDCC SEND 1")
	c.expectOffer()
	c.send("PART #chan")
	c.send("JOIN #chan")
	c.quiet("Closing Connection", 2*grace)
}

// M12: iroffer 3.34 applied a RESUME as soon as it read it ("Resumed at"),
// and its ACCEPT reached the receiver 57 s later through its paced output,
// also after the receiver had cancelled the transfer.
func TestM12LateAccept(t *testing.T) {
	const delay = 300 * time.Millisecond
	for _, cancel := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancelled=%v", cancel), func(t *testing.T) {
			srv, b := newWorld(t, BotConfig{Profile: IrofferLike,
				Faults: []Fault{{Kind: FaultLateAccept, Delay: delay}}})
			c := dialClient(t, srv, "me")
			c.privmsg("Bot", "XDCC SEND 1")
			o := c.expectOffer()
			start := time.Now()
			c.privmsg("Bot", fmt.Sprintf("\x01DCC RESUME file.bin %d 1000\x01", o.port))
			waitTrace(t, b, "resume", "#1 at 1000")
			if cancel {
				c.privmsg("Bot", "XDCC CANCEL")
				waitTrace(t, b, "end", "#1")
			}
			c.expect(fmt.Sprintf("DCC ACCEPT file.bin %d 1000", o.port))
			if d := time.Since(start); d < delay {
				t.Fatalf("ACCEPT after %v, want at least %v", d, delay)
			}
		})
	}
}

// F15: a bot can answer a RESUME with a notice: a refusal and no ACCEPT,
// or, Delay later, a line of its output that is not the ACCEPT.
func TestResumeNotice(t *testing.T) {
	t.Run("refusal", func(t *testing.T) {
		srv, b := newWorld(t, BotConfig{Profile: IrofferLike, Faults: []Fault{
			{Kind: FaultResumeNotice, Text: "** XDCC SEND denied, this pack is locked"}, {Kind: FaultIgnoreResume}}})
		c := dialClient(t, srv, "me")
		c.privmsg("Bot", "XDCC SEND 1")
		o := c.expectOffer()
		c.privmsg("Bot", fmt.Sprintf("\x01DCC RESUME file.bin %d 1000\x01", o.port))
		waitTrace(t, b, "resume", "#1 at 1000")
		c.expect("this pack is locked")
		c.quiet("DCC ACCEPT", 200*time.Millisecond)
	})
	t.Run("delayed", func(t *testing.T) {
		const delay = 200 * time.Millisecond
		srv, _ := newWorld(t, BotConfig{Profile: IrofferLike, Faults: []Fault{
			{Kind: FaultResumeNotice, Text: "** You have a DCC pending", Delay: delay}}})
		c := dialClient(t, srv, "me")
		c.privmsg("Bot", "XDCC SEND 1")
		o := c.expectOffer()
		start := time.Now()
		c.privmsg("Bot", fmt.Sprintf("\x01DCC RESUME file.bin %d 1000\x01", o.port))
		c.expect(fmt.Sprintf("DCC ACCEPT file.bin %d 1000", o.port))
		c.expect("You have a DCC pending")
		if d := time.Since(start); d < delay {
			t.Fatalf("notice after %v, want at least %v", d, delay)
		}
	})
}
