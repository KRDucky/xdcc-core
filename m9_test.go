// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"github.com/KRDucky/xdcc-core/internal/sim"
)

// M9 fault hardening (DEVELOPMENT_PLAN.md M9): slow and silent peers, the
// offer flood, the retry budget, and offers without a size. Each test ends
// in a specific, bounded local outcome.

// Hostile "offer flood", and a notice flood, from the requested bot itself,
// while its transfer cannot take mail. Unrequested offers never reach a transfer (A8); the
// bot's own are rate limited per nick before the mailbox (SECURITY.md T9).
// Before M9 the flood overflowed the mailbox and failed the attempt.
func TestOfferFloodFromTheBot(t *testing.T) {
	content := sim.Seeded(101, 1<<20)
	var once sync.Once
	entered, release := make(chan struct{}), make(chan struct{})
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}}},
		func(c *Config) {
			c.taskHook = func(k machine.ActionKind) {
				if k == machine.ActProcessChunk {
					once.Do(func() { close(entered); <-release }) // the task takes no mail meanwhile
				}
			}
		})
	tr := r.request(1)
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("no data")
	}
	const flood = 500
	for i := range flood {
		r.srv.InjectRaw("me", fmt.Appendf(nil, ":Bot!x@y PRIVMSG me :\x01DCC SEND file.bin 2130706433 %d %d\x01\r\n", 1024+i, 1<<20+i))
		r.srv.InjectRaw("me", fmt.Appendf(nil, ":Evil%d!x@y PRIVMSG me :\x01DCC SEND file.bin 2130706433 %d 1048576\x01\r\n", i, 2048+i))
		r.srv.InjectRaw("me", fmt.Appendf(nil, ":Bot!x@y NOTICE me :** spam %d\r\n", i)) // notices past the mailbox are dropped
	}
	r.drained("flood")
	close(release)
	o := r.mustComplete(tr, content)
	if o.Completed.Attempts != 1 {
		t.Fatalf("the flood cost an attempt: %d attempts", o.Completed.Attempts)
	}
	// The real offer is the first for the request and spends nothing; a
	// burst of 5 repeats passes, and the rest are dropped.
	if n := r.c.sess.limited.Load(); n < flood-5 {
		t.Fatalf("%d offers dropped by the rate limit, want at least %d", n, flood-5)
	}
}

// Slow peers. A sender that trickles a few bytes often enough keeps the
// stall timer from firing for ever; the optional minimum rate ends it
// (SECURITY.md T8).
func TestTrickleSender(t *testing.T) {
	content := sim.Seeded(102, 300_000)
	trickle := []sim.Fault{{Kind: sim.FaultSlow, N: 16, Delay: 20 * time.Millisecond}} // about 800 B/s
	t.Run("the stall timer alone never fires", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}},
			Faults: trickle}, func(c *Config) { c.Timeouts.Stall = 300 * time.Millisecond; c.NoRetry = true })
		tr := r.request(1)
		// Over a second of trickle, several stall windows long.
		waitFor(t, tr, func(s Status) bool { return s.Progress.NewBytes >= 1000 })
		if s := tr.Status(); s.State != StateReceiving || s.Attempt != 1 {
			t.Fatalf("%+v", s)
		}
		tr.Cancel()
		wait(t, tr, 5*time.Second)
	})
	t.Run("the minimum rate ends it", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}},
			Faults: trickle}, func(c *Config) {
			c.Timeouts.Stall = 300 * time.Millisecond
			c.MinRate = MinRate{BytesPerSec: 10_000, Window: 500 * time.Millisecond}
			c.NoRetry = true
		})
		start := time.Now()
		o := wait(t, r.request(1), 10*time.Second)
		if o.Kind != TerminalFailed || o.Failure.Kind != KindTooSlow || o.Failure.Retry != RetryResumable {
			t.Fatalf("%v %v", o.Kind, o.Err())
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Fatalf("took %v", d)
		}
		if p, _ := r.c.Partials(context.Background()); len(p) != 1 || p[0].Length == 0 {
			t.Fatalf("partial: %+v", p)
		}
	})
	t.Run("a fast transfer passes the minimum rate", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}},
			Faults: []sim.Fault{{Kind: sim.FaultSlow, N: 8 << 10, Delay: 10 * time.Millisecond}}}, func(c *Config) {
			c.MinRate = MinRate{BytesPerSec: 10_000, Window: 200 * time.Millisecond}
		})
		if o := r.mustComplete(r.request(1), content); o.Completed.Attempts != 1 {
			t.Fatalf("attempts %d", o.Completed.Attempts)
		}
	})
}

