// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/sim"
	"github.com/KRDucky/xdcc-core/internal/store"
	"github.com/KRDucky/xdcc-core/link"
	"github.com/KRDucky/xdcc-core/proto"
	"golang.org/x/sys/unix"
)

// testSession is a ready session that is driven by direct calls, with no
// goroutine: routing is deterministic and checked without a network.
func testSession(t *testing.T) *session {
	t.Helper()
	irc, _ := link.New(link.Config{})
	s := newSession(libraryEnd(irc))
	s.ready, s.epoch, s.own, s.cm = true, 1, []byte("me"), proto.CaseMappingRFC1459
	return s
}

func botNick(t *testing.T, n string) proto.BotNick {
	t.Helper()
	b, err := proto.ParseBotNick([]byte(n))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// routed registers a transfer for bot, also accepting the given nicks.
func routed(t *testing.T, s *session, bot string, accept ...string) *Transfer {
	t.Helper()
	req := NewPackRequest(botNick(t, bot), proto.PackRef{Kind: proto.PackNumber, Value: 1})
	var nicks []proto.BotNick
	for _, n := range accept {
		nicks = append(nicks, botNick(t, n))
	}
	tr := &Transfer{req: req.WithAcceptNicks(nicks...), mailbox: make(chan mail, 8), nudge: make(chan struct{}, 1)}
	s.request(sessionReq{kind: reqRegister, t: tr})
	return tr
}

func expect(s *session, tr *Transfer, k expectKind, port uint16) {
	s.request(sessionReq{kind: reqExpect, t: tr, expect: k, tail: proto.ReplyTail{Kind: proto.ReplyTailActive, Port: port}})
}

func feed(t *testing.T, s *session, raw string) {
	t.Helper()
	l, err := link.NewInboundLine([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	s.line(l)
}

// got returns the kinds of mail in tr's mailbox, emptying it.
func got(tr *Transfer) []mailKind {
	var out []mailKind
	for {
		select {
		case m := <-tr.mailbox:
			out = append(out, m.kind)
		default:
			return out
		}
	}
}

func offerLine(from, name string, port string) string {
	return ":" + from + "!u@h PRIVMSG me :\x01DCC SEND " + name + " 2130706433 " + port + " 1000\x01"
}

func acceptLine(from, port string) string {
	return ":" + from + "!u@h PRIVMSG me :\x01DCC ACCEPT f.bin " + port + " 500\x01"
}

// The routing rule (ARCHITECTURE.md §6, "Routing"): with several routes for
// one nick, each message goes to one route, chosen the same way every time.
func TestRoutingSeveralTransfersForOneNick(t *testing.T) {
	t.Run("offer prefers an awaiting request over one already offered", func(t *testing.T) {
		s := testSession(t)
		a := routed(t, s, "Bot", "Helper")
		b := routed(t, s, "Helper")
		expect(s, a, expectOffer, 0)
		expect(s, b, expectOffer, 0)
		feed(t, s, offerLine("Bot", "a.bin", "5000")) // only a matches Bot
		feed(t, s, offerLine("Helper", "b.bin", "5001"))
		if ga, gb := got(a), got(b); len(ga) != 1 || len(gb) != 1 {
			t.Fatalf("a %v, b %v", ga, gb)
		}
	})
	t.Run("offer prefers the requested bot over an accepted nick, then the oldest", func(t *testing.T) {
		s := testSession(t)
		a := routed(t, s, "Bot", "Helper")
		b := routed(t, s, "Helper")
		c := routed(t, s, "Other", "Helper")
		expect(s, a, expectOffer, 0)
		expect(s, c, expectOffer, 0)
		expect(s, b, expectOffer, 0) // newest, but asked Helper itself
		feed(t, s, offerLine("Helper", "b.bin", "5001"))
		if ga, gb, gc := got(a), got(b), got(c); len(ga) != 0 || len(gb) != 1 || len(gc) != 0 {
			t.Fatalf("a %v, b %v, c %v", ga, gb, gc)
		}
		feed(t, s, offerLine("Helper", "x.bin", "5002")) // b is offered now: oldest awaiting
		if ga, gc := got(a), got(c); len(ga) != 1 || len(gc) != 0 {
			t.Fatalf("a %v, c %v", ga, gc)
		}
	})
	t.Run("a re-offer goes to the transfer that has its name", func(t *testing.T) {
		s := testSession(t)
		a := routed(t, s, "Helper")
		b := routed(t, s, "Bot", "Helper")
		expect(s, a, expectOffer, 0)
		feed(t, s, offerLine("Helper", "a.bin", "5000"))
		expect(s, b, expectOffer, 0)
		feed(t, s, offerLine("Helper", "a.bin", "5000")) // iroffer retransmits
		if ga, gb := got(a), got(b); len(ga) != 2 || len(gb) != 0 {
			t.Fatalf("a %v, b %v", ga, gb)
		}
		expect(s, a, expectNothing, 0) // between attempts: still named
		feed(t, s, offerLine("Helper", "a.bin", "5003"))
		if ga, gb := got(a), got(b); len(ga) != 1 || len(gb) != 0 {
			t.Fatalf("after retry: a %v, b %v", ga, gb)
		}
	})
	t.Run("an idle route gets an offer only when no other matches", func(t *testing.T) {
		s := testSession(t)
		a := routed(t, s, "Helper")
		b := routed(t, s, "Bot", "Helper")
		expect(s, b, expectOffer, 0)
		feed(t, s, offerLine("Helper", "b.bin", "5000"))
		if ga, gb := got(a), got(b); len(ga) != 0 || len(gb) != 1 {
			t.Fatalf("a %v, b %v", ga, gb)
		}
	})
	t.Run("ACCEPT goes to the RESUME with its port", func(t *testing.T) {
		s := testSession(t)
		a := routed(t, s, "Bot", "Helper")
		b := routed(t, s, "Helper")
		feed(t, s, acceptLine("Helper", "6000")) // nobody resumed: unsolicited
		if ga, gb := got(a), got(b); len(ga) != 0 || len(gb) != 0 {
			t.Fatalf("unsolicited: a %v, b %v", ga, gb)
		}
		expect(s, a, expectAccept, 6000)
		expect(s, b, expectAccept, 5000)
		feed(t, s, acceptLine("Helper", "6000"))
		if ga, gb := got(a), got(b); len(ga) != 1 || len(gb) != 0 {
			t.Fatalf("port 6000: a %v, b %v", ga, gb)
		}
		feed(t, s, acceptLine("Helper", "5000"))
		if ga, gb := got(a), got(b); len(ga) != 0 || len(gb) != 1 {
			t.Fatalf("port 5000: a %v, b %v", ga, gb)
		}
		// No port matches: the requested bot's RESUME gets it, and its
		// machine fails the attempt with AcceptMismatch, as with one route.
		feed(t, s, acceptLine("Helper", "7000"))
		if ga, gb := got(a), got(b); len(ga) != 0 || len(gb) != 1 {
			t.Fatalf("port 7000: a %v, b %v", ga, gb)
		}
		expect(s, b, expectOffer, 0) // a new request clears b's RESUME
		expect(s, a, expectNothing, 0)
		feed(t, s, acceptLine("Helper", "5000"))
		if ga, gb := got(a), got(b); len(ga) != 0 || len(gb) != 0 {
			t.Fatalf("no RESUME pending: a %v, b %v", ga, gb)
		}
	})
	t.Run("a notice goes to the awaiting request", func(t *testing.T) {
		s := testSession(t)
		a := routed(t, s, "Helper")
		b := routed(t, s, "Bot", "Helper")
		expect(s, b, expectOffer, 0)
		feed(t, s, ":Helper!u@h NOTICE me :** All Slots Full, Added you to the main queue")
		if ga, gb := got(a), got(b); len(ga) != 0 || len(gb) != 1 || gb[0] != mailNotice {
			t.Fatalf("a %v, b %v", ga, gb)
		}
	})
}

// End to end: a transfer that also accepts Helper is receiving from Bot when
// a second transfer asks Helper directly. Helper's offer must reach the
// second transfer on its first attempt; with routing by map order it went to
// the first transfer, which ignored it, about half the time.
func TestOfferForDirectRequestNotTakenByAcceptNick(t *testing.T) {
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Faults: []sim.Fault{{Kind: sim.FaultStallAt, Offset: 100_000}}},
		func(c *Config) { c.Timeouts.Stall = time.Minute; c.Timeouts.Offer = 2 * time.Second })
	content := sim.Seeded(2, 300_000)
	helper, err := sim.NewBot(r.srv, sim.BotConfig{Nick: "Helper", Profile: sim.IrofferLike, Channels: []string{"#chan"},
		ConnectWait: 5 * time.Second, IdleTimeout: 5 * time.Second,
		Packs: []sim.Pack{{Number: 1, Name: "other.bin", Content: content}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(helper.Stop)
	a := r.request(1, func(p PackRequest) PackRequest { return p.WithAcceptNicks(botNick(t, "Helper")) })
	waitState(t, a, StateReceiving)
	b, err := r.c.Request(context.Background(), NewPackRequest(botNick(t, "Helper"), proto.PackRef{Kind: proto.PackNumber, Value: 1}))
	if err != nil {
		t.Fatal(err)
	}
	o := r.mustComplete(b, content)
	if o.Completed.Attempts != 1 {
		t.Fatalf("the direct request needed %d attempts: its offer went elsewhere", o.Completed.Attempts)
	}
	if s := a.Status(); s.State != StateReceiving || s.Attempt != 1 {
		t.Fatalf("first transfer disturbed: %+v", s)
	}
}

// Held requests are bounded while the link is down (SEC-7): abandoned ones
// are dropped first, and past the bound a live one fails as a full queue.
func TestHeldRequestsBounded(t *testing.T) {
	s := testSession(t)
	s.ready = false
	for range 3 * sessionQueueSize {
		r := newLineReq(proto.OutboundLine{}, link.ClassRequest, true)
		s.request(sessionReq{kind: reqLine, line: r})
		r.abandon() // the transfer's LineSendTimeout passed
	}
	if len(s.held) > sessionQueueSize {
		t.Fatalf("%d held after abandoned requests", len(s.held))
	}
	var live []*lineReq
	for range sessionQueueSize {
		r := newLineReq(proto.OutboundLine{}, link.ClassRequest, true)
		s.request(sessionReq{kind: reqLine, line: r})
		live = append(live, r)
	}
	over := newLineReq(proto.OutboundLine{}, link.ClassRequest, true)
	s.request(sessionReq{kind: reqLine, line: over})
	select {
	case err := <-over.reply:
		if !errors.Is(err, errQueueFull) {
			t.Fatalf("overflow: %v", err)
		}
	default:
		t.Fatal("overflow request neither held nor failed")
	}
	if len(s.held) != sessionQueueSize {
		t.Fatalf("%d held", len(s.held))
	}
	for _, r := range live {
		select {
		case err := <-r.reply:
			t.Fatalf("live request answered while held: %v", err)
		default:
		}
	}
}

// Concurrent updates do not lose each other's changes, and a committed
// state is not overwritten by a late progress update.
func TestStatusUpdateAtomic(t *testing.T) {
	var c statusCell
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 2000 {
				c.update(func(s *Status) { s.Attempt++ })
			}
		}()
	}
	wg.Wait()
	if got := c.get().Attempt; got != 8*2000 {
		t.Fatalf("Attempt %d, want %d: updates lost", got, 8*2000)
	}
	c.update(func(s *Status) { s.State = StateCompleted })
	c.update(func(s *Status) { s.State = StateFinalizing; s.Progress.Position = 7 })
	if s := c.get(); s.State != StateCompleted || s.Progress.Position != 7 {
		t.Fatalf("%+v", s)
	}
}

// Once shutdown gave an unknown publication to the next startup, a late
// write from the task or reconciler cannot hand it back.
func TestUnresolvedOwnerNextStartupIsFinal(t *testing.T) {
	tr := &Transfer{hub: newHub()}
	tr.setUnresolved(OwnerNextStartup, CauseLookupFailed)
	tr.setUnresolved(OwnerReconciler, CauseLookupFailed)
	if u, ok := tr.Unresolved(); !ok || u.Owner != OwnerNextStartup {
		t.Fatalf("%+v", u)
	}
}

// CancelAndDiscard during the retry wait: no worker holds the partial, so a
// storage worker takes its lock and deletes it, and the outcome says it was
// discarded (F9). It used to be kept, reported DiscardPending.
func TestCancelAndDiscardInRetryWait(t *testing.T) {
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Faults: []sim.Fault{{Kind: sim.FaultCloseAt, Offset: 100_000}}},
		func(c *Config) {
			c.Retry = RetryPolicy{Base: 24 * time.Hour, Cap: 24 * time.Hour, MaxAttempts: 5, ProgressReset: 1, AfterDelayBase: 24 * time.Hour}
		})
	tr := r.request(1)
	waitState(t, tr, StateRetryWait)
	if tr.CancelAndDiscard() != CancelAccepted {
		t.Fatal("not accepted")
	}
	o := wait(t, tr, 5*time.Second)
	if o.Kind != TerminalCancelled || o.Partial != PartialDiscarded {
		t.Fatalf("%+v", o)
	}
	if l := r.listing(); len(l) != 0 {
		t.Fatalf("left %v", l)
	}
}

