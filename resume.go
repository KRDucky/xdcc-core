// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"time"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"github.com/KRDucky/xdcc-core/internal/store"
)

// ResumePolicy says what a transfer does with a partial that existed before
// it started (ARCHITECTURE.md §8.5). Its zero value is the default,
// ResumeAuto(64 << 10). A partial this transfer created itself is always
// resumed by its later attempts.
type ResumePolicy struct {
	mode    resumeMode
	overlap uint32
	set     bool // overlap was given, so 0 means off rather than default
}

type resumeMode uint8

const (
	resumeAuto resumeMode = iota
	resumeNever
	resumeAsk
)

// ResumeAuto resumes, re-reading and comparing the last overlap bytes
// (§7.6). An overlap of 0 turns the comparison off.
func ResumeAuto(overlap uint32) ResumePolicy {
	return ResumePolicy{mode: resumeAuto, overlap: overlap, set: true}
}

// ResumeNever treats an existing partial as a conflict: the transfer fails
// with KindHeld and the partial is left unchanged.
func ResumeNever() ResumePolicy { return ResumePolicy{mode: resumeNever} }

// ResumeAsk emits EventResumeDecisionRequired, shows the partial in
// Status.Decision, and waits for Transfer.DecideResume. Without a decision
// within Timeouts.Decision, the transfer fails with
// KindResumeDecisionTimeout and the partial is kept. It needs no event
// subscriber (OE-13).
func ResumeAsk() ResumePolicy { return ResumePolicy{mode: resumeAsk} }

// overlapOr returns the policy's overlap, or def when it has none.
func (p ResumePolicy) overlapOr(def uint64) uint64 {
	if p.set {
		return uint64(p.overlap)
	}
	return def
}

// String returns the policy's mode, "auto", "ask" or "never", for logs and
// diagnostics.
func (p ResumePolicy) String() string {
	switch p.mode {
	case resumeNever:
		return "never"
	case resumeAsk:
		return "ask"
	}
	return "auto"
}

// ResumeDecision is the host's answer to EventResumeDecisionRequired.
type ResumeDecision uint8

const (
	DecideResume          ResumeDecision = iota // resume the partial
	DecideRestartFromZero                       // delete the partial and download from the start
	DecideAbort                                 // cancel the transfer, keeping the partial
	resumeDecisionCount
)

var resumeDecisionNames = [resumeDecisionCount]string{"resume", "restart from zero", "abort"}

// String returns the decision's name, for logs and diagnostics.
func (d ResumeDecision) String() string {
	if d < resumeDecisionCount {
		return resumeDecisionNames[d]
	}
	return "unknown decision"
}

// DefaultDecisionTimeout bounds a pending resume decision.
const DefaultDecisionTimeout = 300 * time.Second

// DecideResume answers a pending resume decision. A decision given before
// one is asked for is kept and used when it is. An unknown value is
// ignored. It never waits.
func (t *Transfer) DecideResume(d ResumeDecision) {
	if d >= resumeDecisionCount {
		return
	}
	t.mu.Lock()
	t.decision, t.hasDecision = d, true
	t.mu.Unlock()
	select {
	case t.decide <- struct{}{}:
	default:
	}
}

// storedDecision returns the host's decision, if it has given one.
func (t *Transfer) storedDecision() (ResumeDecision, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.decision, t.hasDecision
}

// needsChoice reports whether a partial found now existed before this
// transfer, and marks the check done: later attempts resume their own.
func (t *Transfer) needsChoice() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	first := !t.resumeChecked
	t.resumeChecked = true
	return first
}

// restartable reports whether the host may restart a partial held for
// reason h: the data cannot be resumed, but nothing else owns it. A busy,
// foreign, odd or publishing partial is never offered (§7.9).
func restartable(h store.HeldReason) bool {
	switch h {
	case store.HeldOrphan, store.HeldCorruptSidecar, store.HeldShorterThanCheckpoint,
		store.HeldLongerThanSize, store.HeldIdentityMismatch, store.HeldPartialMissing:
		return true
	}
	return false
}

// askable reports whether a partial found before this transfer goes to the
// resume policy: a resumable partial with data, or, under ResumeAsk, a held
// one the host may restart (only DecideRestartFromZero or DecideAbort then).
func (t *Transfer) askable(p store.Partial) bool {
	if p.Held == store.HeldNone {
		return p.Length > 0
	}
	return t.req.resume.mode == resumeAsk && restartable(p.Held)
}

// pendingChoice is a resume decision the attempt is waiting for.
type pendingChoice struct {
	partial store.Partial
	then    func(ResumeDecision)
	timeout func()
	timer   *time.Timer
	fire    chan struct{}
}

// choose applies the resume policy to a partial that existed before this
// transfer. then runs with the decision, now or when the host answers;
// timeout runs if the host does not answer in time.
func (a *attempt) choose(p store.Partial, then func(ResumeDecision), timeout func()) {
	switch a.t.req.resume.mode {
	case resumeNever:
		a.t.setFailurePartial(p)
		timeout = nil
		then(decideHeld)
		return
	case resumeAsk:
	default:
		then(DecideResume)
		return
	}
	if p.Held != store.HeldNone {
		// A held partial cannot be resumed: the host restarts or aborts.
		inner := then
		then = func(d ResumeDecision) {
			if d == DecideResume {
				a.t.setFailurePartial(p)
				d = decideHeld
			}
			inner(d)
		}
	}
	if d, ok := a.t.storedDecision(); ok {
		then(d)
		return
	}
	a.stopTimers() // the machine's timers wait while the host decides
	c := &pendingChoice{partial: p, then: then, timeout: timeout, fire: make(chan struct{}, 1)}
	c.timer = time.AfterFunc(a.c.cfg.Timeouts.Decision, func() {
		select {
		case c.fire <- struct{}{}:
		default:
		}
	})
	a.choice = c
	info := partialInfo(p)
	a.t.status.update(func(s *Status) { s.State, s.Decision = StateAwaitingDecision, info })
	a.t.emit(Event{Kind: EventResumeDecisionRequired, Partial: info})
}

// decideHeld is the internal answer for ResumeNever: fail with KindHeld.
const decideHeld = resumeDecisionCount

// decided runs when the host answers or the decision times out.
func (a *attempt) decided(timedOut bool) {
	c := a.choice
	if c == nil {
		return
	}
	a.choice = nil
	c.timer.Stop()
	a.t.status.update(func(s *Status) { s.Decision = PartialInfo{} })
	if timedOut {
		a.t.setFailurePartial(c.partial)
		c.timeout()
		return
	}
	d, _ := a.t.storedDecision()
	c.then(d)
}

// clearChoice drops a pending decision when the attempt ends without one.
func (a *attempt) clearChoice() {
	if a.choice != nil {
		a.choice.timer.Stop()
		a.choice = nil
		a.t.status.update(func(s *Status) { s.Decision = PartialInfo{} })
	}
}

// restartFromZero deletes the partial for the host's DecideRestartFromZero.
// It reports false, having failed the attempt, if the store refused.
func (a *attempt) restartFromZero(fail func(machine.ErrorKind)) bool {
	err := a.c.store.Restart(a.name)
	if err == nil {
		a.sidecar = false
		return true
	}
	if store.KindOf(err) == store.KindHeld {
		fail(machine.KindHeld)
	} else {
		fail(machine.KindStorage)
	}
	return false
}
