// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"github.com/KRDucky/xdcc-core/internal/sim"
	"github.com/KRDucky/xdcc-core/internal/store"
	"github.com/KRDucky/xdcc-core/proto"
)

// checkTruthful fails unless the outcome matches the disk: Completed with the
// file published, anything else with nothing at the final name (A24, A26).
func checkTruthful(t *testing.T, r *rig, o TerminalState, content sim.Content) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(r.dir, "file.bin"))
	switch {
	case o.Kind == TerminalCompleted && err != nil:
		t.Fatalf("Completed without a file: %v", err)
	case o.Kind == TerminalCompleted && (sha256.Sum256(data) != content.SHA256() || uint64(len(data)) != content.Size()):
		t.Fatal("Completed with the wrong content")
	case o.Kind != TerminalCompleted && err == nil:
		t.Fatalf("%v with a published file", o.Kind)
	}
}

// OT-15 and OT-19: an error before or after acting, or a worker panic, at each
// finalisation step: the outcome matches the file on disk. With lookups
// working, nothing stays unresolved.
func TestFinalisationFailpoints(t *testing.T) {
	content := sim.Seeded(1, 300_000)
	steps := []store.Step{store.StepRead, store.StepF0, store.StepF2Rename, store.StepF3,
		store.StepF4Unlink, store.StepF4Sync, store.StepF5Unlink, store.StepF5Sync}
	modes := []struct {
		name string
		mode store.FailMode
	}{{"before", store.FailBefore}, {"after", store.FailAfter}, {"panic", store.FailPanic}}
	for _, st := range steps {
		for _, m := range modes {
			t.Run(fmt.Sprintf("%v %s", st, m.name), func(t *testing.T) {
				t.Parallel()
				fp := store.Failpoint{Step: st, Mode: m.mode, Err: syscall.EIO, Times: 1}
				r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike}, withFailpoints(fp))
				tr := r.request(1)
				o := wait(t, tr, 20*time.Second)
				checkTruthful(t, r, o, content)
				if m.mode == store.FailPanic && st >= store.StepF0 && o.Kind == TerminalFailed && o.Failure.Kind != KindInternal {
					t.Fatalf("panic gave %v", o.Failure.Kind)
				}
				if _, ok := tr.Unresolved(); ok {
					t.Fatal("still unresolved after the outcome")
				}
			})
		}
	}
}

// OT-16: F2 blocked, shutdown deadline passes: no outcome, listed as
// unresolved. On release, the worker commits exactly once.
func TestShutdownWithF2Blocked(t *testing.T) {
	content := sim.Seeded(1, 300_000)
	release, entered := make(chan struct{}), make(chan struct{})
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike}, withFailpoints(
		store.Failpoint{Step: store.StepF2Rename, Mode: store.FailBlock, Release: release, Entered: entered}))
	tr := r.request(1)
	items := collect(tr)
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("F2 not reached")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	rep, err := r.c.Shutdown(ctx, ShutdownGraceful)
	if err != nil || len(rep.Unresolved) != 1 || rep.Unresolved[0].ID != tr.ID() {
		t.Fatalf("%+v %v", rep, err)
	}
	if _, ok := tr.Outcome(); ok {
		t.Fatal("outcome committed while F2 was blocked")
	}
	// OT-26: shutdown ends the stream of the unresolved transfer, with no
	// Finished.
	select {
	case got := <-items:
		if n := count(got, EventFinished); n != 0 {
			t.Fatalf("%d Finished events on a stream ended by shutdown", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not end the event stream")
	}
	close(release)
	o := wait(t, tr, 10*time.Second)
	checkTruthful(t, r, o, content)
	if o.Kind != TerminalCompleted {
		t.Fatalf("%v %v", o.Kind, o.Err())
	}
	// A later subscriber sees the one outcome.
	if n := count(<-collect(tr), EventFinished); n != 1 {
		t.Fatalf("%d Finished events", n)
	}
}

// A transfer task stuck in storage when the shutdown deadline passes ends
// its attempt on the deadline. Its gate was closed by Shutdown, so its
// outcome is Cancelled (§6 step 5), never an unresolved entry with nothing
// committed. The hook lets the task end before the supervisor looks, the
// order in which the supervisor used to skip the commit.
func TestShutdownDeadlineCommitsClosedGate(t *testing.T) {
	for i := range runs(20, 10) {
		release, entered := make(chan struct{}), make(chan struct{})
		var tr *Transfer
		r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike}, withFailpoints(
			store.Failpoint{Step: store.StepCreate, Mode: store.FailBlock, Release: release, Entered: entered, Times: 1}),
			func(c *Config) {
				c.afterHard = func() {
					close(release)
					select {
					case <-tr.taskDone:
					case <-time.After(10 * time.Second):
						t.Error("the task did not end after the deadline")
					}
				}
			})
		tr = r.request(1)
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatal("Begin not reached")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		rep, err := r.c.Shutdown(ctx, ShutdownGraceful)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range rep.Unresolved {
			if u.ID == tr.ID() {
				t.Fatalf("run %d: a closed gate reported unresolved: %+v", i, u)
			}
		}
		if o, ok := tr.Outcome(); !ok || o.Kind != TerminalCancelled {
			t.Fatalf("run %d: outcome %v %v, want Cancelled", i, ok, o.Kind)
		}
	}
}

