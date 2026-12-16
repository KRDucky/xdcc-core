// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"github.com/KRDucky/xdcc-core/internal/sim"
	"github.com/KRDucky/xdcc-core/internal/store"
	"github.com/KRDucky/xdcc-core/link"
	"github.com/KRDucky/xdcc-core/proto"
)

// Shutdown's deadline bounds the wait for every transfer, not only the
// first: with two transfers stuck in F2, Shutdown still returns.
func TestShutdownDeadlineBoundsEveryTransfer(t *testing.T) {
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike}, func(c *Config) {
		c.failpoints = []store.Failpoint{{Step: store.StepF2Rename, Mode: store.FailBlock, Release: release}}
		c.ShutdownDeadline = 200 * time.Millisecond
	})
	t.Cleanup(unblock) // runs before the rig's cleanup
	bot2, err := sim.NewBot(r.srv, sim.BotConfig{Nick: "Bot2", Profile: sim.IrofferLike, Channels: []string{"#chan"},
		ConnectWait: 5 * time.Second, IdleTimeout: 5 * time.Second,
		Packs: []sim.Pack{{Number: 1, Name: "other.bin", Content: sim.Seeded(2, 300_000)}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bot2.Stop)
	nick, err := proto.ParseBotNick([]byte("Bot2"))
	if err != nil {
		t.Fatal(err)
	}
	a := r.request(1)
	b, err := r.c.Request(context.Background(), NewPackRequest(nick, proto.PackRef{Kind: proto.PackNumber, Value: 1}))
	if err != nil {
		t.Fatal(err)
	}
	// Both workers claim the gate and then block in F2.
	for deadline := time.Now().Add(10 * time.Second); a.sh.Gate.Load() != machine.GateClaimed ||
		b.sh.Gate.Load() != machine.GateClaimed; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("not both in F2: %v %v", a.Status().State, b.Status().State)
		}
	}

	done := make(chan ShutdownReport, 1)
	go func() {
		rep, _ := r.c.Shutdown(context.Background(), ShutdownGraceful)
		done <- rep
	}()
	select {
	case rep := <-done:
		if len(rep.Unresolved) != 2 {
			t.Fatalf("%+v", rep)
		}
	case <-time.After(10 * time.Second):
		unblock()
		<-done
		t.Fatal("Shutdown waited past its deadline for the second stuck transfer")
	}
}

// A NewClient that fails after claiming the link leaves it free, so the
// host can retry with the same link.
func TestNewClientFailureReleasesLink(t *testing.T) {
	irc, _ := link.New(link.LinkConfig{})
	bad := Config{Link: irc, DownloadDir: filepath.Join(testDir(t), "missing")}
	if _, err := NewClient(context.Background(), bad); err == nil {
		t.Fatal("NewClient opened a missing directory")
	}
	c, err := NewClient(context.Background(), Config{Link: irc, DownloadDir: testDir(t)})
	if err != nil {
		t.Fatalf("retry with the same link: %v", err)
	}
	c.Shutdown(context.Background(), ShutdownGraceful)
	// A link still belongs to one client at a time.
	if _, err := NewClient(context.Background(), Config{Link: irc, DownloadDir: testDir(t)}); err == nil {
		t.Fatal("a consumed link served a second client")
	}
}

// AllowUnknownSize promises to accept legacy offers without a size, ending
// as EndedUnverified (§7.4), which is not implemented. NewClient refuses
// the option rather than silently refusing every such offer.
func TestAllowUnknownSizeRefused(t *testing.T) {
	irc, _ := link.New(link.LinkConfig{})
	cfg := Config{Link: irc, DownloadDir: testDir(t), Security: SecurityPolicy{AllowUnknownSize: true}}
	if c, err := NewClient(context.Background(), cfg); err == nil {
		c.Shutdown(context.Background(), ShutdownGraceful)
		t.Fatal("NewClient accepted AllowUnknownSize, which no offer path honours")
	}
	cfg.Security.AllowUnknownSize = false
	c, err := NewClient(context.Background(), cfg) // the link was not claimed
	if err != nil {
		t.Fatal(err)
	}
	c.Shutdown(context.Background(), ShutdownGraceful)
}

