// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"github.com/KRDucky/xdcc-core/internal/sim"
	"github.com/KRDucky/xdcc-core/internal/store"
	"github.com/KRDucky/xdcc-core/link"
)

func withFailpoints(fps ...store.Failpoint) rigOpt {
	return func(c *Config) {
		c.failpoints = fps
		c.reconcileFirst = 20 * time.Millisecond
		c.NoRetry = true
	}
}

// collect records every item of one subscription until the stream ends.
func collect(tr *Transfer) <-chan []EventItem {
	out := make(chan []EventItem, 1)
	ready := make(chan struct{})
	go func() {
		var got []EventItem
		first := true
		for it := range tr.Events(context.Background()) {
			if first {
				first = false
				close(ready)
			}
			got = append(got, it)
		}
		out <- got
	}()
	<-ready
	return out
}

func count(items []EventItem, k EventKind) int {
	n := 0
	for _, it := range items {
		if it.Kind == ItemEvent && it.Event.Kind == k {
			n++
		}
	}
	return n
}

// OT-22: F2 acts and returns an error, and lookups fail: no outcome, the
// transfer is unresolved with the reconciler; when lookups work again it is
// Completed exactly once.
func TestPublicationUnknownThenCompleted(t *testing.T) {
	content := sim.Seeded(1, 300_000)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike}, withFailpoints(
		store.Failpoint{Step: store.StepF2Rename, Mode: store.FailAfter, Err: syscall.EIO},
		store.Failpoint{Step: store.StepLookupFinal, Mode: store.FailBefore, Err: syscall.EIO, Times: 3},
	))
	tr := r.request(1)
	items := collect(tr)
	waitState(t, tr, StatePublicationUnknown)
	if _, ok := tr.Outcome(); ok {
		t.Fatal("an outcome was committed while publication was unknown")
	}
	// The state can show before the unresolved record does, and the worker
	// owns the publication briefly before handing it to the reconciler.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(2 * time.Millisecond) {
		u, ok := tr.Unresolved()
		if ok && u.Owner == OwnerReconciler {
			break
		}
		if _, done := tr.Outcome(); done || time.Now().After(deadline) {
			t.Fatalf("never owned by the reconciler: %+v %v, outcome %v", u, ok, done)
		}
	}
	if tr.CancelAndDiscard() != CancelTooLate {
		t.Fatal("cancel while unknown must be TooLate")
	}
	o := r.mustComplete(tr, content)
	if o.Completed.Publication != PublicationNameUnconfirmed || !o.Completed.CleanupPending {
		t.Fatalf("%+v", o.Completed)
	}
	got := <-items
	if count(got, EventFinished) != 1 || count(got, EventPublicationUnresolved) == 0 {
		t.Fatalf("events %+v", got)
	}
	if _, ok := tr.Unresolved(); ok {
		t.Fatal("still unresolved after the outcome")
	}
}

// OT-23: F2 has no effect and returns an error, and lookups fail: then
// Failed exactly once, nothing published.
func TestPublicationUnknownThenAbsent(t *testing.T) {
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike}, withFailpoints(
		store.Failpoint{Step: store.StepF2Rename, Mode: store.FailBefore, Err: syscall.EIO},
		store.Failpoint{Step: store.StepLookupFinal, Mode: store.FailBefore, Err: syscall.EIO, Times: 2},
	))
	tr := r.request(1)
	o := wait(t, tr, 30*time.Second)
	if o.Kind != TerminalFailed || o.Failure.Kind != KindStorage || !o.Failure.IntentPersisted {
		t.Fatalf("%v %+v", o.Kind, o.Failure)
	}
	if _, err := os.Stat(filepath.Join(r.dir, "file.bin")); !os.IsNotExist(err) {
		t.Fatal("published although F2 had no effect")
	}
}

