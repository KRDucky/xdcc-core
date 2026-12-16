// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"slices"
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
	probing  bool // a probe job is running: only the run goroutine touches it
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
	// stopping is set by shutdown once it takes over the records. A
	// record still being probed then stays with the run goroutine.
	stopping bool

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
		case <-r.stop:
			return // no job starts after stop, even when one ran past the deadline
		default:
		}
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
	if r.stopping {
		// Handed over after shutdown took the records: close it as
		// shutdown would.
		r.mu.Unlock()
		r.closeRecord(rc)
		return
	}
	r.recs = append(r.recs, rc)
	r.mu.Unlock()
	if t != nil {
		t.setUnresolved(OwnerReconciler, CauseLookupFailed)
	}
}

// closeRecord releases what an unsettled record holds; the next startup owns
// the transfer.
func (r *reconciler) closeRecord(rc *record) {
	rc.rec.Close()
	if rc.t != nil {
		r.c.releaseSlot(rc.t)
		rc.t.setUnresolved(OwnerNextStartup, CauseLookupFailed)
	}
}

// nextJob returns the next runnable job: a due record first, then a
// recovery job.
//
// It takes none once stop is signalled. run checks stop before calling it,
// but shutdown can close stop, and then take the records, in between; a
// probe begun then would hold its record past Shutdown. shutdown closes stop
// before it sets stopping under mu, so this check sees it from then on.
func (r *reconciler) nextJob() (func(), bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	select {
	case <-r.stop:
		return nil, false
	default:
	}
	now := time.Now()
	for _, rc := range r.recs {
		if !rc.dormant && !rc.due.After(now) {
			rc.probing = true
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
	rc.probing = false
	if r.stopping {
		// Shutdown left this record to us: settle or close it, and stop.
		r.removeLocked(rc)
		if conclusive {
			if rc.t != nil {
				r.c.releaseSlot(rc.t)
			}
			return
		}
		r.closeRecord(rc)
		return
	}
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
	// A new array: callers of RecoveryReport read the old one without
	// the client's lock.
	kept := make([]store.RecoveryEntry, 0, len(rep.Entries)+1)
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
//
// The records are taken only after the loop stopped or the deadline passed,
// so a record the loop accepted meanwhile is not missed. A probe still
// running past the deadline keeps its record: the run goroutine settles or
// closes it when the probe returns, so no record is used by two goroutines.
func (r *reconciler) shutdown(deadline time.Time) {
	r.mu.Lock()
	r.queue, r.inQ = nil, map[string]bool{}
	r.mu.Unlock()
	close(r.stop)
	timer := time.NewTimer(time.Until(deadline))
	select {
	case <-r.done:
	case <-timer.C:
	}
	timer.Stop()
	// Records handed over that the loop did not take.
	for {
		select {
		case rec := <-r.c.handoff:
			r.add(rec, true)
			continue
		default:
		}
		break
	}
	r.mu.Lock()
	r.stopping = true
	var recs []*record
	for _, rc := range r.recs {
		if !rc.probing {
			recs = append(recs, rc)
		}
	}
	r.recs = slices.DeleteFunc(r.recs, func(rc *record) bool { return !rc.probing })
	r.mu.Unlock()
	for _, rc := range recs {
		if time.Now().Before(deadline) {
			if _, ok := rc.rec.Probe(rc.rec.AfterPanic()); ok {
				if rc.t != nil {
					r.c.releaseSlot(rc.t)
				}
				continue
			}
		}
		r.closeRecord(rc)
	}
}