// OT-17: Cancel racing the gate claim, 10,000 times at the plan's counts.
// Accepted always gives Cancelled with nothing published; TooLate never does.
func TestCancelRacesGateClaim(t *testing.T) {
	runs := runs(10000, 20)
	content := sim.Seeded(1, 300_000)
	var mu sync.Mutex
	var hook func()
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike}, func(c *Config) {
		c.taskHook = func(k machine.ActionKind) {
			if k == machine.ActFinalize || k == machine.ActVerify {
				mu.Lock()
				h := hook
				mu.Unlock()
				if h != nil {
					go h()
				}
			}
		}
	})
	accepted := 0
	for i := range runs {
		os.Remove(filepath.Join(r.dir, "file.bin"))
		tr := r.request(1)
		got := make(chan CancelDisposition, 2)
		var once sync.Once
		mu.Lock()
		hook = func() {
			once.Do(func() {
				if i%3 == 1 {
					time.Sleep(time.Duration(i%7) * 100 * time.Microsecond)
				}
				got <- tr.Cancel()
			})
		}
		mu.Unlock()
		o := wait(t, tr, 10*time.Second)
		var d CancelDisposition
		select {
		case d = <-got:
		case <-time.After(5 * time.Second):
			t.Fatal("no cancel ran")
		}
		checkTruthful(t, r, o, content)
		switch d {
		case CancelAccepted:
			accepted++
			if o.Kind != TerminalCancelled {
				t.Fatalf("run %d: Accepted gave %v", i, o.Kind)
			}
		case CancelTooLate, CancelAlreadyFinished:
			if o.Kind != TerminalCompleted {
				t.Fatalf("run %d: %v gave %v", i, d, o.Kind)
			}
		}
	}
	t.Logf("%d of %d cancels accepted", accepted, runs)
}

// OT-20: a cancelled task whose last checkpoint is still running: a second
// request for the same file gets Held(Busy) until it finishes.
func TestCheckpointInFlightHoldsName(t *testing.T) {
	release, entered := make(chan struct{}), make(chan struct{})
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Faults: []sim.Fault{{Kind: sim.FaultStallAt, Offset: 100_000}}},
		withFailpoints(store.Failpoint{Step: store.StepCP2, Mode: store.FailBlock, Release: release, Entered: entered}),
		func(c *Config) { c.Timeouts.Stall = time.Minute })
	tr := r.request(1)
	waitState(t, tr, StateReceiving)
	start := time.Now()
	tr.Cancel()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("checkpoint not reached")
	}
	other := r.second("me2")
	bot, _ := proto.ParseBotNick([]byte("Bot"))
	tr2, err := other.Request(context.Background(), NewPackRequest(bot, proto.PackRef{Kind: proto.PackNumber, Value: 1}))
	if err != nil {
		t.Fatal(err)
	}
	second := wait(t, tr2, 10*time.Second)
	if second.Kind != TerminalFailed || second.Failure.Kind != KindHeld {
		t.Fatalf("second request: %v %v", second.Kind, second.Err())
	}
	if o, ok := tr.Outcome(); ok && time.Since(start) > 2*time.Second {
		t.Fatalf("cancel took %v", time.Since(start))
	} else if ok && o.Kind != TerminalCancelled {
		t.Fatal(o.Kind)
	}
	close(release)
	if o := wait(t, tr, 10*time.Second); o.Kind != TerminalCancelled || o.Partial != PartialKept {
		t.Fatalf("%+v", o)
	}
}