// OT-28, OT-27, OT-26: lookups never work. The record goes dormant after 8
// attempts and keeps the lock; a re-arm gives one more attempt; a new
// request is held; Shutdown lists it for the next startup, which settles it.
func TestPublicationNeverResolvable(t *testing.T) {
	content := sim.Seeded(1, 300_000)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike}, withFailpoints(
		store.Failpoint{Step: store.StepLookupFinal, Mode: store.FailBefore, Err: syscall.EIO, Skip: 0},
	))
	tr := r.request(1)
	waitUntil(t, 20*time.Second, func() bool {
		u, ok := tr.Unresolved()
		return ok && u.Attempts >= reconcileBudget
	}, func() string {
		u, _ := tr.Unresolved()
		return fmt.Sprintf("not dormant: %+v", u)
	})
	// Idle, with its one record dormant, the reconciler has nothing left
	// to run until a re-arm: no further attempt can follow the check.
	waitUntil(t, 10*time.Second, r.c.recon.idle, r.c.recon.describe)
	if u, _ := tr.Unresolved(); u.Attempts != reconcileBudget {
		t.Fatalf("attempts after dormancy: %d", u.Attempts)
	}
	r.c.ReconcileUnresolved()
	r.c.ReconcileUnresolved() // idempotent until it runs
	waitUntil(t, 10*time.Second, func() bool {
		u, _ := tr.Unresolved()
		return u.Attempts > reconcileBudget && r.c.recon.idle()
	}, r.c.recon.describe)
	if u, _ := tr.Unresolved(); u.Attempts != reconcileBudget+1 {
		t.Fatalf("attempts after re-arm: %d", u.Attempts)
	}
	before := r.listing()
	again := wait(t, r.request(1), 10*time.Second)
	if again.Kind != TerminalFailed || again.Failure.Kind != KindHeld {
		t.Fatalf("new request: %v %v", again.Kind, again.Err())
	}
	if after := r.listing(); len(after) != len(before) {
		t.Fatalf("files changed: %v -> %v", before, after)
	}

	rep, err := r.c.Shutdown(context.Background(), ShutdownGraceful)
	if err != nil || len(rep.Unresolved) != 1 || rep.Unresolved[0].Owner != OwnerNextStartup {
		t.Fatalf("%+v %v", rep, err)
	}
	if _, ok := tr.Outcome(); ok {
		t.Fatal("shutdown committed an unknown publication")
	}
	// The next startup settles it from the disk.
	irc, _ := link.New(link.Config{})
	cfg := r.cfg
	cfg.Link, cfg.failpoints = irc, nil
	c2, err := NewClient(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Shutdown(context.Background(), ShutdownGraceful)
	data, err := os.ReadFile(filepath.Join(r.dir, "file.bin"))
	if err != nil || len(data) != int(content.Size()) {
		t.Fatalf("startup recovery did not settle it: %v", err)
	}
	if l := r.listing(); len(l) != 1 {
		t.Fatalf("left behind: %v", l)
	}
}

// OT-11: a panic in the transfer task resolves Wait with Failed(Internal).
func TestTaskPanic(t *testing.T) {
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike}, func(c *Config) {
		c.taskHook = func(k machine.ActionKind) {
			if k == machine.ActConnect {
				panic("injected")
			}
		}
	})
	o := wait(t, r.request(1), 10*time.Second)
	if o.Kind != TerminalFailed || o.Failure.Kind != KindInternal {
		t.Fatalf("%v %v", o.Kind, o.Err())
	}
	// The slot and the bot's gate were released: another request runs.
	r.cfg.taskHook = nil
}

// idle reports that the reconciler can run nothing until it is re-armed or
// handed a record: no record is due or being probed, and no recovery job
// is queued or running. Each record is then dormant.
func (r *reconciler) idle() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.queue) > 0 || r.busy != "" {
		return false
	}
	for _, rc := range r.recs {
		if !rc.dormant || rc.probing {
			return false
		}
	}
	return true
}

func (r *reconciler) describe() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := fmt.Sprintf("reconciler not idle: %d queued, busy %q", len(r.queue), r.busy)
	for _, rc := range r.recs {
		s += fmt.Sprintf("; record dormant %v probing %v", rc.dormant, rc.probing) // attempts: not under mu
	}
	return s
}