// Silent senders: one that stops mid-stream and keeps the connection, one
// whose host vanished (half-open: no FIN, no RST, ever), and one that never
// sends. The stall timer ends each, as a resumable Stalled, with the
// partial kept.
func TestSilentSenders(t *testing.T) {
	content := sim.Seeded(103, 300_000)
	for _, f := range []sim.Fault{
		{Kind: sim.FaultStallAt, Offset: 100_000},
		{Kind: sim.FaultHalfOpen, Offset: 100_000},
		{Kind: sim.FaultBlackHole},
	} {
		t.Run(f.Kind.String(), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}},
				Faults: []sim.Fault{f}}, func(c *Config) { c.Timeouts.Stall = 300 * time.Millisecond; c.NoRetry = true })
			start := time.Now()
			o := wait(t, r.request(1), 10*time.Second)
			if o.Kind != TerminalFailed || o.Failure.Kind != KindStalled || o.Failure.Retry != RetryResumable {
				t.Fatalf("%v %v", o.Kind, o.Err())
			}
			if d := time.Since(start); d > 5*time.Second {
				t.Fatalf("took %v", d)
			}
			p, _ := r.c.Partials(context.Background())
			if len(p) != 1 || p[0].Length != f.Offset {
				t.Fatalf("partial: %+v", p)
			}
		})
	}
}

// ackGate holds every Write on a connection, the ACK writer's, until
// release: a peer whose receive buffer is full and stays full, on any
// kernel. Close releases a held Write, as closing a socket does.
type ackGate struct {
	net.Conn
	release <-chan struct{}
	closed  chan struct{}
	once    sync.Once
	held    atomic.Int64 // writes that had to wait
}

func (c *ackGate) Write(b []byte) (int, error) {
	select {
	case <-c.release:
	default:
		c.held.Add(1)
		select {
		case <-c.release:
		case <-c.closed:
			return 0, net.ErrClosed
		}
	}
	return c.Conn.Write(b)
}

func (c *ackGate) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

// A sender that never reads our ACKs while it sends (§3.3 ACK "no read"):
// the ACK writes cannot complete, and the read path goes on regardless
// (PROTOCOL_SPEC.md §10 rules 4 and 7). The transfer completes in one
// attempt. The writes are held in the connection rather than by shrinking
// socket buffers: how a kernel behaves with both directions at their
// minimum differs between hosts, and on some it stops the data too.
func TestAckNeverRead(t *testing.T) {
	content := sim.Seeded(104, 4<<20)
	release := make(chan struct{})
	conns := make(chan *ackGate, 4)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}},
		// 1 KiB writes, so most reads are small and each one is ACKed.
		Faults: []sim.Fault{{Kind: sim.FaultNoAckRead}, {Kind: sim.FaultSlow, N: 1024, Delay: 50 * time.Microsecond}}},
		func(c *Config) {
			c.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
				var d net.Dialer
				conn, err := d.DialContext(ctx, network, address)
				if err != nil {
					return nil, err
				}
				g := &ackGate{Conn: conn, release: release, closed: make(chan struct{})}
				select {
				case conns <- g: // the first ones; a retry must never block in Dial
				default:
				}
				return g, nil
			}
		})
	tr := r.request(1)
	// The sender reads its ACKs once every byte is out: release the held
	// writes when the last byte has arrived.
	go func() {
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			if tr.Status().Progress.Position >= content.Size() {
				break
			}
			select {
			case <-tr.done:
				close(release)
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
		close(release)
	}()
	// On failure, show why each attempt ended.
	var mu sync.Mutex
	var items []EventItem
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for it := range tr.Events(ctx) {
			mu.Lock()
			items = append(items, it)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		for _, it := range items {
			if it.Kind == ItemEvent {
				t.Logf("event %+v", it.Event)
			}
		}
	})
	o := r.mustComplete(tr, content)
	if o.Completed.Attempts != 1 {
		t.Fatalf("attempts %d", o.Completed.Attempts)
	}
	// The ACK path was blocked while the data was read.
	if g := <-conns; g.held.Load() == 0 {
		t.Fatal("no ACK write was held, so the test shows nothing")
	}
}

