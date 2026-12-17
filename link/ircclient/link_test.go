// SPDX-License-Identifier: GPL-3.0-or-later

package ircclient

import (
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/link"
)

// Liveness: a silent connection gets the client's PING, and without an
// answer it is dropped and replaced, with a new epoch. An answer keeps it.
func TestLivenessTimeout(t *testing.T) {
	srv := newFakeServer(t, nil)
	cfg := baseConfig(srv.addr())
	cfg.Timeouts.PingInterval, cfg.Timeouts.PingTimeout = 100*time.Millisecond, 150*time.Millisecond
	h := start(t, cfg)
	fc := srv.accept()
	fc.handshake("me", "")
	h.ready()
	fc.expect("PING :xdcc-core")
	fc.send(":irc.test PONG irc.test :xdcc-core")
	fc.expect("PING :xdcc-core") // answered, so it is still up and pings again
	if ev := h.event(); ev.Kind != link.EventDown || ev.Epoch != 1 || ev.Reason != link.DownConnectionLost {
		t.Fatalf("%+v", ev)
	}
	fc.closed()
	srv.accept().handshake("me", "")
	if ev := h.ready(); ev.Epoch != 2 {
		t.Fatalf("epoch %d", ev.Epoch)
	}
}

// Flood control: once the bucket is empty, the client's PONG goes before a
// waiting library line, library lines keep their order, and a best-effort
// line that finds no token is dropped.
func TestFloodControlOrdering(t *testing.T) {
	srv := newFakeServer(t, nil)
	cfg := baseConfig(srv.addr())
	cfg.Flood = FloodControl{Burst: 2, Interval: time.Second}
	h := start(t, cfg)
	fc := srv.accept()
	fc.handshake("me", "") // registration is not paced
	ev := h.ready()
	h.sendItem(ev.Epoch, link.ClassRequest, "PRIVMSG Bot :r1")
	h.sendItem(ev.Epoch, link.ClassReply, "PRIVMSG Bot :r2")
	h.sendItem(ev.Epoch, link.ClassBestEffort, "PRIVMSG Bot :XDCC CANCEL")
	h.sendItem(ev.Epoch, link.ClassRequest, "PRIVMSG Bot :r3")
	fc.expect("PRIVMSG Bot :r1")
	fc.expect("PRIVMSG Bot :r2")
	start := time.Now()
	fc.send("PING :p")
	fc.expect("PONG :p")
	fc.expect("PRIVMSG Bot :r3")
	if d := time.Since(start); d < 1500*time.Millisecond {
		t.Fatalf("two paced lines in %v, want about 2 s", d)
	}
	if s := h.c.Stats(); s.BestEffortDropped != 1 {
		t.Fatalf("%+v", s)
	}
}

func TestBucket(t *testing.T) {
	t0 := time.Unix(1000, 0)
	b := newBucket(2, time.Second, t0)
	takes := func(at time.Time, n int) []bool {
		var got []bool
		for range n {
			got = append(got, b.take(at))
		}
		return got
	}
	if got := takes(t0, 3); !got[0] || !got[1] || got[2] {
		t.Fatal("burst", got)
	}
	if d := b.next(t0.Add(300 * time.Millisecond)); d != 700*time.Millisecond {
		t.Fatal(d)
	}
	if !b.take(t0.Add(time.Second)) || b.take(t0.Add(1500*time.Millisecond)) {
		t.Fatal("refill")
	}
	if got := takes(t0.Add(10*time.Second), 3); !got[0] || !got[1] || got[2] {
		t.Fatal("refill is capped at the burst", got)
	}
}

// Joins: EventReady waits for each channel to be joined or refused; a KICK
// is delivered and, with RejoinOnKick, the channel is joined again.
func TestJoinAndRejoin(t *testing.T) {
	srv := newFakeServer(t, nil)
	cfg := baseConfig(srv.addr())
	cfg.Channels = []Channel{{Name: "#a"}, {Name: "#b"}}
	cfg.RejoinOnKick = true
	cfg.Timeouts.Rejoin = 20 * time.Millisecond
	h := start(t, cfg)
	fc := srv.accept()
	fc.handshake("me", "")
	fc.expect("JOIN #a")
	fc.expect("JOIN #b")
	fc.send(":irc.test 474 me #b :Cannot join channel (+b)")
	select {
	case ev := <-h.lib.events:
		t.Fatalf("event %v before every join was answered", ev.Kind)
	default:
	}
	fc.send(":me!u@h JOIN :#a")
	h.ready()
	fc.send(":irc.test KICK #a me :out")
	if l := h.line(); l != ":irc.test KICK #a me :out" {
		t.Fatalf("%q", l)
	}
	fc.expect("JOIN #a")
}

