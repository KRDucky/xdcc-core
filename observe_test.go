// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"github.com/KRDucky/xdcc-core/internal/sim"
	"github.com/KRDucky/xdcc-core/link"
	"github.com/KRDucky/xdcc-core/proto"
)

// bareTransfer is a transfer with no task, for the reporting surfaces.
func bareTransfer() *Transfer {
	t := &Transfer{hub: newHub(), done: make(chan struct{}), taskDone: make(chan struct{}), c: &Client{
		active: map[TransferID]*Transfer{}, done: map[TransferID]*Transfer{}, cfg: Config{FinishedRetention: 8}}}
	t.sh.Committed = t.onCommit
	t.status.set(Status{State: StateReceiving})
	return t
}

// OT-2 and OE-5: events with no subscriber cost nothing and change nothing.
func TestEventsWithoutSubscriber(t *testing.T) {
	tr := bareTransfer()
	start := time.Now()
	for i := range 100_000 {
		tr.emit(Event{Kind: EventBotNotice, Position: uint64(i)})
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("100,000 unobserved events took %v", d)
	}
	allocs := testing.AllocsPerRun(1000, func() { tr.emit(Event{Kind: EventBotNotice}) })
	if allocs != 0 {
		t.Fatalf("an unobserved event allocates %v", allocs)
	}
}

// OT-4, OT-5, OT-6: a stalled subscriber lags alone, gets Lagged with the
// right count, and still gets Finished exactly once.
func TestLaggingSubscribers(t *testing.T) {
	tr := bareTransfer()
	ctx := context.Background()
	stalled := make(chan []EventItem)
	release := make(chan struct{})
	ready := make(chan struct{}, 2)
	go func() {
		var got []EventItem
		first := true
		for it := range tr.Events(ctx) {
			got = append(got, it)
			if first {
				first = false
				ready <- struct{}{}
				<-release // stall after the snapshot
			}
		}
		stalled <- got
	}()
	fast := make(chan []EventItem)
	var fastGot atomic.Int64 // items the fast subscriber has taken
	go func() {
		var got []EventItem
		first := true
		for it := range tr.Events(ctx) {
			if first {
				first = false
				ready <- struct{}{}
			}
			got = append(got, it)
			fastGot.Add(1)
		}
		fast <- got
	}()
	<-ready
	<-ready
	const n = subscriberCapacity + 100
	for i := range n {
		// Keep the fast one within half its buffer, however the
		// goroutines are scheduled: it must never lag.
		waitUntil(t, 10*time.Second, func() bool { return int64(i)-fastGot.Load() <= subscriberCapacity/2 },
			func() string { return fmt.Sprintf("the fast subscriber took %d items of %d events", fastGot.Load(), i) })
		tr.emit(Event{Kind: EventBotNotice, Position: uint64(i)})
	}
	tr.commit(machine.Outcome{Kind: machine.TerminalCancelled})
	close(release)
	s, f := <-stalled, <-fast

	var events, lagged, finished int
	var missed uint64
	for _, it := range s {
		switch {
		case it.Kind == ItemLagged:
			lagged++
			missed += it.Missed
		case it.Kind == ItemEvent && it.Event.Kind == EventFinished:
			finished++
		case it.Kind == ItemEvent:
			events++
		}
	}
	if lagged == 0 || missed != uint64(n-events) || finished != 1 {
		t.Fatalf("stalled: %d events, %d lagged items missing %d, %d finished", events, lagged, missed, finished)
	}
	next := uint64(0)
	for _, it := range f[1:] {
		if it.Kind != ItemEvent {
			t.Fatalf("fast subscriber got %v", it.Kind)
		}
		if it.Event.Kind == EventFinished {
			break
		}
		if it.Event.Position != next {
			t.Fatalf("fast subscriber out of order at %d", next)
		}
		next++
	}
	if next != n {
		t.Fatalf("fast subscriber got %d of %d", next, n)
	}
}

