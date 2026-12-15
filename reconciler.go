// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"sync"
	"time"

	"github.com/KRDucky/xdcc-core/internal/store"
)

// The reconciler (ARCHITECTURE.md §6, "Reconciliation" and "Reconciler
// jobs") runs at most one job at a time. A probe job only inspects and
// commits; a recovery job does only what §7.10 rows 1 to 3 direct. What a
// job may do comes from its type, never from this goroutine.

const (
	reconcileBudget   = 8
	reconcileFirst    = 5 * time.Second
	reconcileMaxDelay = 5 * time.Minute
)

type record struct {
	rec      *store.Record
	t        *Transfer
	attempts uint32
	due      time.Time
	dormant  bool
}

type reconciler struct {
	c     *Client
	mu    sync.Mutex
	recs  []*record
	queue []string        // recovery jobs, by partial name
	inQ   map[string]bool // at most one queued job per partial
	wake  chan struct{}
	stop  chan struct{}
	done  chan struct{}
	busy  string // the recovery job running, if any

	// delays scales the schedule, for tests.
	first, maxDelay time.Duration
}

func newReconciler(c *Client) *reconciler {
	r := &reconciler{c: c, inQ: map[string]bool{}, wake: make(chan struct{}, 1),
		stop: make(chan struct{}), done: make(chan struct{}),
		first: reconcileFirst, maxDelay: reconcileMaxDelay}
	if c.cfg.reconcileFirst > 0 {
		r.first, r.maxDelay = c.cfg.reconcileFirst, c.cfg.reconcileFirst*8
	}
	return r
}

func (r *reconciler) poke() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// rearm gives each dormant record one more attempt and queues one recovery
// job per row 6 or 7 partial. Idempotent until the work runs.
func (r *reconciler) rearm() {
	r.mu.Lock()
	for _, rc := range r.recs {
		if rc.dormant {
			rc.dormant = false
			rc.due = time.Now()
		}
	}
	held := map[string]bool{}
	for _, rc := range r.recs {
		held[rc.rec.Final()] = true // a partial with a record never gets a recovery job
	}
	for _, e := range r.c.RecoveryReport().Entries {
		if (e.Row == store.RowUnknown || e.Row == store.RowCleanupBlocked) && !r.inQ[e.Name] && !held[e.Name] {
			r.inQ[e.Name] = true
			r.queue = append(r.queue, e.Name)
		}
	}
	r.mu.Unlock()
	r.poke()
}

func (r *reconciler) run() {
	defer close(r.done)
	for {
		select {
		case rec := <-r.c.handoff:
			r.add(rec, true)
			continue
		default:
		}
		next, ok := r.nextJob()
		if ok {
			next()
			continue
		}
		wait := r.nextDue()
		timer := time.NewTimer(wait)
		select {
		case rec := <-r.c.handoff:
			timer.Stop()
			r.add(rec, true)
		case <-r.wake:
			timer.Stop()
		case <-timer.C:
		case <-r.stop:
			timer.Stop()
			return
		}
	}
}

func (r *reconciler) add(rec *store.Record, now bool) {
	t := r.c.byShared(rec.Shared())
	rc := &record{rec: rec, t: t, due: time.Now().Add(r.first)}
	if now {
		rc.due = time.Now() // from the worker: probed at once
	}
	r.mu.Lock()
	r.recs = append(r.recs, rc)
	r.mu.Unlock()
	if t != nil {
		t.setUnresolved(OwnerReconciler, CauseLookupFailed)
	}
}

// nextJob returns the next runnable job: a due record first, then a
// recovery job.
func (r *reconciler) nextJob() (func(), bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	for _, rc := range r.recs {
		if !rc.dormant && !rc.due.After(now) {
			return func() { r.probe(rc) }, true
		}
	}
	if len(r.queue) > 0 {
		name := r.queue[0]
		r.queue = r.queue[1:]
		r.busy = name
		return func() { r.recover(name) }, true
	}
	return nil, false
}

func (r *reconciler) nextDue() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	wait := time.Hour
	for _, rc := range r.recs {
		if !rc.dormant {
			wait = min(wait, time.Until(rc.due))
		}
	}
	return max(wait, 0)
}

// probe runs one probe job. A conclusive result commits (inside Probe) and
// releases the record; Indeterminate schedules the next attempt or goes
// dormant, keeping everything the record holds.
func (r *reconciler) probe(rc *record) {
	rc.attempts++
	_, conclusive := rc.rec.Probe(rc.rec.AfterPanic())
	r.mu.Lock()
	defer r.mu.Unlock()
	if conclusive {
		r.removeLocked(rc)
		if rc.t != nil {
			r.c.releaseSlot(rc.t)
		}
		return
	}
	if rc.attempts >= reconcileBudget {
		rc.dormant = true
	} else {
		delay := r.first << (rc.attempts - 1)
		rc.due = time.Now().Add(min(delay, r.maxDelay))
	}
	if rc.t != nil {
		if u := rc.t.unresolved.Load(); u != nil {
			v := *u
			v.Attempts = rc.attempts
			rc.t.unresolved.Store(&v)
		}
	}
}

func (r *reconciler) removeLocked(rc *record) {
	for i, x := range r.recs {
		if x == rc {
			r.recs = append(r.recs[:i], r.recs[i+1:]...)
			return
		}
	}
}

func (r *reconciler) recover(name string) {
	e, ok := r.c.store.RecoverName(name)
	r.mu.Lock()
	delete(r.inQ, name)
	r.busy = ""
	r.mu.Unlock()
	r.c.mu.Lock()
	rep := &r.c.recovery
	replaced := false
	kept := rep.Entries[:0]
	for _, x := range rep.Entries {
		switch {
		case x.Name != name:
			kept = append(kept, x)
		case ok && !replaced:
			kept = append(kept, e)
			replaced = true
		}
		// !ok: settled meanwhile, so its stale entry is dropped
	}
	if ok && !replaced {
		kept = append(kept, e)
	}
	rep.Entries = kept
	r.c.mu.Unlock()
}

// shutdown gives every record one more attempt within the time left, then
// stops the goroutine and closes what is still open: those transfers' owner
// becomes NextStartup (§6, "Shutdown", steps 4 and 6).
func (r *reconciler) shutdown(deadline time.Time) {
	r.mu.Lock()
	r.queue, r.inQ = nil, map[string]bool{}
	recs := append([]*record(nil), r.recs...)
	r.mu.Unlock()
	close(r.stop)
	select {
	case <-r.done:
	case <-time.After(time.Until(deadline)):
	}
	// Records handed over after the loop stopped.
	for {
		select {
		case rec := <-r.c.handoff:
			r.add(rec, true)
			r.mu.Lock()
			recs = append(recs, r.recs[len(r.recs)-1])
			r.mu.Unlock()
			continue
		default:
		}
		break
	}
	for _, rc := range recs {
		if time.Now().Before(deadline) {
			if _, ok := rc.rec.Probe(rc.rec.AfterPanic()); ok {
				if rc.t != nil {
					r.c.releaseSlot(rc.t)
				}
				continue
			}
		}
		rc.rec.Close()
		if rc.t != nil {
			r.c.releaseSlot(rc.t)
			rc.t.setUnresolved(OwnerNextStartup, CauseLookupFailed)
		}
	}
}