// A CASEMAPPING announced after the joins went out keys the pending joins
// and a scheduled rejoin again (review finding L8): the answer, folded
// under the new mapping, still clears the join, and the rejoin still
// happens.
func TestCaseMappingChange(t *testing.T) {
	srv := newFakeServer(t, nil)
	cfg := baseConfig(srv.addr())
	cfg.Channels = []Channel{{Name: "#Foo[1]"}}
	cfg.RejoinOnKick = true
	cfg.Timeouts.Rejoin = 100 * time.Millisecond
	h := start(t, cfg)
	fc := srv.accept()
	fc.handshake("me", "") // CASEMAPPING=ascii
	fc.expect("JOIN #Foo[1]")
	fc.send(":irc.test 005 me CASEMAPPING=rfc1459 :are supported")
	fc.send(":me!u@h JOIN #foo{1}")
	// Without the re-key, Ready would wait for Timeouts.Join (waitFor).
	start := time.Now()
	h.ready()
	if d := time.Since(start); d > waitFor/2 {
		t.Fatalf("ready after %v", d)
	}
	fc.send(":irc.test KICK #foo{1} me :out")
	fc.send(":irc.test 005 me CASEMAPPING=ascii :are supported")
	fc.expect("JOIN #Foo[1]")
}

// A join forwarded to another channel (470) counts as answered, so Ready
// does not wait for Timeouts.Join (review finding L12).
func TestJoinForwarded(t *testing.T) {
	srv := newFakeServer(t, nil)
	cfg := baseConfig(srv.addr())
	cfg.Channels = []Channel{{Name: "#a"}, {Name: "#b"}}
	h := start(t, cfg)
	fc := srv.accept()
	fc.handshake("me", "")
	fc.expect("JOIN #a")
	fc.expect("JOIN #b")
	fc.send(":irc.test 470 me #a ##a :Forwarding to another channel")
	fc.send(":me!u@h JOIN ##a")
	fc.send(":me!u@h JOIN #b")
	start := time.Now()
	h.ready()
	if d := time.Since(start); d > waitFor/2 {
		t.Fatalf("ready after %v", d)
	}
}

// Joins and the end of the MOTD are each bounded: a server that answers
// neither still gets EventReady after Timeouts.Join each.
func TestJoinTimeout(t *testing.T) {
	srv := newFakeServer(t, nil)
	cfg := baseConfig(srv.addr())
	cfg.Channels = []Channel{{Name: "#a"}}
	cfg.Timeouts.Join = 50 * time.Millisecond
	h := start(t, cfg)
	fc := srv.accept()
	fc.expect("CAP LS 302")
	fc.skipTo("USER ")
	fc.send(":irc.test 001 me :Welcome")
	fc.expect("JOIN #a")
	h.ready()
}

// Each connection is a new epoch, and items of an old epoch are never
// written to the new connection (LT-7 for the built-in client).
func TestEpochsAndStaleItems(t *testing.T) {
	srv := newFakeServer(t, nil)
	h := start(t, baseConfig(srv.addr()))
	fc := srv.accept()
	fc.handshake("me", "")
	h.ready()
	fc.send("ERROR :Closing Link")
	fc.c.Close()
	if ev := h.event(); ev.Kind != link.EventDown || ev.Epoch != 1 || ev.Reason != link.DownServerClosed {
		t.Fatalf("%+v", ev)
	}
	h.sendItem(1, link.ClassRequest, "PRIVMSG Bot :stale")
	fc2 := srv.accept()
	fc2.handshake("me", "")
	ev := h.ready()
	if ev.Epoch != 2 {
		t.Fatal(ev.Epoch)
	}
	h.sendItem(1, link.ClassRequest, "PRIVMSG Bot :stale too")
	h.sendItem(2, link.ClassRequest, "PRIVMSG Bot :fresh")
	fc2.expect("PRIVMSG Bot :fresh")
	if s := h.c.Stats(); s.StaleDropped < 2 {
		t.Fatalf("%+v", s)
	}
}