// A worker still in finalisation at the shutdown deadline hands its record
// off after the reconciler's last drain. The record is still closed, so its
// lock is released, and the next startup owns the transfer.
func TestLateHandoffClosed(t *testing.T) {
	release, entered := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike}, func(c *Config) {
		c.ShutdownDeadline = 200 * time.Millisecond
		c.failpoints = []store.Failpoint{
			{Step: store.StepF2Rename, Mode: store.FailBefore, Err: syscall.EIO, Times: 1},
			{Step: store.StepLookupFinal, Mode: store.FailBlock, Times: 1, Release: release, Entered: entered},
			{Step: store.StepLookupPartial, Mode: store.FailBefore, Err: syscall.EIO},
		}
	})
	t.Cleanup(unblock)
	tr := r.request(1)
	select {
	case <-entered:
	case <-time.After(20 * time.Second):
		t.Fatalf("finalisation not reached: %+v", tr.Status())
	}
	if _, err := r.c.Shutdown(context.Background(), ShutdownGraceful); err != nil {
		t.Fatal(err)
	}
	unblock() // the worker now finds publication unknown and hands off

	parts, _ := filepath.Glob(filepath.Join(r.dir, "*.xdccpart"))
	if len(parts) != 1 {
		t.Fatalf("partials %v", r.listing())
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		u, ok := tr.Unresolved()
		if ok && u.Owner == OwnerNextStartup && !locked(t, parts[0]) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("record not closed: %+v %v, locked %v", u, ok, locked(t, parts[0]))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// locked reports whether another open file description holds a flock on
// path.
func locked(t *testing.T, path string) bool {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := unix.Flock(int(f.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
		return true
	}
	unix.Flock(int(f.Fd()), unix.LOCK_UN)
	return false
}
