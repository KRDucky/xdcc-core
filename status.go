// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"sync"

	"github.com/KRDucky/xdcc-core/internal/machine"
)

// PublicState is a transfer's state as hosts see it.
type PublicState uint8

const (
	StateWaiting            PublicState = iota // waiting for a slot or the link
	StateRequesting                            // sending the request
	StateAwaitingOffer                         // waiting for the bot's offer
	StateQueued                                // in the bot's queue
	StateNegotiating                           // checking the offer, or resuming
	StateConnecting                            // opening the DCC connection
	StateReceiving                             // receiving data
	StateVerifying                             // checking the complete file
	StateFinalizing                            // publishing the file
	StatePublicationUnknown                    // publication could not be established (§6)
	StateRetryWait                             // waiting before the next attempt
	StateAwaitingDecision                      // waiting for the host's resume decision
	StateCompleted                             // terminal: the file is published; see Completed
	StateFailed                                // terminal: see TransferError
	StateCancelled                             // terminal: Cancel or Shutdown stopped it
	StateEndedUnverified                       // an offer without a size ended; see Unverified
	publicStateCount
)

var publicStateNames = [...]string{
	"waiting", "requesting", "awaiting offer", "queued", "negotiating", "connecting",
	"receiving", "verifying", "finalizing", "publication unknown", "retry wait",
	"awaiting decision", "completed", "failed", "cancelled", "ended unverified",
}

// String returns the state's name, for logs and diagnostics.
func (s PublicState) String() string {
	if s < publicStateCount {
		return publicStateNames[s]
	}
	return "unknown state"
}

// Terminal reports whether s is a committed outcome.
func (s PublicState) Terminal() bool { return s >= StateCompleted && s < publicStateCount }

func publicState(s machine.State) PublicState {
	switch k := s.Kind(); k {
	case machine.StatePreflight, machine.StateRequesting:
		return StateRequesting
	case machine.StateAwaitingOffer:
		return StateAwaitingOffer
	case machine.StateQueued:
		return StateQueued
	case machine.StateOfferReceived, machine.StateResumeRequested:
		return StateNegotiating
	case machine.StateConnecting, machine.StateListening:
		return StateConnecting
	case machine.StateVerifyingOverlap, machine.StateReceiving, machine.StateDraining:
		return StateReceiving
	case machine.StateVerifying:
		return StateVerifying
	case machine.StateFinalizing:
		if s.PublicationUnknown() {
			return StatePublicationUnknown
		}
		return StateFinalizing
	case machine.StateCompleted:
		return StateCompleted
	case machine.StateCancelled:
		return StateCancelled
	case machine.StateEndedUnverified:
		return StateEndedUnverified
	default:
		return StateFailed
	}
}

// Progress is a transfer's byte counts (§7.6).
type Progress struct {
	Position        uint64 // bytes known to be in the file, max(E, A); never moves backwards within an attempt
	Size            uint64 // the offered size; 0 for an offer without a size
	OverlapVerified uint64 // resumed bytes re-read and found equal (V)
	NewBytes        uint64 // bytes written by this attempt beyond the resume point (W)
}

// Status is a transfer's latest state.
type Status struct {
	State    PublicState // where the transfer is
	Attempt  uint32      // the current attempt, from 1; 0 before the first
	Name     string      // the final name, once known
	Progress Progress    // the byte counts of the current attempt
	// Decision is the partial a pending resume decision is about, while
	// State is StateAwaitingDecision (ResumeAsk).
	Decision PartialInfo
}

// statusCell is the latest-value cell of §6: the writer never waits, and
// every watcher either has a wake-up pending or will next read a value at
// least as new.
type statusCell struct {
	mu       sync.Mutex
	v        Status
	watchers map[*StatusWatch]struct{}
}

func (c *statusCell) set(s Status) {
	c.mu.Lock()
	c.store(s)
	c.mu.Unlock()
}

// store writes s and wakes every watcher. c.mu is held; the sends never wait.
func (c *statusCell) store(s Status) {
	c.v = s
	for w := range c.watchers {
		select {
		case w.ch <- struct{}{}:
		default: // a wake-up is already pending
		}
	}
}

// update applies f under the lock, so concurrent updaters (the task, and
// whichever goroutine commits the outcome) never lose each other's changes.
// A terminal state is final: a late progress update keeps it.
func (c *statusCell) update(f func(*Status)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.v
	f(&s)
	if c.v.State.Terminal() {
		s.State = c.v.State
	}
	c.store(s)
}

func (c *statusCell) get() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.v
}

// StatusWatch notifies about status changes. Notifications coalesce.
type StatusWatch struct {
	c  *statusCell
	ch chan struct{}
}

func (c *statusCell) watch() *StatusWatch {
	w := &StatusWatch{c: c, ch: make(chan struct{}, 1)}
	c.mu.Lock()
	if c.watchers == nil {
		c.watchers = map[*StatusWatch]struct{}{}
	}
	c.watchers[w] = struct{}{}
	c.mu.Unlock()
	return w
}

// Changed receives after any change since the last receive.
func (w *StatusWatch) Changed() <-chan struct{} { return w.ch }

// Status returns the latest status.
func (w *StatusWatch) Status() Status { return w.c.get() }

// Close stops notifications. Idempotent.
func (w *StatusWatch) Close() {
	w.c.mu.Lock()
	delete(w.c.watchers, w)
	w.c.mu.Unlock()
}