// The down reason follows how the connection ended: ERROR or a clean
// close by the server is DownServerClosed, a reset is DownConnectionLost
// (a timeout is covered by TestLivenessTimeout).
func TestDownReasons(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(fc *fakeConn)
		want link.DownReason
	}{
		{"ERROR", func(fc *fakeConn) { fc.send("ERROR :Closing Link"); fc.c.Close() }, link.DownServerClosed},
		{"clean close", func(fc *fakeConn) { fc.c.Close() }, link.DownServerClosed},
		{"reset", func(fc *fakeConn) {
			fc.c.(*net.TCPConn).SetLinger(0)
			fc.c.Close()
		}, link.DownConnectionLost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newFakeServer(t, nil)
			h := start(t, baseConfig(srv.addr()))
			fc := srv.accept()
			fc.handshake("me", "")
			h.ready()
			tc.end(fc)
			if ev := h.event(); ev.Kind != link.EventDown || ev.Reason != tc.want {
				t.Fatalf("%+v, want %v", ev, tc.want)
			}
			srv.accept().handshake("me", "")
			h.ready()
		})
	}
}

// Clean shutdown: QUIT, EventDown with DownHostRequest, both host halves
// closed, and Run returns nil.
func TestShutdown(t *testing.T) {
	srv := newFakeServer(t, nil)
	h := start(t, baseConfig(srv.addr()))
	fc := srv.accept()
	fc.handshake("me", "")
	h.ready()
	h.cancel()
	fc.expect("QUIT :bye")
	fc.c.Close()
	if err := h.runErr(); err != nil {
		t.Fatal(err)
	}
	if ev := h.event(); ev.Kind != link.EventDown || ev.Reason != link.DownHostRequest {
		t.Fatalf("%+v", ev)
	}
	select {
	case <-h.lib.hostDone:
	default:
		t.Fatal("host halves not closed")
	}
}

// A server that ignores QUIT is closed after Timeouts.Quit.
func TestShutdownQuitTimeout(t *testing.T) {
	srv := newFakeServer(t, nil)
	cfg := baseConfig(srv.addr())
	cfg.Timeouts.Quit = 50 * time.Millisecond
	h := start(t, cfg)
	fc := srv.accept()
	fc.handshake("me", "")
	h.ready()
	h.cancel()
	fc.expect("QUIT :bye")
	if err := h.runErr(); err != nil {
		t.Fatal(err)
	}
	fc.closed()
}

// When the library shuts down, the client quits and Run returns nil.
func TestLibraryCloses(t *testing.T) {
	srv := newFakeServer(t, nil)
	h := start(t, baseConfig(srv.addr()))
	fc := srv.accept()
	fc.handshake("me", "")
	h.ready()
	h.lib.shutdown()
	fc.expect("QUIT :bye")
	fc.c.Close()
	if err := h.runErr(); err != nil {
		t.Fatal(err)
	}
}

// LT-1 and LT-5 through the client: lines flow both ways at once, each
// direction in order.
func TestFIFOBothWays(t *testing.T) {
	srv := newFakeServer(t, nil)
	h := start(t, baseConfig(srv.addr()))
	fc := srv.accept()
	fc.handshake("me", "")
	ev := h.ready()
	const n = 1000
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range n {
			fc.send(":Bot!b@h PRIVMSG me :in %d", i)
		}
	}()
	go func() {
		defer wg.Done()
		for i := range n {
			l, _ := newLine(fmt.Sprintf("PRIVMSG Bot :out %d", i))
			h.lib.out <- link.OutboundItem{Epoch: ev.Epoch, Line: l}
		}
	}()
	for i := range n {
		if l := h.line(); l != fmt.Sprintf(":Bot!b@h PRIVMSG me :in %d", i) {
			t.Fatalf("inbound %d: %q", i, l)
		}
	}
	for i := range n {
		fc.expect(fmt.Sprintf("PRIVMSG Bot :out %d", i))
	}
	wg.Wait()
}

// heldConn holds writes while hold is set, until release closes: an IRC
// connection that is not draining, without shrinking socket buffers.
type heldConn struct {
	net.Conn
	hold    *atomic.Bool
	release <-chan struct{}
}

func (c *heldConn) Write(b []byte) (int, error) {
	if c.hold.Load() {
		<-c.release
	}
	return c.Conn.Write(b)
}