// OT-25: a worker panic at each ledger stage with lookups failing: Claimed
// and IntentDurable commit Failed(Internal), Published commits Completed, all
// from the ledger with no probe; PublishInFlight stays unresolved until a
// probe can run.
func TestWorkerPanicAtLedgerStages(t *testing.T) {
	content := sim.Seeded(1, 300_000)
	cases := []struct {
		name string
		step store.Step
		want TerminalKind
	}{
		{"claimed", store.StepF0, TerminalFailed},
		{"publish in flight", store.StepF2Rename, TerminalFailed},
		{"published", store.StepF3, TerminalCompleted},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike}, withFailpoints(
				store.Failpoint{Step: c.step, Mode: store.FailPanic, Times: 1},
				store.Failpoint{Step: store.StepLookupFinal, Mode: store.FailBefore, Err: syscall.EIO, Times: 3},
			))
			tr := r.request(1)
			if c.step == store.StepF2Rename {
				waitState(t, tr, StatePublicationUnknown)
				// The reconciler's first probe may already have replaced the
				// cause with the failed lookup.
				if u, ok := tr.Unresolved(); !ok || (u.Cause != CauseWorkerPanicked && u.Cause != CauseLookupFailed) {
					t.Fatalf("%+v", u)
				}
			}
			o := wait(t, tr, 20*time.Second)
			checkTruthful(t, r, o, content)
			if o.Kind != c.want || (o.Kind == TerminalFailed && o.Failure.Kind != KindInternal) {
				t.Fatalf("%v %v", o.Kind, o.Err())
			}
		})
	}
}

// OT-10: shutdown with stalled subscribers finishes within its deadline and
// every Wait resolves.
func TestShutdownWithStalledSubscribers(t *testing.T) {
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Faults: []sim.Fault{{Kind: sim.FaultStallAt, Offset: 100_000}}},
		func(c *Config) { c.Timeouts.Stall = time.Minute })
	tr := r.request(1)
	block := make(chan struct{})
	defer close(block)
	for range 3 {
		go func() {
			for range tr.Events(context.Background()) {
				<-block
			}
		}()
	}
	waitState(t, tr, StateReceiving)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	if _, err := r.c.Shutdown(ctx, ShutdownGraceful); err != nil || time.Since(start) > 2*time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
	wait(t, tr, time.Second)
}

// LT-10: with the host not draining outbound, cancel still finishes.
func TestCancelWithOutboundFull(t *testing.T) { forEachHost(t, testCancelWithOutboundFull) }

func testCancelWithOutboundFull(t *testing.T, host hostKind) {
	const n = 80
	// Every transfer holds a slot, so each sends its request line at once.
	r := newRigOn(t, host, sim.BotConfig{Profile: sim.IrofferLike}, func(c *Config) { c.MaxConcurrentTransfers = n })
	// Registered and draining first: otherwise the lines wait in the
	// session for the link to come up, and never reach the outbound
	// channel this test is about.
	echo, _ := proto.ParseBotNick([]byte("Echo"))
	ready, err := proto.Privmsg(echo, []byte("ready"), proto.DefaultLineBudget())
	if err != nil {
		t.Fatal(err)
	}
	if err := r.c.sendLine(context.Background(), ready, 0, true); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 10*time.Second, func() bool { return slices.Contains(r.h.lines(), "PRIVMSG Echo :ready") },
		func() string { return "the host never wrote the first line" })
	r.h.pause()
	defer r.h.resume()
	var trs []*Transfer
	for i := range n {
		bot, _ := proto.ParseBotNick([]byte(fmt.Sprintf("Nobody%d", i)))
		tr, err := r.c.Request(context.Background(), NewPackRequest(bot, proto.PackRef{Kind: proto.PackNumber, Value: 1}))
		if err != nil {
			t.Fatal(err)
		}
		trs = append(trs, tr)
	}
	// The case under test: the link's outbound channel is full, so the
	// session holds the rest of the request lines.
	out := r.c.sess.l.Outbound()
	waitUntil(t, 10*time.Second, func() bool { return len(out) == cap(out) },
		func() string { return fmt.Sprintf("outbound holds %d of %d lines", len(out), cap(out)) })
	start := time.Now()
	for _, tr := range trs {
		tr.Cancel()
	}
	for _, tr := range trs {
		if o := wait(t, tr, 2*time.Second); o.Kind != TerminalCancelled {
			t.Fatalf("%v %v", o.Kind, o.Err())
		}
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("cancels took %v", d)
	}
}