// Per-bot gates are dropped once no transfer holds or waits for them, so
// the map does not grow with every bot nick ever requested.
func TestBotGatesDoNotAccumulate(t *testing.T) {
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike})
	r.mustComplete(r.request(1), sim.Seeded(1, 300_000))
	for i := range 10 {
		nick, _ := proto.ParseBotNick(fmt.Appendf(nil, "Nobody%d", i))
		tr, err := r.c.Request(context.Background(), NewPackRequest(nick, proto.PackRef{Kind: proto.PackNumber, Value: 1}))
		if err != nil {
			t.Fatal(err)
		}
		tr.Cancel()
		if o := wait(t, tr, 5*time.Second); o.Kind != TerminalCancelled {
			t.Fatalf("%v %v", o.Kind, o.Err())
		}
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		r.c.mu.Lock()
		n := len(r.c.bots)
		r.c.mu.Unlock()
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d bot gates kept after every transfer finished", n)
		}
	}
}

// waitSession waits until the session answers a line request with want, so
// a link event delivered before has been processed.
func waitSession(t *testing.T, c *Client, want error) {
	probe, err := proto.NewOutboundLine([]byte("PING :probe"), proto.DefaultLineBudget())
	if err != nil {
		t.Error(err)
		return
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if err := c.sendLine(context.Background(), probe, link.ClassBestEffort, false); errors.Is(err, want) {
			return
		}
	}
	t.Errorf("the session never answered %v", want)
}

// resumeSendRig is a transfer that resumes a partial seeded by an earlier,
// cancelled transfer, so its first attempt sends DCC RESUME whatever the
// machine's speed. hook runs in the task just before that send, and the
// test fails if it never does. (A rig that reset the first attempt instead
// depended on a checkpoint landing before the reset: on a slow runner the
// retry had nothing durable to resume and requested afresh.)
func resumeSendRig(t *testing.T, hook func(*rig, *Transfer)) (*rig, *Transfer) {
	t.Helper()
	var r atomic.Pointer[rig]
	var tr atomic.Pointer[Transfer]
	var fired atomic.Bool
	var once sync.Once
	rr, _ := resumeRigWith(t, sim.Seeded(20, 2_000_000), 700_000, nil, func(c *Config) {
		c.taskHook = func(k machine.ActionKind) {
			if k == machine.ActSendResume {
				once.Do(func() {
					fired.Store(true)
					hook(r.Load(), tr.Load())
				})
			}
		}
	})
	r.Store(rr)
	tr.Store(rr.request(1))
	t.Cleanup(func() {
		if !fired.Load() && !t.Failed() {
			t.Error("the transfer never sent DCC RESUME")
		}
	})
	return rr, tr.Load()
}

// A send failure of DCC RESUME is classified like one of XDCC SEND: a
// closed link ends the transfer without a retry, a link that went down is
// LinkLost, and a cancellation is Cancelled. None of them is a stall.
func TestResumeSendFailures(t *testing.T) {
	t.Run("link closed", func(t *testing.T) {
		t.Parallel()
		_, tr := resumeSendRig(t, func(r *rig, _ *Transfer) {
			r.p.host.Inbound.Close()
			waitSession(t, r.c, errLinkClosed)
		})
		items := collect(tr)
		o := wait(t, tr, 30*time.Second)
		if o.Kind != TerminalFailed || o.Failure.Kind != KindLinkClosed {
			t.Fatalf("%v %v", o.Kind, o.Err())
		}
		for _, it := range <-items {
			if it.Kind == ItemEvent && it.Event.Kind == EventRetrying && it.Event.Attempt > 1 {
				t.Fatalf("retried on a closed link, cause %v", it.Event.Cause)
			}
		}
	})
	t.Run("link down", func(t *testing.T) {
		t.Parallel()
		_, tr := resumeSendRig(t, func(r *rig, _ *Transfer) {
			r.p.mu.Lock()
			epoch := r.p.epoch
			r.p.mu.Unlock()
			r.p.host.Inbound.Deliver(context.Background(), link.LinkEvent{Kind: link.LinkDown, Epoch: epoch})
			waitSession(t, r.c, errLinkDown)
		})
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for it := range tr.Events(ctx) {
			if it.Kind == ItemEvent && it.Event.Kind == EventRetrying && it.Event.Attempt == 2 {
				if it.Event.Cause != KindLinkLost {
					t.Fatalf("retry cause %v, want %v", it.Event.Cause, KindLinkLost)
				}
				return
			}
		}
		t.Fatalf("no retry after the link went down: %+v", tr.Status())
	})
	for i := range 3 {
		t.Run(fmt.Sprintf("cancelled %d", i), func(t *testing.T) {
			t.Parallel()
			_, tr := resumeSendRig(t, func(_ *rig, tr *Transfer) {
				if tr.Cancel() != CancelAccepted {
					t.Error("cancel not accepted")
				}
			})
			if o := wait(t, tr, 30*time.Second); o.Kind != TerminalCancelled {
				t.Fatalf("%v %v", o.Kind, o.Err())
			}
		})
	}
}

