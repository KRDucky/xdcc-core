// SPDX-License-Identifier: GPL-3.0-or-later

package sim

import (
	"fmt"
	"math"
	"net"
	"strings"
	"testing"
	"time"
)

func TestRegistration(t *testing.T) {
	srv, _ := newWorld(t, BotConfig{})
	c := dialClient(t, srv, "me")
	c.expect(" 005 me CASEMAPPING=rfc1459")
	c.expect(" 422 ")
	c.send("PING :abc")
	c.expect("PONG irc.sim :abc")

	// Nick in use, folded per rfc1459: "BOT" and "Bot" are one nick.
	d := dialUnregistered(t, srv)
	d.send("NICK BOT")
	d.send("USER u 0 * :x")
	d.expect(" 433 * BOT :Nickname is already in use")
	d.send("NICK bad,nick")
	d.expect(" 432 ")
	d.send("NICK other")
	d.expect(" 001 other ")
	d.send("FOO")
	d.expect(" 421 other FOO ")
	d.send("PRIVMSG nobody :hi")
	d.expect(" 401 other nobody ")
	d.send("JOIN nochan")
	d.expect(" 403 ")
}

func dialUnregistered(t *testing.T, srv *Server) *client {
	t.Helper()
	c := &client{t: t, nick: "?", lines: make(chan string, 1024)}
	conn, err := net.Dial("tcp", srv.Addr())
	if err != nil {
		t.Fatal(err)
	}
	c.conn = conn
	go c.readLines()
	t.Cleanup(func() { conn.Close() })
	return c
}

func TestChannelsAndRelay(t *testing.T) {
	srv, _ := newWorld(t, BotConfig{})
	a := dialClient(t, srv, "alice")
	b := dialClient(t, srv, "bob")
	a.send("JOIN #chan")
	a.expect(" 353 alice = #chan :Bot alice")
	b.send("JOIN #CHAN")
	a.expect(":bob!u@client.sim JOIN #CHAN")
	b.privmsg("#chan", "hello")
	a.expect(":bob!u@client.sim PRIVMSG #chan :hello")
	b.send("NICK robert")
	a.expect(":bob!u@client.sim NICK :robert")
	b.expect("NICK :robert")
	srv.Kick("#chan", "robert", "bye")
	a.expect("KICK #chan robert :bye")
	if srv.InChannel("#chan", "robert") || !srv.InChannel("#chan", "alice") {
		t.Fatal("membership")
	}
	a.send("PART #chan")
	a.expect("PART #chan")
	b.send("JOIN #chan")
	a.quiet("JOIN", 100*time.Millisecond)
	b.send("QUIT :done")
	if !srv.Disconnect("alice") || srv.Disconnect("nobody") {
		t.Fatal("disconnect")
	}
}

// TestLineLimit: a relayed line is cut at the server limit, CRLF included
// [S1 §2.3]; a cut offer is the truncation hazard of PROTOCOL_SPEC §3.
func TestLineLimit(t *testing.T) {
	srv, _ := newWorld(t, BotConfig{})
	a := dialClient(t, srv, "alice")
	b := dialClient(t, srv, "bob")
	long := strings.Repeat("x", 600)
	b.privmsg("alice", long)
	l := a.expect("PRIVMSG alice")
	if len(l) != 510 {
		t.Fatalf("relayed line is %d bytes, want 510", len(l))
	}
	// An inbound line over the limit is cut, and the rest discarded.
	b.send("PRIVMSG alice :" + strings.Repeat("y", 1000))
	b.privmsg("alice", "after")
	if l := a.expect("PRIVMSG alice"); len(l) > 510 {
		t.Fatalf("cut line %d", len(l))
	}
	a.expect(":after")
}

func TestInjectRaw(t *testing.T) {
	srv, _ := newWorld(t, BotConfig{})
	a := dialClient(t, srv, "alice")
	if !srv.InjectRaw("alice", []byte(":evil PRIVMSG alice :\x01DCC SEND x 1 2 3\x01\r\n")) || srv.InjectRaw("Bot", nil) {
		t.Fatal("inject")
	}
	a.expect(":evil PRIVMSG alice")
}