// LT-2 through the client: with writes stuck and the outbound queue full,
// inbound lines keep arriving.
func TestInboundWhileWritesHeld(t *testing.T) {
	srv := newFakeServer(t, nil)
	cfg := baseConfig(srv.addr())
	var hold atomic.Bool
	release := make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	cfg.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &heldConn{Conn: c, hold: &hold, release: release}, nil
	}
	h := start(t, cfg)
	fc := srv.accept()
	fc.handshake("me", "")
	ev := h.ready()
	hold.Store(true)
	for i := 0; i < link.DefaultOutboundCapacity+2; i++ {
		l, _ := newLine(fmt.Sprintf("PRIVMSG Bot :%d", i))
		select {
		case h.lib.out <- link.OutboundItem{Epoch: ev.Epoch, Line: l}:
		default:
		}
	}
	eventually(t, "outbound to fill", func() bool { return len(h.lib.out) == link.DefaultOutboundCapacity })
	for i := range 300 {
		fc.send(":Bot!b@h PRIVMSG me :%d", i)
	}
	for i := range 300 {
		if l := h.line(); l != fmt.Sprintf(":Bot!b@h PRIVMSG me :%d", i) {
			t.Fatalf("%q", l)
		}
	}
	once.Do(func() { close(release) })
	fc.expect("PRIVMSG Bot :0")
}

// A server that floods PINGs (review finding L1): the client answers the
// latest PING, so every PONG is either written or replaced and counted,
// nothing queues up per PING, and a library line still goes out within a
// few paced lines instead of after the whole backlog.
func TestPingFlood(t *testing.T) {
	srv := newFakeServer(t, nil)
	cfg := baseConfig(srv.addr())
	cfg.Flood = FloodControl{Burst: 2, Interval: 20 * time.Millisecond}
	h := start(t, cfg)
	fc := srv.accept()
	fc.handshake("me", "")
	ev := h.ready()
	const n = 50000
	var flood strings.Builder
	for i := range n {
		fmt.Fprintf(&flood, "PING :%d\r\n", i)
	}
	wrote := make(chan error, 1)
	go func() {
		_, err := io.WriteString(fc.c, flood.String())
		wrote <- err
	}()
	h.sendItem(ev.Epoch, link.ClassRequest, "PRIVMSG Bot :XDCC SEND #1")
	pongs := 0
	for l := fc.next(); l != "PRIVMSG Bot :XDCC SEND #1"; l = fc.next() {
		if !strings.HasPrefix(l, "PONG :") {
			t.Fatalf("unexpected %q", l)
		}
		pongs++
	}
	// Strictly queued PONGs would put n lines, 1000 s at this pace, first.
	if pongs > 200 {
		t.Fatalf("%d PONGs before the library line", pongs)
	}
	last := fmt.Sprintf("PONG :%d", n-1)
	for l := fc.next(); l != last; l = fc.next() {
		if !strings.HasPrefix(l, "PONG :") {
			t.Fatalf("unexpected %q", l)
		}
		pongs++
	}
	pongs++
	if err := <-wrote; err != nil {
		t.Fatal(err)
	}
	// Each PING got its PONG written or replaced by a later one.
	if s := h.c.Stats(); uint64(pongs)+s.ControlDropped != n || pongs > n/10 {
		t.Fatalf("%d PONGs written, %+v", pongs, s)
	}
}

// A server that drops the client right after the welcome does not reset
// the backoff (review finding L3): the delays keep doubling.
func TestBackoffAfterEarlyDrop(t *testing.T) {
	srv := newFakeServer(t, nil)
	cfg := baseConfig(srv.addr())
	cfg.Reconnect = Backoff{Base: 20 * time.Millisecond, Max: 5 * time.Second}
	h := start(t, cfg)
	var closedAt time.Time
	for range 5 {
		fc := srv.accept()
		fc.handshake("me", "")
		h.ready()
		fc.c.Close()
		closedAt = time.Now()
		if ev := h.event(); ev.Kind != link.EventDown {
			t.Fatalf("%+v", ev)
		}
	}
	srv.accept()
	// After five failures the delay is drawn from [160 ms, 320 ms]; a reset
	// backoff would give at most 20 ms.
	if gap := time.Since(closedAt); gap < 150*time.Millisecond {
		t.Fatalf("reconnected %v after the fifth early drop", gap)
	}
}

// healthyUp: how long a connection must stay registered to reset the
// backoff is Max, at most a minute.
func TestHealthyUp(t *testing.T) {
	c := &Client{cfg: Config{Reconnect: Backoff{Base: time.Second, Max: 10 * time.Minute}}}
	if c.healthyUp() != time.Minute {
		t.Fatal(c.healthyUp())
	}
	c.cfg.Reconnect.Max = 30 * time.Second
	if c.healthyUp() != 30*time.Second {
		t.Fatal(c.healthyUp())
	}
}