// OT-8: a late subscriber gets Snapshot, then Finished, then the end.
func TestLateSubscriber(t *testing.T) {
	tr := bareTransfer()
	tr.commit(machine.Outcome{Kind: machine.TerminalFailed, Failure: machine.KindStalled})
	var got []EventItem
	for it := range tr.Events(context.Background()) {
		got = append(got, it)
	}
	if len(got) != 2 || got[0].Kind != ItemSnapshot || got[0].Snapshot.State != StateFailed ||
		got[1].Event.Kind != EventFinished || got[1].Event.Outcome.Failure.Kind != KindStalled {
		t.Fatalf("%+v", got)
	}
	// OT-7: breaking out early unsubscribes.
	tr2 := bareTransfer()
	for range tr2.Events(context.Background()) {
		break
	}
	if len(tr2.hub.subs) != 0 {
		t.Fatal("subscriber kept after break")
	}
}

// OT-13: concurrent Wait from 100 goroutines gets the same outcome.
func TestConcurrentWait(t *testing.T) {
	tr := bareTransfer()
	var wg sync.WaitGroup
	results := make([]TerminalState, 100)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], _ = tr.Wait(context.Background())
		}()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	if _, err := tr.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("Wait returned before an outcome")
	}
	cancel()
	tr.commit(machine.Outcome{Kind: machine.TerminalCancelled})
	if tr.commit(machine.Outcome{Kind: machine.TerminalCompleted}) {
		t.Fatal("second commit accepted")
	}
	wg.Wait()
	for _, r := range results {
		if r.Kind != TerminalCancelled {
			t.Fatal(r.Kind)
		}
	}
}

// OT-3 and OT-1: a subscriber that never reads does not slow anything, and
// Wait needs no subscriber.
func TestSubscriberThatNeverReads(t *testing.T) {
	content := sim.Seeded(5, 2_000_000)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "f.bin", Content: content}}})
	tr := r.request(1)
	block := make(chan struct{})
	defer close(block)
	go func() {
		for range tr.Events(context.Background()) {
			<-block // never returns while the test runs
		}
	}()
	r.mustComplete(tr, content)
}

// OT-14: the finished registry is bounded and held handles stay valid.
func TestRegistryBounded(t *testing.T) {
	content := sim.Seeded(1, 300_000)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike}, func(c *Config) { c.FinishedRetention = 2 })
	var trs []*Transfer
	for range 4 {
		tr := r.request(1)
		r.mustComplete(tr, content)
		os.Remove(filepath.Join(r.dir, "file.bin"))
		trs = append(trs, tr)
	}
	if _, ok := r.c.Transfer(trs[0].ID()); ok {
		t.Fatal("oldest outcome not evicted")
	}
	if _, ok := r.c.Transfer(trs[3].ID()); !ok {
		t.Fatal("newest outcome evicted")
	}
	if o, ok := trs[0].Outcome(); !ok || o.Kind != TerminalCompleted {
		t.Fatal("held handle lost its outcome")
	}
}