// LT-4: a line send abandoned at any point is either sent exactly once and
// reported sent, or never sent.
func TestLineSendCancelled(t *testing.T) { forEachHost(t, testLineSendCancelled) }

func testLineSendCancelled(t *testing.T, host hostKind) {
	r := newRigOn(t, host, sim.BotConfig{Profile: sim.IrofferLike})
	bot, _ := proto.ParseBotNick([]byte("Echo"))
	const n = 2000
	ok := map[string]bool{}
	for i := range n {
		text := fmt.Sprintf("n%d", i)
		line, err := proto.Privmsg(bot, []byte(text), proto.DefaultLineBudget())
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(i%50)*time.Microsecond)
		if r.c.sendLine(ctx, line, 0, false) == nil {
			ok[text] = true
		}
		cancel()
	}
	// A last line, sent without a deadline and held until the link is
	// ready (it may not be yet: early lines then fail), goes out after
	// every line queued before it (one session, one outbound channel, one writer):
	// once the host has written it, every line that will ever be sent has
	// been, and none can follow.
	end, err := proto.Privmsg(bot, []byte("end"), proto.DefaultLineBudget())
	if err != nil {
		t.Fatal(err)
	}
	if err := r.c.sendLine(context.Background(), end, 0, true); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 10*time.Second, func() bool { return slices.Contains(r.h.lines(), "PRIVMSG Echo :end") },
		func() string { return fmt.Sprintf("the closing line was never sent; %d lines were", len(r.h.lines())) })
	seen := map[string]int{}
	for _, l := range r.h.lines() {
		var k int
		if _, err := fmt.Sscanf(l, "PRIVMSG Echo :n%d", &k); err == nil {
			seen[fmt.Sprintf("n%d", k)]++
		}
	}
	for k, c := range seen {
		if c != 1 || !ok[k] {
			t.Fatalf("%s sent %d times, reported ok %v", k, c, ok[k])
		}
	}
	for k := range ok {
		if seen[k] != 1 {
			t.Fatalf("%s reported sent but not seen", k)
		}
	}
	t.Logf("%d of %d sent", len(ok), n)
}

// Shutdown waits, up to its deadline, for a cancelled transfer whose last
// checkpoint is still running, and lists it in StorageBusy if it is.
func TestShutdownReportsStorageBusy(t *testing.T) {
	release, entered := make(chan struct{}), make(chan struct{})
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Faults: []sim.Fault{{Kind: sim.FaultStallAt, Offset: 100_000}}},
		withFailpoints(store.Failpoint{Step: store.StepCP2, Mode: store.FailBlock, Release: release, Entered: entered}),
		func(c *Config) { c.Timeouts.Stall = time.Minute })
	tr := r.request(1)
	waitState(t, tr, StateReceiving)
	tr.Cancel()
	<-entered
	if o := wait(t, tr, 5*time.Second); o.Kind != TerminalCancelled {
		t.Fatal(o.Kind)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	rep, err := r.c.Shutdown(ctx, ShutdownGraceful)
	if err != nil || len(rep.StorageBusy) != 1 || rep.StorageBusy[0] != tr.ID() || time.Since(start) > 2*time.Second {
		t.Fatalf("%+v %v after %v", rep, err, time.Since(start))
	}
	close(release)
	select {
	case <-tr.taskDone:
	case <-time.After(5 * time.Second):
		t.Fatal("task did not end after release")
	}
}