// A reconciler probe outlives the shutdown deadline while a second record
// waits behind it. Shutdown closes the waiting record for the next startup;
// when the stuck probe returns, the reconciler settles its own record and
// stops, and never probes the record shutdown closed (§6 "Shutdown", step 6).
func TestShutdownDuringReconcilerProbe(t *testing.T) {
	release, entered := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{
		{Number: 1, Name: "file.bin", Content: sim.Seeded(1, 300_000)},
		{Number: 2, Name: "two.bin", Content: sim.Seeded(2, 300_000)}}}, withFailpoints(
		store.Failpoint{Step: store.StepF2Rename, Mode: store.FailBefore, Err: syscall.EIO},
		// The first worker's own probe fails, the reconciler's first probe
		// blocks, and the second worker's own probe fails.
		store.Failpoint{Step: store.StepLookupFinal, Mode: store.FailBefore, Err: syscall.EIO, Times: 1},
		store.Failpoint{Step: store.StepLookupFinal, Mode: store.FailBlock, Release: release, Entered: entered, Times: 1},
		store.Failpoint{Step: store.StepLookupFinal, Mode: store.FailBefore, Err: syscall.EIO, Times: 1},
	))
	t.Cleanup(unblock)
	a := r.request(1)
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the reconciler's probe was not reached")
	}
	if u, ok := a.Unresolved(); !ok || u.Owner != OwnerReconciler {
		t.Fatalf("blocked outside the reconciler: %+v %v", u, ok)
	}
	b := r.request(2)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		if u, ok := b.Unresolved(); ok && u.Owner == OwnerReconciler {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("second transfer not handed over: %v", b.Status().State)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	rep, err := r.c.Shutdown(ctx, ShutdownGraceful)
	if err != nil || len(rep.Unresolved) != 2 {
		t.Fatalf("%+v %v", rep, err)
	}
	unblock()
	// F2 had no effect, so the stuck probe settles its record as Failed.
	if o := wait(t, a, 10*time.Second); o.Kind != TerminalFailed || o.Failure.Kind != KindStorage {
		t.Fatalf("%v %v", o.Kind, o.Err())
	}
	select {
	case <-r.c.recon.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the reconciler kept running after shutdown")
	}
	if o, ok := b.Outcome(); ok {
		t.Fatalf("the reconciler probed a record after shutdown closed it: %v", o.Kind)
	}
	if u, ok := b.Unresolved(); !ok || u.Owner != OwnerNextStartup {
		t.Fatalf("%+v %v", u, ok)
	}
}

// Request's ctx bounds only the call: an ended ctx starts nothing.
func TestRequestWithEndedContext(t *testing.T) {
	irc, _ := link.New(link.LinkConfig{})
	c, err := NewClient(context.Background(), Config{Link: irc, DownloadDir: testDir(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Shutdown(context.Background(), ShutdownGraceful)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	nick, _ := proto.ParseBotNick([]byte("Bot"))
	if tr, err := c.Request(ctx, NewPackRequest(nick, proto.PackRef{Kind: proto.PackNumber, Value: 1})); !errors.Is(err, context.Canceled) || tr != nil {
		t.Fatalf("%v %v", tr, err)
	}
	if _, ok := c.Transfer(1); ok {
		t.Fatal("a transfer was started")
	}
}