func TestServerClose(t *testing.T) {
	srv, err := NewServer(ServerConfig{})
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewBot(srv, BotConfig{Nick: "Bot", Packs: []Pack{{Number: 1, Name: "a", Content: Bytes([]byte("a"))}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewBot(srv, BotConfig{Nick: "bot"}); err == nil {
		t.Fatal("duplicate bot nick accepted")
	}
	c := dialClient(t, srv, "me")
	c.privmsg("Bot", "XDCC SEND 1")
	c.expectOffer()
	done := make(chan struct{})
	go func() { srv.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(wait):
		t.Fatal("Close hangs")
	}
	if srv.Close() != nil {
		t.Fatal("second Close")
	}
	if _, err := NewBot(srv, BotConfig{Nick: "late"}); err == nil {
		t.Fatal("bot attached to a closed server")
	}
	b.Stop()
}

// TestCloseWithSilentClient: a client that never registers does not stop
// Close (Graphify finding on PR #8).
func TestCloseWithSilentClient(t *testing.T) {
	srv, err := NewServer(ServerConfig{})
	if err != nil {
		t.Fatal(err)
	}
	c, err := net.Dial("tcp", srv.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	// Wait until the server has accepted it, so Close has an unregistered
	// connection to deal with.
	for deadline := time.Now().Add(wait); ; time.Sleep(time.Millisecond) {
		srv.mu.Lock()
		n := len(srv.conns)
		srv.mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("never accepted")
		}
	}
	done := make(chan struct{})
	go func() { srv.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(wait):
		t.Fatal("Close hangs on an unregistered client")
	}
}

// TestKickOnce: the kicked user sees one KICK line.
func TestKickOnce(t *testing.T) {
	srv, _ := newWorld(t, BotConfig{})
	a := dialClient(t, srv, "alice")
	a.send("JOIN #chan")
	a.expect(" 366 ")
	srv.Kick("#chan", "alice", "out")
	a.expect("KICK #chan alice :out")
	a.send("PING :marker")
	for {
		l := a.expect("")
		if strings.Contains(l, "KICK") {
			t.Fatal("second KICK line")
		}
		if strings.Contains(l, "marker") {
			return
		}
	}
}

func TestGraphifySecondRound(t *testing.T) {
	if _, err := NewServer(ServerConfig{LineLimit: 1}); err == nil {
		t.Fatal("a one-byte line limit was accepted")
	}
	for in, want := range map[string]message{
		"  :srv PING :x": {prefix: "srv", command: "PING", params: []string{"x"}},
		":srv :hello":    {prefix: "srv"},
		"PRIVMSG a :b c": {command: "PRIVMSG", params: []string{"a", "b c"}},
	} {
		got := parseLine([]byte(in))
		if got.prefix != want.prefix || got.command != want.command || strings.Join(got.params, "|") != strings.Join(want.params, "|") {
			t.Errorf("%q: %+v", in, got)
		}
	}
	srv, _ := newWorld(t, BotConfig{})
	a := dialClient(t, srv, "alice")
	b := dialClient(t, srv, "bob")
	a.send("JOIN #a,#b")
	a.expect(" 366 ")
	a.expect(" 366 ")
	b.send("PRIVMSG #a :outsider")
	b.expect(" 404 ")
	a.quiet("outsider", 200*time.Millisecond)
	a.send("PART #a,#b")
	a.expect("PART #a")
	a.expect("PART #b")
	if srv.InChannel("#a", "alice") || srv.InChannel("#b", "alice") {
		t.Fatal("PART with a list left alice in a channel")
	}
	a.send("JOIN #a")
	a.expect(" 366 ")
	srv.Kick("#a", "alice", "bye")
	a.expect(":irc.sim KICK #a alice :bye")
}

// Graphify's third review of PR #8.
func TestGraphifyThirdRound(t *testing.T) {
	srv, _ := newWorld(t, BotConfig{})
	c := dialClient(t, srv, "me")
	c.send("NICK " + strings.Repeat("n", nickLen+1))
	c.expect(" 432 ")

	b := &Bot{transfers: []*transfer{
		{nick: "u", port: 5001, name: "pack-1.zip", token: "1"},
		{nick: "u", port: 5002, name: "song.mp3", token: "2"},
	}}
	if got := b.findResume("u", "pack", "5002", ""); got.port != 5002 {
		t.Fatalf("a name substring beat an exact port: %d", got.port)
	}
	if got := b.findResume("u", "pack", "0", "2"); got.token != "2" {
		t.Fatal("a name substring beat an exact token")
	}
	if got := b.findResume("u", "song", "0", ""); got.port != 5002 {
		t.Fatal("name match")
	}
	if b.findResume("other", "x", "0", "") != nil {
		t.Fatal("another nick's transfer")
	}

	buf := []byte("abc")
	content := Bytes(buf)
	sum := content.SHA256()
	buf[0] = 'z'
	got := make([]byte, 3)
	content.ReadAt(got, 0)
	if string(got) != "abc" || content.SHA256() != sum {
		t.Fatal("Bytes kept the caller's slice")
	}
}

// Graphify's fourth review of PR #8.
func TestGraphifyFourthRound(t *testing.T) {
	// A 4-byte ACK after a high-water mark near the top of uint64 ends.
	v := newAckView(1<<40, 0, false, false)
	v.highwater = math.MaxUint64 - 10
	done := make(chan struct{})
	go func() { v.narrow(5); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("narrow loops near 2^64")
	}
	if v.highwater != math.MaxUint64-10 {
		t.Fatalf("mark moved to %d", v.highwater)
	}
	// The lift is the smallest value at or above the mark.
	v = newAckView(1<<40, 0, false, false)
	v.highwater = 5<<32 + 100
	v.narrow(50)
	if v.highwater != 6<<32+50 {
		t.Fatalf("lifted to %d", v.highwater)
	}
	v.narrow(200)
	if v.highwater != 6<<32+200 {
		t.Fatalf("lifted to %d", v.highwater)
	}

	// A repeated JOIN is not announced again.
	srv, bot := newWorld(t, BotConfig{})
	a := dialClient(t, srv, "a")
	b := dialClient(t, srv, "b")
	a.send("JOIN #chan")
	a.expect(" 366 ")
	b.send("JOIN #chan")
	b.expect(" 366 ")
	a.expect(":b!")
	b.send("JOIN #chan")
	a.quiet(":b!", 200*time.Millisecond)

	// A stopped bot frees its nick and channels.
	bot.Stop()
	if srv.InChannel("#chan", "Bot") {
		t.Fatal("stopped bot still in the channel")
	}
	if _, err := NewBot(srv, BotConfig{Nick: "Bot", Channels: []string{"#chan"},
		Packs: []Pack{{Number: 1, Name: "x", Content: Seeded(1, 10)}}}); err != nil {
		t.Fatalf("replacement bot: %v", err)
	}
}

// With RequireChannel, a nick that leaves while queued gets nothing when a
// slot opens.
func TestQueuedNickLeaves(t *testing.T) {
	srv, _ := newWorld(t, BotConfig{Profile: IrofferLike, Slots: 1, RequireChannel: true,
		Faults: []Fault{{Kind: FaultStallAt, Offset: 1000}}})
	a := dialClient(t, srv, "a")
	b := dialClient(t, srv, "b")
	for _, c := range []*client{a, b} {
		c.send("JOIN #chan")
		c.expect(" 366 ")
	}
	a.send("PRIVMSG Bot :XDCC SEND #1")
	a.expect("DCC SEND")
	b.send("PRIVMSG Bot :XDCC SEND #1")
	b.expect("main queue")
	b.send("PART #chan")
	b.expect("PART")
	a.send("PRIVMSG Bot :XDCC CANCEL")
	b.quiet("DCC SEND", 500*time.Millisecond)
}

// Graphify's fifth review of PR #8.
func TestGraphifyFifthRound(t *testing.T) {
	// XDCC REMOVE n leaves the nick's other queued packs in place.
	srv, bot := newWorld(t, BotConfig{Profile: IrofferLike, Slots: 1,
		Packs: []Pack{{Number: 1, Name: "a", Content: Seeded(1, 10)}, {Number: 2, Name: "b", Content: Seeded(2, 10)},
			{Number: 3, Name: "c", Content: Seeded(3, 10)}},
		Faults: []Fault{{Kind: FaultStallAt, Offset: 5}}})
	other := dialClient(t, srv, "other")
	other.send("PRIVMSG Bot :XDCC SEND #1")
	other.expect("DCC SEND")
	me := dialClient(t, srv, "me")
	me.send("PRIVMSG Bot :XDCC SEND #2")
	me.expect("main queue")
	me.send("PRIVMSG Bot :XDCC SEND #3")
	me.expect("main queue")
	me.send("PRIVMSG Bot :XDCC REMOVE 2")
	// The bot answers an invalid pack in order after REMOVE, so once the
	// answer arrives the REMOVE is done, whatever other connections do.
	me.send("PRIVMSG Bot :XDCC SEND #99")
	me.expect("Invalid Pack Number")
	other.send("PRIVMSG Bot :XDCC CANCEL")
	off := me.expectOffer()
	if off.name != "c" {
		t.Fatalf("offered %q, want pack 3", off.name)
	}
	_ = bot

	// NICK changes while the channel fans out: run under -race.
	a := dialClient(t, srv, "a")
	b := dialClient(t, srv, "b")
	for _, c := range []*client{a, b} {
		c.send("JOIN #chan")
		c.expect(" 366 ")
	}
	for i := range 50 {
		a.send(fmt.Sprintf("NICK a%d", i))
		b.send("PRIVMSG #chan :hello")
	}
	b.send("PING :x")
	b.expect("PONG")
}

// Each PONG satisfies one barrier: a token reused for a later barrier waits
// for a fresh PONG, not one answered long ago.
func TestPongedSingleUse(t *testing.T) {
	srv, _ := newWorld(t, BotConfig{})
	c := dialClient(t, srv, "me")
	c.expect(" 422 ")
	waitPonged := func() {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for !srv.Ponged("tok") {
			if time.Now().After(deadline) {
				t.Fatal("no PONG recorded")
			}
			time.Sleep(time.Millisecond)
		}
	}
	c.send("PONG :tok")
	waitPonged()
	if srv.Ponged("tok") {
		t.Fatal("a used PONG satisfied a second barrier")
	}
	c.send("PONG :tok")
	waitPonged()
}