// OT-9: Cancel in every negotiation and data state finishes within 2 s and
// keeps the partial.
func TestCancelInEachState(t *testing.T) {
	cases := []struct {
		name  string
		bc    sim.BotConfig
		bot   string
		state PublicState
		pump  bool
	}{
		{"waiting for the link", sim.BotConfig{Profile: sim.IrofferLike}, "Bot", StateRequesting, false},
		{"awaiting offer", sim.BotConfig{Profile: sim.IrofferLike}, "Nobody", StateAwaitingOffer, true},
		{"connecting", sim.BotConfig{Profile: sim.IrofferLike}, "Bot", StateConnecting, true},
		{"receiving", sim.BotConfig{Profile: sim.IrofferLike, Faults: []sim.Fault{{Kind: sim.FaultStallAt, Offset: 100_000}}}, "Bot", StateReceiving, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, c.bc, func(cf *Config) {
				cf.Timeouts.Stall = time.Minute
				if c.state == StateConnecting {
					cf.Dial = func(ctx context.Context, _, _ string) (net.Conn, error) { <-ctx.Done(); return nil, ctx.Err() }
				}
			})
			client := r.c
			if !c.pump {
				// A link the host never makes ready.
				irc, _ := link.New(link.Config{})
				cfg := r.cfg
				cfg.Link, cfg.DownloadDir = irc, testDir(t)
				var err error
				if client, err = NewClient(context.Background(), cfg); err != nil {
					t.Fatal(err)
				}
				defer client.Shutdown(context.Background(), ShutdownGraceful)
			}
			bot, _ := proto.ParseBotNick([]byte(c.bot))
			tr, err := client.Request(context.Background(), NewPackRequest(bot, proto.PackRef{Kind: proto.PackNumber, Value: 1}))
			if err != nil {
				t.Fatal(err)
			}
			waitState(t, tr, c.state)
			start := time.Now()
			if d := tr.Cancel(); d != CancelAccepted {
				t.Fatal(d)
			}
			o := wait(t, tr, 2*time.Second)
			if o.Kind != TerminalCancelled || o.Partial != PartialKept || time.Since(start) > 2*time.Second {
				t.Fatalf("%+v after %v", o, time.Since(start))
			}
			if tr.Cancel() != CancelAlreadyFinished {
				t.Fatal("second cancel")
			}
			if c.state == StateReceiving {
				if p, err := r.c.Partials(context.Background()); err != nil || len(p) != 1 || p[0].Length == 0 || p[0].Held != 0 {
					t.Fatalf("partial not kept: %+v %v", p, err)
				}
			}
		})
	}
}

func waitState(t *testing.T, tr *Transfer, want PublicState) {
	t.Helper()
	w := tr.WatchStatus()
	defer w.Close()
	deadline := time.After(10 * time.Second)
	for {
		s := w.Status()
		if s.State == want && (want != StateReceiving || s.Progress.NewBytes > 0) {
			return
		}
		select {
		case <-w.Changed():
		case <-deadline:
			t.Fatalf("state %v, want %v", s.State, want)
		}
	}
}

// OT-18: CancelAndDiscard deletes the partial; after completion it is too
// late and nothing is deleted.
func TestCancelAndDiscard(t *testing.T) {
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Faults: []sim.Fault{{Kind: sim.FaultStallAt, Offset: 100_000}}},
		func(c *Config) { c.Timeouts.Stall = time.Minute })
	tr := r.request(1)
	waitState(t, tr, StateReceiving)
	if tr.CancelAndDiscard() != CancelAccepted {
		t.Fatal("not accepted")
	}
	o := wait(t, tr, 5*time.Second)
	if o.Kind != TerminalCancelled || o.Partial != PartialDiscarded || len(r.listing()) != 0 {
		t.Fatalf("%+v, left %v", o, r.listing())
	}

	content := sim.Seeded(1, 300_000)
	r2 := newRig(t, sim.BotConfig{Profile: sim.IrofferLike})
	done := r2.request(1)
	r2.mustComplete(done, content)
	if d := done.CancelAndDiscard(); d != CancelAlreadyFinished || len(r2.listing()) != 1 {
		t.Fatalf("%v %v", d, r2.listing())
	}
}

// LT-8: EventDown during negotiation fails the attempt with LinkLost and the
// retry succeeds; EventDown during Data lets the transfer finish. LT-7: no
// XDCC SEND crosses a reconnect.
func TestLinkDown(t *testing.T) { forEachHost(t, testLinkDown) }

func testLinkDown(t *testing.T, host hostKind) {
	content := sim.Seeded(1, 300_000)
	r := newRigOn(t, host, sim.BotConfig{Profile: sim.IrofferLike})
	bot, _ := proto.ParseBotNick([]byte("Nobody"))
	stuck, _ := r.c.Request(context.Background(), NewPackRequest(bot, proto.PackRef{Kind: proto.PackNumber, Value: 1}))
	waitState(t, stuck, StateAwaitingOffer)
	retried := retryCause(stuck)
	r.h.reconnect()
	if cause := <-retried; cause != KindLinkLost {
		t.Fatalf("retry cause %v", cause)
	}
	stuck.Cancel()

	slow := sim.Seeded(30, 3_000_000)
	r2 := newRigOn(t, host, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "s.bin", Content: slow}},
		Faults: []sim.Fault{{Kind: sim.FaultSlow, N: 64 << 10, Delay: 2 * time.Millisecond}}})
	tr := r2.request(1)
	waitState(t, tr, StateReceiving)
	r2.h.reconnect()
	o := r2.mustComplete(tr, slow)
	if o.Completed.Attempts != 1 {
		t.Fatalf("data phase restarted: %d attempts", o.Completed.Attempts)
	}
	sends := 0
	for _, l := range r2.h.lines() {
		if strings.Contains(strings.ToUpper(l), "XDCC SEND") {
			sends++
		}
	}
	if sends != 1 {
		t.Fatalf("%d XDCC SEND lines", sends)
	}
	_ = content
}