// The per-bot retry budget (§7.8, SECURITY.md T19): a bot that fails every
// connection gets at most BotBudget retries across all transfers from it,
// not MaxAttempts per transfer.
func TestRetryBudgetPerBot(t *testing.T) {
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{
		{Number: 1, Name: "a.bin", Content: sim.Seeded(105, 1000)},
		{Number: 2, Name: "b.bin", Content: sim.Seeded(106, 1000)},
	}, Faults: []sim.Fault{{Kind: sim.FaultRefuse}}}, fastTimers, func(c *Config) {
		c.Retry.BotBudget, c.Retry.BotWindow = 3, time.Hour
	})
	first := r.request(1)
	if o := wait(t, first, 30*time.Second); o.Kind != TerminalFailed || o.Failure.Kind != KindConnectFailed {
		t.Fatalf("%v %v", o.Kind, o.Err())
	}
	if n := first.Status().Attempt; n != 4 {
		t.Fatalf("first transfer: %d attempts, want 1 + the budget of 3", n)
	}
	second := r.request(2)
	if o := wait(t, second, 30*time.Second); o.Kind != TerminalFailed || o.Failure.Kind != KindConnectFailed {
		t.Fatalf("%v %v", o.Kind, o.Err())
	}
	if n := second.Status().Attempt; n != 1 {
		t.Fatalf("second transfer: %d attempts, want 1: the budget is spent", n)
	}
}

func TestBotBudgetWindowAndBound(t *testing.T) {
	b := newBotBudget(RetryPolicy{BotBudget: 2, BotWindow: time.Minute})
	now := time.Unix(1_800_000_000, 0)
	if !b.take([]byte("Bot"), now) || !b.take([]byte("bOT"), now) || b.take([]byte("BOT"), now) {
		t.Fatal("the budget is per bot under RFC 1459 folding")
	}
	if !b.take([]byte("Other"), now) {
		t.Fatal("another bot has its own budget")
	}
	if !b.take([]byte("Bot"), now.Add(time.Minute)) {
		t.Fatal("the window did not renew")
	}
	for i := range maxBotBudgets {
		b.take(fmt.Appendf(nil, "b%d", i), now.Add(time.Minute))
	}
	if len(b.bots) > maxBotBudgets || b.take([]byte("late"), now.Add(time.Minute)) {
		t.Fatalf("%d bots tracked; a new one retried with the table full", len(b.bots))
	}
	if !b.take([]byte("late"), now.Add(3*time.Minute)) || len(b.bots) > maxBotBudgets {
		t.Fatal("expired entries were not reclaimed")
	}
	if !(*botBudget)(nil).take([]byte("x"), now) || !newBotBudget(RetryPolicy{}).take([]byte("x"), now) {
		t.Fatal("no budget refused")
	}
}

