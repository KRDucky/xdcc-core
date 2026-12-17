// SPDX-License-Identifier: GPL-3.0-or-later

package machine

import "sync/atomic"

// GateValue is a value of the publication gate (§6).
type GateValue uint32

const (
	// GateOpen: nothing is committed to publication; cancellation is possible.
	GateOpen GateValue = iota
	// GateClosed: publication can never happen; the partial is kept.
	GateClosed
	// GateClosedDiscard: as GateClosed, and the partial is to be discarded.
	GateClosedDiscard
	// GateClaimed: the storage worker owns the outcome; cancellation is too late.
	GateClaimed
	gateCount
)

var gateNames = [gateCount]string{"open", "closed", "closed, discard", "claimed"}

func (g GateValue) String() string {
	if g < gateCount {
		return gateNames[g]
	}
	return "unknown gate value"
}

// IsClosed reports either closed value.
func (g GateValue) IsClosed() bool { return g == GateClosed || g == GateClosedDiscard }

// Gate is the publication gate. It leaves GateOpen at most once and never
// changes afterwards (INV-15). The zero value is open and ready to use.
type Gate struct{ v atomic.Uint32 }

// Load returns the current value.
func (g *Gate) Load() GateValue { return GateValue(g.v.Load()) }

// Close attempts Open → Closed, or Open → ClosedDiscard when discard is set.
// It returns the value after the attempt and whether this call changed it.
func (g *Gate) Close(discard bool) (GateValue, bool) {
	to := GateClosed
	if discard {
		to = GateClosedDiscard
	}
	if g.v.CompareAndSwap(uint32(GateOpen), uint32(to)) {
		return to, true
	}
	return g.Load(), false
}

// Claim attempts Open → Claimed. Only the storage worker calls it, as the
// first action of the Finalize job.
func (g *Gate) Claim() (GateValue, bool) {
	if g.v.CompareAndSwap(uint32(GateOpen), uint32(GateClaimed)) {
		return GateClaimed, true
	}
	return g.Load(), false
}

// CancelDisposition is what a cancel request achieved (§6 "Cancellation").
type CancelDisposition uint8

const (
	CancelAccepted CancelDisposition = iota
	CancelTooLate
	CancelAlreadyFinished
	cancelCount
)

var cancelNames = [cancelCount]string{"accepted", "too late", "already finished"}

func (c CancelDisposition) String() string {
	if c < cancelCount {
		return cancelNames[c]
	}
	return "unknown cancel disposition"
}

// Cancel applies a cancel request to the gate. committed reports whether the
// outcome is already committed, which takes precedence.
func (g *Gate) Cancel(discard, committed bool) CancelDisposition {
	if committed {
		return CancelAlreadyFinished
	}
	v, _ := g.Close(discard)
	if v.IsClosed() {
		return CancelAccepted
	}
	return CancelTooLate
}

// LedgerStage records how far publication went (§6). Each stage is stored
// before its operation begins, or after it returns where stated.
type LedgerStage uint32

const (
	// LedgerNone: the gate has not been claimed.
	LedgerNone LedgerStage = iota
	// LedgerClaimed: at claim; nothing changed on disk yet.
	LedgerClaimed
	// LedgerIntentDurable: after F1 returns; recovery would publish.
	LedgerIntentDurable
	// LedgerPublishInFlight: before F2 starts; only the worker or a probe can know.
	LedgerPublishInFlight
	// LedgerPublishUnknown: a probe returned Indeterminate and the record was handed over.
	LedgerPublishUnknown
	// LedgerPublished: after F2 success or a probe returning Same.
	LedgerPublished
	// LedgerCleaned: after F5 returns.
	LedgerCleaned
	ledgerCount
)

var ledgerNames = [ledgerCount]string{"none", "claimed", "intent durable", "publish in flight", "publish unknown", "published", "cleaned"}

func (s LedgerStage) String() string {
	if s < ledgerCount {
		return ledgerNames[s]
	}
	return "unknown ledger stage"
}

// ledgerAllowed reports whether the ledger may move from one stage to another.
func ledgerAllowed(from, to LedgerStage) bool {
	switch from {
	case LedgerNone:
		return to == LedgerClaimed
	case LedgerClaimed:
		return to == LedgerIntentDurable
	case LedgerIntentDurable:
		return to == LedgerPublishInFlight
	case LedgerPublishInFlight:
		// Back to IntentDurable only when a probe returned Different and the
		// conflict policy chose a new name, so F1 runs again for that name.
		// The earlier F2 was conclusively not a publication.
		return to == LedgerPublished || to == LedgerPublishUnknown || to == LedgerIntentDurable
	case LedgerPublishUnknown:
		return to == LedgerPublished
	case LedgerPublished:
		return to == LedgerCleaned
	}
	return false
}

// Ledger is the publication ledger. Stages move forward along the §6 order,
// with one exception: PublishInFlight back to IntentDurable, when a conflict
// rename chooses a new name and F1 runs again for it (ledgerAllowed). The
// zero value is LedgerNone.
type Ledger struct{ v atomic.Uint32 }

// Load returns the current stage.
func (l *Ledger) Load() LedgerStage { return LedgerStage(l.v.Load()) }

// Advance moves the ledger from its current stage to the next one. It refuses
// a move the §6 order does not allow, and returns whether it moved.
func (l *Ledger) Advance(to LedgerStage) bool {
	for {
		from := l.v.Load()
		if !ledgerAllowed(LedgerStage(from), to) {
			return false
		}
		if l.v.CompareAndSwap(from, uint32(to)) {
			return true
		}
	}
}

// Outcome is a committed terminal result.
type Outcome struct {
	Kind            TerminalKind
	Failure         ErrorKind // TerminalFailed
	Retry           RetryClass
	IntentPersisted bool // TerminalFailed: recovery may still publish
	Integrity       IntegrityLevel
	Publication     Publication
	CleanupPending  bool
	Bytes           uint64 // TerminalEndedUnverified: the bytes in the partial, A
}

// OutcomeCell commits an outcome exactly once: the first writer wins and later
// commits are refused (INV-6). The zero value is empty.
type OutcomeCell struct{ p atomic.Pointer[Outcome] }

// Commit stores o if nothing is committed yet. It refuses TerminalNone.
func (c *OutcomeCell) Commit(o Outcome) bool {
	if o.Kind == TerminalNone || o.Kind >= terminalCount {
		return false
	}
	return c.p.CompareAndSwap(nil, &o)
}

// Load returns the committed outcome and true, or false if none.
func (c *OutcomeCell) Load() (Outcome, bool) {
	p := c.p.Load()
	if p == nil {
		return Outcome{}, false
	}
	return *p, true
}
