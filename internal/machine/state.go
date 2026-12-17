// SPDX-License-Identifier: GPL-3.0-or-later

package machine

import "time"

// State is one transfer attempt's machine state. Its fields are unexported,
// so only Step and the constructors produce one; the zero value is a Preflight
// state of attempt 0 and is valid. State holds no pointers or slices, so
// copies are independent.
type State struct {
	kind    StateKind
	attempt uint32

	// Preflight facts about the partial.
	partialL, partialD uint64
	sidecarSize        uint64
	hasSidecarSize     bool

	offer     OfferInfo
	haveOffer bool
	acct      Accounting

	inflight       uint64 // bytes read and handed to the worker, not yet processed
	inflightChunks uint64

	lastAck        uint64
	acked          bool
	wSinceRecord   uint64 // W since the last checkpoint request
	poisoned       bool
	overrun        bool  // bytes beyond Z were offered
	uncheckedWrite bool  // a write did not complete as planned
	peerClosed     bool  // EOF seen
	drained        bool  // the Draining state was passed through
	sockets        uint8 // Connect or Listen actions this attempt (INV-7)
	awaitingClaim  bool  // Verifying passed; the Finalize job is queued
	integrity      IntegrityLevel
	pubUnknown     bool          // Finalizing: a probe returned Indeterminate
	queueUntil     time.Duration // when the attempt's queue wait ends, once queued
	queueSet       bool
	requestedAt    time.Duration // when the request reached the link
	offerFrom      time.Duration // when the current offer wait began
	offerDue       time.Duration // when the offer timer fires
	offerLag       time.Duration // request to first offer, unless queued: the bot's reply lag
	resumeAt       time.Duration // when RESUME was sent
	acceptDue      time.Duration // when the accept timer fires
	unsized        bool          // the offer had no size: Z is Params.UnsizedLimit
	rateRx         uint64        // bytes received in the current minimum-rate window
	timerGen       [timerCount]uint32
	timerArmed     [timerCount]bool
	ignored        uint64 // inputs that were invalid in their state

	outcome Outcome // terminal states
}

// NewState returns the Preflight state for an attempt.
func NewState(attempt uint32) State { return State{attempt: attempt} }

// NextAttempt returns the Preflight state of the next attempt after a failure
// whose class allows a retry. It carries nothing forward: the durable
// position comes back through the next InPreflight, read from the sidecar. It
// returns false for any other state.
func NextAttempt(s State) (State, bool) {
	if s.kind != StateFailed || s.outcome.Retry == RetryNever {
		return State{}, false
	}
	return State{attempt: s.attempt + 1}, true
}

// Kind returns the state's kind.
func (s State) Kind() StateKind { return s.kind }

// Attempt returns the attempt number.
func (s State) Attempt() uint32 { return s.attempt }

// Accounting returns the §7.6 counters. They are meaningful once an offer is
// accepted.
func (s State) Accounting() Accounting { return s.acct }

// InFlight returns the bytes handed to the worker and not yet processed.
func (s State) InFlight() uint64 { return s.inflight }

// Offer returns the matched offer and whether there is one.
func (s State) Offer() (OfferInfo, bool) { return s.offer, s.haveOffer }

// Outcome returns the outcome of a terminal state, and false otherwise.
func (s State) Outcome() (Outcome, bool) {
	if !s.kind.Terminal() {
		return Outcome{}, false
	}
	return s.outcome, true
}

// LastAck returns the last ACK value sent this attempt, and whether one was.
func (s State) LastAck() (uint64, bool) { return s.lastAck, s.acked }

// Poisoned reports whether a sync failed this attempt.
func (s State) Poisoned() bool { return s.poisoned }

// PublicationUnknown reports a Finalizing state whose probe was Indeterminate.
// It is not terminal (§6).
func (s State) PublicationUnknown() bool { return s.kind == StateFinalizing && s.pubUnknown }

// Unsized reports an offer without a size, whose Z is only a limit.
func (s State) Unsized() bool { return s.unsized }

// Ignored returns the number of inputs that were invalid in their state.
func (s State) Ignored() uint64 { return s.ignored }