// Offers without a size (ARCHITECTURE.md §7.4). Refused by default; with
// AllowUnknownSize they end as EndedUnverified at the partial name, never
// Completed and never published.
func TestUnknownSize(t *testing.T) {
	content := sim.Seeded(107, 300_000)
	allow := func(c *Config) { c.Security.AllowUnknownSize = true }
	noSize := sim.Fault{Kind: sim.FaultNoSize}
	pack := []sim.Pack{{Number: 1, Name: "file.bin", Content: content}}
	partial := func(t *testing.T, r *rig) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(r.dir, "file.bin.xdccpart"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(r.dir, "file.bin")); err == nil {
			t.Fatal("published")
		}
		return b
	}
	t.Run("refused by default", func(t *testing.T) {
		t.Parallel()
		var dials atomic.Int32
		r := newRig(t, sim.BotConfig{Profile: sim.Spec1994, Packs: pack, Faults: []sim.Fault{noSize}},
			countingDial(&dials), func(c *Config) { c.NoRetry = true })
		o := wait(t, r.request(1), 10*time.Second)
		if o.Kind != TerminalFailed || o.Failure.Kind != KindPolicyRefused || dials.Load() != 0 {
			t.Fatalf("%v %v, %d dials", o.Kind, o.Err(), dials.Load())
		}
	})
	for _, prof := range profiles {
		t.Run("ended unverified "+prof.String(), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, sim.BotConfig{Profile: prof, Packs: pack, Faults: []sim.Fault{noSize}}, allow)
			tr := r.request(1)
			items := collect(tr)
			o := wait(t, tr, 30*time.Second)
			if o.Kind != TerminalEndedUnverified || o.Err() != ErrEndedUnverified {
				t.Fatalf("%v %v", o.Kind, o.Err())
			}
			if o.Unverified != (Unverified{Path: "file.bin.xdccpart", Bytes: content.Size()}) {
				t.Fatalf("%+v", o.Unverified)
			}
			if sha256.Sum256(partial(t, r)) != content.SHA256() {
				t.Fatal("content differs")
			}
			if s := tr.Status(); s.State != StateEndedUnverified || s.Progress.Size != 0 {
				t.Fatalf("status %+v", s)
			}
			for _, it := range <-items {
				if it.Event.Kind == EventOfferAccepted && (!it.Event.SizeUnknown || it.Event.Size != 0) {
					t.Fatalf("offer event %+v", it.Event)
				}
			}
			p, _ := r.c.Partials(context.Background())
			if len(p) != 1 || !p[0].SizeUnknown || p[0].Held != HeldNone || p[0].DurableOffset != content.Size() {
				t.Fatalf("partial %+v", p)
			}
		})
	}
	// The documented limit: without a size, a FIN early cannot be told
	// from the end. It still never claims completion.
	t.Run("early FIN ends unverified", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: pack,
			Faults: []sim.Fault{noSize, {Kind: sim.FaultCloseAt, Offset: 100_000}}}, allow)
		o := wait(t, r.request(1), 30*time.Second)
		if o.Kind != TerminalEndedUnverified || o.Unverified.Bytes != 100_000 || len(partial(t, r)) != 100_000 {
			t.Fatalf("%v %+v %v", o.Kind, o.Unverified, o.Err())
		}
	})
	// A reset is never an end: the attempt fails, and the next one resumes.
	t.Run("reset resumes", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: pack,
			Faults: []sim.Fault{noSize, {Kind: sim.FaultResetAt, Offset: 100_000, Attempt: 1}}}, allow)
		tr := r.request(1)
		o := wait(t, tr, 30*time.Second)
		if o.Kind != TerminalEndedUnverified || o.Unverified.Bytes != content.Size() || tr.Status().Attempt != 2 {
			t.Fatalf("%v %+v %v, attempt %d", o.Kind, o.Unverified, o.Err(), tr.Status().Attempt)
		}
		if sha256.Sum256(partial(t, r)) != content.SHA256() {
			t.Fatal("content differs")
		}
	})
	// The limit is MaxFileSize: more is an overrun, never written.
	t.Run("limit", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: pack, Faults: []sim.Fault{noSize}}, allow,
			func(c *Config) { c.Security.MaxFileSize, c.NoRetry = 100_000, true })
		o := wait(t, r.request(1), 30*time.Second)
		if o.Kind != TerminalFailed || o.Failure.Kind != KindOverrun {
			t.Fatalf("%v %v", o.Kind, o.Err())
		}
		if p, _ := r.c.Partials(context.Background()); len(p) != 1 || p[0].Length > 100_000 {
			t.Fatalf("%+v", p)
		}
	})
	t.Run("expected size", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: pack, Faults: []sim.Fault{noSize}}, allow,
			func(c *Config) { c.NoRetry = true })
		o := wait(t, r.request(1, func(p PackRequest) PackRequest { return p.WithExpectedSize(content.Size()) }), 10*time.Second)
		if o.Kind != TerminalFailed || o.Failure.Kind != KindSizeChanged {
			t.Fatalf("%v %v", o.Kind, o.Err())
		}
	})
	// Requesting it again with a size is another file: held for the host.
	t.Run("then a sized offer", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: pack,
			Faults: []sim.Fault{{Kind: sim.FaultNoSize, Attempt: 1}}}, allow, func(c *Config) { c.NoRetry = true })
		if o := wait(t, r.request(1), 30*time.Second); o.Kind != TerminalEndedUnverified {
			t.Fatalf("%v %v", o.Kind, o.Err())
		}
		r.botEnded(1)
		o := wait(t, r.request(1), 30*time.Second)
		if o.Kind != TerminalFailed || o.Failure.Kind != KindHeld {
			t.Fatalf("%v %v", o.Kind, o.Err())
		}
	})
}