// retryCause subscribes at once and reports the first retry's cause.
func retryCause(tr *Transfer) <-chan ErrorKind {
	out := make(chan ErrorKind, 1)
	ready := make(chan struct{})
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		first := true
		for it := range tr.Events(ctx) {
			if first {
				first = false
				close(ready)
			}
			if it.Kind == ItemEvent && it.Event.Kind == EventRetrying {
				out <- it.Event.Cause
				return
			}
		}
		out <- KindInternal
	}()
	<-ready
	return out
}

// LT-9: the host closes its inbound side: new requests fail with
// LinkClosed, an active transfer finishes.
func TestHostClosesLink(t *testing.T) { forEachHost(t, testHostClosesLink) }

func testHostClosesLink(t *testing.T, host hostKind) {
	slow := sim.Seeded(31, 2_000_000)
	r := newRigOn(t, host, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "s.bin", Content: slow}},
		Faults: []sim.Fault{{Kind: sim.FaultSlow, N: 64 << 10, Delay: 2 * time.Millisecond}}})
	tr := r.request(1)
	waitState(t, tr, StateReceiving)
	r.h.closeInbound()
	o := wait(t, r.request(2), 10*time.Second)
	if o.Kind != TerminalFailed || o.Failure.Kind != KindLinkClosed {
		t.Fatalf("%v %v", o.Kind, o.Err())
	}
	r.mustComplete(tr, slow)
}

// Shutdown cancels running transfers, keeps partials, and reports.
func TestShutdown(t *testing.T) {
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Faults: []sim.Fault{{Kind: sim.FaultStallAt, Offset: 100_000}}},
		func(c *Config) { c.Timeouts.Stall = time.Minute })
	tr := r.request(1)
	waitState(t, tr, StateReceiving)
	start := time.Now()
	rep, err := r.c.Shutdown(context.Background(), ShutdownGraceful)
	if err != nil || rep.Finished != 1 || len(rep.Unresolved) != 0 || time.Since(start) > 3*time.Second {
		t.Fatalf("%+v %v after %v", rep, err, time.Since(start))
	}
	if o, _ := tr.Outcome(); o.Kind != TerminalCancelled {
		t.Fatal(o.Kind)
	}
	if _, err := r.c.Shutdown(context.Background(), ShutdownGraceful); !errors.Is(err, ErrClientClosed) {
		t.Fatal(err)
	}
	if _, err := r.c.Request(context.Background(), tr.req); !errors.Is(err, ErrClientClosed) {
		t.Fatal(err)
	}
}

// No goroutine, socket or file leak after many runs (M6 acceptance).
func TestNoLeaks(t *testing.T) {
	runs := 1000
	if testing.Short() {
		runs = 100
	}
	before := runtime.NumGoroutine()
	func() {
		content := sim.Seeded(40, 20_000)
		r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "l.bin", Content: content}}})
		for range runs {
			tr := r.request(1)
			r.mustComplete(tr, content)
			os.Remove(filepath.Join(r.dir, "l.bin"))
		}
		r.c.Shutdown(context.Background(), ShutdownGraceful)
		r.p.close()
		r.bot.Stop()
		r.srv.Close()
	}()
	deadline := time.Now().Add(10 * time.Second)
	for runtime.NumGoroutine() > before+2 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > before+2 {
		buf := make([]byte, 1<<20)
		t.Fatalf("%d goroutines before, %d after\n%s", before, n, buf[:runtime.Stack(buf, true)])
	}
}
